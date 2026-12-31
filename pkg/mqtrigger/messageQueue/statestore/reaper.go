// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package statestore

import (
	"context"
	"sync"
	"time"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/mqtrigger/mqpub"
)

// Retention tuning (RFC-0027). The reaper trims each subscribed stream to the
// minimum committed cursor (E3: no live subscriber loses an unconsumed event),
// with two backstops that deliberately override a stalled subscriber's floor —
// documented, bounded loss, identical in kind to a broker's retention evicting
// a lagging consumer group:
const (
	// reaperInterval paces retention ticks.
	reaperInterval = time.Minute
	// Release confirmed progress between full scans. The publisher counts
	// retained events, including deliveries waiting for the next trim.
	progressInterval = 5 * time.Second
	// maxStreamAge is the age backstop: events older than this are trimmed even
	// if a stalled subscriber has not consumed them.
	maxStreamAge = 7 * 24 * time.Hour
	// maxStreamEvents is the size backstop: a stream's retained backlog never
	// exceeds this many events.
	maxStreamEvents = 100_000
	// ageScanPages bounds the age-backstop scan per stream per tick, so one huge
	// backlog cannot monopolize a tick (the scan resumes next tick).
	ageScanPages = 10
	ageScanBatch = 32
	// reaperTickTimeout deadlines one tick's store calls: the embedded client
	// driver has its own HTTP timeout, but the external Postgres driver would
	// otherwise inherit no deadline — one hung connection would wedge the single
	// reaper goroutine forever and silently stall retention.
	reaperTickTimeout = 30 * time.Second
)

// subscriptionSet tracks the provider's live subscriptions for the reaper.
type subscriptionSet struct {
	mu   sync.Mutex
	subs map[*subscription]struct{}
}

func newSubscriptionSet() *subscriptionSet {
	return &subscriptionSet{subs: map[*subscription]struct{}{}}
}

func (ss *subscriptionSet) add(s *subscription) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.subs[s] = struct{}{}
}

func (ss *subscriptionSet) remove(s *subscription) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	delete(ss.subs, s)
}

// noMinCursor marks a stream whose loss-free floor is unknown this tick; the
// min-cursor trim candidate is skipped (any floor >= 0 exceeds it) and only the
// documented-loss backstops apply.
const noMinCursor = int64(-1)

// byStream snapshots the minimum committed cursor per subscribed stream (one
// stream can have several triggers). A subscription that has not yet
// established its cursor (started == false — e.g. stuck retrying a KV read
// after a failover) has an unknown durable floor that may lie BELOW every
// started sibling's cursor, so its stream gets noMinCursor: trimming to the
// started-only minimum there would delete events the latecomer has not
// consumed and mislabel the loss "mincursor" (invariant E3).
func (ss *subscriptionSet) byStream(registered []fv1.MessageQueueTrigger, selected map[string]bool) map[string]int64 {
	ss.mu.Lock()
	min := map[string]int64{}
	active := make(map[string]bool, len(ss.subs))
	for s := range ss.subs {
		if selected != nil && !selected[s.stream] {
			continue
		}
		if len(registered) != 0 {
			active[cursorKey(s.trigger)] = true
		}
		if !s.started.Load() {
			min[s.stream] = noMinCursor
			continue
		}
		c := s.committed.Load()
		if cur, ok := min[s.stream]; !ok || (cur != noMinCursor && c < cur) {
			min[s.stream] = c
		}
	}
	ss.mu.Unlock()
	// A cached trigger can still be queued for reconciliation. A same-name
	// predecessor on this topic cannot vouch for its replacement's cursor.
	for i := range registered {
		tr := &registered[i]
		stream := mqpub.StreamForTopic(tr.Namespace, tr.Spec.Topic)
		if _, ok := min[stream]; ok && !active[cursorKey(tr)] {
			min[stream] = noMinCursor
		}
	}
	return min
}

// forStream snapshots the live subscriptions on one stream.
func (ss *subscriptionSet) forStream(stream string) []*subscription {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	var subs []*subscription
	for s := range ss.subs {
		if s.stream == stream {
			subs = append(subs, s)
		}
	}
	return subs
}

// changedStreams coalesces commits per stream. The subsequent snapshot
// includes every sibling, even those that made no progress.
func (ss *subscriptionSet) changedStreams() map[string]bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	changed := make(map[string]bool)
	for sub := range ss.subs {
		if sub.dirty.Swap(false) {
			changed[sub.stream] = true
		}
	}
	return changed
}

