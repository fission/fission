// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
)

func TestQ1Cancelable(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"caller canceled", "pod timeout", "shutdown"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				q := newReadyPodQueue("")
				defer q.ShutDown()
				gp := &GenericPool{logger: logr.Discard(), readyPodQueue: q, podReadyTimeout: time.Minute}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := make(chan error, 1)
				go func() {
					_, _, err := gp.snapshot().choosePod(ctx, nil)
					result <- err
				}()
				synctest.Wait()
				require.Empty(t, result)
				switch scenario {
				case "caller canceled":
					cancel()
				case "pod timeout":
					synctest.Sleep(time.Minute)
				case "shutdown":
					q.ShutDown()
				}
				synctest.Wait()
				require.Len(t, result, 1, "an empty queue must release the caller without waiting for a pod")
				err := <-result
				switch scenario {
				case "caller canceled":
					require.ErrorIs(t, err, context.Canceled)
				case "pod timeout":
					require.ErrorIs(t, err, context.DeadlineExceeded)
				case "shutdown":
					require.ErrorContains(t, err, "not running")
				}
			})
		})
	}
}

func TestQ2Reachable(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newReadyPodQueue("")
		defer q.ShutDown()
		q.AddAfter("a", 0)
		q.AddAfter("a", 0)
		q.AddAfter("b", 0)
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		for range 20 {
			_, err := q.get(canceled)
			require.ErrorIs(t, err, context.Canceled)
		}

		ctx, stop := context.WithTimeout(t.Context(), time.Minute)
		defer stop()
		a, err := q.get(ctx)
		require.NoError(t, err)
		require.Equal(t, "a", a)
		q.AddAfter(a, 0) // Dirty while processing. Done must publish it again.
		b, err := q.get(ctx)
		require.NoError(t, err)
		require.Equal(t, "b", b)
		q.Done(b)
		q.Done(a)

		again, err := q.get(ctx)
		require.NoError(t, err)
		require.Equal(t, a, again)
		q.Done(again)
		q.AddAfter("later", time.Second)
		start := time.Now()
		later, err := q.get(ctx)
		require.NoError(t, err)
		require.Equal(t, "later", later)
		require.Equal(t, time.Second, time.Since(start))
		q.Done(later)
	})
}

func TestQ3Exclusive(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newReadyPodQueue("")
		defer q.ShutDown()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		results := make(chan string, 8)
		for range cap(results) {
			go func() {
				key, err := q.get(ctx)
				if err == nil {
					results <- key
					q.Done(key)
				}
			}()
		}
		synctest.Wait()
		q.AddAfter("first", 0)
		q.AddAfter("second", 0)
		synctest.Wait()
		cancel()
		synctest.Wait()
		require.Len(t, results, 2)
		require.ElementsMatch(t, []string{"first", "second"}, []string{<-results, <-results})
	})
}
