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
	k8stesting "k8s.io/client-go/testing"
	metrics "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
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
		samples := []string{"900m", "100m"}
		mc.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
			cpu := samples[0]
			samples = samples[1:]
			return true, &metrics.PodMetricsList{Items: []metrics.PodMetrics{{
				Name: svc.Name, Namespace: "default", Labels: map[string]string{"managed": "false"},
				Containers: []metrics.ContainerMetrics{{Usage: apiv1.ResourceList{apiv1.ResourceCPU: resource.MustParse(cpu)}}},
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
