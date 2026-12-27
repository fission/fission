// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"
	metrics "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/crd"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/executor/fscache"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

// TestUpdateCPUUtilizationSvcStopsOnContextCancel guards against the goroutine
// leak where updateCPUUtilizationSvc looped on the ticker forever and ignored
// context cancellation, so it outlived the pool (one leaked goroutine per pool
// ever created). It must return promptly once its context is cancelled.
func TestUpdateCPUUtilizationSvcStopsOnContextCancel(t *testing.T) {
	gp := &GenericPool{
		logger:        loggerfactory.GetLogger(),
		metricsClient: metricsfake.NewSimpleClientset(),
		fnNamespace:   "fission-function",
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		gp.updateCPUUtilizationSvc(ctx, "env")
		close(done)
	}()

	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("updateCPUUtilizationSvc did not return after its context was cancelled")
	}
}

func TestAdoptedPodCPUAdmission(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		mc := metricsfake.NewSimpleClientset()
		mc.Resources = []*metav1.APIResourceList{{GroupVersion: "metrics.k8s.io/v1beta1"}}
		env := &fv1.Environment{Name: "env1", Namespace: "default", UID: "env"}
		gp := &GenericPool{
			logger: logr.Discard(), metricsClient: mc, fnNamespace: "default", env: env,
			fsCache: fscache.MakeFunctionServiceCache(logr.Discard()),
		}
		fn := liveFn("fn-uid-1", 3)
		svc := fscache.FuncSvc{
			Name: "warm", Address: "10.9.9.9:8888", Function: &fn.ObjectMeta,
			Environment: env, CPULimit: resource.MustParse("850m"),
			KubernetesObjects: []apiv1.ObjectReference{{Kind: "pod", Name: "warm", Namespace: "default", UID: "pod"}},
		}
		gp.fsCache.AdoptPoolPod(svc, 0)
		svcStart := time.Now()
		samples := []struct {
			cpu string
			at  time.Time
		}{
			{"900m", svcStart},
			{"100m", svcStart.Add(-time.Minute)},
			{"100m", svcStart.Add(time.Minute)},
		}
		mc.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
			sample := samples[0]
			samples = samples[1:]
			return true, &metrics.PodMetricsList{Items: []metrics.PodMetrics{{
				Name: svc.Name, Namespace: "default", Timestamp: metav1.NewTime(sample.at), Labels: map[string]string{"managed": "false"},
				Containers: []metrics.ContainerMetrics{{Usage: apiv1.ResourceList{apiv1.ResourceCPU: resource.MustParse(sample.cpu)}}},
			}}}, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go gp.updateCPUUtilizationSvc(ctx, env.UID)
		synctest.Wait()
		tick := func() {
			synctest.Sleep(30 * time.Second)
			synctest.Wait()
		}
		tick()
		_, err := gp.fsCache.GetFuncSvc(ctx, svc.Function, 1, 1)
		require.True(t, ferror.IsTooManyRequests(err), "the first CPU sample must exclude the busy pod, got %v", err)
		tick()
		_, err = gp.fsCache.GetFuncSvc(ctx, svc.Function, 1, 1)
		require.True(t, ferror.IsTooManyRequests(err), "a delayed idle sample overwrote the current CPU measurement: %v", err)
		tick()
		got, err := gp.fsCache.GetFuncSvc(ctx, svc.Function, 1, 1)
		require.NoError(t, err)
		require.Equal(t, svc.Name, got.Name)
	})
}

func TestCPUAfterAddressReuse(t *testing.T) {
	t.Parallel()
	fc := fscache.MakeFunctionServiceCache(logr.Discard())
	fn := liveFn("fn-uid-1", 3)
	old := fscache.FuncSvc{
		Name: "old", Address: "10.9.9.9:8888", Function: &fn.ObjectMeta,
		Environment: &fv1.Environment{UID: "env"}, CPULimit: resource.MustParse("850m"),
		KubernetesObjects: []apiv1.ObjectReference{{Kind: "pod", Namespace: "default", UID: "old"}},
	}
	fc.AdoptPoolPod(old, 0)
	next := old
	next.Name = "new"
	next.KubernetesObjects = []apiv1.ObjectReference{{Kind: "pod", Namespace: "default", UID: "new"}}
	fc.PodToFsvc.Store(next.Name, &next)
	fc.AddUnreservedFunc(t.Context(), next, 2, 0)
	busy := resource.MustParse("900m")
	fc.UpdatePodCPU("env", "default", old.Name, busy)
	fc.UpdatePodCPU("env", "other", next.Name, busy)
	fc.UpdatePodCPU("other", "default", next.Name, busy)
	got, err := fc.GetFuncSvc(t.Context(), next.Function, 2, 1)
	require.NoError(t, err)
	require.Equal(t, next.Name, got.Name)
}

