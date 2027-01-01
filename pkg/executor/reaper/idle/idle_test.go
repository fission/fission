// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package idle

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	apiv1 "k8s.io/api/core/v1"
	k8sErrs "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/crd"
	"github.com/fission/fission/pkg/executor/fscache"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/utils/metrics/metricstest"
)

func TestGetDeploymentObj(t *testing.T) {
	t.Parallel()
	objs := []apiv1.ObjectReference{
		{Kind: "Service", Name: "svc"},
		{Kind: "Deployment", Name: "depl", Namespace: "ns"},
	}
	got := getDeploymentObj(objs)
	require.NotNil(t, got)
	assert.Equal(t, "depl", got.Name)

	assert.Nil(t, getDeploymentObj([]apiv1.ObjectReference{{Kind: "Service"}}), "no deployment returns nil")
}

func TestIdleThreshold(t *testing.T) {
	t.Parallel()
	def := 2 * time.Minute
	assert.Equal(t, def, idleThreshold(nil, def), "nil function uses default")

	fn := &fv1.Function{}
	assert.Equal(t, def, idleThreshold(fn, def), "unset IdleTimeout uses default")

	timeout := 30
	fn.Spec.IdleTimeout = &timeout
	assert.Equal(t, 30*time.Second, idleThreshold(fn, def), "IdleTimeout overrides default")
}

// fakeStrategy records which function services Reap was invoked on.
type fakeStrategy struct {
	execType fv1.ExecutorType
	idle     []*fscache.FuncSvc
	prepErr  error
	prepares int

	mu     sync.Mutex
	reaped []string
}

func (f *fakeStrategy) Name() string                          { return "fake" }
func (f *fakeStrategy) ExecutorType() fv1.ExecutorType        { return f.execType }
func (f *fakeStrategy) Interval() time.Duration               { return time.Hour }
func (f *fakeStrategy) ListIdle() ([]*fscache.FuncSvc, error) { return f.idle, nil }
func (f *fakeStrategy) Prepare(_ context.Context) error {
	f.prepares++
	return f.prepErr
}
func (f *fakeStrategy) Reap(_ context.Context, fsvc *fscache.FuncSvc) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reaped = append(f.reaped, fsvc.Name)
	return nil
}

func fsvc(name string, executor fv1.ExecutorType) *fscache.FuncSvc {
	return &fscache.FuncSvc{
		Name:     name,
		Executor: executor,
		Function: &metav1.ObjectMeta{Name: name, Namespace: "default"},
	}
}

// TestReapLag pins what the #1989 metric measures. The distinction that matters:
// it is the reaper's own responsiveness — how late it was — not how long the
// function sat idle. A function idle for an hour under a one-hour timeout is
// reaped ON TIME and must record ~0, or the metric just restates the timeout
// back to whoever configured it.
func TestReapLag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		idleFor   time.Duration
		threshold time.Duration
		want      float64
	}{
		{"reaped on the deadline is zero lag", 2 * time.Minute, 2 * time.Minute, 0},
		{"one tick late", 125 * time.Second, 2 * time.Minute, 5},
		{"long idle timeout still reports only the delay", time.Hour + 3*time.Second, time.Hour, 3},
		{"saturated reaper falling minutes behind", 10 * time.Minute, 2 * time.Minute, 480},
		{"per-function timeout shorter than the default", 35 * time.Second, 30 * time.Second, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.InDelta(t, tc.want, reapLag(tc.idleFor, tc.threshold), 1e-9)
		})
	}
}

func TestEmptyPoolReap(t *testing.T) {
	t.Parallel()
	fc := fscache.MakeFunctionServiceCache(logr.Discard())
	api := fissionfake.NewClientset()
	kube := k8sfake.NewSimpleClientset()
	s := NewPoolDeleteStrategy(logr.Discard(), api, fc, kube, time.Minute, time.Second, false, nil)
	NewReaper(logr.Discard(), s).reapOnce(t.Context(), s)
	assert.Empty(t, api.Actions())
	assert.Empty(t, kube.Actions())
}

