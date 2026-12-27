// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sTypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/maps"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

func (gp *GenericPool) getEnvironmentPoolLabels(env *fv1.Environment) map[string]string {
	envLabels := maps.CopyStringMap(env.Labels)
	delete(envLabels, fv1.POOL_OCI_IMAGE_HASH)
	delete(envLabels, fv1.ENVIRONMENT_RUNTIME_HASH)
	maps.MergeStringMap(envLabels, gp.poolIdentityLabels(env))
	return envLabels
}

// Only stable pool identity belongs in the immutable Deployment selector.
func (gp *GenericPool) poolIdentityLabels(env *fv1.Environment) map[string]string {
	envLabels := make(map[string]string)
	envLabels[fv1.EXECUTOR_TYPE] = string(fv1.ExecutorTypePoolmgr)
	envLabels[fv1.ENVIRONMENT_NAME] = env.Name
	envLabels[fv1.ENVIRONMENT_NAMESPACE] = env.Namespace
	envLabels[fv1.ENVIRONMENT_UID] = string(env.UID)
	envLabels["managed"] = "true" // this allows us to easily find pods managed by the deployment
	if gp.ociImageHash != "" {
		// Routes this pool's warm pods to its own readyPodQueue and keeps
		// the plain pool's seed/selectors from picking them up.
		envLabels[fv1.POOL_OCI_IMAGE_HASH] = gp.ociImageHash
	}
	return envLabels
}

func (gp *GenericPool) getDeployAnnotations(env *fv1.Environment) map[string]string {
	deployAnnotations := maps.CopyStringMap(env.Annotations)
	deployAnnotations[fv1.EXECUTOR_INSTANCEID_LABEL] = gp.instanceID
	return deployAnnotations
}

// podRelabelPatch is the strategic-merge patch that claims a pool pod for a
// function. No omitempty on either map: a nil map marshals as null, which is
// delete-semantics under StrategicMergePatchType, and omitting the key would
// silently turn that into a no-op.
type podRelabelPatch struct {
	Metadata podRelabelMetadata `json:"metadata"`
}

type podRelabelMetadata struct {
	ResourceVersion string            `json:"resourceVersion"`
	Annotations     map[string]string `json:"annotations"`
	Labels          map[string]string `json:"labels"`
}

// The queue stores names. A pod can be replaced or relabeled between
// enqueue and the cache read, before the patch version check can help.
func (gp poolSnapshot) ownsWarmPod(pod *apiv1.Pod) bool {
	hash, hasHash := pod.Labels[fv1.POOL_OCI_IMAGE_HASH]
	return pod.Namespace == gp.fnNamespace &&
		pod.Labels[fv1.EXECUTOR_TYPE] == string(fv1.ExecutorTypePoolmgr) &&
		pod.Labels[fv1.ENVIRONMENT_UID] == string(gp.environment.UID) &&
		pod.Labels["managed"] == "true" &&
		hash == gp.ociImageHash && hasHash == (gp.ociImageHash != "")
}

