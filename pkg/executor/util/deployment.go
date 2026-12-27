// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

// CreateOrGetDeployment waits for a new Deployment or reconciles the current one.
// A successful Create returns its UID even when the subsequent wait fails.
func CreateOrGetDeployment(ctx context.Context, kube kubernetes.Interface, logger logr.Logger, instanceID, namespace string, desired *appsv1.Deployment, timeout int) (*appsv1.Deployment, types.UID, error) {
	deployments := kube.AppsV1().Deployments(namespace)
	minScale := desiredReplicas(desired)
	current, err := deployments.Get(ctx, desired.Name, metav1.GetOptions{})
	var raceErr error
	if k8serrors.IsNotFound(err) {
		current, err = deployments.Create(ctx, desired, metav1.CreateOptions{})
		if err == nil {
			otelUtils.SpanTrackEvent(ctx, "deploymentCreated", otelUtils.GetAttributesForDeployment(current)...)
			latest, waitErr := WaitForDeployment(ctx, kube, logger, current, minScale, timeout)
			return latest, current.UID, waitErr
		}
		if k8serrors.IsAlreadyExists(err) {
			raceErr = err
			current, err = deployments.Get(ctx, desired.Name, metav1.GetOptions{})
		}
	}
	if err == nil {
		current, err = reconcileDeployment(ctx, kube, logger, instanceID, current, desired, minScale, timeout)
	}
	if err != nil {
		// Preserve AlreadyExists so a failed read or update cannot trigger deletion by name.
		if raceErr != nil {
			return nil, "", fmt.Errorf("%w: reconciling deployment: %w", raceErr, err)
		}
		return nil, "", err
	}
	return current, "", nil
}

func reconcileDeployment(ctx context.Context, kube kubernetes.Interface, logger logr.Logger, instanceID string, current, desired *appsv1.Deployment, minScale int32, timeout int) (*appsv1.Deployment, error) {
	if current.DeletionTimestamp != nil {
		return nil, DeploymentConflict(current)
	}
	if current.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] != instanceID {
		// Adopt without waiting for the rollout during executor bootstrap.
		current.Annotations = desired.Annotations
		current.Labels = desired.Labels
		current.OwnerReferences = desired.OwnerReferences
		AdoptConfigRevision(current, desired)
		spec := &current.Spec.Template.Spec
		spec.Containers = desired.Spec.Template.Spec.Containers
		spec.ServiceAccountName = desired.Spec.Template.Spec.ServiceAccountName
		spec.TerminationGracePeriodSeconds = desired.Spec.Template.Spec.TerminationGracePeriodSeconds
		updated, err := kube.AppsV1().Deployments(current.Namespace).Update(ctx, current, metav1.UpdateOptions{})
		if k8serrors.IsNotFound(err) {
			return nil, DeploymentConflict(current)
		}
		return updated, err
	}
	if err := EnsureDeploymentMinScale(ctx, kube, logger, current, minScale); err != nil {
		return nil, err
	}
	// Status may still count a pod that the idle reaper is removing.
	if DeploymentAvailable(current, minScale) {
		return current, nil
	}
	latest, err := WaitForDeployment(ctx, kube, logger, current, minScale, timeout)
	if errors.Is(err, ErrDeploymentNotAvailable) || errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("%w: %w", ErrDeploymentWaitTimeout, err)
	}
	return latest, err
}

// ScaleDeployment requests an exact count for the named deployment. A concurrent
// change is returned to the caller as a conflict.
func ScaleDeployment(ctx context.Context, kubeClient kubernetes.Interface, logger logr.Logger, ns, name string, replicas int32) error {
	dep, err := kubeClient.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if dep.DeletionTimestamp != nil {
		return DeploymentConflict(dep)
	}
	return updateScale(ctx, kubeClient, logger, dep, replicas)
}

// EnsureDeploymentMinScale raises a deployment to the specialization minimum.
// Retry only a rejected write. The HPA may have already scaled above the
// minimum by the time we read again.
func EnsureDeploymentMinScale(ctx context.Context, kubeClient kubernetes.Interface, logger logr.Logger, observed *appsv1.Deployment, minimum int32) error {
	retryWrite := false
	return retry.OnError(retry.DefaultRetry, func(error) bool { return retryWrite }, func() error {
		current := observed
		if retryWrite {
			retryWrite = false
			if err := ctx.Err(); err != nil {
				return err
			}
			fresh, err := readDeployment(ctx, kubeClient, observed)
			if err != nil {
				return err
			}
			current = fresh
		}
		if current.DeletionTimestamp != nil {
			return DeploymentConflict(current)
		}
		if desiredReplicas(current) >= minimum {
			return nil
		}
		err := updateScale(ctx, kubeClient, logger, current, minimum)
		retryWrite = k8serrors.IsConflict(err)
		return err
	})
}