func TestPoolPassReleasesSnapshot(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail=%t", fail), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fc := fscache.MakeFunctionServiceCache(logr.Discard())
				api := fissionfake.NewClientset()
				kube := k8sfake.NewSimpleClientset()
				if fail {
					kube.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
						return true, nil, assert.AnError
					})
				}
				s := NewPoolDeleteStrategy(logr.Discard(), api, fc, kube, time.Minute, time.Second, false, nil)
				svc := fsvc("pod", fv1.ExecutorTypePoolmgr)
				svc.Environment = &fv1.Environment{}
				fc.AddUnreservedFunc(t.Context(), *svc, 1, 0)
				fc.MarkAvailable(crd.CacheKeyUGFromMeta(svc.Function), svc.Address)
				synctest.Sleep(idleListAge + time.Second)
				NewReaper(logr.Discard(), s).reapOnce(t.Context(), s)
				require.NotEmpty(t, kube.Actions())
				assert.Nil(t, s.envUIDs)
				assert.Nil(t, s.fnByUID)
				assert.Nil(t, s.provisionedPods)
			})
		})
	}
}

func TestReaperCandidatePasses(t *testing.T) {
	t.Parallel()
	s := &fakeStrategy{execType: fv1.ExecutorTypeNewdeploy}
	r := NewReaper(logr.Discard(), s)
	s.idle = []*fscache.FuncSvc{fsvc("pool", fv1.ExecutorTypePoolmgr)}
	r.reapOnce(t.Context(), s)
	assert.Zero(t, s.prepares)
	s.idle = append(s.idle, fsvc("first", s.execType))
	r.reapOnce(t.Context(), s)
	assert.Equal(t, 1, s.prepares)
	s.prepErr = assert.AnError
	r.reapOnce(t.Context(), s)
	assert.Equal(t, 2, s.prepares)
	assert.Equal(t, []string{"first"}, s.reaped)
}

func TestReaperReapOnce_FiltersByExecutorType(t *testing.T) {
	t.Parallel()
	s := &fakeStrategy{
		execType: fv1.ExecutorTypeNewdeploy,
		idle: []*fscache.FuncSvc{
			fsvc("nd1", fv1.ExecutorTypeNewdeploy),
			fsvc("pool1", fv1.ExecutorTypePoolmgr),
			fsvc("nd2", fv1.ExecutorTypeNewdeploy),
		},
	}
	r := NewReaper(logr.Discard(), s)
	r.reapOnce(t.Context(), s)

	s.mu.Lock()
	defer s.mu.Unlock()
	assert.Equal(t, 1, s.prepares)
	sort.Strings(s.reaped)
	assert.Equal(t, []string{"nd1", "nd2"}, s.reaped, "only matching executor type is reaped")
}

func TestReaperReapOnce_SkipsTickOnPrepareError(t *testing.T) {
	t.Parallel()
	s := &fakeStrategy{
		execType: fv1.ExecutorTypeNewdeploy,
		idle:     []*fscache.FuncSvc{fsvc("nd1", fv1.ExecutorTypeNewdeploy)},
		prepErr:  assert.AnError,
	}
	r := NewReaper(logr.Discard(), s)
	r.reapOnce(t.Context(), s)
	assert.Empty(t, s.reaped, "a Prepare error skips the whole tick")
}

