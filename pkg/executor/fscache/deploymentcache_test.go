// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestD1AddressOwners(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"older first", "newer first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fc := MakeFunctionServiceCache(logr.Discard())
				const address = "newdeploy-fn.default:80"
				for gen := int64(1); gen <= 2; gen++ {
					_, err := fc.Add(FuncSvc{Function: &metav1.ObjectMeta{UID: "fn", Generation: gen}, Address: address})
					require.NoError(t, err)
				}
				entries := fc.ListByFunctionUID("fn")
				require.Len(t, entries, 2)
				a, b := entries[0], entries[1]
				if (a.Function.Generation < b.Function.Generation) != (order == "older first") {
					a, b = b, a
				}
				synctest.Sleep(2 * time.Minute)
				require.NoError(t, fc.TouchByAddress(address))
				assert.False(t, fc.StillIdle(a, time.Minute))
				assert.False(t, fc.StillIdle(b, time.Minute))

				fc.DeleteEntry(a)
				synctest.Sleep(2 * time.Minute)
				require.NoError(t, fc.TouchByAddress(address))
				assert.False(t, fc.StillIdle(b, time.Minute))
				fc.DeleteEntry(b)
				assert.True(t, IsNotFoundError(fc.TouchByAddress(address)))
			})
		})
	}
}

func TestD2KeepReplacement(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fc := MakeFunctionServiceCache(logr.Discard())
		svc := FuncSvc{Function: &metav1.ObjectMeta{UID: "fn"}, Address: "svc:80"}
		_, err := fc.Add(svc)
		require.NoError(t, err)
		stale, err := fc.GetByFunction(svc.Function)
		require.NoError(t, err)
		fc.DeleteEntry(stale)
		// Reinsert without advancing time. The key, address and creation
		// timestamp all match, but this is a different cache insertion.
		_, err = fc.Add(svc)
		require.NoError(t, err)
		assert.False(t, fc.StillIdle(stale, 0))
		deleted, err := fc.DeleteOld(stale, 0)
		require.NoError(t, err)
		assert.False(t, deleted)
		fc.DeleteEntry(stale)
		assert.NoError(t, fc.TouchByAddress(svc.Address))
		assert.Len(t, fc.ListByFunctionUID(svc.Function.UID), 1)
	})
}

func TestD3KeepTouched(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fc := MakeFunctionServiceCache(logr.Discard())
		svc := FuncSvc{Function: &metav1.ObjectMeta{UID: "fn"}, Address: "svc:80"}
		_, err := fc.Add(svc)
		require.NoError(t, err)
		synctest.Sleep(2 * time.Minute)
		old, err := fc.ListOld(time.Minute)
		require.NoError(t, err)
		require.Len(t, old, 1)
		require.NoError(t, fc.TouchByAddress(svc.Address))
		deleted, err := fc.DeleteOld(old[0], time.Minute)
		require.NoError(t, err)
		assert.False(t, deleted)
		synctest.Sleep(2 * time.Minute)
		deleted, err = fc.DeleteOld(old[0], time.Minute)
		require.NoError(t, err)
		assert.True(t, deleted)
		deleted, err = fc.DeleteOld(old[0], time.Minute)
		require.NoError(t, err)
		assert.False(t, deleted)
	})
}

func TestD3SharedDeploymentActivity(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"publish", "duplicate", "lookup", "live lookup"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fc := MakeFunctionServiceCache(logr.Discard())
				first := FuncSvc{Function: &metav1.ObjectMeta{UID: "fn", Generation: 1}, Address: "svc:80"}
				second := FuncSvc{Function: &metav1.ObjectMeta{UID: "fn", Generation: 2}, Address: first.Address}
				_, err := fc.Add(first)
				require.NoError(t, err)
				snapshot, err := fc.GetByFunction(first.Function)
				require.NoError(t, err)
				if source != "publish" {
					_, err = fc.Add(second)
					require.NoError(t, err)
				}
				synctest.Sleep(2 * time.Minute)
				switch source {
				case "publish", "duplicate":
					_, err = fc.Add(second)
				case "lookup":
					_, err = fc.GetByFunction(second.Function)
				case "live lookup":
					_, err = fc.GetLiveByFunctionUID(second.Function.UID)
				}
				require.NoError(t, err)
				assert.False(t, fc.StillIdle(snapshot, time.Minute))
				idle, err := fc.ListOld(time.Minute)
				require.NoError(t, err)
				assert.Empty(t, idle)
				for _, svc := range fc.ListByFunctionUID(first.Function.UID) {
					assert.Equal(t, time.Now(), svc.Atime)
				}
			})
		})
	}
}

func TestScaleZeroSharedAddress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fc := MakeFunctionServiceCache(logr.Discard())
		add := func(gen int64, address string) *FuncSvc {
			_, err := fc.Add(FuncSvc{Function: &metav1.ObjectMeta{UID: "fn", Generation: gen}, Address: address})
			require.NoError(t, err)
			for _, entry := range fc.ListByFunctionUID("fn") {
				if entry.Function.Generation == gen {
					return entry
				}
			}
			t.Fatal("missing inserted generation")
			return nil
		}
		a := add(1, "shared")
		b := add(2, "shared")
		other := add(3, "other")
		synctest.Sleep(2 * time.Minute)
		finish := fc.BeginScaleToZero(a, time.Minute)
		require.NotNil(t, finish)
		require.Nil(t, fc.BeginScaleToZero(b, time.Minute))
		_, err := fc.GetByFunctionContext(t.Context(), other.Function)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = fc.GetByFunctionContext(ctx, a.Function)
		require.ErrorIs(t, err, context.Canceled)
		result := make(chan error, 1)
		go func() {
			_, err := fc.GetByFunctionContext(t.Context(), b.Function)
			result <- err
		}()
		synctest.Wait()
		require.Empty(t, result)
		fc.DeleteEntry(a)
		next := add(1, "shared")
		finish(true)
		synctest.Wait()
		require.Len(t, result, 1)
		require.True(t, IsNotFoundError(<-result))
		got, err := fc.GetByFunctionContext(t.Context(), next.Function)
		require.NoError(t, err)
		require.Equal(t, next.entryID, got.entryID)
	})
}
