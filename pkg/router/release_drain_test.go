// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	eclient "github.com/fission/fission/pkg/executor/client"
)

type blockedRelease struct {
	nopTapper
	done chan struct{}
}

func (b *blockedRelease) UnTap(context.Context, *fv1.Function, *url.URL) error {
	<-b.done
	return nil
}

func TestListenerReleaseDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ts, _ := newIncrementalTS(t)
		blocked := &blockedRelease{done: make(chan struct{})}
		rrt := newTestRRT(nil, blocked, 1, 1)
		rrt.params.releases = eclient.ReleasesFor(nil)
		ts.tsRoundTripperParams = rrt.params
		rrt.tapURL = mustParseURL(t, "http://pod:8888")
		rrt.settle()
		returned := make(chan error, 1)
		go func() {
			returned <- runListeners(t.Context(), logr.Discard(), Options{Port: 65536, InternalPort: 65536}, ts, func(ctx context.Context) bool { <-ctx.Done(); return false })
		}()
		synctest.Wait()
		assert.Empty(t, returned, "listener group exited before the slot release returned")
		close(blocked.done)
		synctest.Wait()
		require.ErrorContains(t, <-returned, "listener :65536")
	})
}

func TestRouterManagerDrainBudget(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"75s", 80 * time.Second},
		{"5s", 30 * time.Second},
		{"", 35 * time.Second},
		{"invalid", 35 * time.Second},
		{"2562047h47m16.854775807s", time.Duration(1<<63 - 1)},
	} {
		t.Setenv("GRACEFUL_SHUTDOWN_TIMEOUT", tc.value)
		assert.Equal(t, tc.want, routerManagerTimeout())
	}
}

func TestListenerReleaseDrainDeadline(t *testing.T) {
	t.Setenv("GRACEFUL_SHUTDOWN_TIMEOUT", "2s")
	synctest.Test(t, func(t *testing.T) {
		ts, _ := newIncrementalTS(t)
		group := eclient.ReleasesFor(nil)
		ts.tsRoundTripperParams = &tsRoundTripperParams{releases: group}
		blocked := make(chan struct{})
		defer close(blocked)
		group.Go(func() { <-blocked })
		start := time.Now()
		err := runListeners(t.Context(), logr.Discard(), Options{Port: 65536, InternalPort: 65536}, ts, func(ctx context.Context) bool { <-ctx.Done(); return false })
		require.ErrorContains(t, err, "listener :65536")
		assert.Equal(t, 2*time.Second, time.Since(start))
	})
}