func TestPoolDeleteStrategy_Skips(t *testing.T) {
	t.Parallel()
	newStrategy := func() (*PoolDeleteStrategy, *fscache.FunctionServiceCache) {
		fc := fscache.MakeFunctionServiceCache(logr.Discard())
		s := NewPoolDeleteStrategy(logr.Discard(), nil, fc, k8sfake.NewSimpleClientset(), 2*time.Minute, 5*time.Second, false, nil)
		s.envUIDs = map[types.UID]struct{}{}
		s.fnByUID = map[types.UID]fv1.Function{}
		s.provisionedPods = map[string]struct{}{}
		return s, fc
	}

	idleFsvc := func() *fscache.FuncSvc {
		return &fscache.FuncSvc{
			Name:        "p",
			Executor:    fv1.ExecutorTypePoolmgr,
			Function:    &metav1.ObjectMeta{Name: "fn", Namespace: "default"},
			Environment: &fv1.Environment{},
			Atime:       time.Now().Add(-time.Hour),
			KubernetesObjects: []apiv1.ObjectReference{
				{Kind: "Pod", Namespace: "default", Name: "p"},
			},
		}
	}

	// Reap validates the listed entry against the live pool cache.
	// Exercise both indexes, including for pods that should be exempt.
	reapIdle := func(t *testing.T, s *PoolDeleteStrategy, fc *fscache.FunctionServiceCache, f *fscache.FuncSvc) {
		t.Helper()
		synctest.Test(t, func(t *testing.T) {
			fc.PodToFsvc.Store(f.Name, f)
			fc.AddFunc(t.Context(), *f, 1, 0)
			fc.MarkAvailable(crd.CacheKeyUGFromMeta(f.Function), f.Address)
			synctest.Sleep(time.Hour)
			listed, err := s.ListIdle()
			require.NoError(t, err)
			require.Len(t, listed, 1)
			require.NoError(t, s.Reap(t.Context(), listed[0]))
		})
	}

	t.Run("websocket connection is skipped", func(t *testing.T) {
		s, fc := newStrategy()
		f := idleFsvc()
		fc.WebsocketFsvc.Store(f.Name, f)
		require.NoError(t, s.Reap(t.Context(), f))
	})

	t.Run("infinite functions-per-container is skipped", func(t *testing.T) {
		s, _ := newStrategy()
		f := idleFsvc()
		f.Environment.Spec.AllowedFunctionsPerContainer = fv1.AllowedFunctionsPerContainerInfinite
		require.NoError(t, s.Reap(t.Context(), f))
	})

	t.Run("not-yet-idle is skipped", func(t *testing.T) {
		s, _ := newStrategy()
		f := idleFsvc()
		f.Atime = time.Now() // fresh
		require.NoError(t, s.Reap(t.Context(), f))
	})

	t.Run("provisioned pod (labeled) is skipped", func(t *testing.T) {
		s, fc := newStrategy()
		const uid = types.UID("fn-uid-1")
		s.fnByUID[uid] = fv1.Function{
			Name: "fn", Namespace: "default", UID: uid,
			Spec: fv1.FunctionSpec{
				ProvisionedConcurrency: &fv1.ProvisionedConcurrencyConfig{Target: 2},
			},
		}
		// Pod carries the provisioned label → provisioner wants it → exempt.
		s.provisionedPods["default/p"] = struct{}{}
		f := idleFsvc()
		f.Function.UID = uid
		reapIdle(t, s, fc, f)
		_, ok := fc.PodToFsvc.Load(f.Name)
		assert.True(t, ok, "labeled pod must survive Reap")
	})

	t.Run("unlabeled pod of provisioned function is reaped (PR2 per-pod-label fix)", func(t *testing.T) {
		s, fc := newStrategy()
		const uid = types.UID("fn-uid-1")
		s.fnByUID[uid] = fv1.Function{
			Name: "fn", Namespace: "default", UID: uid,
			Spec: fv1.FunctionSpec{
				ProvisionedConcurrency: &fv1.ProvisionedConcurrencyConfig{Target: 2},
			},
		}
		// provisionedPods is empty — provisioner cleared the label (window close /
		// target drop). Pod must be reaped despite the function opting into PC.
		f := idleFsvc()
		f.Function.UID = uid
		reapIdle(t, s, fc, f)
		_, ok := fc.PodToFsvc.Load(f.Name)
		assert.False(t, ok, "unlabeled pod of PC function must be reaped")
	})

	t.Run("non-provisioned function is reaped normally", func(t *testing.T) {
		s, fc := newStrategy()
		const uid = types.UID("fn-uid-2")
		// Function does NOT opt into provisioned concurrency.
		s.fnByUID[uid] = fv1.Function{
			Name: "fn", Namespace: "default", UID: uid,
		}
		f := idleFsvc()
		f.Function.UID = uid
		reapIdle(t, s, fc, f)
		// PodToFsvc entry must be gone — Reap proceeded past the PC
		// exemption and called DeleteOldPoolCache → DeleteFunctionSvc,
		// which removes the PodToFsvc entry.
		_, ok := fc.PodToFsvc.Load(f.Name)
		assert.False(t, ok, "PodToFsvc entry must be removed by Reap when PC is not enabled")
	})
}

