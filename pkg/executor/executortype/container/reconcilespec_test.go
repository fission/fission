// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package container

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/fscache"
	hpautils "github.com/fission/fission/pkg/executor/util/hpa"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

func newSpecTestContainer(t *testing.T) *Container {
	t.Helper()
	logger := loggerfactory.GetLogger()
	kubeClient := fake.NewClientset()
	return &Container{
		logger:           logger,
		kubernetesClient: kubeClient,
		fsCache:          fscache.MakeFunctionServiceCache(logger),
		nsResolver:       utils.DefaultNSResolver(),
		hpaops:           hpautils.NewHpaOperations(logger, kubeClient, "test-instance"),
	}
}

func countDeploymentUpdates(t *testing.T, caaf *Container) int {
	t.Helper()
	n := 0
	// SAFETY: the test constructs caaf with a *fake.Clientset.
	for _, a := range caaf.kubernetesClient.(*fake.Clientset).Actions() {
		if a.GetVerb() == "update" && a.GetResource().Resource == "deployments" {
			n++
		}
	}
	return n
}

// seedFnWithDeployment creates the function's deployment via the production
// spec builder (so the selector and annotations are the real ones), records it
// in the fake clientset, and registers the live fsvc entry the helper resolves
// through. The deployment's RV annotation is whatever fn.ResourceVersion was at
// seed time.
func seedFnWithDeployment(t *testing.T, caaf *Container, fn *fv1.Function) string {
	t.Helper()
	objName := caaf.getObjName(fn)
	one := int32(1)
	depl, err := caaf.getDeploymentSpec(t.Context(), fn, &one, objName, "default",
		caaf.getDeployLabels(fn.ObjectMeta), caaf.getDeployAnnotations(fn.ObjectMeta))
	require.NoError(t, err)
	_, err = caaf.kubernetesClient.AppsV1().Deployments("default").Create(t.Context(), depl, metav1.CreateOptions{})
	require.NoError(t, err)
	_, err = caaf.fsCache.Add(fscache.FuncSvc{
		Name:     objName,
		Function: &fn.ObjectMeta,
		Address:  "10.0.0.1:8888",
		Executor: fv1.ExecutorTypeContainer,
	})
	require.NoError(t, err)
	return objName
}

// TestContainerReconcileDeploymentSpec pins the helper's four branches — the
// RV-equal no-op is the idempotency claim every create-routed reconcile leans
// on, and the stale branch is the level-trigger that un-swallows a coalesced
// update.
func TestContainerReconcileDeploymentSpec(t *testing.T) {
	t.Parallel()

	t.Run("no live cache entry is a no-op", func(t *testing.T) {
		t.Parallel()
		caaf := newSpecTestContainer(t)
		fn := newTestContainerFunction()
		fn.UID = "00000000-0000-0000-0000-000000000001"
		require.NoError(t, caaf.reconcileDeploymentSpec(t.Context(), fn))
		assert.Zero(t, countDeploymentUpdates(t, caaf))
	})

	t.Run("deployment gone is a no-op, not an error", func(t *testing.T) {
		t.Parallel()
		caaf := newSpecTestContainer(t)
		fn := newTestContainerFunction()
		fn.UID = "00000000-0000-0000-0000-000000000002"
		_, err := caaf.fsCache.Add(fscache.FuncSvc{
			Name: "vanished", Function: &fn.ObjectMeta, Address: "10.0.0.9:8888", Executor: fv1.ExecutorTypeContainer,
		})
		require.NoError(t, err)
		require.NoError(t, caaf.reconcileDeploymentSpec(t.Context(), fn))
		assert.Zero(t, countDeploymentUpdates(t, caaf))
	})

	t.Run("matching RV annotation issues no update", func(t *testing.T) {
		t.Parallel()
		caaf := newSpecTestContainer(t)
		fn := newTestContainerFunction()
		fn.UID = "00000000-0000-0000-0000-000000000003"
		fn.ResourceVersion = "41"
		seedFnWithDeployment(t, caaf, fn)
		require.NoError(t, caaf.reconcileDeploymentSpec(t.Context(), fn))
		assert.Zero(t, countDeploymentUpdates(t, caaf), "an already-current deployment must not be rewritten")
	})

	t.Run("stale RV annotation pushes the current spec", func(t *testing.T) {
		t.Parallel()
		caaf := newSpecTestContainer(t)
		fn := newTestContainerFunction()
		fn.UID = "00000000-0000-0000-0000-000000000004"
		fn.ResourceVersion = "41"
		objName := seedFnWithDeployment(t, caaf, fn)

		fn.ResourceVersion = "42" // the update the deployment never saw
		require.NoError(t, caaf.reconcileDeploymentSpec(t.Context(), fn))
		assert.Equal(t, 1, countDeploymentUpdates(t, caaf), "a stale deployment must be converged")

		depl, err := caaf.kubernetesClient.AppsV1().Deployments("default").Get(t.Context(), objName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "42", depl.Annotations[fv1.FUNCTION_RESOURCE_VERSION],
			"the converged deployment must carry the new function RV")
	})
}