// DeploymentConflict prevents both executors from cleaning up a replacement by name.
func DeploymentConflict(dep *appsv1.Deployment) error {
	return k8serrors.NewConflict(appsv1.Resource("deployments"), dep.Name, errors.New("deployment disappeared, changed identity or is terminating"))
}

func readDeployment(ctx context.Context, kube kubernetes.Interface, observed *appsv1.Deployment) (*appsv1.Deployment, error) {
	dep, err := kube.AppsV1().Deployments(observed.Namespace).Get(ctx, observed.Name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return nil, DeploymentConflict(observed)
	}
	if err != nil {
		return nil, err
	}
	if dep.UID != observed.UID || dep.DeletionTimestamp != nil {
		return nil, DeploymentConflict(observed)
	}
	return dep, nil
}

func updateScale(ctx context.Context, kubeClient kubernetes.Interface, logger logr.Logger, dep *appsv1.Deployment, replicas int32) error {
	ns, name := dep.Namespace, dep.Name
	otelUtils.SpanTrackEvent(ctx, "scaleDeployment", otelUtils.MapToAttributes(map[string]string{
		"deployment-name":      name,
		"deployment-namespace": ns,
		"replicas":             fmt.Sprintf("%d", replicas),
	})...)
	logger = otelUtils.LoggerWithTraceID(ctx, logger)
	logger.Info("scaling deployment",
		"deployment", name,
		"namespace", ns,
		"replicas", replicas)
	_, err := kubeClient.AppsV1().Deployments(ns).UpdateScale(ctx, name, &autoscalingv1.Scale{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       ns,
			UID:             dep.UID,
			ResourceVersion: dep.ResourceVersion,
		},
		Spec: autoscalingv1.ScaleSpec{
			Replicas: replicas,
		},
	}, metav1.UpdateOptions{})
	if k8serrors.IsNotFound(err) {
		return DeploymentConflict(dep)
	}
	return err
}

// waitPollInitialDelay/waitPollMaxDelay shape WaitForDeployment's adaptive
// poll: scale-from-zero deployments usually become available well under a
// second, so polling starts fine-grained and backs off ×1.5 to the old 1s
// interval — a fixed 1s tick quantized every newdeploy/container cold start
// up to a full second.
const (
	waitPollInitialDelay = 50 * time.Millisecond
	waitPollMaxDelay     = time.Second
)

// nextWaitPollDelay returns the poll interval following cur.
func nextWaitPollDelay(cur time.Duration) time.Duration {
	return min(cur*3/2, waitPollMaxDelay)
}

// ErrDeploymentNotAvailable is the reason WaitForDeployment's timeout error
// carries: the deployment did not report enough available replicas in the
// window. Callers distinguish it from polling/API failures with errors.Is.
var ErrDeploymentNotAvailable = errors.New("deployment did not become available")

// ErrDeploymentWaitTimeout marks a WaitForDeployment timeout on a deployment
// that already existed when the wait began. The newdeploy and container
// managers wrap the timeout error with it on that path so destroyOnCreateError
// can leave the objects standing: they are complete, may already serve
// traffic, and a status that lags the spec (a paused rollout, a stalled
// deployment controller) can hold the wait past the timeout window without
// the deployment being broken. Polling and API failures keep their original
// classification; a timeout on the create path stays unwrapped and still
// tears down the half-created objects.
var ErrDeploymentWaitTimeout = errors.New("wait on an existing deployment timed out")

func desiredReplicas(dep *appsv1.Deployment) int32 {
	if dep.Spec.Replicas == nil {
		return 1
	}
	return *dep.Spec.Replicas
}

// DeploymentAvailable reports whether depl has at least replicas available,
// as observed by the deployment controller for the spec currently stored.
//
// The generation gate matters on the scale-from-zero path. UpdateScale only
// writes the spec and bumps metadata.generation; status is written later, by
// the deployment controller. A Get issued right after ScaleDeployment can
// therefore still carry the status of the previous generation, which counts
// the pod the idle reaper is tearing down, so AvailableReplicas alone would
// report a serving deployment while the Service has no endpoint. Until
// ObservedGeneration catches up, the status says nothing about this scale
// request. Same gate as WaitForDeploymentRollout in the integration framework.
//
// The spec check covers the way down. Once the idle reaper scales the
// deployment in, Spec.Replicas drops at once while the status can still count
// the pod that is going away, which would keep a cached function service
// looking valid.
func DeploymentAvailable(depl *appsv1.Deployment, replicas int32) bool {
	return depl.DeletionTimestamp == nil && desiredReplicas(depl) >= replicas &&
		depl.Status.ObservedGeneration >= depl.Generation &&
		depl.Status.AvailableReplicas >= replicas
}

