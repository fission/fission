// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	restfake "k8s.io/client-go/rest/fake"
	k8stesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

func secret(ns, name, rv string) *apiv1.Secret {
	return &apiv1.Secret{Namespace: ns, Name: name, ResourceVersion: rv}
}

func configMap(ns, name, rv string) *apiv1.ConfigMap {
	return &apiv1.ConfigMap{Namespace: ns, Name: name, ResourceVersion: rv}
}

func secretRef(ns, name string) fv1.SecretReference {
	return fv1.SecretReference{Namespace: ns, Name: name}
}

func configMapRef(ns, name string) fv1.ConfigMapReference {
	return fv1.ConfigMapReference{Namespace: ns, Name: name}
}

func TestReferencedResourcesRVSum(t *testing.T) {
	t.Parallel()

	const ns = "default"

	tests := []struct {
		name    string
		objects []runtime.Object
		spec    fv1.FunctionSpec
		want    int64
	}{
		{
			name:    "sums referenced secret and configmap resource versions",
			objects: []runtime.Object{secret(ns, "s1", "10"), configMap(ns, "c1", "20")},
			spec: fv1.FunctionSpec{
				Secrets:    []fv1.SecretReference{secretRef(ns, "s1")},
				ConfigMaps: []fv1.ConfigMapReference{configMapRef(ns, "c1")},
			},
			want: 30,
		},
		{
			name: "ignores unreferenced objects in the namespace",
			objects: []runtime.Object{
				secret(ns, "s1", "10"), secret(ns, "s2", "99"),
				configMap(ns, "c1", "20"), configMap(ns, "c2", "77"),
			},
			spec: fv1.FunctionSpec{
				Secrets:    []fv1.SecretReference{secretRef(ns, "s1")},
				ConfigMaps: []fv1.ConfigMapReference{configMapRef(ns, "c1")},
			},
			want: 30,
		},
		{
			name:    "empty references return zero without listing",
			objects: []runtime.Object{secret(ns, "s1", "10")},
			want:    0,
		},
		{
			name:    "missing referenced object contributes zero and does not error",
			objects: []runtime.Object{secret(ns, "s1", "10")},
			spec: fv1.FunctionSpec{
				Secrets: []fv1.SecretReference{secretRef(ns, "s1"), secretRef(ns, "ghost")},
			},
			want: 10,
		},
		{
			name:    "cross-namespace reference is skipped",
			objects: []runtime.Object{secret("other", "s1", "10")},
			spec: fv1.FunctionSpec{
				Secrets: []fv1.SecretReference{secretRef("other", "s1")},
			},
			want: 0,
		},
		{
			name:    "env valueFrom references contribute (RFC-0030)",
			objects: []runtime.Object{secret(ns, "s1", "10"), configMap(ns, "c1", "20")},
			spec: fv1.FunctionSpec{
				Env: []apiv1.EnvVar{
					{Name: "A", ValueFrom: &apiv1.EnvVarSource{SecretKeyRef: &apiv1.SecretKeySelector{
						Name: "s1", Key: "k"}}},
					{Name: "B", ValueFrom: &apiv1.EnvVarSource{ConfigMapKeyRef: &apiv1.ConfigMapKeySelector{
						Name: "c1", Key: "k"}}},
				},
			},
			want: 30,
		},
		{
			name:    "envFrom references contribute (RFC-0030)",
			objects: []runtime.Object{secret(ns, "s1", "10"), configMap(ns, "c1", "20")},
			spec: fv1.FunctionSpec{
				EnvFrom: []apiv1.EnvFromSource{
					{SecretRef: &apiv1.SecretEnvSource{Name: "s1"}},
					{ConfigMapRef: &apiv1.ConfigMapEnvSource{Name: "c1"}},
				},
			},
			want: 30,
		},
		{
			name:    "object referenced via both channels contributes once",
			objects: []runtime.Object{secret(ns, "s1", "10")},
			spec: fv1.FunctionSpec{
				Secrets: []fv1.SecretReference{secretRef(ns, "s1")},
				EnvFrom: []apiv1.EnvFromSource{
					{SecretRef: &apiv1.SecretEnvSource{Name: "s1"}},
				},
			},
			want: 10,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := fake.NewClientset(tc.objects...)
			got, err := ReferencedResourcesRVSum(t.Context(), client, ns, tc.spec)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestScaleDeployment(t *testing.T) {
	t.Parallel()

	const ns, name = "default", "dep1"
	replicas := int32(1)
	dep := &appsv1.Deployment{
		Namespace: ns, Name: name, UID: "original", ResourceVersion: "17",
		Spec: appsv1.DeploymentSpec{Replicas: &replicas},
	}
	client := fake.NewClientset(dep)

	// Capture the scale subresource update directly: the fake clientset's
	// GetScale read-back has a known scheme-conversion bug, so we assert on
	// the object the helper sends rather than reading it back.
	var captured *autoscalingv1.Scale
	client.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "scale" {
			return false, nil, nil
		}
		// SAFETY: this reactor is registered for "update" on the scale subresource, so the action is an UpdateAction carrying a *Scale.
		obj := action.(k8stesting.UpdateAction).GetObject()
		// SAFETY: see above; the update object on the scale subresource is a *Scale.
		captured = obj.(*autoscalingv1.Scale)
		return true, obj, nil
	})

	err := ScaleDeployment(t.Context(), client, loggerfactory.GetLogger(), ns, name, 3)
	require.NoError(t, err)
	require.NotNil(t, captured)
	assert.Equal(t, int32(3), captured.Spec.Replicas)
	assert.Equal(t, dep.ResourceVersion, captured.ResourceVersion)
	assert.Equal(t, dep.UID, captured.UID)
}

func TestWaitForDeployment(t *testing.T) {
	t.Parallel()

	const ns = "default"

	t.Run("returns once available replicas meet the target", func(t *testing.T) {
		t.Parallel()
		dep := &appsv1.Deployment{
			Namespace: ns, Name: "ready",
			Status: appsv1.DeploymentStatus{AvailableReplicas: 1},
		}
		client := fake.NewClientset(dep)

		got, err := WaitForDeployment(t.Context(), client, loggerfactory.GetLogger(), dep, 1, 1)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.GreaterOrEqual(t, got.Status.AvailableReplicas, int32(1))
	})

	t.Run("ignores a status the controller has not caught up with", func(t *testing.T) {
		t.Parallel()
		// Scaled in from one replica to zero and back up: the spec is at
		// generation 2, while the status still describes generation 1 and
		// counts the pod the idle reaper is tearing down.
		one := int32(1)
		scaled := &appsv1.Deployment{
			Namespace: ns, Name: "scaled-up", Generation: 2,
			Spec:   appsv1.DeploymentSpec{Replicas: &one},
			Status: appsv1.DeploymentStatus{ObservedGeneration: 1, AvailableReplicas: 1},
		}
		client := fake.NewClientset(scaled)
		var gets int
		client.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
			latest := scaled.DeepCopy()
			gets++
			if gets > 1 {
				latest.Status.ObservedGeneration = latest.Generation
			}
			return true, latest, nil
		})

		got, err := WaitForDeployment(t.Context(), client, loggerfactory.GetLogger(), scaled, 1, 1)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, got.Generation, got.Status.ObservedGeneration,
			"returned on a status that predates the scale request")
	})

	t.Run("surfaces a get error", func(t *testing.T) {
		t.Parallel()
		client := fake.NewClientset()
		missing := &appsv1.Deployment{Namespace: ns, Name: "ghost"}

		got, err := WaitForDeployment(t.Context(), client, loggerfactory.GetLogger(), missing, 1, 1)
		require.Error(t, err)
		assert.Nil(t, got)
	})

	t.Run("returns promptly when the context is cancelled", func(t *testing.T) {
		t.Parallel()
		// Deployment exists but is not yet available, so the loop would
		// otherwise sleep; a cancelled context must short-circuit instead of
		// blocking for the (floored) timeout window.
		dep := &appsv1.Deployment{
			Namespace: ns, Name: "pending",
			Status: appsv1.DeploymentStatus{AvailableReplicas: 0},
		}
		client := fake.NewClientset(dep)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		got, err := WaitForDeployment(ctx, client, loggerfactory.GetLogger(), dep, 1, 1)
		require.Error(t, err)
		assert.Nil(t, got)
	})

	t.Run("expires on its own window when the caller context does not", func(t *testing.T) {
		// The other subtests short-circuit before the deadline; this one covers
		// the timeout path itself. The caller context carries no deadline, so
		// only the wait's own (floored) window can end the loop, and the error
		// must be the ErrDeploymentNotAvailable sentinel callers classify on —
		// not a context error. The synctest bubble advances the virtual clock
		// through the window instantly.
		synctest.Test(t, func(t *testing.T) {
			dep := &appsv1.Deployment{
				Namespace: ns, Name: "pending",
				Status: appsv1.DeploymentStatus{AvailableReplicas: 0},
			}
			client := fake.NewClientset(dep)

			started := time.Now()
			got, err := WaitForDeployment(t.Context(), client, loggerfactory.GetLogger(), dep, 1, 1)
			require.Error(t, err)
			assert.Nil(t, got)
			assert.ErrorIs(t, err, ErrDeploymentNotAvailable,
				"the wait's own timeout must carry the sentinel")
			assert.NotErrorIs(t, err, context.DeadlineExceeded,
				"the caller context never expires, so the error must not be a context error")
			assert.GreaterOrEqual(t, time.Since(started), time.Duration(fv1.DefaultSpecializationTimeOut)*time.Second,
				"the virtual clock must have advanced through the wait's own window")
		})
	})
}