// Run the actual scan so each candidate has the identity and timestamp
// that the reaper receives from the deployment cache.
func reapListedDeployment(t *testing.T, s *ScaleDownStrategy, svc *fscache.FuncSvc) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		_, err := s.fsCache.Add(*svc)
		require.NoError(t, err)
		synctest.Sleep(time.Hour)
		listed, err := s.ListIdle()
		require.NoError(t, err)
		require.Len(t, listed, 1)
		require.NoError(t, s.Reap(t.Context(), listed[0]))
	})
}

func TestScaleDownStrategy_Reap(t *testing.T) {
	t.Parallel()
	const ns, deplName, fnName = "default", "fn-depl", "fn"

	makeFn := func(minScale int) *fv1.Function {
		fn := &fv1.Function{Name: fnName, Namespace: ns}
		fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale = minScale
		return fn
	}
	makeFsvc := func() *fscache.FuncSvc {
		return &fscache.FuncSvc{
			Name:        "p",
			Executor:    fv1.ExecutorTypeNewdeploy,
			Function:    &metav1.ObjectMeta{Name: fnName, Namespace: ns},
			Environment: &fv1.Environment{},
			Atime:       time.Now().Add(-time.Hour),
			KubernetesObjects: []apiv1.ObjectReference{
				{Kind: "Deployment", Name: deplName, Namespace: ns},
			},
		}
	}
	deployWithReplicas := func(r int32) *appsv1.Deployment {
		return &appsv1.Deployment{
			Name: deplName, Namespace: ns,
			Spec: appsv1.DeploymentSpec{Replicas: &r},
		}
	}
	// captureScale records the replica count of any scale update.
	captureScale := func(kc *k8sfake.Clientset, got *int32) {
		kc.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
			if action.GetSubresource() != "scale" {
				return false, nil, nil
			}
			// SAFETY: this reactor is registered for "update" on the scale subresource, so the action is an UpdateAction carrying a *Scale.
			sc := action.(k8stesting.UpdateAction).GetObject().(*autoscalingv1.Scale)
			*got = sc.Spec.Replicas
			return true, sc, nil
		})
	}

	for _, tc := range []struct {
		name     string
		conflict bool
		writeErr error
		executor fv1.ExecutorType
	}{
		{"lost scale response", false, context.DeadlineExceeded, fv1.ExecutorTypeContainer},
		{"container scales to zero", false, nil, fv1.ExecutorTypeContainer},
		{"newdeploy scales to zero", false, nil, fv1.ExecutorTypeNewdeploy},
		{"scale conflict retains address", true, nil, fv1.ExecutorTypeContainer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fc := fscache.MakeFunctionServiceCache(logr.Discard())
				svc := makeFsvc()
				svc.Executor = tc.executor
				svc.Address = "service:8888"
				_, err := fc.Add(*svc)
				require.NoError(t, err)
				kc := k8sfake.NewSimpleClientset(deployWithReplicas(1))
				result := make(chan error, 1)
				kc.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
					require.Equal(t, "scale", action.GetSubresource())
					// Hold the API response until a cache lookup has started.
					go func() {
						_, err := fc.GetByFunction(svc.Function)
						result <- err
					}()
					synctest.Wait()
					assert.Empty(t, result, "the old address escaped during scale-to-zero")
					if tc.conflict {
						return true, nil, k8sErrs.NewConflict(action.GetResource().GroupResource(), deplName, assert.AnError)
					}
					return true, &autoscalingv1.Scale{}, tc.writeErr
				})
				strategy := NewScaleDownStrategy(logr.Discard(), tc.executor, fissionfake.NewClientset(makeFn(0)), fc, kc, 2*time.Minute, 5*time.Second, false)
				synctest.Sleep(time.Hour)
				listed, err := strategy.ListIdle()
				require.NoError(t, err)
				require.Len(t, listed, 1)
				require.ErrorIs(t, strategy.Reap(t.Context(), listed[0]), tc.writeErr)
				synctest.Wait()
				require.Len(t, result, 1)
				if tc.conflict {
					require.NoError(t, <-result)
				} else {
					require.Error(t, <-result, "a stale informer can still report a ready replica")
				}
			})
		})
	}

	for _, name := range []string{"already at zero", "different UID", "terminating", "new cache entry during GET", "missing deployment"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			depl := deployWithReplicas(1)
			switch name {
			case "already at zero", "new cache entry during GET":
				depl = deployWithReplicas(0)
			case "different UID":
				depl.UID = "replacement"
			case "terminating":
				now := metav1.Now()
				depl.DeletionTimestamp = &now
			}
			kc := k8sfake.NewSimpleClientset(depl)
			fc := fscache.MakeFunctionServiceCache(logr.Discard())
			svc := makeFsvc()
			svc.Address = "service:8888"
			if name == "new cache entry during GET" {
				kc.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
					fc.DeleteEntry(svc)
					_, err := fc.Add(*svc)
					return true, depl, err
				})
			}
			if name == "missing deployment" {
				kc = k8sfake.NewSimpleClientset()
			}
			s := NewScaleDownStrategy(logr.Discard(), svc.Executor, fissionfake.NewClientset(makeFn(0)), fc, kc, 2*time.Minute, 5*time.Second, false)
			synctest.Test(t, func(t *testing.T) {
				_, err := fc.Add(*svc)
				require.NoError(t, err)
				synctest.Sleep(time.Hour)
				listed, err := s.ListIdle()
				require.NoError(t, err)
				require.Len(t, listed, 1)
				err = s.Reap(t.Context(), listed[0])
				if name == "missing deployment" {
					require.True(t, k8sErrs.IsNotFound(err))
				} else {
					require.NoError(t, err)
				}
				require.Len(t, fc.ListByFunctionUID(svc.Function.UID), 1, "retain the teardown index")
				_, err = fc.GetByFunction(svc.Function)
				if name == "new cache entry during GET" {
					require.NoError(t, err)
				} else {
					require.True(t, fscache.IsNotFoundError(err))
				}
				require.Len(t, kc.Actions(), 1)
				assert.Equal(t, "get", kc.Actions()[0].GetVerb())
			})
		})
	}

	t.Run("scales an idle deployment down to MinScale", func(t *testing.T) {
		kc := k8sfake.NewSimpleClientset(deployWithReplicas(3))
		var scaled int32 = -1
		captureScale(kc, &scaled)
		s := NewScaleDownStrategy(logr.Discard(), fv1.ExecutorTypeNewdeploy,
			fissionfake.NewClientset(makeFn(1)), fscache.MakeFunctionServiceCache(logr.Discard()), kc, 2*time.Minute, 5*time.Second, true)

		reapListedDeployment(t, s, makeFsvc())
		assert.Equal(t, int32(1), scaled, "deployment scaled to MinScale")
	})

	for _, name := range []string{"S1StillIdle", "S2SameDeployment", "S3NoLostUpdate", "recreated function", "scale conflict"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc := makeFsvc()
			svc.Address = "service:8888"
			svc.KubernetesObjects[0].UID = "original"
			depl := deployWithReplicas(3)
			depl.UID = "original"
			depl.ResourceVersion = "17"
			if name == "S2SameDeployment" {
				depl.UID = "replacement"
			}
			kc := k8sfake.NewSimpleClientset(depl)
			fc := fscache.MakeFunctionServiceCache(logr.Discard())
			if name == "S1StillIdle" {
				kc.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, depl, fc.TouchByAddress(svc.Address)
				})
			}
			fn := makeFn(1)
			if name == "recreated function" {
				fn.UID = "replacement"
			}
			attempts := 0
			var scale *autoscalingv1.Scale
			kc.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
				require.Equal(t, "scale", action.GetSubresource())
				// SAFETY: the update reactor checks the scale subresource above, so the payload is a *Scale.
				scale = action.(k8stesting.UpdateAction).GetObject().(*autoscalingv1.Scale)
				attempts++
				if name == "scale conflict" {
					return true, nil, k8sErrs.NewConflict(action.GetResource().GroupResource(), deplName, assert.AnError)
				}
				return true, scale, nil
			})
			s := NewScaleDownStrategy(logr.Discard(), fv1.ExecutorTypeNewdeploy, fissionfake.NewClientset(fn), fc, kc, 2*time.Minute, 5*time.Second, true)
			reapListedDeployment(t, s, svc)
			if name == "S3NoLostUpdate" || name == "scale conflict" {
				assert.Equal(t, 1, attempts)
				require.NotNil(t, scale)
				assert.Equal(t, depl.ResourceVersion, scale.ResourceVersion)
			} else {
				assert.Nil(t, scale, "a stale candidate must not issue a scale request")
			}
		})
	}

	t.Run("no scale when already at or below MinScale", func(t *testing.T) {
		kc := k8sfake.NewSimpleClientset(deployWithReplicas(1))
		var scaled int32 = -1
		captureScale(kc, &scaled)
		s := NewScaleDownStrategy(logr.Discard(), fv1.ExecutorTypeNewdeploy,
			fissionfake.NewClientset(makeFn(1)), fscache.MakeFunctionServiceCache(logr.Discard()), kc, 2*time.Minute, 5*time.Second, true)

		reapListedDeployment(t, s, makeFsvc())
		assert.Equal(t, int32(-1), scaled, "no scale issued when already at MinScale")
	})

	t.Run("missing function is not an error", func(t *testing.T) {
		kc := k8sfake.NewSimpleClientset(deployWithReplicas(3))
		s := NewScaleDownStrategy(logr.Discard(), fv1.ExecutorTypeNewdeploy,
			fissionfake.NewClientset(), fscache.MakeFunctionServiceCache(logr.Discard()), kc, 2*time.Minute, 5*time.Second, true)

		reapListedDeployment(t, s, makeFsvc())
	})
}

