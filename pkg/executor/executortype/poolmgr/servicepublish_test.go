// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/anishathalye/porcupine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	fakefission "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestServicePublication(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"update", "late request", "delete during backoff", "replaced", "deleting", "retired version"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				gpm, kube := gpmForServiceTest(t)
				gpm.functionServicesEnabled = true
				fn := fnForService("hello", 1)
				gpm.fissionClient = fakefission.NewClientset(fn.DeepCopy())
				functions := gpm.fissionClient.CoreV1().Functions(fn.Namespace)
				services := kube.CoreV1().Services(fn.Namespace)
				switch scenario {
				case "update":
					gpm.maybeEnsureFunctionService(fn)
					synctest.Wait()
					_, err := services.Get(ctx, functionServiceName(fn), metav1.GetOptions{})
					require.NoError(t, err)
					next := fn.DeepCopy()
					next.Generation++
					_, err = functions.Update(ctx, next, metav1.UpdateOptions{})
					require.NoError(t, err)
					gpm.maybeEnsureFunctionService(next)
					synctest.Wait()
					gpm.maybeEnsureFunctionService(fn)
					synctest.Wait()
					svc, err := services.Get(ctx, functionServiceName(fn), metav1.GetOptions{})
					require.NoError(t, err)
					assert.Equal(t, "2", svc.Spec.Selector[fv1.FUNCTION_GENERATION])
					return
				case "delete during backoff":
					once := true
					kube.PrependReactor("create", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
						if once {
							once = false
							return true, nil, assert.AnError
						}
						return false, nil, nil
					})
					gpm.maybeEnsureFunctionService(fn)
					synctest.Wait()
					require.False(t, once)
					require.NoError(t, functions.Delete(ctx, fn.Name, metav1.DeleteOptions{}))
					gpm.deleteFnSvcEnsuredForUID(fn.UID)
					require.NoError(t, gpm.deleteFunctionService(ctx, fn))
					synctest.Sleep(3 * time.Second)
				case "late request":
					require.NoError(t, functions.Delete(ctx, fn.Name, metav1.DeleteOptions{}))
				case "replaced":
					next := fn.DeepCopy()
					next.UID = "other"
					gpm.fissionClient = fakefission.NewClientset(next)
				case "deleting":
					next := fn.DeepCopy()
					now := metav1.Now()
					next.DeletionTimestamp = &now
					gpm.fissionClient = fakefission.NewClientset(next)
				case "retired version":
					fn.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v1"}
				}
				if scenario != "delete during backoff" {
					gpm.maybeEnsureFunctionService(fn)
					synctest.Wait()
				}
				_, err := services.Get(ctx, functionServiceName(fn), metav1.GetOptions{})
				assert.True(t, apierrors.IsNotFound(err), "stale publication recreated the Service")
				_, exists := gpm.fnSvcEnsured.Load(fnSvcEnsureKey(fn))
				assert.False(t, exists, "obsolete work must not leave a debounce entry")
			})
		})
	}
}

func TestServiceCreateConflict(t *testing.T) {
	t.Parallel()
	gpm, kube := gpmForServiceTest(t)
	fn := fnForService("hello", 2)
	kube.PrependReactor("create", "services", func(action k8stesting.Action) (bool, runtime.Object, error) {
		// SAFETY: the typed services client sends a create action carrying a *corev1.Service.
		older := action.(k8stesting.CreateAction).GetObject().(*corev1.Service).DeepCopy()
		older.Spec.Selector[fv1.FUNCTION_GENERATION] = "1"
		resource := action.GetResource()
		require.NoError(t, kube.Tracker().Create(resource, older, older.Namespace))
		return true, nil, apierrors.NewAlreadyExists(resource.GroupResource(), older.Name)
	})
	require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))
	svc, err := kube.CoreV1().Services(fn.Namespace).Get(t.Context(), functionServiceName(fn), metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "2", svc.Spec.Selector[fv1.FUNCTION_GENERATION])
}

// During one debounce interval only a strictly newer generation may win.
func TestServiceAttemptHistory(t *testing.T) {
	t.Parallel()
	model := porcupine.Model{
		Init: func() any { return int64(0) },
		Step: func(state, input, output any) (bool, any) {
			current, requested := state.(int64), input.(int64)
			return output == (requested > current), max(current, requested)
		},
	}
	gpm, _ := gpmForServiceTest(t)
	key := fnSvcKey{uid: "uid"}
	var clock atomic.Int64
	var wg sync.WaitGroup
	generations := []int64{1, 2, 1, 3, 2, 4, 3, 4}
	history := make([]porcupine.Operation, len(generations))
	start := make(chan struct{})
	for i, generation := range generations {
		wg.Go(func() {
			<-start
			call := clock.Add(1)
			accepted := gpm.claimServiceAttempt(key, generation) != nil
			history[i] = porcupine.Operation{ClientId: i, Call: call, Return: clock.Add(1), Input: generation, Output: accepted}
		})
	}
	close(start)
	wg.Wait()
	require.True(t, porcupine.CheckOperations(model, history), "generation claims are not linearizable")
}

func TestServiceAttemptFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gpm, kube := gpmForServiceTest(t)
		gpm.functionServicesEnabled = true
		fn := fnForService("hello", 1)
		gpm.fissionClient = fakefission.NewClientset(fn.DeepCopy())
		key := fnSvcEnsureKey(fn)
		var replacement *fnSvcAttempt
		calls := 0
		kube.PrependReactor("create", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
			calls++
			if calls == 2 {
				// A new request arrives while the old retry is in the API.
				replacement = gpm.claimServiceAttempt(key, 2)
			}
			return true, nil, assert.AnError
		})
		gpm.maybeEnsureFunctionService(fn)
		synctest.Wait()
		synctest.Sleep(3 * time.Second)
		require.Equal(t, 2, calls)
		require.NotNil(t, replacement)
		current, ok := gpm.fnSvcEnsured.Load(key)
		require.True(t, ok)
		assert.Same(t, replacement, current)
		assert.Nil(t, gpm.claimServiceAttempt(key, 2))
		synctest.Sleep(fnSvcEnsureDebounce)
		assert.NotNil(t, gpm.claimServiceAttempt(key, 2))
	})
}
