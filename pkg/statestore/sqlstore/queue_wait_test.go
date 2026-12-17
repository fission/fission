// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/statestore"
)

func TestQueueConnectionWait(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"enqueue", "lease", "nack", "visible"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				db := openSQLite(t, ":memory:")
				defer db.Close()
				s, err := Open(ctx, db, sqliteDialect)
				require.NoError(t, err)
				q, err := s.Queue()
				require.NoError(t, err)
				const window = time.Minute
				enqueue := func(delay time.Duration) error {
					_, err := q.Enqueue(ctx, "q", statestore.Message{Body: []byte("work")}, statestore.EnqueueOptions{Delay: delay})
					return err
				}
				lease := func() ([]statestore.LeasedMessage, error) {
					return q.Lease(ctx, "q", 1, window)
				}
				var first []statestore.LeasedMessage
				switch op {
				case "visible":
					require.NoError(t, enqueue(window))
				case "lease", "nack":
					require.NoError(t, enqueue(0))
					if op == "nack" {
						first, err = lease()
						require.NoError(t, err)
						require.Len(t, first, 1)
					}
				}

				// Hold the only connection for longer than the requested window.
				conn, err := db.Conn(ctx)
				require.NoError(t, err)
				done := make(chan error, 1)
				var got []statestore.LeasedMessage
				go func() {
					switch op {
					case "enqueue":
						done <- enqueue(window)
					case "nack":
						done <- q.Nack(ctx, first[0].Receipt, window)
					default:
						var leaseErr error
						got, leaseErr = lease()
						done <- leaseErr
					}
				}()
				synctest.Wait()
				require.Positive(t, db.Stats().WaitCount)
				time.Sleep(2 * window)
				require.NoError(t, conn.Close())
				require.NoError(t, <-done)
				if op == "lease" || op == "visible" {
					require.Len(t, got, 1)
				}
				time.Sleep(window - time.Nanosecond)
				before, err := lease()
				require.NoError(t, err)
				require.Empty(t, before, "connection wait must not consume the visibility window")
				time.Sleep(time.Nanosecond)
				after, err := lease()
				require.NoError(t, err)
				require.Len(t, after, 1)
			})
		})
	}
}