// TestPoolDeleteStrategy_DrainThenDelete: with drainBeforeDelete on, reaping
// first removes the served label (the pod leaves its function Service's
// EndpointSlices) and defers the actual delete past a drain grace.
func TestPoolDeleteStrategy_DrainThenDelete(t *testing.T) {
	t.Parallel()
	pod := &apiv1.Pod{
		Name:      "fn-pod",
		Namespace: "default",
		Labels:    map[string]string{fv1.SERVED_LABEL: "true", "managed": "false"},
	}
	kc := k8sfake.NewSimpleClientset(pod)
	fc := fscache.MakeFunctionServiceCache(logr.Discard())
	s := NewPoolDeleteStrategy(logr.Discard(), nil, fc, kc, 2*time.Minute, 5*time.Second, true, nil)
	s.fnByUID = map[types.UID]fv1.Function{}

	f := &fscache.FuncSvc{
		Name:        "fn-pod",
		Executor:    fv1.ExecutorTypePoolmgr,
		Function:    &metav1.ObjectMeta{Name: "fn", Namespace: "default", UID: "u1"},
		Environment: &fv1.Environment{},
		Atime:       time.Now().Add(-time.Hour),
		KubernetesObjects: []apiv1.ObjectReference{
			{Kind: "pod", Name: "fn-pod", Namespace: "default"},
		},
	}

	s.drainThenDelete(t.Context(), f)

	got, err := kc.CoreV1().Pods("default").Get(t.Context(), "fn-pod", metav1.GetOptions{})
	require.NoError(t, err, "the pod must NOT be deleted during the drain grace")
	_, served := got.Labels[fv1.SERVED_LABEL]
	assert.False(t, served, "the served label must be removed so the pod leaves the slices")
	assert.Equal(t, "false", got.Labels["managed"], "other labels are untouched")
}

