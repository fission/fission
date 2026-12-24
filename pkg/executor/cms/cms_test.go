// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package cms

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/executortype"
	fClient "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
)

// fakeExecutor satisfies executortype.ExecutorType by embedding the interface
// (the other methods are never called in these tests) and only implements
// RefreshFuncPods, recording invocations.
type fakeExecutor struct {
	executortype.ExecutorType
	refreshCount int
	refreshErr   error
}

func (f *fakeExecutor) RefreshFuncPods(context.Context, logr.Logger, fv1.Function) error {
	f.refreshCount++
	return f.refreshErr
}

const cmsNamespace = "ns1"

func functionRefingConfigMap(name, cmName string) fv1.Function {
	fn := fv1.Function{Name: name, Namespace: cmsNamespace}
	fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypePoolmgr
	fn.Spec.ConfigMaps = []fv1.ConfigMapReference{{Name: cmName, Namespace: cmsNamespace}}
	return fn
}

func functionRefingSecret(name, secretName string) fv1.Function {
	fn := fv1.Function{Name: name, Namespace: cmsNamespace}
	fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypePoolmgr
	fn.Spec.Secrets = []fv1.SecretReference{{Name: secretName, Namespace: cmsNamespace}}
	return fn
}

func TestGetConfigmapRelatedFuncs(t *testing.T) {
	t.Parallel()
	related := functionRefingConfigMap("fn-related", "cfg")
	unrelated := functionRefingConfigMap("fn-unrelated", "other")
	client := fClient.NewClientset(&related, &unrelated)

	meta := &metav1.ObjectMeta{Name: "cfg", Namespace: cmsNamespace}
	funcs, err := getConfigmapRelatedFuncs(t.Context(), meta, client)
	require.NoError(t, err)
	require.Len(t, funcs, 1)
	assert.Equal(t, "fn-related", funcs[0].Name)

	none, err := getConfigmapRelatedFuncs(t.Context(), &metav1.ObjectMeta{Name: "nope", Namespace: cmsNamespace}, client)
	require.NoError(t, err)
	assert.Empty(t, none)
}

func TestGetSecretRelatedFuncs(t *testing.T) {
	t.Parallel()
	related := functionRefingSecret("fn-related", "sec")
	unrelated := functionRefingSecret("fn-unrelated", "other")
	client := fClient.NewClientset(&related, &unrelated)

	meta := &metav1.ObjectMeta{Name: "sec", Namespace: cmsNamespace}
	funcs, err := getSecretRelatedFuncs(t.Context(), logr.Discard(), meta, client)
	require.NoError(t, err)
	require.Len(t, funcs, 1)
	assert.Equal(t, "fn-related", funcs[0].Name)
}

func TestRefreshPods(t *testing.T) {
	t.Run("invokes the executor for a known type", func(t *testing.T) {
		exec := &fakeExecutor{}
		types := map[fv1.ExecutorType]executortype.ExecutorType{fv1.ExecutorTypePoolmgr: exec}
		err := refreshPods(t.Context(), logr.Discard(), []fv1.Function{functionRefingConfigMap("fn", "cfg")}, types, make(map[refreshTarget]bool))
		require.NoError(t, err)
		assert.Equal(t, 1, exec.refreshCount)
	})

	t.Run("returns executor failures", func(t *testing.T) {
		exec := &fakeExecutor{refreshErr: errors.New("boom")}
		types := map[fv1.ExecutorType]executortype.ExecutorType{fv1.ExecutorTypePoolmgr: exec}
		err := refreshPods(t.Context(), logr.Discard(), []fv1.Function{functionRefingConfigMap("fn", "cfg")}, types, make(map[refreshTarget]bool))
		require.ErrorIs(t, err, exec.refreshErr)
		assert.Equal(t, 1, exec.refreshCount)
	})

	t.Run("unknown executor type is handled", func(t *testing.T) {
		err := refreshPods(t.Context(), logr.Discard(), []fv1.Function{functionRefingConfigMap("fn", "cfg")},
			map[fv1.ExecutorType]executortype.ExecutorType{}, make(map[refreshTarget]bool))
		require.NoError(t, err)
	})
}

func configMap(name, rv string) *apiv1.ConfigMap {
	return &apiv1.ConfigMap{Name: name, Namespace: cmsNamespace, ResourceVersion: rv}
}

