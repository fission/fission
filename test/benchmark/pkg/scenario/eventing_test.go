// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/test/benchmark/pkg/loadgen"
)

func TestPublishCounts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rejected := loadgen.HTTPStatusError(http.StatusTooManyRequests)
		outcomes := []error{nil, rejected, nil, rejected, loadgen.HTTPStatusError(500), errors.New("transport")}
		var counts publishCounts
		r := loadgen.RunClosedLoop(t.Context(), loadgen.ClosedLoopConfig{
			Doer: func(context.Context) (int64, error) {
				synctest.Sleep(time.Second)
				err := outcomes[0]
				outcomes = outcomes[1:]
				return 0, err
			},
			Concurrency: 1, WarmUp: 2500 * time.Millisecond, Duration: 3500 * time.Millisecond,
			Observe: counts.observe,
		})
		assert.EqualValues(t, 4, r.Total)
		assert.EqualValues(t, 3, r.Errors)
		assert.EqualValues(t, 1, counts.rejected.Load())
		assert.EqualValues(t, 2, counts.accepted.Load())
	})
}

func TestWaitTopicDrain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failure int64
		err     error
	}{
		{"complete", 0, nil}, {"exhausted", 1, nil}, {"unknown", 0, errors.New("peek failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				reads := 0
				peek := func(_ context.Context, topic string) (int64, bool, error) {
					if topic == "errors" {
						return tc.failure, false, tc.err
					}
					require.Equal(t, "orders", topic)
					reads++
					switch reads {
					case 1:
						return 1, false, nil // stale empty tail
					case 2:
						return 2, true, nil // still retained
					default:
						return 2, false, nil
					}
				}
				drained, err := waitTopicDrain(t.Context(), peek, "orders", "errors", 2)
				assert.Equal(t, 3, reads)
				if tc.failure != 0 || tc.err != nil {
					require.Error(t, err)
					assert.True(t, drained.IsZero())
					return
				}
				require.NoError(t, err)
				assert.Equal(t, 4*time.Second, drained.Sub(start))
			})
		})
	}
}