// choosePod picks a ready pod from the pool and relabels it, waiting if necessary.
// returns the key and pod API object.
func (gp poolSnapshot) choosePod(ctx context.Context, newLabels map[string]string) (string, *apiv1.Pod, error) {
	startTime := time.Now()
	podTimeout := startTime.Add(gp.podReadyTimeout)
	deadline, ok := ctx.Deadline()
	if ok {
		deadline = deadline.Add(-1 * time.Second)
		if deadline.Before(podTimeout) {
			podTimeout = deadline
		}
	}
	waitCtx, cancel := context.WithDeadline(ctx, podTimeout)
	defer cancel()
	expoDelay := 100 * time.Millisecond
	logger := otelUtils.LoggerWithTraceID(ctx, gp.logger)
	// The executor Manager cache is synced before the API server serves, so no
	// per-pool cache-sync wait is needed here anymore.
	for {
		otelUtils.SpanTrackEvent(ctx, "waitForPod", otelUtils.MapToAttributes(newLabels)...)
		key, err := gp.readyPodQueue.get(waitCtx)
		if err != nil {
			return "", nil, fmt.Errorf("waiting for a ready pod: %w", err)
		}
		logger.V(1).Info("got key from the queue", "key", key)
		namespace, name, err := cache.SplitMetaNamespaceKey(key)
		if err != nil {
			logger.Error(err, "error splitting key", "key", key)
			gp.readyPodQueue.Done(key)
			return "", nil, err
		}
		pod := &apiv1.Pod{}
		if err := gp.crClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, pod); err != nil {
			if ctx.Err() != nil {
				gp.readyPodQueue.Done(key)
				gp.readyPodQueue.AddAfter(key, 0)
				return "", nil, ctx.Err()
			}
			// Not in the cache (e.g. already specialized and relabelled out of the
			// poolmgr-managed set, or deleted): skip this stale key.
			logger.V(1).Info("ready pod not found in cache; skipping", "key", key, "err", err)
			gp.readyPodQueue.Done(key)
			continue
		}
		if !gp.ownsWarmPod(pod) {
			logger.V(1).Info("pod no longer belongs to this warm pool", "key", key)
			gp.readyPodQueue.Done(key)
			continue
		}
		if utils.IsPodTerminated(pod) {
			logger.Error(nil, "pod is terminated", "key", key)
			gp.readyPodQueue.Done(key)
			continue
		}
		if !utils.IsReadyPod(pod) {
			// Normal transient: the generic pod is still warming up. It is
			// requeued with exponential backoff and re-checked, so this is an
			// expected retry, not an error (it was logged at Error with a nil
			// error, which flooded the executor log during pool warm-up).
			//
			// Distinguish "no container statuses yet" (the race that causes
			// fetcher i/o timeouts — kubelet has not reported container status
			// so the fetcher HTTP server may not be listening) from "container
			// reported but not Ready" (normal warmup) so the log line is
			// actionable when debugging.
			if len(pod.Status.ContainerStatuses) == 0 {
				logger.Info("pod not ready: containerStatuses empty (kubelet has not reported yet)",
					"key", key, "pod", pod.Name, "podIP", pod.Status.PodIP,
					"phase", pod.Status.Phase, "delay", expoDelay)
			} else {
				ready, total := utils.PodContainerReadyStatus(pod)
				logger.V(1).Info("pod not ready, pod will be checked again",
					"key", key, "delay", expoDelay,
					"readyContainers", ready, "totalContainers", total)
			}
			gp.readyPodQueue.Done(key)
			gp.readyPodQueue.AddAfter(key, expoDelay)
			expoDelay *= 2
			continue
		}
		chosenPod := pod.DeepCopy()
		otelUtils.SpanTrackEvent(ctx, "foundPod", otelUtils.GetAttributesForPod(chosenPod)...)

		if gp.environment.Spec.AllowedFunctionsPerContainer != fv1.AllowedFunctionsPerContainerInfinite {
			// A second executor or a requeued key can still see managed=true
			// after another caller has claimed this pod. Require the exact
			// observed version so a stale patch cannot take ownership.
			// Append executor instance id to pod annotations to
			// indicate this pod is managed by this executor.
			annotations := gp.getDeployAnnotations(gp.environment)
			annotations[fv1.SERVE_PENDING_ANNOTATION] = "true"
			stampRuntime(annotations, chosenPod, gp.environment)
			patch := podRelabelPatch{Metadata: podRelabelMetadata{
				ResourceVersion: chosenPod.ResourceVersion,
				Annotations:     annotations,
				Labels:          newLabels,
			}}
			// Stays on encoding/json (v1): this is a StrategicMergePatch,
			// where a nil map marshals as null (= delete the field) under v1
			// but as {} (= no-op) under json/v2 — a semantic change, not just
			// a byte-level one.
			patchBytes, _ := json.Marshal(patch)
			logger.Info("relabel pod", "pod", string((patchBytes)))
			newPod, err := gp.kubernetesClient.CoreV1().Pods(chosenPod.Namespace).Patch(ctx, chosenPod.Name, k8sTypes.StrategicMergePatchType, patchBytes, metav1.PatchOptions{})
			if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				// ending retry loop when the request canceled
				gp.readyPodQueue.Done(key)
				gp.readyPodQueue.AddAfter(key, expoDelay)
				return "", nil, fmt.Errorf("failed to relabel pod: %w", err)
			} else if err != nil {
				logger.Error(err, "failed to relabel pod", "pod", chosenPod.Name, "delay", expoDelay)
				gp.readyPodQueue.Done(key)
				gp.readyPodQueue.AddAfter(key, expoDelay)
				expoDelay *= 2
				continue
			}
			otelUtils.SpanTrackEvent(ctx, "podRelabel", otelUtils.GetAttributesForPod(chosenPod)...)

			// With StrategicMergePatchType, the client-go sometimes return
			// nil error and the labels & annotations remain the same.
			// So we have to check both of them to ensure the patch success.
			for k, v := range newLabels {
				if newPod.Labels[k] != v {
					gp.readyPodQueue.Done(key)
					gp.readyPodQueue.AddAfter(key, expoDelay)
					return "", nil, fmt.Errorf("value of necessary labels '%s' mismatch: want '%s', get '%v'",
						k, v, newPod.Labels[k])
				}
			}
			for k, v := range annotations {
				if newPod.Annotations[k] != v {
					gp.readyPodQueue.Done(key)
					gp.readyPodQueue.AddAfter(key, expoDelay)
					return "", nil, fmt.Errorf("value of necessary annotations '%s' mismatch: want '%s', get '%v'",
						k, v, newPod.Annotations[k])
				}
			}
		}

		// Re-touch the pool's activity clock at claim time: the wait above
		// can consume most of the pod-ready window, and the idle reaper
		// must never see a pool that just claimed a pod as idle.
		gp.lastActive.Store(time.Now().UnixNano())

		logger.Info("chose pod", "labels", newLabels,
			"pod", chosenPod.Name, "elapsed_time", time.Since(startTime))

		return key, chosenPod, nil
	}
}