// TestReaperMetrics asserts what the instruments record AT THEIR CALL SITES,
// which is where the #1989 metrics can be wrong in ways a pure-function test of
// reapLag cannot see: fired on a skip, missed on a real reap, or a whole failed
// pass recording nothing at all.
//
// metricstest installs a MeterProvider globally and only the FIRST install in a
// test binary takes effect, so every metric assertion in this package has to
// live in this one test rather than being spread across the others.
func TestReaperMetrics(t *testing.T) {
	reg := metricstest.SetupMeter(t)

	// sampleCount reads a series' counter value or histogram sample count,
	// returning 0 when the series was never recorded.
	sampleCount := func(name string, labels map[string]string) float64 {
		t.Helper()
		families, err := reg.Gather()
		require.NoError(t, err)
		for _, fam := range families {
			if fam.GetName() != name {
				continue
			}
			m := metricstest.FindMetric(fam, labels)
			if m == nil {
				return 0
			}
			if m.GetCounter() != nil {
				return m.GetCounter().GetValue()
			}
			return float64(m.GetHistogram().GetSampleCount())
		}
		return 0
	}

	const lag = "fission_executor_idle_reap_lag_seconds"
	const errs = "fission_executor_idle_reap_errors_total"
	newdeploy := map[string]string{"executor_type": "newdeploy"}

	const ns, deplName, fnName = "default", "fn-depl", "fn"
	fn := &fv1.Function{Name: fnName, Namespace: ns}
	fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale = 1
	newFsvc := func() *fscache.FuncSvc {
		return &fscache.FuncSvc{
			Name: "p", Executor: fv1.ExecutorTypeNewdeploy,
			Function:    &metav1.ObjectMeta{Name: fnName, Namespace: ns},
			Environment: &fv1.Environment{},
			Atime:       time.Now().Add(-time.Hour),
			KubernetesObjects: []apiv1.ObjectReference{
				{Kind: "Deployment", Name: deplName, Namespace: ns},
			},
		}
	}
	newDeploy := func(r int32) *appsv1.Deployment {
		return &appsv1.Deployment{Name: deplName, Namespace: ns, Spec: appsv1.DeploymentSpec{Replicas: &r}}
	}
	newScaleDown := func(kc *k8sfake.Clientset) *ScaleDownStrategy {
		return NewScaleDownStrategy(logr.Discard(), fv1.ExecutorTypeNewdeploy,
			fissionfake.NewClientset(fn), fscache.MakeFunctionServiceCache(logr.Discard()),
			kc, 2*time.Minute, 5*time.Second, true)
	}

	t.Run("a real reap records one lag sample", func(t *testing.T) {
		before := sampleCount(lag, newdeploy)
		reapListedDeployment(t, newScaleDown(k8sfake.NewSimpleClientset(newDeploy(3))), newFsvc())
		assert.InDelta(t, before+1, sampleCount(lag, newdeploy), 0.001, "scaling down to MinScale is a reap")
	})

	t.Run("a skip records nothing", func(t *testing.T) {
		before := sampleCount(lag, newdeploy)
		// Already at MinScale: nothing is released, so it is not a reap.
		reapListedDeployment(t, newScaleDown(k8sfake.NewSimpleClientset(newDeploy(1))), newFsvc())
		assert.InDelta(t, before, sampleCount(lag, newdeploy), 0.001, "an at-MinScale deployment must not count as reaped")
	})

	t.Run("a failed pass is counted at its stage", func(t *testing.T) {
		// The case that was invisible before: a Prepare failure aborts the whole
		// pass, so nothing is reaped and no lag is sampled. Without a
		// stage-labelled error the series look exactly like a quiet cluster.
		prepareFail := map[string]string{"executor_type": "newdeploy", "stage": "prepare"}
		before := sampleCount(errs, prepareFail)

		fc := fissionfake.NewClientset()
		fc.PrependReactor("list", "environments", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, assert.AnError
		})
		s := NewScaleDownStrategy(logr.Discard(), fv1.ExecutorTypeNewdeploy, fc,
			fscache.MakeFunctionServiceCache(logr.Discard()), k8sfake.NewSimpleClientset(),
			2*time.Minute, 5*time.Second, true)

		r := NewReaper(logr.Discard(), s)
		r.reapOnce(t.Context(), s)
		assert.Empty(t, fc.Actions())
		assert.InDelta(t, before, sampleCount(errs, prepareFail), 0.001)
		synctest.Test(t, func(t *testing.T) {
			_, err := s.fsCache.Add(*newFsvc())
			require.NoError(t, err)
			synctest.Sleep(idleListAge + time.Second)
			r.reapOnce(t.Context(), s)
		})
		assert.InDelta(t, before+1, sampleCount(errs, prepareFail), 0.001,
			"a Prepare failure must increment the error counter at stage=prepare")
	})
}

