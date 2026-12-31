// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/throttler"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

func newIdentityResolver() *executorResolver {
	logger := loggerfactory.GetLogger()
	return &executorResolver{
		logger:    logger,
		fmap:      makeFunctionServiceMap(logger, 0),
		throttler: throttler.MakeThrottler(time.Minute),
	}
}

func TestAddressOwnerReplacement(t *testing.T) {
	t.Parallel()
	r := newIdentityResolver()
	exec := &stubExecutor{addr: "old:8888"}
	r.executor = exec
	old := newdeployFn("fn")
	old.Generation = 1
	next := old.DeepCopy()
	next.UID = "replacement"
	_, err := r.Resolve(t.Context(), old, "")
	require.NoError(t, err)
	exec.addr = "new:8888"
	entry, err := r.Resolve(t.Context(), next, "")
	require.NoError(t, err)
	require.NotNil(t, entry.SvcURL)
	assert.Equal(t, exec.addr, entry.SvcURL.Host)
	assert.False(t, entry.FromCache)

	// A late error from an old request must leave the replacement cached.
	r.Invalidate(old, nil, InvalidateHard)
	again, err := r.Resolve(t.Context(), next, "")
	require.NoError(t, err)
	assert.True(t, again.FromCache)
}

func TestAddressOwnerRefresh(t *testing.T) {
	t.Parallel()
	stale := newdeployFn("fn")
	stale.Generation = 1
	fresh := stale.DeepCopy()
	fresh.Generation++
	r := newIdentityResolver()
	r.reader = fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(fresh).Build()
	exec := &recordingExecutor{}
	r.executor = exec
	entry, err := r.Resolve(t.Context(), stale, "")
	require.NoError(t, err)
	require.NotNil(t, exec.gotFn)
	require.Equal(t, fresh.Generation, exec.gotFn.Generation)
	got, err := r.fromCache(fresh)
	require.NoError(t, err)
	assert.Equal(t, entry.SvcURL, got)
	got, err = r.fromCache(stale)
	require.NoError(t, err)
	assert.Nil(t, got)
}

type blockedLiveExecutor struct {
	stubExecutor
	release chan struct{}
}

func (e *blockedLiveExecutor) GetServiceForFunction(_ context.Context, fn *fv1.Function) (string, error) {
	if fn.Labels[fv1.FUNCTION_VERSION] != "" {
		return "pinned:8888", nil
	}
	<-e.release
	return "live:8888", nil
}

func TestAddressOwnerPinnedFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newIdentityResolver()
		exec := &blockedLiveExecutor{release: make(chan struct{})}
		r.executor = exec
		live := newdeployFn("fn")
		live.Generation = 1
		pin := live.DeepCopy()
		pin.Labels = map[string]string{fv1.FUNCTION_VERSION: "v1"}
		var first, second ResolvedEntry
		var firstErr, secondErr error
		go func() { first, firstErr = r.Resolve(t.Context(), live, "") }()
		synctest.Wait()
		go func() { second, secondErr = r.Resolve(t.Context(), pin, "") }()
		synctest.Wait()
		close(exec.release)
		synctest.Wait()
		require.NoError(t, firstErr)
		require.NoError(t, secondErr)
		require.NotNil(t, first.SvcURL)
		require.NotNil(t, second.SvcURL)
		assert.Equal(t, "live:8888", first.SvcURL.Host)
		assert.Equal(t, "pinned:8888", second.SvcURL.Host)
	})
}

func TestAddressOwnerSwitchToPool(t *testing.T) {
	t.Parallel()
	stale := newdeployFn("fn")
	fresh := poolFn("fn")
	fresh.Generation = stale.Generation + 1
	r := newIdentityResolver()
	r.reader = fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(fresh).Build()
	exec := &stubExecutor{addr: "pool:8888"}
	r.executor = exec
	_, err := r.Resolve(t.Context(), stale, "")
	require.ErrorContains(t, err, "switched to poolmgr")
	assert.Zero(t, exec.calls)
	assert.Empty(t, r.fmap.cache.Copy())
}

// TestAddressFollowerResolvesAfterLeaderFailure verifies that a coalesced
// follower whose leader failed (leaving the address cache empty) resolves the
// address directly instead of returning a nil URL with no error. A nil URL used
// to send the transport into a multi-second backoff loop ending in HTTP 500
// (#3183).
func TestAddressFollowerResolvesAfterLeaderFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newIdentityResolver()
		exec := &failingLeaderExecutor{
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		r.executor = exec
		fn := newdeployFn("fn")
		fn.Generation = 1

		var leaderEntry ResolvedEntry
		var leaderErr error
		go func() { leaderEntry, leaderErr = r.Resolve(t.Context(), fn, "") }()
		<-exec.entered
		synctest.Wait()

		var followerEntry ResolvedEntry
		var followerErr error
		go func() { followerEntry, followerErr = r.Resolve(t.Context(), fn, "") }()
		synctest.Wait()
		close(exec.release)
		synctest.Wait()

		require.Error(t, leaderErr)
		assert.Nil(t, leaderEntry.SvcURL)
		require.NoError(t, followerErr)
		require.NotNil(t, followerEntry.SvcURL)
		assert.Equal(t, "live:8888", followerEntry.SvcURL.Host)
		assert.False(t, followerEntry.FromCache)

		cached, err := r.fromCache(fn)
		require.NoError(t, err)
		require.NotNil(t, cached)
		assert.Equal(t, "live:8888", cached.Host)
	})
}

type failingLeaderExecutor struct {
	stubExecutor
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (e *failingLeaderExecutor) GetServiceForFunction(_ context.Context, _ *fv1.Function) (string, error) {
	first := false
	e.once.Do(func() { first = true; close(e.entered) })
	if first {
		<-e.release
		return "", errors.New("executor unavailable")
	}
	return "live:8888", nil
}

func TestResolveRejectsEmptyExecutorAddress(t *testing.T) {
	t.Parallel()
	r := newIdentityResolver()
	r.executor = &stubExecutor{addr: ""}
	fn := newdeployFn("fn")
	fn.Generation = 1
	_, err := r.Resolve(t.Context(), fn, "")
	require.Error(t, err)
}
