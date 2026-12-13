// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package kubewatcher

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// The API may finish opening a replacement stream after stop has returned.
func TestStopDuringRestart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		kc := kubefake.NewClientset()
		first, late := watch.NewRaceFreeFake(), watch.NewRaceFreeFake()
		entered, release := make(chan struct{}), make(chan struct{})
		count := 0
		kc.PrependWatchReactor("pods", func(clienttesting.Action) (bool, watch.Interface, error) {
			count++
			if count == 1 {
				return true, first, nil
			}
			close(entered)
			<-release
			return true, late, nil
		})
		w := &fv1.KubernetesWatchTrigger{Namespace: "team", Name: "pods", Spec: fv1.KubernetesWatchTriggerSpec{Type: "POD"}}
		ws, err := MakeWatchSubscription(t.Context(), logr.Discard(), w, kc, nil)
		require.NoError(t, err)
		first.Stop()
		<-entered
		ws.stop()
		close(release)
		synctest.Wait()
		assert.True(t, late.IsStopped(), "replacement stream leaked after stop")
	})
}

func TestOffboardDuringOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		kc := kubefake.NewClientset()
		stream := watch.NewRaceFreeFake()
		entered, release := make(chan struct{}), make(chan struct{})
		kc.PrependWatchReactor("pods", func(clienttesting.Action) (bool, watch.Interface, error) {
			close(entered)
			<-release
			return true, stream, nil
		})
		kw := MakeKubeWatcher(t.Context(), logr.Discard(), kc, nil)
		active := true
		kw.isTenant = func(string) bool { return active }
		w := &fv1.KubernetesWatchTrigger{Namespace: "team", Name: "pods", Spec: fv1.KubernetesWatchTriggerSpec{Type: "POD"}}
		var subscribed bool
		var err error
		go func() { subscribed, err = kw.addWatch(w) }()
		<-entered
		active = false
		assert.False(t, kw.pruneInactive())
		close(release)
		synctest.Wait()
		require.NoError(t, err)
		assert.False(t, subscribed)
		assert.True(t, stream.IsStopped())
		assert.Empty(t, kw.watches)
		subscribed, err = kw.addWatch(w)
		require.NoError(t, err)
		assert.False(t, subscribed)
	})
}

type watchCapture struct{ ctx context.Context }

func (c *watchCapture) Publish(ctx context.Context, _ string, _ map[string]string, _, _ string) {
	c.ctx = ctx
}

func TestWatchReconnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		code   int32
		wantRV string
	}{
		{"expired", 410, ""}, {"transient", 500, "42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				kc := kubefake.NewClientset()
				first, second := watch.NewRaceFreeFake(), watch.NewRaceFreeFake()
				var versions []string
				kc.PrependWatchReactor("pods", func(a clienttesting.Action) (bool, watch.Interface, error) {
					// SAFETY: PrependWatchReactor receives only client-go WatchAction values.
					versions = append(versions, a.(clienttesting.WatchAction).GetWatchRestrictions().ResourceVersion)
					switch len(versions) {
					case 1:
						return true, first, nil
					case 2:
						return true, nil, errors.New("temporary outage")
					default:
						return true, second, nil
					}
				})
				w := &fv1.KubernetesWatchTrigger{Namespace: "team", Name: "pods", Spec: fv1.KubernetesWatchTriggerSpec{Type: "POD", FunctionReference: fv1.FunctionReference{Type: fv1.FunctionReferenceTypeFunctionName, Name: "fn"}}}
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				capture := &watchCapture{}
				ws, err := MakeWatchSubscription(parent, logr.Discard(), w, kc, capture)
				require.NoError(t, err)
				first.Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{ResourceVersion: "42"}})
				first.Error(&metav1.Status{Status: metav1.StatusFailure, Code: tc.code})
				synctest.Wait()
				assert.True(t, first.IsStopped())
				synctest.Sleep(3 * time.Second)
				assert.Equal(t, []string{"", tc.wantRV, tc.wantRV}, versions)
				assert.False(t, second.IsStopped())
				require.NotNil(t, capture.ctx)
				assert.NoError(t, capture.ctx.Err())
				second.Error(&metav1.Status{Status: metav1.StatusFailure, Code: 500})
				synctest.Wait()
				ws.stop()
				synctest.Sleep(time.Minute)
				assert.ErrorIs(t, capture.ctx.Err(), context.Canceled)
				assert.True(t, second.IsStopped())
				assert.Len(t, versions, 3)
			})
		})
	}
}