// WaitForDeployment polls the deployment until the deployment controller has
// observed the current spec and reports at least replicas AvailableReplicas,
// or until specializationTimeout seconds elapse. Shared by the newdeploy and
// container managers. specializationTimeout is floored at
// fv1.DefaultSpecializationTimeOut. AvailableReplicas is used in preference to
// ReadyReplicas since the pods may not be able to serve network traffic yet.
func WaitForDeployment(ctx context.Context, kubeClient kubernetes.Interface, logger logr.Logger, depl *appsv1.Deployment, replicas int32, specializationTimeout int) (latestDepl *appsv1.Deployment, err error) {
	oldStatus := depl.Status
	otelUtils.SpanTrackEvent(ctx, "waitForDeployment", otelUtils.GetAttributesForDeployment(depl)...)
	// if no specializationTimeout is set, use default value
	if specializationTimeout < fv1.DefaultSpecializationTimeOut {
		specializationTimeout = fv1.DefaultSpecializationTimeOut
	}

	logger = otelUtils.LoggerWithTraceID(ctx, logger)

	// Bound the Kubernetes GETs as well as the delays between them.
	// The parent may carry an earlier specialization deadline.
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(specializationTimeout)*time.Second)
	defer cancel()
	deadline, _ := waitCtx.Deadline()
	expired := func() bool { return waitCtx.Err() != nil || !time.Now().Before(deadline) }
	delay := waitPollInitialDelay
	// One reusable timer across polls (Reset is safe on Go ≥1.23 timers)
	// instead of a time.After allocation per iteration.
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	latestDepl = depl
	for !expired() {
		current, readErr := readDeployment(waitCtx, kubeClient, depl)
		// A response can race cancellation. Never publish a late success.
		if expired() {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
		latestDepl = current
		if DeploymentAvailable(latestDepl, replicas) {
			otelUtils.SpanTrackEvent(ctx, "deploymentAvailable", otelUtils.GetAttributesForDeployment(latestDepl)...)
			return latestDepl, nil
		}
		timer.Reset(delay)
		select {
		case <-waitCtx.Done():
		case <-timer.C:
		}
		delay = nextWaitPollDelay(delay)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// The clock can reach the parent deadline before its timer runs.
	if parent, ok := ctx.Deadline(); ok && !time.Now().Before(parent) {
		return nil, context.DeadlineExceeded
	}
	logger.Error(nil, "Deployment provision failed within timeout window", "name", latestDepl.Name, "old_status", oldStatus,
		"current_status", latestDepl.Status, "timeout", specializationTimeout)

	// this error appears in the executor pod logs
	timeoutError := fmt.Errorf("%w within the timeout window of %d seconds", ErrDeploymentNotAvailable, specializationTimeout)
	return nil, timeoutError
}

// RefreshDeploymentConfig uses the same reference namespace and main
// container as deployment creation. Never synthesize a missing container
// or overwrite its image during a configuration-only rollout.
func RefreshDeploymentConfig(ctx context.Context, kube kubernetes.Interface, workloadNS string, fn *fv1.Function, identity labels.Set, main string) error {
	if fn.UID == "" || identity[fv1.FUNCTION_UID] != string(fn.UID) {
		return fmt.Errorf("missing function identity for %s/%s", fn.Namespace, fn.Name)
	}
	deployments := kube.AppsV1().Deployments(workloadNS)
	selector := identity.AsSelector()
	list, err := deployments.List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return err
	}
	var failures []error
	for i := range list.Items {
		observed := &list.Items[i]
		current := observed
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			// Status writes also advance resourceVersion. Retry those against a
			// fresh read, but never carry a decision across a spec or owner change.
			if current == nil {
				fresh, err := deployments.Get(ctx, observed.Name, metav1.GetOptions{})
				if err != nil {
					return err
				}
				if fresh.UID != observed.UID || fresh.Generation != observed.Generation || !selector.Matches(labels.Set(fresh.Labels)) {
					return nil
				}
				current = fresh
			}
			if current.DeletionTimestamp != nil {
				return nil
			}
			if !DoesContainerExistInPodSpec(main, &current.Spec.Template.Spec) {
				return fmt.Errorf("runtime container %q missing from deployment %s/%s", main, workloadNS, current.Name)
			}
			count, digest, err := DeploymentConfigRevision(ctx, kube, fn.Namespace, fn.Spec)
			if err != nil {
				return err
			}
			patch := fmt.Sprintf(`{"metadata":{"uid":%q,"resourceVersion":%q},"spec":{"template":{"metadata":{"annotations":{"%s":%q}},"spec":{"containers":[{"name":%q,"env":[{"name":%q,"value":"%d"}]}]}}}}`, current.UID, current.ResourceVersion, ConfigRevisionAnnotation, digest, main, fv1.ResourceVersionCount, count)
			_, err = deployments.Patch(ctx, current.Name, types.StrategicMergePatchType, []byte(patch), metav1.PatchOptions{})
			current = nil
			return err
		})
		if err != nil && !k8serrors.IsNotFound(err) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// ConfigRevisionAnnotation identifies the configuration used by the pod.