// RunRetention runs on the elected leader with the controller's cached
// trigger list. Loss of leadership cancels pending store operations.
func (s *Statestore) RunRetention(ctx context.Context, list func(context.Context) ([]fv1.MessageQueueTrigger, error)) error {
	full := time.NewTicker(reaperInterval)
	progress := time.NewTicker(progressInterval)
	defer full.Stop()
	defer progress.Stop()
	for {
		var selected map[string]bool
		select {
		case <-ctx.Done():
			return nil
		case <-full.C:
		case <-progress.C:
			selected = s.subs.changedStreams()
			if len(selected) == 0 {
				continue
			}
		}
		tickCtx, cancel := context.WithTimeout(ctx, reaperTickTimeout)
		registered, err := list(tickCtx)
		if err != nil {
			s.logger.Error(err, "reaper: listing registered topic subscribers")
		} else {
			s.reapTick(tickCtx, registered, selected)
		}
		cancel()
	}
}

// A nil selection runs the full retention policy. Between full scans only
// release confirmed progress, without running age or size backstops.
func (s *Statestore) reapTick(ctx context.Context, registered []fv1.MessageQueueTrigger, selected map[string]bool) {
	for stream, minCursor := range s.subs.byStream(registered, selected) {
		if ctx.Err() != nil {
			return
		}
		if selected != nil {
			if minCursor > 0 {
				s.trimCommitted(ctx, stream, minCursor)
			}
			continue
		}
		head := s.reapStream(ctx, stream, minCursor)
		if head < 0 {
			continue
		}
		// The tick already paid the Head read — refresh the per-trigger lag
		// gauge (head − committed cursor) from it, the RFC-0027 scaling and
		// alerting signal, with reaperInterval freshness.
		for _, sub := range s.subs.forStream(stream) {
			if sub.started.Load() {
				recordLag(ctx, sub.trigger.Namespace, sub.trigger.Name, max(0, head-sub.committed.Load()))
			}
		}
	}
}

func (s *Statestore) trimCommitted(ctx context.Context, stream string, cursor int64) {
	first, err := s.el.Read(ctx, stream, 0, 1)
	if err != nil {
		s.logger.Error(err, "reaper: reading stream floor", "stream", stream)
		return
	}
	if len(first) != 0 && first[0].Seq <= cursor {
		s.trim(ctx, stream, first[0].Seq-1, cursor, "mincursor")
	}
}

// reapStream trims one stream and returns its head (for the lag gauge), or -1
// when the head could not be read.
func (s *Statestore) reapStream(ctx context.Context, stream string, minCursor int64) int64 {
	// Current floor: the seq just below the first retained event (== head when
	// the stream is fully trimmed or empty).
	head, err := s.el.Head(ctx, stream)
	if err != nil {
		s.logger.Error(err, "reaper: reading stream head", "stream", stream)
		return -1
	}
	first, err := s.el.Read(ctx, stream, 0, 1)
	if err != nil {
		s.logger.Error(err, "reaper: reading stream floor", "stream", stream)
		return head
	}
	floor := head
	if len(first) == 1 {
		floor = first[0].Seq - 1
	}

	// Candidate 1 — min-cursor (loss-free): everything at or below the slowest
	// subscriber's committed cursor is consumed.
	trimTo := minCursor // trim events with Seq <= trimTo
	reason := "mincursor"

	// Candidate 2 — size backstop.
	if sizeTo := head - s.reaperMaxEvents; sizeTo > trimTo {
		trimTo, reason = sizeTo, "size"
	}

	// Candidate 3 — age backstop: bounded forward scan for events older than the
	// cutoff (resumes next tick if the backlog is huge).
	cutoff := time.Now().Add(-s.reaperMaxAge)
	ageTo := floor
	from := floor
scan:
	for range ageScanPages {
		evs, rerr := s.el.Read(ctx, stream, from, ageScanBatch)
		if rerr != nil {
			s.logger.Error(rerr, "reaper: age scan", "stream", stream)
			break
		}
		if len(evs) == 0 {
			break
		}
		for _, ev := range evs {
			if !ev.At.Before(cutoff) {
				break scan
			}
			ageTo = ev.Seq
		}
		from = evs[len(evs)-1].Seq
	}
	if ageTo > trimTo {
		trimTo, reason = ageTo, "age"
	}

	if trimTo <= floor {
		return head // nothing new to trim
	}
	s.trim(ctx, stream, floor, trimTo, reason)
	return head
}

func (s *Statestore) trim(ctx context.Context, stream string, floor, trimTo int64, reason string) {
	if err := s.el.Trim(ctx, stream, trimTo+1); err != nil {
		s.logger.Error(err, "reaper: trimming stream", "stream", stream, "below", trimTo+1)
		return
	}
	recordTrimmed(ctx, reason, trimTo-floor)
	s.logger.V(1).Info("reaper: trimmed topic stream",
		"stream", stream, "events", trimTo-floor, "reason", reason)
}