func req(name string) ctrl.Request {
	return ctrl.Request{Name: name, Namespace: cmsNamespace}
}

func TestConfigMapReconciler(t *testing.T) {
	related := functionRefingConfigMap("fn", "cfg")
	exec := &fakeExecutor{}
	r := &ConfigMapReconciler{
		logger:        logr.Discard(),
		client:        crfake.NewClientBuilder().WithObjects(configMap("cfg", "2"), configMap("unreferenced", "1")).Build(),
		fissionClient: fClient.NewClientset(&related),
		types:         map[fv1.ExecutorType]executortype.ExecutorType{fv1.ExecutorTypePoolmgr: exec},
	}

	t.Run("referenced configmap recycles the function's pods", func(t *testing.T) {
		_, err := r.Reconcile(t.Context(), req("cfg"))
		require.NoError(t, err)
		assert.Equal(t, 1, exec.refreshCount)
	})

	t.Run("unreferenced configmap is a no-op", func(t *testing.T) {
		before := exec.refreshCount
		_, err := r.Reconcile(t.Context(), req("unreferenced"))
		require.NoError(t, err)
		assert.Equal(t, before, exec.refreshCount)
	})

	t.Run("deleted configmap is a no-op", func(t *testing.T) {
		before := exec.refreshCount
		_, err := r.Reconcile(t.Context(), req("gone"))
		require.NoError(t, err)
		assert.Equal(t, before, exec.refreshCount)
	})
}

func secret(name, rv string) *apiv1.Secret {
	return &apiv1.Secret{Name: name, Namespace: cmsNamespace, ResourceVersion: rv}
}

func TestSecretReconciler(t *testing.T) {
	related := functionRefingSecret("fn", "sec")
	exec := &fakeExecutor{}
	r := &SecretReconciler{
		logger:        logr.Discard(),
		client:        crfake.NewClientBuilder().WithObjects(secret("sec", "2")).Build(),
		fissionClient: fClient.NewClientset(&related),
		types:         map[fv1.ExecutorType]executortype.ExecutorType{fv1.ExecutorTypePoolmgr: exec},
	}
	_, err := r.Reconcile(t.Context(), req("sec"))
	require.NoError(t, err)
	assert.Equal(t, 1, exec.refreshCount)
}

func TestWatchHandoff(t *testing.T) {
	t.Parallel()
	w := newConfigWatch()
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[ctrl.Request]())
	t.Cleanup(q.ShutDown)
	w.OnAdd(configMap("initial", "1"), true)
	w.OnUpdate(configMap("same", "1"), configMap("same", "1"))
	w.OnUpdate(configMap("deleted", "1"), configMap("deleted", "2"))
	w.OnDelete(configMap("deleted", "2"))
	w.OnUpdate(secret("cfg", "1"), secret("cfg", "2"))
	w.OnUpdate(secret("cfg", "2"), secret("cfg", "3"))
	require.Len(t, w.pending, 1)
	assert.Zero(t, q.Len())
	require.NoError(t, w.Start(t.Context(), q))
	assert.Empty(t, w.pending)
	require.Equal(t, 1, q.Len())
	got, shutdown := q.Get()
	require.False(t, shutdown)
	assert.Equal(t, req("cfg"), got)
	w.OnUpdate(secret("cfg", "3"), secret("cfg", "4"))
	q.Done(got)
	assert.Equal(t, 1, q.Len(), "an update while processing must requeue the key")
}

func TestWatchConcurrentHandoff(t *testing.T) {
	t.Parallel()
	w := newConfigWatch()
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[ctrl.Request]())
	t.Cleanup(q.ShutDown)
	var updates sync.WaitGroup
	start := make(chan struct{})
	const keys = 100
	for i := range keys {
		updates.Go(func() {
			name := strconv.Itoa(i)
			<-start
			w.OnUpdate(secret(name, "1"), secret(name, "2"))
		})
	}
	close(start)
	require.NoError(t, w.Start(t.Context(), q))
	updates.Wait()
	assert.Equal(t, keys, q.Len())
}

