// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/fission/fission/pkg/executor/fscache"
)

func TestPoolPodControllerPodCleanup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		informer, service, live types.UID
		transient               bool
	}{
		{"original", "A", "A", "A", false},
		{"replacement before read", "B", "B", "B", false},
		{"service index ahead of informer", "A", "B", "B", false},
		{"replacement before delete", "A", "A", "B", false},
		{"retry delete", "A", "A", "A", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := &corev1.Pod{Name: "test.pod", Namespace: "ns", UID: tc.informer}
			gpm := newReaperGpm(t, pod)
			live := pod.DeepCopy()
			live.UID = tc.live
			kube := fake.NewClientset(live)
			ppc := NewPoolPodController(gpm.logger, kube)
			t.Cleanup(ppc.spCleanupPodQueue.ShutDown)
			ppc.InjectGpm(gpm)
			gpm.fsCache.AdoptPoolPod(fscache.FuncSvc{
				Name:              pod.Name,
				Function:          &metav1.ObjectMeta{Name: "fn", Namespace: "ns", UID: "fn"},
				Address:           "pod:8888",
				KubernetesObjects: []corev1.ObjectReference{{Kind: "pod", UID: tc.service}},
			}, 0)

			// The fake client does not enforce UID preconditions.
			failOnce := tc.transient
			kube.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
				// SAFETY: client-go dispatches only delete actions for pods to this reactor.
				opts := a.(k8stesting.DeleteAction).GetDeleteOptions()
				require.NotNil(t, opts.Preconditions)
				require.Equal(t, new(types.UID("A")), opts.Preconditions.UID)
				if failOnce {
					failOnce = false
					return true, nil, errors.New("unavailable")
				}
				if *opts.Preconditions.UID != live.UID {
					return true, nil, apierrors.NewConflict(corev1.Resource("pods"), pod.Name, errors.New("UID changed"))
				}
				return false, nil, nil
			})
			key := podCleanupKey{ObjectKey: client.ObjectKeyFromObject(pod), UID: "A"}
			ppc.spCleanupPodQueue.Add(key)
			require.False(t, ppc.spCleanupPodQueueProcessFunc(t.Context()))
			if tc.transient {
				require.Equal(t, 1, ppc.spCleanupPodQueue.NumRequeues(key))
				// Deliver the retry immediately without waiting for backoff.
				ppc.spCleanupPodQueue.Add(key)
				require.False(t, ppc.spCleanupPodQueueProcessFunc(t.Context()))
			}
			assert.Zero(t, ppc.spCleanupPodQueue.NumRequeues(key))
			if tc.informer == "B" {
				assert.Empty(t, kube.Actions())
			}
			got, err := kube.CoreV1().Pods(pod.Namespace).Get(t.Context(), pod.Name, metav1.GetOptions{})
			if tc.live == "A" {
				require.True(t, apierrors.IsNotFound(err))
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.live, got.UID)
			}
			_, exists := gpm.fsCache.PodToFsvc.Load(pod.Name)
			assert.Equal(t, tc.service == "B", exists)
		})
	}
}

// A queued pod may have disappeared before the worker runs. Retire its
// route even when the informer no longer returns that incarnation.
func TestCleanupRetiresQueuedService(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"missing", "replaced", "terminal", "same name in another namespace"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			pod := &corev1.Pod{Name: "warm", Namespace: "one", UID: "old"}
			key := podCleanupKey{ObjectKey: client.ObjectKeyFromObject(pod), UID: pod.UID}
			var objects []client.Object
			switch state {
			case "missing":
			case "replaced":
				pod.UID = "new"
				objects = append(objects, pod)
			case "terminal":
				pod.Status.Phase = corev1.PodFailed
				objects = append(objects, pod)
			default:
				objects = append(objects, pod)
			}
			gpm := newReaperGpm(t, objects...)
			kube := fake.NewClientset(pod)
			ppc := NewPoolPodController(gpm.logger, kube)
			t.Cleanup(ppc.spCleanupPodQueue.ShutDown)
			ppc.InjectGpm(gpm)
			adopt := func(ns string, uid types.UID) {
				gpm.fsCache.AdoptPoolPod(fscache.FuncSvc{
					Name: key.Name, Function: &metav1.ObjectMeta{Name: "fn", Namespace: ns, UID: uid},
					Address: ns + ":8888", KubernetesObjects: []corev1.ObjectReference{{Kind: "pod", Namespace: ns, Name: key.Name, UID: uid}},
				}, 0)
			}
			adopt("one", "old")
			if state == "same name in another namespace" {
				adopt("two", "peer")
			}
			require.NoError(t, ppc.cleanupSpecializedPod(t.Context(), key))
			services, err := gpm.fsCache.ListOldForPool(0, nil)
			require.NoError(t, err)
			if state == "same name in another namespace" {
				require.Len(t, services, 1)
				assert.Equal(t, "two:8888", services[0].Address)
			} else {
				assert.Empty(t, kube.Actions())
				assert.Empty(t, services)
			}
		})
	}
}
