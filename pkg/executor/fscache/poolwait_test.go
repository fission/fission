// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/fission/fission/pkg/crd"
	ferror "github.com/fission/fission/pkg/error"
)

func TestW1HasProvider(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"cpu limited", "two failures", "failure then success", "success then failure"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := NewPoolCache(logr.Discard())
				key := crd.CacheKeyUG{UID: "fn"}
				for range 2 {
					require.NoError(t, c.ReserveCapacity(key, 2, 0))
				}
				complete := func(address string) {
					c.SetSvcValue(t.Context(), key, address, &FuncSvc{Address: address}, resource.MustParse("1"), 2, 0)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				outcomes := make(chan error, 2)
				request := func() {
					_, err := c.GetSvcValue(ctx, key, 2, 2)
					outcomes <- err
				}
				if scenario == "cpu limited" {
					for _, address := range []string{"a", "b"} {
						complete(address)
						c.SetCPUUtilization(key, address, resource.MustParse("2"))
					}
					go request()
					synctest.Wait()
					require.Len(t, outcomes, 1, "no specialization can serve this waiter")
					require.True(t, ferror.IsTooManyRequests(<-outcomes))
					return
				}
				go request()
				go request()
				synctest.Wait()
				require.Empty(t, outcomes)
				if scenario == "success then failure" {
					complete("a")
				} else {
					c.MarkSpecializationFailure(key)
				}
				if scenario == "failure then success" {
					complete("b")
				} else {
					c.MarkSpecializationFailure(key)
				}
				synctest.Wait()
				require.Len(t, outcomes, 2, "a caller is still parked after the last completion")
				retries := 0
				for range 2 {
					if err := <-outcomes; err != nil {
						require.True(t, IsNotFoundError(err), "retry must own a cold-start reservation: %v", err)
						retries++
					}
				}
				expected := 1
				if scenario == "two failures" {
					expected = 2
				}
				require.Equal(t, expected, retries)
				require.True(t, ferror.IsTooManyRequests(c.ReserveCapacity(key, 2, 0)), "W2: reservations must stay within the cap")
			})
		})
	}
}

func TestL2UnreservedPublication(t *testing.T) {
	t.Parallel()
	fc := MakeFunctionServiceCache(logr.Discard())
	svc := FuncSvc{Function: &metav1.ObjectMeta{UID: "fn"}, Address: "pod"}
	key := crd.CacheKeyUGFromMeta(svc.Function)
	require.NoError(t, fc.ReserveCapacity(key, 2, 0))
	// The provisioner publishes a pod without reserving a request slot.
	fc.AddUnreservedFunc(t.Context(), svc, 1, 0)
	require.True(t, ferror.IsTooManyRequests(fc.ReserveCapacity(key, 2, 0)), "one published pod plus one pending reservation fills the cap")
	fc.MarkSpecializationFailure(key)
	require.NoError(t, fc.ReserveCapacity(key, 2, 0))
}

func TestW1LastPodDeletion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := NewPoolCache(logr.Discard())
		key := crd.CacheKeyUG{UID: "fn"}
		for range 2 {
			require.NoError(t, c.ReserveCapacity(key, 2, 0))
		}
		c.SetSvcValue(t.Context(), key, "old", &FuncSvc{}, resource.MustParse("850m"), 2, 0)
		c.SetCPUUtilization(key, "old", resource.MustParse("1"))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() {
			_, err := c.GetSvcValue(ctx, key, 2, 2)
			result <- err
		}()
		synctest.Wait()
		require.Empty(t, result)
		c.MarkFuncDeleted(key)
		require.NoError(t, c.DeleteValue(ctx, key, "old"))
		c.SetSvcValue(ctx, key, "new", &FuncSvc{}, resource.Quantity{}, 2, 1)
		synctest.Wait()
		require.Len(t, result, 1, "the pending pod must still reach the queued caller")
		require.NoError(t, <-result)
		require.True(t, c.cache[key].deleted)
		require.NoError(t, c.DeleteValue(ctx, key, "new"))
		require.NotContains(t, c.cache, key)
	})
}

func TestDeletedGroupCleanup(t *testing.T) {
	t.Parallel()
	for _, deleteFirst := range []bool{true, false} {
		c := NewPoolCache(logr.Discard())
		key := crd.CacheKeyUG{UID: "fn"}
		require.NoError(t, c.ReserveCapacity(key, 1, 0))
		if deleteFirst {
			c.MarkFuncDeleted(key)
		}
		c.MarkSpecializationFailure(key)
		if !deleteFirst {
			c.MarkFuncDeleted(key)
		}
		require.NotContains(t, c.cache, key)
		c.SetCPUUtilization(key, "old", resource.MustParse("1"))
		require.NotContains(t, c.cache, key)
	}
}