func TestDrainPodIdentity(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"before patch", "during grace", "retry", "unchanged"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				pod := &apiv1.Pod{Name: "warm", Namespace: "default", UID: "original", Labels: map[string]string{fv1.SERVED_LABEL: "true"}}
				kc := k8sfake.NewSimpleClientset(pod)
				s := NewPoolDeleteStrategy(logr.Discard(), nil, fscache.MakeFunctionServiceCache(logr.Discard()), kc, time.Minute, time.Second, true, nil)
				ref := apiv1.ObjectReference{Kind: "pod", Name: pod.Name, Namespace: pod.Namespace, UID: pod.UID}
				f := &fscache.FuncSvc{Name: pod.Name, Function: &metav1.ObjectMeta{Name: "hello"}, KubernetesObjects: []apiv1.ObjectReference{ref}}
				// The fake accepts UID changes. Check the API preconditions
				// here and simulate a conflict when a replacement is live.
				kc.PrependReactor("patch", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
					// SAFETY: client-go dispatches only patch actions for pods to this reactor.
					assert.JSONEq(t, fmt.Sprintf(`{"metadata":{"uid":"original","annotations":{"%s":null},"labels":{"%s":null}}}`, fv1.SERVE_PENDING_ANNOTATION, fv1.SERVED_LABEL), string(a.(k8stesting.PatchAction).GetPatch()))
					if phase == "before patch" {
						return true, nil, k8sErrs.NewConflict(apiv1.Resource("pods"), pod.Name, assert.AnError)
					}
					return false, nil, nil
				})
				failNext := phase == "retry"
				kc.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
					// SAFETY: client-go dispatches only delete actions for pods to this reactor.
					pre := a.(k8stesting.DeleteAction).GetDeleteOptions().Preconditions
					assert.Equal(t, &metav1.Preconditions{UID: &ref.UID}, pre)
					if failNext {
						failNext = false
						return true, nil, assert.AnError
					}
					if phase != "unchanged" {
						return true, nil, k8sErrs.NewConflict(apiv1.Resource("pods"), pod.Name, assert.AnError)
					}
					return false, nil, nil
				})
				s.drainThenDelete(t.Context(), f)
				synctest.Wait()
				require.Len(t, kc.Actions(), 1)
				assert.Equal(t, "patch", kc.Actions()[0].GetVerb())
				time.Sleep(drainGraceMin + 20*time.Second)
				synctest.Wait()
				if phase == "retry" {
					assert.Len(t, kc.Actions(), 3)
				} else {
					assert.Len(t, kc.Actions(), 2)
				}
				_, err := kc.CoreV1().Pods(pod.Namespace).Get(t.Context(), pod.Name, metav1.GetOptions{})
				if phase == "unchanged" {
					assert.True(t, k8sErrs.IsNotFound(err))
				} else {
					assert.NoError(t, err)
				}
			})
		})
	}
}
