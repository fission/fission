// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package harness

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPollDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		blocked bool
	}{
		{"in flight", true}, {"between attempts", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				calls := 0
				err := Poll(t.Context(), time.Second, time.Minute, func(ctx context.Context) (bool, error) {
					calls++
					if tc.blocked {
						select {
						case <-ctx.Done():
							return false, ctx.Err()
						case <-time.After(time.Minute):
							return true, nil
						}
					}
					return false, nil
				})
				assert.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Equal(t, time.Second, time.Since(start))
				assert.Equal(t, 1, calls)
			})
		})
	}
}

func TestPollCancelledBeforeStart(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := Poll(ctx, time.Minute, time.Second, func(context.Context) (bool, error) {
		t.Error("unexpected probe")
		return true, nil
	})
	require.ErrorIs(t, err, context.Canceled)
}
