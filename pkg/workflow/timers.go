// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"context"
	"encoding/json/v2"
	"time"

	"k8s.io/apimachinery/pkg/types"
)

const (
	// timerQueue holds Queue-backed backoff delays (and phase-4 Wait
	// states): durable, so a pod death never loses a pending retry.
	timerQueue = "wf-timers"

	timerBatch        = 16
	timerLease        = 30 * time.Second
	timerPollInterval = time.Second
	timerRetryOnErr   = 5 * time.Second
)

// timerMsg is one armed delay.
type timerMsg struct {
	ArmedAt   int64  `json:"armedAt,omitempty"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
	Branch    string `json:"branch,omitempty"`
	Region    string `json:"region,omitempty"`
	State     string `json:"state"`
	Attempt   int32  `json:"attempt"`
}

// TimerLoop turns fired wf-timers messages into CAS-appended TimerFired
// events. Idempotent by the same guard the invoker uses: a duplicate
// delivery or a raced terminal just Acks. Safe to run on multiple replicas
// (leases serialize deliveries).
func (e *Engine) TimerLoop(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if n := e.timerPollOnce(ctx); n == 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(timerPollInterval):
			}
		}
	}
}

func (e *Engine) timerPollOnce(ctx context.Context) int {
	msgs, err := e.q.Lease(ctx, timerQueue, timerBatch, timerLease)
	if err != nil {
		e.logger.Error(err, "leasing timers")
		return 0
	}
	for _, msg := range msgs {
		var tm timerMsg
		// Queue-durable bytes, possibly enqueued by a previous release:
		// decode with the same leniency as every other durable decode.
		// timerMsg carries no user bytes today, but a future field must not
		// silently tighten the contract.
		if err := json.Unmarshal(msg.Body, &tm, docDecOpts); err != nil {
			// Undecodable = never processable: settle it away.
			e.logger.Error(err, "dropping undecodable timer message", "id", msg.ID)
			if killErr := e.q.Kill(ctx, msg.Receipt, "undecodable timer message"); killErr != nil {
				e.logger.Error(killErr, "killing undecodable timer message (it will re-lease)", "id", msg.ID)
			}
			continue
		}

		// Use the fold that armed this timer. Reading a fresh head here
		// would skip a terminal event or a delivery whose Ack was lost.
		ev := Event{Type: EvTimerFired, State: tm.State, Branch: tm.Branch, Region: tm.Region, Attempt: tm.Attempt}
		stream := streamNameForUID(tm.UID)
		_, err := appendGuarded(ctx, e.el, stream, tm.ArmedAt, ev, func(raced Event) bool {
			switch raced.Type {
			case EvTimerFired:
				// A legacy delivery without ArmedAt cannot prove which
				// visit it belongs to. A matching earlier fire wins. The
				// current visit can re-arm with a sequence on resync.
				return raced.Region == tm.Region && raced.Branch == tm.Branch && raced.State == tm.State && raced.Attempt == tm.Attempt
			case EvBranchesJoined:
				// The region closed; a late branch timer is moot (the fold
				// would ignore it anyway, but not appending is cleaner).
				// A join before an unsequenced timer may be unrelated.
				return tm.ArmedAt != 0 && tm.Branch != ""
			default:
				return isTerminalEvent(raced.Type)
			}
		})
		if err != nil {
			e.logger.Error(err, "appending TimerFired; will retry", "run", tm.Name, "state", tm.State, "attempt", tm.Attempt)
			if nackErr := e.q.Nack(ctx, msg.Receipt, timerRetryOnErr); nackErr != nil {
				e.logger.V(1).Info("timer nack raced a newer lease (expected)", "id", msg.ID, "error", nackErr)
			}
			continue
		}
		if err := e.q.Ack(ctx, msg.Receipt); err != nil {
			e.logger.V(1).Info("timer ack raced a newer lease (expected)", "id", msg.ID, "error", err)
		}
		e.wake(types.NamespacedName{Namespace: tm.Namespace, Name: tm.Name})
	}
	return len(msgs)
}
