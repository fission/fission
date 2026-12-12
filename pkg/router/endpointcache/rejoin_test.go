// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package endpointcache

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestA1PodLimit(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"empty", "delete", "offboard"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ix := NewIndex()
			es := slice("s1", "fn", "default", 8888, "10.0.0.1")
			ix.ApplySlice(es)
			admit := func() (func(), AdmitResult) {
				_, done, result := ix.Admit("default", "fn", "", 1, "")
				if done != nil {
					t.Cleanup(done)
				}
				return done, result
			}
			release, first := admit()
			require.Equal(t, Admitted, first)
			switch mode {
			case "empty":
				ix.ApplySlice(slice("s1", "fn", "default", 8888))
			case "offboard":
				ix.RemoveNamespace("default")
			case "delete":
				ix.DeleteSlice(es)
			}
			ix.ApplySlice(es)
			_, second := admit()
			require.Equal(t, AllBusy, second)
			release()
			_, third := admit()
			require.Equal(t, Admitted, third)
		})
	}
}

// A reader may still be between the snapshot load and its admission CAS
// when the same pod returns. The old and new snapshots must agree.
func TestA1PodLimitDelayedPick(t *testing.T) {
	t.Parallel()
	ix := NewIndex()
	es := slice("s1", "fn", "default", 8888, "10.0.0.1")
	ix.ApplySlice(es)
	snapshot := ix.Lookup("default", "fn", "")
	require.Len(t, snapshot, 1)
	ix.DeleteSlice(es)
	ix.ApplySlice(slice("s2", "fn", "default", 8888, "10.0.0.1"))
	require.True(t, snapshot[0].inflight.CompareAndSwap(0, 1))
	_, _, result := ix.Admit("default", "fn", "", 1, "")
	require.Equal(t, AllBusy, result)
	snapshot[0].inflight.Add(-1)
}

func TestA2Balanced(t *testing.T) {
	t.Parallel()
	ix := NewIndex()
	es := slice("s1", "fn", "default", 8888, "10.0.0.1")
	ix.ApplySlice(es)
	_, release, first := ix.Admit("default", "fn", "", 1, "")
	require.Equal(t, Admitted, first)
	ix.DeleteSlice(es)
	es.Endpoints[0].TargetRef.UID = "replacement"
	ix.ApplySlice(es)
	_, done, second := ix.Admit("default", "fn", "", 1, "")
	require.Equal(t, Admitted, second)
	t.Cleanup(done)
	release()
	release()
	_, _, result := ix.Admit("default", "fn", "", 1, "")
	require.Equal(t, AllBusy, result)
}