func TestCPUAdmissionSameNameAcrossNamespaces(t *testing.T) {
	t.Parallel()
	fc := fscache.MakeFunctionServiceCache(logr.Discard())
	for _, ns := range []string{"one", "two"} {
		fc.AdoptPoolPod(fscache.FuncSvc{
			Name: "warm", Address: ns + ":8888", Function: &metav1.ObjectMeta{UID: types.UID(ns)},
			Environment: &fv1.Environment{UID: "env"}, CPULimit: resource.MustParse("850m"),
			KubernetesObjects: []apiv1.ObjectReference{{Kind: "pod", Name: "warm", Namespace: ns, UID: types.UID(ns)}},
		}, 0)
	}
	fc.UpdatePodCPU("env", "one", "warm", resource.MustParse("900m"))
	_, err := fc.GetFuncSvc(t.Context(), &metav1.ObjectMeta{UID: "one"}, 1, 1)
	require.True(t, ferror.IsTooManyRequests(err), "busy pod passed CPU admission: %v", err)
	peer, err := fc.GetFuncSvc(t.Context(), &metav1.ObjectMeta{UID: "two"}, 1, 1)
	require.NoError(t, err)
	require.Equal(t, "two:8888", peer.Address)
}

func TestCPUAfterPodNameReuse(t *testing.T) {
	t.Parallel()
	fc := fscache.MakeFunctionServiceCache(logr.Discard())
	now := time.Now()
	svc := fscache.FuncSvc{
		Name: "warm", Address: "one:8888", Function: &metav1.ObjectMeta{UID: "fn"},
		Environment: &fv1.Environment{UID: "env"}, CPULimit: resource.MustParse("850m"),
		KubernetesObjects: []apiv1.ObjectReference{{Kind: "pod", Name: "warm", Namespace: "default", UID: "old"}},
	}
	fc.AdoptPoolPod(svc, 0)
	svc.Ctime = now
	svc.Address = "two:8888"
	svc.KubernetesObjects = []apiv1.ObjectReference{{Kind: "pod", Name: "warm", Namespace: "default", UID: "new"}}
	fc.AdoptPoolPod(svc, 0)
	fc.RetirePoolPod("old")
	busy := resource.MustParse("900m")
	fc.UpdatePodCPUAt("env", "default", "warm", busy, now.Add(-time.Second))
	got, err := fc.GetFuncSvc(t.Context(), svc.Function, 2, 1)
	require.NoError(t, err)
	require.Equal(t, svc.Address, got.Address)
	fc.UpdatePodCPUAt("env", "default", "warm", busy, now.Add(time.Second))
	_, err = fc.GetFuncSvc(t.Context(), svc.Function, 2, 1)
	require.True(t, ferror.IsTooManyRequests(err), "replacement lost its metrics index: %v", err)
}

func TestCPUAdmissionRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		limit string
	}{{"no CPU limit", "0"}, {"missing metrics", "1"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				fc := fscache.MakeFunctionServiceCache(logr.Discard())
				fn := liveFn("fn-uid-1", 3)
				pod := specializedAdoptPod("warm", "default", "fn-uid-1", "3")
				pod.Spec.Containers = []apiv1.Container{{}}
				if tc.limit != "0" {
					pod.Spec.Containers[0].Resources.Limits = apiv1.ResourceList{apiv1.ResourceCPU: resource.MustParse(tc.limit)}
				}
				svc := fscache.FuncSvc{
					Name: pod.Name, Address: "10.9.9.9:8888", Function: &fn.ObjectMeta,
					Environment: &fv1.Environment{UID: "env"}, CPULimit: podCPUThreshold(pod),
					KubernetesObjects: []apiv1.ObjectReference{{Kind: "pod", Name: pod.Name, Namespace: "default", UID: "pod"}},
				}
				fc.AdoptPoolPod(svc, 0)
				sample := time.Now()
				busy := resource.MustParse("900m")
				fc.UpdatePodCPUAt("env", "default", pod.Name, busy, sample)
				if tc.limit != "0" {
					synctest.Sleep(89 * time.Second)
					_, err := fc.GetFuncSvc(ctx, svc.Function, 1, 1)
					require.True(t, ferror.IsTooManyRequests(err), "fresh high CPU must still reject")
					fc.UpdatePodCPUAt("env", "default", pod.Name, busy, sample)
					synctest.Sleep(time.Second)
				}
				got, err := fc.GetFuncSvc(ctx, svc.Function, 1, 1)
				require.NoError(t, err)
				require.Equal(t, svc.Name, got.Name)
				_, err = fc.GetFuncSvc(ctx, svc.Function, 1, 1)
				require.True(t, ferror.IsTooManyRequests(err), "request limit remains binding")
				fc.MarkAvailable(crd.CacheKeyUGFromMeta(svc.Function), svc.Address)
				if tc.limit != "0" {
					fc.UpdatePodCPUAt("env", "default", pod.Name, busy, time.Now())
					_, err = fc.GetFuncSvc(ctx, svc.Function, 1, 1)
					require.True(t, ferror.IsTooManyRequests(err), "a new busy reading restores CPU admission")
				}
			})
		})
	}
}