const ConfigRevisionAnnotation = "fission.io/config-revision"

// AdoptConfigRevision copies only the platform marker. Other pod annotations
// may have been added by admission or by the deployment operator.
func AdoptConfigRevision(existing, desired *appsv1.Deployment) {
	revision := desired.Spec.Template.Annotations[ConfigRevisionAnnotation]
	if revision == "" {
		delete(existing.Spec.Template.Annotations, ConfigRevisionAnnotation)
		return
	}
	metav1.SetMetaDataAnnotation(&existing.Spec.Template.ObjectMeta, ConfigRevisionAnnotation, revision)
}

// ConfigRevisions maps kind/name to UID and opaque resource version.
// Missing references have an empty pair. No Secret values are included.
type ConfigRevisions map[string][2]string

// Digest returns a stable rollout marker independent of enumeration order.
func (revisions ConfigRevisions) Digest() (string, error) {
	if len(revisions) == 0 {
		return "", nil
	}
	// JSON sorts the map keys. Keep resource versions opaque.
	data, err := json.Marshal(revisions, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// DeploymentConfigRevision computes both markers from the same API reads.
// Keep RESOURCE_VERSION_COUNT for existing runtimes. Distinct sets can have
// equal sums, so the pod template also needs the full revision digest.
func DeploymentConfigRevision(ctx context.Context, client kubernetes.Interface, namespace string, spec fv1.FunctionSpec) (int64, string, error) {
	count, revisions, err := referencedResources(ctx, client, namespace, spec)
	if err != nil {
		return 0, "", err
	}
	digest, err := revisions.Digest()
	return count, digest, err
}

// ReferencedResourcesRVSum returns the legacy numeric environment value.
func ReferencedResourcesRVSum(ctx context.Context, client kubernetes.Interface, namespace string, spec fv1.FunctionSpec) (int64, error) {
	count, _, err := referencedResources(ctx, client, namespace, spec)
	return count, err
}

func referencedResources(ctx context.Context, client kubernetes.Interface, namespace string, spec fv1.FunctionSpec) (int64, ConfigRevisions, error) {
	var rvCount int64
	revisions := make(ConfigRevisions)
	// Deduplicate: the same object referenced via Spec.Secrets AND an env
	// field must contribute once, or removing one of two references would
	// change the sum and roll pods for a content-identical state.
	secretNames := make(map[string]struct{})
	for _, ref := range spec.Secrets {
		if ref.Namespace == namespace {
			secretNames[ref.Name] = struct{}{}
		}
	}
	// Env references are same-namespace by construction (LocalObjectReference).
	for _, name := range spec.EnvSecretNames() {
		secretNames[name] = struct{}{}
	}
	cfgmapNames := make(map[string]struct{})
	for _, ref := range spec.ConfigMaps {
		if ref.Namespace == namespace {
			cfgmapNames[ref.Name] = struct{}{}
		}
	}
	for _, name := range spec.EnvConfigMapNames() {
		cfgmapNames[name] = struct{}{}
	}

	for name := range secretNames {
		s, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if k8serrors.IsNotFound(err) {
				revisions["secret/"+name] = [2]string{}
				continue
			}
			return 0, nil, err
		}
		revisions["secret/"+name] = [2]string{string(s.UID), s.ResourceVersion}
		rv, _ := strconv.ParseInt(s.ResourceVersion, 10, 64)
		rvCount += rv
	}

	for name := range cfgmapNames {
		cfg, err := client.CoreV1().ConfigMaps(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if k8serrors.IsNotFound(err) {
				revisions["configmap/"+name] = [2]string{}
				continue
			}
			return 0, nil, err
		}
		revisions["configmap/"+name] = [2]string{string(cfg.UID), cfg.ResourceVersion}
		rv, _ := strconv.ParseInt(cfg.ResourceVersion, 10, 64)
		rvCount += rv
	}

	return rvCount, revisions, nil
}
