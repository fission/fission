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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// TestRunDetached covers the helper that runs the best-effort post-specialization
// writes off the cold-start path: it must (a) hand fn a context that survives the
// caller's cancellation but still carries a deadline, and (b) contain a panic so
// a faulty write can never crash the executor.
func TestRunDetached(t *testing.T) {
	t.Parallel()
	gp := &GenericPool{logger: logr.Discard()}

	t.Run("detaches cancellation but keeps a deadline", func(t *testing.T) {
		t.Parallel()
		// A parent that is already cancelled — mirrors the RPC ctx after getFuncSvc
		// returns. runDetached must not propagate that cancellation to fn.
		parent, cancel := context.WithCancel(context.Background())
		cancel()

		// Capture the context state INSIDE fn: runDetached cancels dctx via a
		// deferred cancel the moment fn returns, so reading it after the fact would
		// race that cancel.
		type state struct {
			err         error
			hasDeadline bool
		}
		got := make(chan state, 1)
		gp.runDetached(parent, "test-op", func(dctx context.Context) {
			_, hasDeadline := dctx.Deadline()
			got <- state{err: dctx.Err(), hasDeadline: hasDeadline}
		})

		select {
		case s := <-got:
			require.NoError(t, s.err, "detached context must not inherit the parent's cancellation")
			require.True(t, s.hasDeadline, "detached context must carry a bounding deadline")
		case <-time.After(2 * time.Second):
			require.FailNow(t, "runDetached never invoked fn")
		}
	})

	t.Run("recovers a panic in fn", func(t *testing.T) {
		t.Parallel()
		ran := make(chan struct{})
		// If runDetached did not recover, this panic would crash the whole test
		// binary; reaching the assertion below proves it was contained.
		gp.runDetached(context.Background(), "panic-op", func(_ context.Context) {
			defer close(ran)
			panic("boom")
		})
		select {
		case <-ran:
		case <-time.After(2 * time.Second):
			require.FailNow(t, "runDetached never invoked fn")
		}
		// Let the recover defer unwind; a broken recover would have aborted the
		// process before this returns.
		time.Sleep(50 * time.Millisecond)
	})
}

func TestPublishPod(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"normal", "shared", "drained", "replacement", "drain during retry", "retry"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				pod := &apiv1.Pod{Name: "warm", Namespace: "default", UID: "original", Labels: map[string]string{"managed": "false"},
					Annotations: map[string]string{fv1.SERVE_PENDING_ANNOTATION: "true", "unrelated": "keep"}}
				ref := apiv1.ObjectReference{Name: pod.Name, Namespace: pod.Namespace, UID: pod.UID}
				switch phase {
				case "shared":
					pod.Annotations = nil
				case "replacement":
					pod.UID = "other"
				case "drained":
					delete(pod.Annotations, fv1.SERVE_PENDING_ANNOTATION)
				}
				kc := fake.NewSimpleClientset(pod)
				gp := &GenericPool{kubernetesClient: kc}
				if phase == "retry" || phase == "drain during retry" {
					first := true
					kc.PrependReactor("patch", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
						if !first {
							return false, nil, nil
						}
						first = false
						if phase == "drain during retry" {
							delete(pod.Annotations, fv1.SERVE_PENDING_ANNOTATION)
							require.NoError(t, kc.Tracker().Update(apiv1.SchemeGroupVersion.WithResource("pods"), pod, pod.Namespace))
						}
						return true, nil, assert.AnError
					})
				}
				err := gp.publishPod(t.Context(), ref, "10.0.0.1:8888", "42", "digest", phase != "shared")
				got, getErr := kc.CoreV1().Pods(pod.Namespace).Get(t.Context(), pod.Name, metav1.GetOptions{})
				require.NoError(t, getErr)
				if phase == "drained" || phase == "replacement" || phase == "drain during retry" {
					require.Error(t, err)
					assert.Equal(t, pod.Annotations, got.Annotations)
					assert.Equal(t, pod.Labels, got.Labels)
					return
				}
				require.NoError(t, err)
				assert.Equal(t, fv1.SERVED_VALUE, got.Labels[fv1.SERVED_LABEL])
				assert.Equal(t, "10.0.0.1:8888", got.Annotations[fv1.ANNOTATION_SVC_HOST])
				assert.Equal(t, "42", got.Annotations[fv1.FUNCTION_RESOURCE_VERSION])
				if phase != "shared" {
					assert.Equal(t, "digest", got.Annotations[configRevisionAnnotation])
				}
				assert.NotContains(t, got.Annotations, fv1.SERVE_PENDING_ANNOTATION)
				assert.Equal(t, pod.Annotations["unrelated"], got.Annotations["unrelated"])
			})
		})
	}
}

