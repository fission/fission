// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package container

import (
	"context"
	"fmt"
	"maps"

	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/util"
	"github.com/fission/fission/pkg/utils"
)

func (cn *Container) createOrGetDeployment(ctx context.Context, fn *fv1.Function, deployName string, deployLabels map[string]string, deployAnnotations map[string]string, deployNamespace string) (*appsv1.Deployment, types.UID, error) {

	// The specializationTimeout here refers to the creation of the pod and not the loading of function
	// as in other executors.
	specializationTimeout := fn.Spec.InvokeStrategy.ExecutionStrategy.SpecializationTimeout
	minScale := int32(fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale)

	// Always scale to at least one pod when createOrGetDeployment
	// is called. The idleObjectReaper will scale-in the deployment
	// later if no requests to the function.
	if minScale <= 0 {
		minScale = 1
	}

	deployment, err := cn.getDeploymentSpec(ctx, fn, &minScale, deployName, deployNamespace, deployLabels, deployAnnotations)
	if err != nil {
		return nil, "", err
	}

	return util.CreateOrGetDeployment(ctx, cn.kubernetesClient, cn.logger, cn.instanceID, deployNamespace, deployment, specializationTimeout)
}

func (cn *Container) updateDeployment(ctx context.Context, deployment *appsv1.Deployment, ns string) error {
	_, err := cn.kubernetesClient.AppsV1().Deployments(ns).Update(ctx, deployment, metav1.UpdateOptions{})
	return err
}

func (cn *Container) deleteDeployment(ctx context.Context, ns string, name string) error {
	// DeletePropagationBackground deletes the object immediately and dependent are deleted later
	// DeletePropagationForeground not advisable; it marks for deletion and API can still serve those objects
	deletePropagation := metav1.DeletePropagationBackground
	return cn.kubernetesClient.AppsV1().Deployments(ns).Delete(ctx, name, metav1.DeleteOptions{
		PropagationPolicy: &deletePropagation,
	})
}

func (cn *Container) getDeploymentSpec(ctx context.Context, fn *fv1.Function, targetReplicas *int32,
	deployName string, deployNamespace string, deployLabels map[string]string, deployAnnotations map[string]string) (*appsv1.Deployment, error) {

	replicas := int32(fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale)
	if targetReplicas != nil {
		replicas = *targetReplicas
	}

	if fn.Spec.PodSpec == nil {
		return nil, fmt.Errorf("podSpec is not set for function %s", fn.Name)
	}

	gracePeriodSeconds := int64(6 * 60)
	if fn.Spec.PodSpec.TerminationGracePeriodSeconds != nil && *fn.Spec.PodSpec.TerminationGracePeriodSeconds >= 0 {
		gracePeriodSeconds = *fn.Spec.PodSpec.TerminationGracePeriodSeconds
	}

	podAnnotations := make(map[string]string)

	if cn.useIstio {
		podAnnotations["sidecar.istio.io/inject"] = "false"
	}

	podLabels := make(map[string]string)

	maps.Copy(podLabels, deployLabels)

	// Set maxUnavailable and maxSurge to 20% is because we want
	// fission to rollout newer function version gradually without
	// affecting any online service. For example, if you set maxSurge
	// to 100%, the new ReplicaSet scales up immediately and may
	// consume all remaining compute resources which might be an
	// issue if a cluster's resource is on a budget.
	// TODO: add to ExecutionStrategy so that the user
	// can do more fine control over different functions.
	maxUnavailable := intstr.FromString("20%")
	maxSurge := intstr.FromString("20%")

	// Fission updates the pod template directly and does not use
	// Deployment rollback, so old ReplicaSets can be removed.
	revisionHistoryLimit := int32(0)

	resources := cn.getResources(fn)

	// Other executor types rely on Environments to add configmaps and secrets.
	// When the function declares RFC-0030 EnvFrom, that field is authoritative
	// and the legacy whole-object synthesis from the name-only references is
	// skipped — one source of truth, no double-injection (RFC-0030 §2). The
	// legacy synthesis is preserved byte-for-byte when the new field is absent.
	var envFromSources []apiv1.EnvFromSource
	if len(fn.Spec.EnvFrom) == 0 {
		var err error
		envFromSources, err = util.ConvertConfigSecrets(ctx, fn, cn.kubernetesClient)
		if err != nil {
			return nil, err
		}
	}

	rvCount, digest, err := util.DeploymentConfigRevision(ctx, cn.kubernetesClient, fn.Namespace, fn.Spec)
	if err != nil {
		return nil, err
	}

	if digest != "" {
		podAnnotations[util.ConfigRevisionAnnotation] = digest
	}

	// Platform-owned env for the user container, computed once: it seeds the
	// container AND is re-appended last by ApplyFunctionEnv below, whose
	// kubelet-last-wins ordering is what keeps these names authoritative.
	platformEnv := []apiv1.EnvVar{
		{
			Name:  fv1.ResourceVersionCount,
			Value: fmt.Sprintf("%d", rvCount),
		},
	}

	container := &apiv1.Container{
		Name:                   fn.Name,
		ImagePullPolicy:        cn.runtimeImagePullPolicy,
		TerminationMessagePath: "/dev/termination-log",
		// Connection-draining preStop hook; see utils.DrainLifecycle.
		Lifecycle: utils.DrainLifecycle(gracePeriodSeconds),
		Env:       platformEnv,
		EnvFrom:   envFromSources,
		// https://istio.io/docs/setup/kubernetes/additional-setup/requirements/
		Resources: resources,
	}
	// RFC-0030 §4 files mode. Poolmgr and newdeploy get this from the fetcher;
	// the container executor has none, so the same layout is produced with
	// native projected volumes. Built from the validated reference rather than
	// taken from pod-spec input, and applied BEFORE MergePodSpec so a
	// user-supplied podSpec cannot redirect a platform-constructed mount.
	mpVolumes, mpMounts, err := util.MountPathVolumes(fn)
	if err != nil {
		return nil, err
	}
	container.VolumeMounts = append(container.VolumeMounts, mpMounts...)

	podSpec, err := util.MergePodSpec(&apiv1.PodSpec{
		Containers:                    []apiv1.Container{*container},
		Volumes:                       mpVolumes,
		TerminationGracePeriodSeconds: &gracePeriodSeconds,
	}, fn.Spec.PodSpec)
	if err != nil {
		return nil, err
	}
	pod := apiv1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      podLabels,
			Annotations: podAnnotations,
		},
		Spec: *podSpec,
	}

	pod.Spec = *(util.ApplyImagePullSecret("", pod.Spec))

	// After MergePodSpec, so the user's own podspec cannot reorder the
	// platform-last guarantee (env podspec < EnvFrom < Env, platform above all).
	if err := util.ApplyFunctionEnv(&pod.Spec, fn.Name, deployNamespace, fn, platformEnv); err != nil {
		return nil, err
	}

	var ownerReferences []metav1.OwnerReference
	if cn.enableOwnerReferences {
		ownerReferences = []metav1.OwnerReference{
			*metav1.NewControllerRef(fn, fv1.SchemeGroupVersion.WithKind("Function")),
		}
	}
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:            deployName,
			Labels:          deployLabels,
			Annotations:     deployAnnotations,
			OwnerReferences: ownerReferences,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: deployLabels,
			},
			Template: pod,
			Strategy: appsv1.DeploymentStrategy{
				Type: appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{
					MaxUnavailable: &maxUnavailable,
					MaxSurge:       &maxSurge,
				},
			},
			RevisionHistoryLimit: &revisionHistoryLimit,
		},
	}

	return deployment, nil
}