func (gp poolSnapshot) labelsForFunction(metadata *metav1.ObjectMeta) map[string]string {
	label := gp.getEnvironmentPoolLabels(gp.environment)
	label[fv1.FUNCTION_NAME] = metadata.Name
	label[fv1.FUNCTION_UID] = string(metadata.UID)
	label[fv1.FUNCTION_NAMESPACE] = metadata.Namespace // function CRD must stay within same namespace of environment CRD
	label["managed"] = "false"                         // this allows us to easily find pods not managed by the deployment
	return label
}

// specializedPodLabels is labelsForFunction plus the function-generation label
// (RFC-0002), and the function-version label when metadata carries one
// (RFC-0025) -- mirroring functionServiceSelector's belt-and-braces addition
// so the specialized pod stays self-describing alongside the Service that
// selects it. Used for the choosePod relabel only — listing/selection paths
// (RefreshFuncPods, the legacy useSvc/istio selectors) keep labelsForFunction so
// they still match pods of every generation.
func (gp poolSnapshot) specializedPodLabels(metadata *metav1.ObjectMeta) map[string]string {
	label := gp.labelsForFunction(metadata)
	label[fv1.FUNCTION_GENERATION] = strconv.FormatInt(metadata.Generation, 10)
	copyVersionLabel(label, metadata.Labels)
	return label
}

// A failed specialization has no cache entry for the idle reaper to
// revisit. Finish cleanup even if the specialization request was cancelled.
func (gp *GenericPool) scheduleDeletePod(ctx context.Context, name string, uid k8sTypes.UID) {
	gp.runDetached(ctx, "delete failed pool pod "+name, func(dctx context.Context) {
		if err := gp.deletePoolPod(dctx, name, uid); err != nil && !apierrors.IsConflict(err) {
			gp.logger.Error(err, "error deleting failed pool pod", "pod", name, "namespace", gp.fnNamespace)
		}
	})
}

// Keep the observed UID even if a delete succeeded but its reply was lost.
// A conflict tells the Istio caller to re-list before another claim.
func (gp *GenericPool) deletePoolPod(ctx context.Context, name string, uid k8sTypes.UID) error {
	if uid == "" {
		return fmt.Errorf("missing UID for pool pod %s/%s", gp.fnNamespace, name)
	}
	opts := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}
	return retry.OnError(retry.DefaultBackoff, func(err error) bool {
		return ctx.Err() == nil && !apierrors.IsConflict(err) && !apierrors.IsForbidden(err) && !apierrors.IsInvalid(err)
	}, func() error {
		err := gp.kubernetesClient.CoreV1().Pods(gp.fnNamespace).Delete(ctx, name, opts)
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	})
}

const (
	claimedRuntimeName = "fission.io/claimed-runtime"
	claimedRuntimeID   = "fission.io/claimed-container-id"
)

// Record the running container in the same resource-version guarded patch
// as the claim. A warm pod may already have restarted before specialization.
func stampRuntime(annotations map[string]string, pod *apiv1.Pod, env *fv1.Environment) {
	name := env.Name
	if c := env.Spec.Runtime.Container; c != nil && c.Name != "" && env.Spec.Runtime.PodSpec != nil {
		name = c.Name
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == name && status.ContainerID != "" {
			annotations[claimedRuntimeName] = name
			annotations[claimedRuntimeID] = status.ContainerID
			return
		}
	}
}

// A replacement process in the same pod has the same address, but no
// in-memory function. Do not infer replacement from a readiness transition.
func lostRuntime(pod *apiv1.Pod) bool {
	id := pod.Annotations[claimedRuntimeID]
	name := pod.Annotations[claimedRuntimeName]
	if id == "" || name == "" || pod.Labels["managed"] != "false" || pod.Labels[fv1.FUNCTION_UID] == "" || pod.Labels[fv1.EXECUTOR_TYPE] != string(fv1.ExecutorTypePoolmgr) || pod.DeletionTimestamp != nil {
		return false
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == name {
			return status.ContainerID != "" && status.ContainerID != id
		}
	}
	return false
}
