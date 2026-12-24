// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/fscache"
	fClient "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestProvisionerLeaderHandoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		old, first, fn := setupWindowProvisioner(t, []fv1.ProvisionedWindow{
			{Name: "morning", Start: "CRON_TZ=UTC 0 9 * * *", Duration: "1h", Target: 1},
		})
		old.config.ReconcileInterval = 24 * time.Hour
		ctx, cancel := context.WithCancel(t.Context())
		finished := make(chan struct{})
		go func() { defer close(finished); old.Run(ctx) }()
		synctest.Wait()
		_, armed := old.timers.Load(fn.UID)
		require.True(t, armed)
		cancel()
		synctest.Wait()
		select {
		case <-finished:
		default:
			t.Fatal("old leader did not stop")
		}
		_, armed = old.timers.Load(fn.UID)
		assert.False(t, armed, "timer still registered after leader exit")

		second := &fakeGPM{refs: first.refs}
		next := NewProvisioner(old.logger, second, old.fissionClient, old.kubernetesClient, old.crClient, old.config)
		nextCtx, stop := context.WithCancel(t.Context())
		go next.Run(nextCtx)
		synctest.Wait()
		synctest.Sleep(9 * time.Hour)
		synctest.Wait()
		assert.Zero(t, first.calls.Load(), "old leader started a warmup")
		assert.Equal(t, int64(1), second.calls.Load())
		stop()
		synctest.Wait()
		old.forget(fn.UID)
		next.forget(fn.UID)
	})
}

func TestProvisionerDrainsTimerWorker(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p, gpm, fn := setupWindowProvisioner(t, []fv1.ProvisionedWindow{
			{Name: "morning", Start: "CRON_TZ=UTC 0 9 * * *", Duration: "1h", Target: 1},
		})
		p.config.ReconcileInterval = 24 * time.Hour
		block := make(chan struct{})
		gpm.block = block
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); p.Run(ctx) }()
		synctest.Wait()
		synctest.Sleep(9 * time.Hour)
		synctest.Wait()
		assert.Equal(t, int64(1), gpm.concurrent.Load())
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("shutdown did not cancel the running warmup")
		}
		assert.Zero(t, gpm.concurrent.Load(), "worker outlived Run")
		close(block)
		synctest.Wait()
		assert.Zero(t, countLabelledPods(t, p))
		p.forget(fn.UID)
	})
}

func TestProvisionerInvalidatesFiredTimer(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"forget", "replace", "remove windows"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p, gpm, fn := setupWindowProvisioner(t, []fv1.ProvisionedWindow{
					{Name: "morning", Start: "CRON_TZ=UTC 0 9 * * *", Duration: "1h", Target: 1},
				})
				block := make(chan struct{})
				var started atomic.Bool
				client, isFake := p.fissionClient.(*fClient.Clientset)
				require.True(t, isFake)
				client.PrependReactor("get", "functions", func(k8stesting.Action) (bool, runtime.Object, error) {
					started.Store(true)
					<-block
					return true, fn.DeepCopy(), nil
				})
				p.armTransition(fn)
				synctest.Sleep(9 * time.Hour)
				synctest.Wait()
				assert.True(t, started.Load())
				switch action {
				case "forget":
					p.forget(fn.UID)
				case "replace":
					next := fn.DeepCopy()
					next.Generation++
					next.Spec.ProvisionedConcurrency.Windows[0].Start = "CRON_TZ=UTC 0 11 * * *"
					p.armTransition(next)
				case "remove windows":
					next := fn.DeepCopy()
					next.Generation++
					next.Spec.ProvisionedConcurrency.Windows = nil
					p.armTransition(next)
				}
				close(block)
				synctest.Wait()
				assert.Zero(t, gpm.calls.Load(), "a retired timer initiated work")
				_, ok := p.timers.Load(fn.UID)
				assert.Equal(t, action == "replace", ok, "a retired timer changed the current schedule")
				p.forget(fn.UID)
			})

		})
	}
}

func TestProvisionerCancelledWorkerCannotPublish(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fn := provisionedFnWithUID("fn", "uid", 1)
		pod := podNoProvisionedLabel("warm", "uid")
		gpm := &fakeGPM{svc: &fscache.FuncSvc{Function: &fn.ObjectMeta, Address: "pod", KubernetesObjects: []corev1.ObjectReference{podRef("warm", "default")}}}
		p := newTestProvisionerWithGPM(t, gpm, fn, pod)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		p.fireEagerSpecializations(ctx, fn, 1)
		synctest.Wait()
		assert.Zero(t, gpm.calls.Load())
		assert.NotContains(t, getPod(t, p, pod.Name).Labels, fv1.PROVISIONED_LABEL)
	})
}

// An API request can finish after cancellation. Shutdown must join the
// callback and reject its result even if the client returns a valid object.
func TestProvisionerJoinsFiredCallback(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p, gpm, fn := setupWindowProvisioner(t, []fv1.ProvisionedWindow{
			{Name: "morning", Start: "CRON_TZ=UTC 0 9 * * *", Duration: "1h", Target: 1},
		})
		p.config.ReconcileInterval = 24 * time.Hour
		block := make(chan struct{})
		var intercept, reading atomic.Bool
		client, isFake := p.fissionClient.(*fClient.Clientset)
		require.True(t, isFake)
		client.PrependReactor("get", "functions", func(k8stesting.Action) (bool, runtime.Object, error) {
			if !intercept.Load() {
				return false, nil, nil
			}
			reading.Store(true)
			<-block
			return true, fn.DeepCopy(), nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); p.Run(ctx) }()
		synctest.Wait()
		intercept.Store(true)
		synctest.Sleep(9 * time.Hour)
		synctest.Wait()
		assert.True(t, reading.Load())
		cancel()
		synctest.Wait()
		select {
		case <-done:
			t.Error("Run returned with a callback still reading")
		default:
		}
		close(block)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("shutdown did not finish after the callback returned")
		}
		assert.Zero(t, gpm.calls.Load())
		_, ok := p.timers.Load(fn.UID)
		assert.False(t, ok)
	})
}