func TestDefaultPoolRefresh(t *testing.T) {
	t.Parallel()
	fn := functionRefingSecret("fn", "sec")
	fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = ""
	exec := &fakeExecutor{}
	r := &SecretReconciler{
		logger:        logr.Discard(),
		client:        crfake.NewClientBuilder().WithObjects(secret("sec", "2")).Build(),
		fissionClient: fClient.NewClientset(&fn),
		types:         map[fv1.ExecutorType]executortype.ExecutorType{fv1.ExecutorTypePoolmgr: exec},
	}
	_, err := r.Reconcile(t.Context(), req("sec"))
	require.NoError(t, err)
	assert.Equal(t, 1, exec.refreshCount)
}

type snapshotExecutor struct {
	fakeExecutor
	generations []int64
}

func (s *snapshotExecutor) RefreshVersionPods(_ context.Context, _ logr.Logger, v *fv1.FunctionVersion) error {
	s.generations = append(s.generations, v.Spec.FunctionGeneration)
	return nil
}

func TestSnapshotOnlyRefresh(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		secret bool
		owner  string
		shared bool
		want   []int64
	}{
		{"secret", true, "owner", false, []int64{3}},
		{"configmap", false, "owner", false, []int64{3}},
		{"replaced", true, "retired", false, nil},
		{"shared", true, "owner", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			live := &fv1.Function{Name: "fn", Namespace: cmsNamespace, UID: "owner", Generation: 4}
			v := &fv1.FunctionVersion{Name: "fn-v3", Namespace: cmsNamespace}
			v.Spec.FunctionName = live.Name
			v.Spec.FunctionUID = types.UID(tc.owner)
			v.Spec.FunctionGeneration = 3
			v.Spec.Snapshot.Secrets = functionRefingSecret("fn", "shared").Spec.Secrets
			v.Spec.Snapshot.ConfigMaps = functionRefingConfigMap("fn", "shared").Spec.ConfigMaps
			if tc.shared {
				live.Spec.Secrets = v.Spec.Snapshot.Secrets
			}
			unrelated := v.DeepCopy()
			unrelated.Name = "fn-v2"
			unrelated.Spec.FunctionGeneration = 2
			unrelated.Spec.Snapshot = fv1.FunctionSpec{}
			sc := runtime.NewScheme()
			require.NoError(t, scheme.AddToScheme(sc))
			require.NoError(t, apiv1.AddToScheme(sc))
			c := crfake.NewClientBuilder().WithScheme(sc).
				WithIndex(&fv1.FunctionVersion{}, versionObjectIndex, versionObjectKeys).
				WithObjects(live, v, unrelated, secret("shared", "2"), configMap("shared", "2")).Build()
			exec := &snapshotExecutor{}
			backends := map[fv1.ExecutorType]executortype.ExecutorType{fv1.ExecutorTypePoolmgr: exec}
			fc := fClient.NewClientset(live)
			var err error
			if tc.secret {
				r := &SecretReconciler{logger: logr.Discard(), client: c, fissionClient: fc, types: backends}
				_, err = r.Reconcile(t.Context(), req("shared"))
			} else {
				r := &ConfigMapReconciler{logger: logr.Discard(), client: c, fissionClient: fc, types: backends}
				_, err = r.Reconcile(t.Context(), req("shared"))
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, exec.generations)
			if tc.shared {
				assert.Equal(t, 1, exec.refreshCount)
			} else {
				assert.Zero(t, exec.refreshCount)
			}
		})
	}
}

func TestVersionObjectKeys(t *testing.T) {
	t.Parallel()
	v := &fv1.FunctionVersion{Namespace: cmsNamespace}
	spec := &v.Spec.Snapshot
	spec.Secrets = []fv1.SecretReference{{Namespace: "other", Name: "excluded"}}
	spec.EnvFrom = []apiv1.EnvFromSource{{SecretRef: &apiv1.SecretEnvSource{LocalObjectReference: apiv1.LocalObjectReference{Name: "credentials"}}}}
	spec.Env = []apiv1.EnvVar{{ValueFrom: &apiv1.EnvVarSource{ConfigMapKeyRef: &apiv1.ConfigMapKeySelector{LocalObjectReference: apiv1.LocalObjectReference{Name: "options"}}}}}
	assert.ElementsMatch(t, []string{"secret/credentials", "configmap/options"}, versionObjectKeys(v))
	spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeNewdeploy
	assert.Empty(t, versionObjectKeys(v))
}