func TestPodRuntimeAddress(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "10.0.0.1:8888", podRuntimeAddress("10.0.0.1"))
	assert.Equal(t, "[2001:db8::1]:8888", podRuntimeAddress("2001:db8::1"))
}

func TestFailedClaimCleanup(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"transient", "lost reply", "replacement on retry"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				pod := &apiv1.Pod{Name: "failed", Namespace: "default", UID: "first"}
				kc := fake.NewSimpleClientset(pod)
				gp := &GenericPool{kubernetesClient: kc, logger: logr.Discard(), fnNamespace: pod.Namespace}
				res := apiv1.SchemeGroupVersion.WithResource("pods")
				first := true
				kc.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
					// SAFETY: client-go dispatches only delete actions for pods to this reactor.
					pre := a.(k8stesting.DeleteAction).GetDeleteOptions().Preconditions
					assert.Equal(t, &metav1.Preconditions{UID: &pod.UID}, pre)
					if first {
						first = false
						if phase != "transient" {
							assert.NoError(t, kc.Tracker().Delete(res, pod.Namespace, pod.Name))
						}
						if phase == "replacement on retry" {
							next := pod.DeepCopy()
							next.UID = "second"
							assert.NoError(t, kc.Tracker().Create(res, next, pod.Namespace))
						}
						return true, nil, assert.AnError
					}
					if phase == "replacement on retry" && pre != nil && pre.UID != nil && *pre.UID == pod.UID {
						return true, nil, apierrors.NewConflict(res.GroupResource(), pod.Name, assert.AnError)
					}
					return false, nil, nil
				})
				parent, cancel := context.WithCancel(t.Context())
				cancel()
				gp.scheduleDeletePod(parent, pod.Name, pod.UID)
				time.Sleep(detachedWriteTimeout)
				synctest.Wait()
				require.Len(t, kc.Actions(), 2)
				got, err := kc.CoreV1().Pods(pod.Namespace).Get(t.Context(), pod.Name, metav1.GetOptions{})
				if phase == "replacement on retry" {
					require.NoError(t, err)
					assert.Equal(t, "second", string(got.UID))
				} else {
					assert.True(t, apierrors.IsNotFound(err))
				}
			})
		})
	}
}

func TestIstioClaimCleanupConflict(t *testing.T) {
	t.Parallel()
	fn := fnForService("hello", 1)
	pod := &apiv1.Pod{Name: "old", Namespace: fn.Namespace, UID: "listed", Labels: map[string]string{
		fv1.FUNCTION_NAME: fn.Name, fv1.FUNCTION_UID: string(fn.UID),
	}}
	kc := fake.NewSimpleClientset(pod)
	gp := &GenericPool{kubernetesClient: kc, logger: logr.Discard(), fnNamespace: pod.Namespace, env: newTestEnv(), useIstio: true}
	conflict := apierrors.NewConflict(apiv1.Resource("pods"), pod.Name, assert.AnError)
	kc.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		// SAFETY: client-go dispatches only delete actions for pods to this reactor.
		assert.Equal(t, &metav1.Preconditions{UID: &pod.UID}, a.(k8stesting.DeleteAction).GetDeleteOptions().Preconditions)
		return true, nil, conflict
	})
	_, err := gp.snapshot().getFuncSvc(t.Context(), fn, false)
	require.ErrorIs(t, err, conflict)
	require.Len(t, kc.Actions(), 2, "a conflicted target requires a fresh list before another claim")
}