// TestContainerUpdateFuncDeploymentSelectorGuard pins the immutable-selector
// guard: a Function whose CR labels changed (which changes the computed
// selector without bumping Generation) must be left in place with a nil
// return — an Update would be rejected by the API server, and an error here
// requeues forever against a permanently immutable field.
func TestContainerUpdateFuncDeploymentSelectorGuard(t *testing.T) {
	t.Parallel()
	caaf := newSpecTestContainer(t)
	fn := newTestContainerFunction()
	fn.UID = "00000000-0000-0000-0000-000000000005"
	fn.ResourceVersion = "41"
	seedFnWithDeployment(t, caaf, fn)

	fn.Labels = map[string]string{"team": "other"} // changes getDeployLabels -> selector
	fn.ResourceVersion = "42"
	require.NoError(t, caaf.updateFuncDeployment(t.Context(), fn),
		"a selector change must be skipped, never surfaced as a requeue-forever error")
	assert.Zero(t, countDeploymentUpdates(t, caaf), "no in-place Update may be attempted across a selector change")
}

func TestRefreshRuntimeConfig(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mgr := newSpecTestContainer(t)
	mgr.nsResolver = &utils.NamespaceResolver{FunctionNamespace: "workloads"}
	fn := fnForObjName("worker", "default")
	fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeContainer
	fn.Spec.ConfigMaps = []fv1.ConfigMapReference{{Name: "options", Namespace: fn.Namespace}}
	dep := &appsv1.Deployment{Name: "worker", Namespace: "workloads", UID: "deployment", ResourceVersion: "7", Labels: mgr.getDeployLabels(fn.ObjectMeta)}
	dep.Spec.Template.Spec.Containers = []apiv1.Container{{Name: fn.Name, Env: []apiv1.EnvVar{{Name: fv1.ResourceVersionCount, Value: "1"}}}}
	mgr.kubernetesClient = fake.NewSimpleClientset(dep,
		&apiv1.ConfigMap{Namespace: fn.Namespace, Name: "options", ResourceVersion: "31"},
		&apiv1.ConfigMap{Namespace: dep.Namespace, Name: "options", ResourceVersion: "42"})
	require.NoError(t, mgr.RefreshFuncPods(ctx, mgr.logger, *fn))
	got, err := mgr.kubernetesClient.AppsV1().Deployments(dep.Namespace).Get(ctx, dep.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "31", got.Spec.Template.Spec.Containers[0].Env[0].Value)
}

func TestContainerUpdateScaleConflict(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mgr := newSpecTestContainer(t)
	fn := newTestContainerFunction()
	fn.UID = "00000000-0000-0000-0000-000000000006"
	fn.ResourceVersion = "41"
	name := seedFnWithDeployment(t, mgr, fn)
	kube, ok := mgr.kubernetesClient.(*fake.Clientset)
	require.True(t, ok)
	deps := kube.AppsV1().Deployments(fn.Namespace)
	original, err := deps.Get(ctx, name, metav1.GetOptions{})
	require.NoError(t, err)
	original.UID = "worker"
	original.ResourceVersion = "17"
	_, err = deps.Update(ctx, original, metav1.UpdateOptions{})
	require.NoError(t, err)
	fn.ResourceVersion = "42"
	scaled := false
	kube.PrependReactor("update", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		update, ok := a.(k8stesting.UpdateAction)
		require.True(t, ok)
		d, ok := update.GetObject().(*appsv1.Deployment)
		require.True(t, ok)
		assert.Equal(t, original.UID, d.UID)
		if !scaled {
			scaled = true
			live := original.DeepCopy()
			live.ResourceVersion = "18"
			live.Spec.Replicas = new(int32(7))
			require.NoError(t, kube.Tracker().Update(a.GetResource(), live, fn.Namespace))
			if d.ResourceVersion == original.ResourceVersion {
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), name, errors.New("scaled"))
			}
		}
		return false, nil, nil
	})
	err = mgr.reconcileDeploymentSpec(ctx, fn)
	assert.True(t, apierrors.IsConflict(err), "stale replica count must not be written: %v", err)
	require.NoError(t, mgr.reconcileDeploymentSpec(ctx, fn))
	got, err := deps.Get(ctx, name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "42", got.Annotations[fv1.FUNCTION_RESOURCE_VERSION])
	require.NotNil(t, got.Spec.Replicas)
	assert.Equal(t, int32(7), *got.Spec.Replicas)
}