func TestWaitForDeploymentStalledRead(t *testing.T) {
	t.Parallel()
	const window = time.Duration(fv1.DefaultSpecializationTimeOut) * time.Second
	for _, tc := range []struct {
		name                       string
		parentTimeout, wantElapsed time.Duration
		wantErr                    error
	}{
		{"wait deadline", window + time.Minute, window, ErrDeploymentNotAvailable},
		{"same deadline", window, window, context.DeadlineExceeded},
		{"caller deadline", time.Second, time.Second, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// The transport never sends headers. Only the request context
				// can interrupt the in-flight deployment GET.
				client := restfake.CreateHTTPClient(func(req *http.Request) (*http.Response, error) {
					<-req.Context().Done()
					return nil, req.Context().Err()
				})
				kube, err := kubernetes.NewForConfigAndClient(&rest.Config{Host: "https://kube.test"}, client)
				require.NoError(t, err)
				dep := &appsv1.Deployment{Namespace: "default", Name: "stalled"}
				ctx, cancel := context.WithTimeout(t.Context(), tc.parentTimeout)
				defer cancel()
				start := time.Now()
				got, err := WaitForDeployment(ctx, kube, loggerfactory.GetLogger(), dep, 1, 1)
				assert.Nil(t, got)
				assert.ErrorIs(t, err, tc.wantErr)
				assert.Equal(t, tc.wantElapsed, time.Since(start))
			})
		})
	}
}