func TestPartialRefresh(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"secret", "configmap"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			a := functionRefingSecret("a", "cfg")
			a.UID = "healthy"
			a.Spec.ConfigMaps = functionRefingConfigMap("a", "cfg").Spec.ConfigMaps
			b := a.DeepCopy()
			b.Name, b.UID = "b", "failed"
			b.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeContainer
			failure := errors.New("temporary API failure")
			healthy, failed := &snapshotExecutor{}, &fakeExecutor{refreshErr: failure}
			owner := &fv1.Function{Name: "owner", Namespace: cmsNamespace, UID: "owner"}
			v := &fv1.FunctionVersion{Name: "owner-v1", Namespace: cmsNamespace}
			v.Spec.FunctionName, v.Spec.FunctionUID, v.Spec.FunctionGeneration = owner.Name, owner.UID, 1
			v.Spec.Snapshot = a.Spec
			sc := runtime.NewScheme()
			require.NoError(t, scheme.AddToScheme(sc))
			require.NoError(t, apiv1.AddToScheme(sc))
			backends := map[fv1.ExecutorType]executortype.ExecutorType{
				fv1.ExecutorTypePoolmgr: healthy, fv1.ExecutorTypeContainer: failed,
			}
			fc := fClient.NewClientset(&a, b)
			c := crfake.NewClientBuilder().WithScheme(sc).
				WithIndex(&fv1.FunctionVersion{}, versionObjectIndex, versionObjectKeys).
				WithObjects(owner, v, secret("cfg", "2"), configMap("cfg", "2")).Build()
			reconcile := (&SecretReconciler{logger: logr.Discard(), client: c, fissionClient: fc, types: backends}).Reconcile
			update := func() error { return c.Update(t.Context(), secret("cfg", "2")) }
			if kind == "configmap" {
				reconcile = (&ConfigMapReconciler{logger: logr.Discard(), client: c, fissionClient: fc, types: backends}).Reconcile
				update = func() error { return c.Update(t.Context(), configMap("cfg", "2")) }
			}
			_, err := reconcile(t.Context(), req("cfg"))
			require.ErrorIs(t, err, failure)
			assert.Equal(t, 1, healthy.refreshCount)
			failed.refreshErr = nil
			_, err = reconcile(t.Context(), req("cfg"))
			require.NoError(t, err)
			assert.Equal(t, 1, healthy.refreshCount)
			assert.Equal(t, 2, failed.refreshCount)
			assert.Equal(t, []int64{1}, healthy.generations)
			failed.refreshErr = failure
			_, err = reconcile(t.Context(), req("cfg"))
			require.ErrorIs(t, err, failure)
			require.NoError(t, update())
			failed.refreshErr = nil
			_, err = reconcile(t.Context(), req("cfg"))
			require.NoError(t, err)
			assert.Equal(t, 3, healthy.refreshCount)
			assert.Equal(t, 4, failed.refreshCount)
			assert.Equal(t, []int64{1, 1, 1}, healthy.generations)
		})
	}
}

func TestWatchReplacement(t *testing.T) {
	t.Parallel()
	for name, leader := range map[string]bool{"leader": true, "standby": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newConfigWatch()
			q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[ctrl.Request]())
			t.Cleanup(q.ShutDown)
			if leader {
				require.NoError(t, w.Start(t.Context(), q))
			}
			for _, object := range []any{secret("old", "1"), configMap("settings", "1")} {
				w.OnAdd(object, true)
				w.OnDelete(object)
			}
			assert.Empty(t, w.pending)
			assert.Zero(t, q.Len())
			w.OnAdd(secret("old", "2"), false)
			w.OnAdd(configMap("settings", "3"), false)
			if !leader {
				require.Len(t, w.pending, 2)
				require.NoError(t, w.Start(t.Context(), q))
			}
			require.Equal(t, 2, q.Len())
			var got []ctrl.Request
			for q.Len() > 0 {
				key, shutdown := q.Get()
				require.False(t, shutdown)
				got = append(got, key)
				q.Done(key)
			}
			assert.ElementsMatch(t, []ctrl.Request{req("old"), req("settings")}, got)
		})
	}
}
