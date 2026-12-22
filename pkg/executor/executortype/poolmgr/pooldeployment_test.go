// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/util/workqueue"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

func deploymentFixture(t *testing.T) (*GenericPool, *k8sfake.Clientset) {
	t.Helper()
	gp := newTestGenericPool(t)
	gp.env = newTestEnv()
	gp.env.UID, gp.env.ResourceVersion = "env", "10"
	gp.fnNamespace = gp.env.Namespace
	gp.instanceID = "old"
	spec, err := gp.genDeploymentSpec(gp.env)
	require.NoError(t, err)
	depl := &appsv1.Deployment{ObjectMeta: gp.genDeploymentMeta(gp.env), Spec: *spec}
	depl.Namespace, depl.UID, depl.ResourceVersion = gp.fnNamespace, "pool-a", "17"
	depl.Finalizers = []string{"example.org/cleanup"}
	gp.deployment = depl.DeepCopy()
	gp.deployment.ResourceVersion = "12" // controller status advanced since creation
	kc := k8sfake.NewSimpleClientset(depl)
	gp.kubernetesClient = kc
	return gp, kc
}

func TestPoolDeploymentUpdate(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"adopt", "update"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			gp, kc := deploymentFixture(t)
			before, cached := gp.env, gp.deployment
			gp.instanceID = "new"
			next := before.DeepCopy()
			next.ResourceVersion = "11"
			next.Spec.Runtime.Image = "runtime:next"
			apply := func() error { return gp.updatePoolDeployment(t.Context(), next) }
			if operation == "adopt" {
				apply = func() error { return gp.createPoolDeployment(t.Context(), before) }
			}
			version := "17"
			kc.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				live := cached.DeepCopy()
				live.ResourceVersion = version
				return true, live, nil
			})
			attempts := 0
			kc.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
				attempts++
				// SAFETY: the typed deployments client sends an update action carrying a *appsv1.Deployment.
				got := action.(k8stesting.UpdateAction).GetObject().(*appsv1.Deployment)
				assert.Equal(t, cached.UID, got.UID)
				assert.Equal(t, cached.Finalizers, got.Finalizers)
				assert.Equal(t, version, got.ResourceVersion)
				if attempts == 1 {
					version = "18"
					return true, nil, k8serrors.NewConflict(action.GetResource().GroupResource(), got.Name, assert.AnError)
				}
				return false, nil, nil
			})
			require.True(t, k8serrors.IsConflict(apply()))
			assert.Same(t, before, gp.snapshot().environment)
			assert.Same(t, cached, gp.deployment, "a failed update must not publish the response")
			require.NoError(t, apply())
			assert.Equal(t, 2, attempts)
			assert.Equal(t, cached.Name, gp.deployment.Name)
			if operation == "update" {
				assert.Same(t, next, gp.snapshot().environment)
			}
		})
	}
}

func TestPoolDeploymentReplacement(t *testing.T) {
	t.Parallel()
	gp, kc := deploymentFixture(t)
	before := gp.env
	kc.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		replacement := gp.deployment.DeepCopy()
		replacement.UID = "pool-b"
		return true, replacement, nil
	})
	next := before.DeepCopy()
	next.ResourceVersion = "11"
	require.Error(t, gp.updatePoolDeployment(t.Context(), next))
	assert.Same(t, before, gp.snapshot().environment)
	for _, action := range kc.Actions() {
		assert.NotEqual(t, "update", action.GetVerb())
	}
}

func TestPoolDeploymentDeletePrecondition(t *testing.T) {
	t.Parallel()
	gp, kc := deploymentFixture(t)
	gp.readyPodQueue = workqueue.NewTypedDelayingQueueWithConfig(workqueue.TypedDelayingQueueConfig[string]{Name: "test-delete"})
	require.NoError(t, gp.destroy(t.Context()))
	actions := kc.Actions()
	require.Len(t, actions, 1)
	action, ok := actions[0].(k8stesting.DeleteAction)
	require.True(t, ok, "destroy should delete the deployment")
	opts := action.GetDeleteOptions()
	require.NotNil(t, opts.Preconditions)
	require.NotNil(t, opts.Preconditions.UID)
	assert.Equal(t, gp.deployment.UID, *opts.Preconditions.UID)
}