func TestWaitForDeploymentLateReply(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dep := &appsv1.Deployment{Namespace: "default", Name: "late", Status: appsv1.DeploymentStatus{AvailableReplicas: 1}}
		kube := fake.NewClientset()
		kube.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
			// Simulate a decoded response that reaches the loop after cancellation.
			synctest.Sleep(time.Duration(fv1.DefaultSpecializationTimeOut+1) * time.Second)
			return true, dep, nil
		})
		got, err := WaitForDeployment(t.Context(), kube, loggerfactory.GetLogger(), dep, 1, 1)
		require.ErrorIs(t, err, ErrDeploymentNotAvailable)
		assert.Nil(t, got)
	})
}

func TestNextWaitPollDelay(t *testing.T) {
	t.Parallel()
	// ×1.5 growth from the initial delay, capped at the old fixed interval.
	assert.Equal(t, 75*time.Millisecond, nextWaitPollDelay(waitPollInitialDelay))
	assert.Equal(t, waitPollMaxDelay, nextWaitPollDelay(900*time.Millisecond))
	assert.Equal(t, waitPollMaxDelay, nextWaitPollDelay(waitPollMaxDelay))
	// The schedule reaches its cap quickly, bounding the extra apiserver GETs
	// an adaptive poll adds over the old 1/s: ~9 in the first ~5s of a wait.
	d, polls := waitPollInitialDelay, 0
	for elapsed := time.Duration(0); d < waitPollMaxDelay; polls++ {
		elapsed += d
		d = nextWaitPollDelay(d)
		require.Less(t, elapsed, 6*time.Second)
	}
	assert.LessOrEqual(t, polls, 10)
}

