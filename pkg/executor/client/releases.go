// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"sync"
)

// ReleaseGroup tracks background returns of executor slots. The router
// joins them after both listeners have stopped serving requests.
type ReleaseGroup struct {
	mu     sync.Mutex
	active int
	idle   chan struct{}
}

// ReleasesFor shares the executor client's pending confirmation cleanups
// with the router's normal releases. Alternate clients get a local group.
func ReleasesFor(executor ClientInterface) *ReleaseGroup {
	if c, ok := executor.(*client); ok && c != nil {
		return &c.releases
	}
	return &ReleaseGroup{}
}

// Go registers the release before returning control to the handler.
func (g *ReleaseGroup) Go(release func()) {
	if g == nil {
		go release()
		return
	}
	g.mu.Lock()
	g.active++
	g.mu.Unlock()
	go func() {
		defer g.done()
		release()
	}()
}

func (g *ReleaseGroup) done() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
	if g.active == 0 && g.idle != nil {
		close(g.idle)
		g.idle = nil
	}
}

// Wait waits for outstanding releases or the caller's drain deadline.
// Only allocate a notification channel at shutdown. No waiting goroutine
// survives a timeout, even if an RPC takes longer than the drain.
func (g *ReleaseGroup) Wait(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	if g.active == 0 {
		g.mu.Unlock()
		return nil
	}
	if g.idle == nil {
		g.idle = make(chan struct{})
	}
	idle := g.idle
	g.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
