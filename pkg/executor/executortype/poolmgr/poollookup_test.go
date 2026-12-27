// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

func TestPoolLookupCancellation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		accepted bool
	}{
		{"waiting for busy manager", false},
		{"waiting for reply", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				gpm := &GenericPoolManager{requestChannel: make(chan *request)}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := make(chan error, 1)
				go func() {
					_, _, err := gpm.getPool(&request{ctx: ctx, env: &fv1.Environment{}})
					result <- err
				}()
				var pending *request
				if tc.accepted {
					pending = <-gpm.requestChannel
				}
				synctest.Wait()
				cancel()
				synctest.Wait()
				select {
				case err := <-result:
					require.ErrorIs(t, err, context.Canceled)
				default:
					t.Error("pool lookup still blocked after cancellation")
					if pending == nil {
						pending = <-gpm.requestChannel
					}
					pending.responseChannel <- &response{}
					return
				}
				if pending != nil {
					// The manager must be able to finish even after the caller leaves.
					select {
					case pending.responseChannel <- &response{}:
					default:
						t.Fatal("late reply would block every subsequent lookup")
					}
				}
			})
		})
	}
}

func TestCancelledEnvLookupSkipsDispatch(t *testing.T) {
	t.Parallel()
	gpm := &GenericPoolManager{requestChannel: make(chan *request, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := gpm.getEnvPools(ctx, &fv1.Environment{})
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, gpm.requestChannel)
}