func TestPoolDeploymentAdoptChecksPool(t *testing.T) {
	t.Parallel()
	for _, label := range []string{fv1.ENVIRONMENT_UID, fv1.POOL_OCI_IMAGE_HASH} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			gp, kc := deploymentFixture(t)
			foreign := gp.deployment.DeepCopy()
			foreign.Labels[label] = "other"
			kc.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, foreign, nil
			})
			gp.deployment = nil
			gp.instanceID = "new"
			require.Error(t, gp.createPoolDeployment(t.Context(), gp.env))
			assert.Nil(t, gp.deployment)
			assert.Len(t, kc.Actions(), 1)
		})
	}
}

func TestPoolSelector(t *testing.T) {
	t.Parallel()
	gp := newTestGenericPool(t)
	env := newTestEnv()
	env.UID = "env"
	env.Labels = map[string]string{"team": "red", fv1.POOL_OCI_IMAGE_HASH: "custom", fv1.ENVIRONMENT_RUNTIME_HASH: "custom"}
	before := env.DeepCopy()
	spec, err := gp.genDeploymentSpec(env)
	require.NoError(t, err)
	sel, err := metav1.LabelSelectorAsSelector(spec.Selector)
	require.NoError(t, err)
	assert.True(t, sel.Matches(labels.Set(spec.Template.Labels)))
	assert.NotContains(t, spec.Template.Labels, fv1.POOL_OCI_IMAGE_HASH)
	assert.Equal(t, "red", spec.Template.Labels["team"])
	assert.Equal(t, before, env)

	next := env.DeepCopy()
	next.Labels["team"] = "blue"
	updated, err := gp.genDeploymentSpec(next)
	require.NoError(t, err)
	assert.Equal(t, spec.Selector, updated.Selector)
	assert.Equal(t, "blue", updated.Template.Labels["team"])
	assert.True(t, sel.Matches(labels.Set(updated.Template.Labels)))

	gp.env = next
	specialized := gp.snapshot().labelsForFunction(&metav1.ObjectMeta{Name: "fn"})
	assert.False(t, sel.Matches(labels.Set(specialized)))
	assert.NotContains(t, specialized, fv1.ENVIRONMENT_RUNTIME_HASH)
	assert.NotContains(t, specialized, fv1.POOL_OCI_IMAGE_HASH)
	gp.ociImageHash = "image"
	imagePod := gp.getEnvironmentPoolLabels(next)
	assert.Equal(t, "image", imagePod[fv1.POOL_OCI_IMAGE_HASH])
	assert.False(t, sel.Matches(labels.Set(imagePod)))
}

func TestLegacyPoolSelector(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"adopt", "update"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			gp, kc := deploymentFixture(t)
			old := gp.deployment.DeepCopy()
			old.Spec.Selector.MatchExpressions = nil
			old.Spec.Selector.MatchLabels["team"] = "red"
			old.Spec.Template.Labels["team"] = "red"
			kc.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, old.DeepCopy(), nil
			})
			next := gp.env.DeepCopy()
			next.Labels = map[string]string{"team": "blue", "region": "east"}
			if operation == "adopt" {
				gp.instanceID = "new"
				require.NoError(t, gp.createPoolDeployment(t.Context(), next))
			} else {
				next.ResourceVersion = "11"
				require.NoError(t, gp.updatePoolDeployment(t.Context(), next))
			}
			got := gp.deployment
			assert.Equal(t, old.Spec.Selector, got.Spec.Selector)
			assert.Equal(t, "red", got.Spec.Template.Labels["team"])
			assert.Equal(t, "east", got.Spec.Template.Labels["region"])
			assert.Equal(t, "blue", got.Labels["team"])
			assert.Equal(t, "blue", next.Labels["team"])
		})
	}
}