func TestRefreshDeploymentConflict(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"status", "replacement", "spec", "ownership", "missing runtime"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			fn := &fv1.Function{Name: "fn", Namespace: "tenant", UID: "function"}
			fn.Spec.ConfigMaps = []fv1.ConfigMapReference{configMapRef(fn.Namespace, "options")}
			identity := map[string]string{fv1.FUNCTION_UID: string(fn.UID)}
			dep := &appsv1.Deployment{Name: "fn", Namespace: "tenant", Labels: identity, UID: "original", ResourceVersion: "7", Generation: 1}
			dep.Spec.Template.Spec.Containers = []apiv1.Container{{Name: "worker", Image: "selected"}}
			kube := fake.NewSimpleClientset(dep, configMap(fn.Namespace, "options", "13"))
			attempts := 0
			kube.PrependReactor("patch", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
				attempts++
				patch, ok := a.(k8stesting.PatchAction)
				require.True(t, ok)
				if attempts == 1 {
					assert.Contains(t, string(patch.GetPatch()), `"resourceVersion":"7"`)
					assert.Contains(t, string(patch.GetPatch()), `"uid":"original"`)
					return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), dep.Name, errors.New("concurrent update"))
				}
				assert.Contains(t, string(patch.GetPatch()), `"resourceVersion":"8"`)
				return true, dep.DeepCopy(), nil
			})
			kube.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				next := dep.DeepCopy()
				next.ResourceVersion = "8"
				switch change {
				case "replacement":
					next.UID = "replacement"
				case "spec":
					next.Generation++
				case "ownership":
					next.Labels[fv1.FUNCTION_UID] = "other"
				}
				return true, next, nil
			})
			main := "worker"
			if change == "missing runtime" {
				main = "absent"
			}
			err := RefreshDeploymentConfig(ctx, kube, fn.Namespace, fn, identity, main)
			if change == "missing runtime" {
				require.ErrorContains(t, err, "runtime container")
				assert.Zero(t, attempts)
				return
			}
			require.NoError(t, err)
			if change == "status" {
				assert.Equal(t, 2, attempts)
			} else {
				assert.Equal(t, 1, attempts)
			}
		})
	}
}

func TestRefreshRevisionCollision(t *testing.T) {
	t.Parallel()
	const ns = "tenant"
	for _, tc := range []struct {
		name          string
		before, after []runtime.Object
	}{
		{"opaque", []runtime.Object{secret(ns, "s", "rv-a")}, []runtime.Object{secret(ns, "s", "rv-b")}},
		{"equal numeric sum", []runtime.Object{secret(ns, "s", "10"), configMap(ns, "c", "20")}, []runtime.Object{secret(ns, "s", "30")}},
		{"outside int64", []runtime.Object{secret(ns, "s", "9223372036854775808")}, []runtime.Object{secret(ns, "s", "9223372036854775809")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fn := &fv1.Function{Name: "fn", Namespace: ns, UID: "owner"}
			fn.Spec.EnvFrom = []apiv1.EnvFromSource{
				{SecretRef: &apiv1.SecretEnvSource{Name: "s"}},
				{ConfigMapRef: &apiv1.ConfigMapEnvSource{Name: "c", Optional: new(true)}},
			}
			identity := map[string]string{fv1.FUNCTION_UID: string(fn.UID)}
			dep := &appsv1.Deployment{Name: "fn", Namespace: ns, UID: "worker", Labels: identity, ResourceVersion: "1"}
			dep.Spec.Template.Annotations = map[string]string{"keep": "yes"}
			dep.Spec.Template.Spec.Containers = []apiv1.Container{{Name: "worker"}}
			refresh := func(objects []runtime.Object) *apiv1.PodTemplateSpec {
				kube := fake.NewSimpleClientset(append([]runtime.Object{dep}, objects...)...)
				require.NoError(t, RefreshDeploymentConfig(t.Context(), kube, ns, fn, identity, "worker"))
				var err error
				dep, err = kube.AppsV1().Deployments(ns).Get(t.Context(), "fn", metav1.GetOptions{})
				require.NoError(t, err)
				assert.Equal(t, "yes", dep.Spec.Template.Annotations["keep"])
				return &dep.Spec.Template
			}
			first := refresh(tc.before)
			second := refresh(tc.after)
			assert.Equal(t, first.Spec.Containers[0].Env, second.Spec.Containers[0].Env)
			assert.NotEqual(t, first.Annotations, second.Annotations)
			assert.Equal(t, second, refresh(tc.after))
		})
	}
}

