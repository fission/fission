// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/fission/fission/pkg/crd"
)

func TestP1PodCapacity(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := NewPoolCache(logr.Discard())
		key := crd.CacheKeyUG{UID: "fn"}
		for range 2 {
			require.NoError(t, c.ReserveCapacity(key, 2, 0))
		}
		results := make(chan *FuncSvc, 2)
		for range 2 {
			go func() {
				svc, err := c.GetSvcValue(t.Context(), key, 2, 2)
				assert.NoError(t, err)
				results <- svc
			}()
		}
		synctest.Wait()
		for _, addr := range []string{"first", "second"} {
			c.SetSvcValue(t.Context(), key, addr, &FuncSvc{Address: addr}, resource.Quantity{}, 2, 0)
			synctest.Wait()
			assert.Len(t, results, 1, "each pod has one slot after its own reservation")
			select {
			case svc := <-results:
				require.NotNil(t, svc)
				assert.Equal(t, addr, svc.Address)
			default:
				t.Fatal("no waiter served")
			}
		}
	})
}

func TestP2CancelableSend(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := NewPoolCache(logr.Discard())
		key := crd.CacheKeyUG{UID: "fn"}
		require.NoError(t, c.ReserveCapacity(key, 1, 0))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// Stop GetSvcValue just before its select. Let the setter reach its
		// unbuffered send, then cancel while nobody is receiving.
		_, wait, err := c.getSvcValue(ctx, key, 2, 1)
		require.NoError(t, err)
		require.NotNil(t, wait)
		finished := make(chan struct{})
		go func() {
			c.SetSvcValue(t.Context(), key, "pod", &FuncSvc{}, resource.Quantity{}, 2, 0)
			close(finished)
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case <-finished:
		default:
			t.Error("canceled handoff still holds the cache lock")
			<-wait.svcChannel
			<-finished
		}
		_, err = c.GetSvcValue(t.Context(), key, 2, 1)
		require.NoError(t, err, "a canceled waiter must not consume the remaining slot")
	})
}

func TestP3NoLostSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := NewPoolCache(logr.Discard())
		key := crd.CacheKeyUG{UID: "fn"}
		require.NoError(t, c.ReserveCapacity(key, 1, 0))
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() {
			_, err := c.GetSvcValue(ctx, key, 2, 1)
			result <- err
		}()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-result, context.Canceled)
		go func() {
			_, err := c.GetSvcValue(t.Context(), key, 2, 1)
			result <- err
		}()
		synctest.Wait()
		c.SetSvcValue(t.Context(), key, "pod", &FuncSvc{}, resource.Quantity{}, 2, 0)
		require.NoError(t, <-result, "a live caller must be able to replace the canceled waiter")
	})
}