func TestDeploymentWaitIdentity(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"replacement", "terminating", "gone"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			observed := &appsv1.Deployment{Namespace: "team", Name: "worker", UID: "original"}
			current := observed.DeepCopy()
			current.Status.AvailableReplicas = 1
			switch change {
			case "replacement":
				current.UID = "replacement"
			case "terminating":
				now := metav1.Now()
				current.DeletionTimestamp = &now
				assert.False(t, DeploymentAvailable(current, 1))
			case "gone":
				current.Name = "unrelated"
			}
			got, err := WaitForDeployment(t.Context(), fake.NewClientset(current), loggerfactory.GetLogger(), observed, 1, 1)
			assert.Nil(t, got)
			assert.True(t, apierrors.IsConflict(err), "must prevent cleanup by name: %v", err)
		})
	}
}

func TestEnsureDeploymentMinScale(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		change       string
		wantVersions []string
		conflict     bool
	}{
		{"status", []string{"17", "18"}, false},
		{"scaled higher", []string{"17"}, false},
		{"replacement", []string{"17"}, true},
		{"deleted", []string{"17"}, true},
		{"terminating", []string{"17"}, true},
		{"already large", nil, false},
		{"default replicas", nil, false},
	} {
		t.Run(tc.change, func(t *testing.T) {
			t.Parallel()
			observed := &appsv1.Deployment{Namespace: "team", Name: "worker", UID: "original", ResourceVersion: "17"}
			observed.Spec.Replicas = new(int32(0))
			live := observed.DeepCopy()
			live.ResourceVersion = "18"
			switch tc.change {
			case "scaled higher":
				live.Spec.Replicas = new(int32(7))
			case "replacement":
				live.UID = "new"
			case "deleted":
				live.Name = "other"
			case "terminating":
				now := metav1.Now()
				live.DeletionTimestamp = &now
			case "already large":
				observed.Spec.Replicas = new(int32(7))
			case "default replicas":
				observed.Spec.Replicas = nil
			}
			client := fake.NewClientset(live)
			var versions []string
			client.PrependReactor("update", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
				require.Equal(t, "scale", a.GetSubresource())
				update, ok := a.(k8stesting.UpdateAction)
				require.True(t, ok)
				scale, ok := update.GetObject().(*autoscalingv1.Scale)
				require.True(t, ok)
				assert.Equal(t, observed.UID, scale.UID)
				assert.Equal(t, int32(1), scale.Spec.Replicas)
				versions = append(versions, scale.ResourceVersion)
				if scale.ResourceVersion != live.ResourceVersion {
					return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), observed.Name, errors.New("concurrent update"))
				}
				return true, scale, nil
			})
			synctest.Test(t, func(t *testing.T) {
				err := EnsureDeploymentMinScale(t.Context(), client, loggerfactory.GetLogger(), observed, 1)
				if tc.conflict {
					require.True(t, apierrors.IsConflict(err), "got %v", err)
				} else {
					require.NoError(t, err)
				}
			})
			assert.Equal(t, tc.wantVersions, versions)
		})
	}
}
