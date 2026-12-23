// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/fission/fission/pkg/statestore"
)

// Queue lifecycle states (the state column of state_queue).
const (
	stQueued = "queued"
	stLeased = "leased"
	stAcked  = "acked"
	stDead   = "dead"
)

type queueStore struct{ s *Store }

// newMessageID returns a globally-unique message id (durable across restarts, so
// no per-process counter can collide).
func newMessageID(queue string) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return queue + "/" + hex.EncodeToString(b[:])
}

// reap dead-letters leases whose budget is spent (exhausted purely by expiry —
// SQS maxReceiveCount) and requeues the rest. It runs on e, which is the pool
// (from DeadLetters) or the lease transaction (from Lease); the two updates are
// disjoint on attempts.
func (q *queueStore) reap(ctx context.Context, e execer, queue string, now int64) error {
	if _, err := q.s.execOn(ctx, e,
		`UPDATE state_queue SET state = ?, reason = ?, died_at = ?, dedup_key = NULL
		 WHERE queue = ? AND state = ? AND expiry <= ? AND attempts >= ?`,
		stDead, statestore.ReasonLeaseExpired, now, queue, stLeased, now, q.s.maxAttempts,
	); err != nil {
		return err
	}
	_, err := q.s.execOn(ctx, e,
		`UPDATE state_queue SET state = ?, visible_at = ?
		 WHERE queue = ? AND state = ? AND expiry <= ? AND attempts < ?`,
		stQueued, now, queue, stLeased, now, q.s.maxAttempts,
	)
	return err
}

// Enqueue implements statestore.Queue, collapsing a not-yet-settled DedupKey.
func (q *queueStore) Enqueue(ctx context.Context, queue string, msg statestore.Message, o statestore.EnqueueOptions) (string, error) {
	if o.DedupKey == "" {
		if o.Delay <= 0 {
			return q.insertMessage(ctx, q.s.db, queue, msg, o)
		}
		// Start the delay after acquiring a connection, as keyed enqueues do.
		conn, err := q.s.db.Conn(ctx)
		if err != nil {
			return "", err
		}
		defer conn.Close()
		return q.insertMessage(ctx, conn, queue, msg, o)
	}

	// SQLite serializes transactions on the store's single connection.
	// PostgreSQL needs a lock even when no row exists. Read committed gives
	// the lookup a fresh snapshot after the previous writer releases it.
	var id string
	err := q.s.inTx(ctx, func(tx *sql.Tx) error {
		if q.s.dialect.Name == "postgres" {
			// Hash collisions only serialize unrelated writers. The lookup
			// compares the full queue and key before returning an existing ID.
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`, queue, o.DedupKey); err != nil {
				return err
			}
		}
		err := tx.QueryRowContext(ctx, q.s.rebind(
			`SELECT id FROM state_queue WHERE queue = ? AND dedup_key = ? AND state IN (?, ?) LIMIT 1`),
			queue, o.DedupKey, stQueued, stLeased,
		).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			id, err = q.insertMessage(ctx, tx, queue, msg, o)
		}
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

func (q *queueStore) insertMessage(ctx context.Context, e execer, queue string, msg statestore.Message, o statestore.EnqueueOptions) (string, error) {
	now := nowNanos()
	id := newMessageID(queue)
	dedup := sql.NullString{String: o.DedupKey, Valid: o.DedupKey != ""}
	_, err := q.s.execOn(ctx, e,
		`INSERT INTO state_queue (id, queue, body, state, visible_at, attempts, epoch, dedup_key, enqueued_at)
		 VALUES (?, ?, ?, ?, ?, 0, 0, ?, ?)`,
		id, queue, msg.Body, stQueued, now+o.Delay.Nanoseconds(), dedup, now,
	)
	if err != nil {
		return "", err
	}
	return id, nil
}

// Lease implements statestore.Queue: reap expirations, then lease up to n visible
// messages, bumping each lease's epoch.
func (q *queueStore) Lease(ctx context.Context, queue string, n int, leaseFor time.Duration) ([]statestore.LeasedMessage, error) {
	var out []statestore.LeasedMessage
	err := q.s.inTx(ctx, func(tx *sql.Tx) error {
		now := nowNanos()
		if err := q.reap(ctx, tx, queue, now); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, q.s.rebind(
			`SELECT id, body, epoch, attempts FROM state_queue
			 WHERE queue = ? AND state = ? AND visible_at <= ? AND attempts < ?
			 ORDER BY enqueued_at, id LIMIT ?`+q.s.dialect.LockClause),
			queue, stQueued, now, q.s.maxAttempts, n,
		)
		if err != nil {
			return err
		}
		type cand struct {
			id       string
			body     []byte
			epoch    int64
			attempts int
		}
		var cands []cand
		for rows.Next() {
			var c cand
			if err := rows.Scan(&c.id, &c.body, &c.epoch, &c.attempts); err != nil {
				_ = rows.Close()
				return err
			}
			cands = append(cands, c)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()

		// Pool waits, reaping and reading the batch must not consume the lease.
		expiry := nowNanos() + leaseFor.Nanoseconds()
		leaseSQL := q.s.rebind(`UPDATE state_queue SET state = ?, epoch = ?, attempts = ?, expiry = ? WHERE id = ?`)
		for _, c := range cands {
			newEpoch := c.epoch + 1
			newAttempts := c.attempts + 1
			if _, err := tx.ExecContext(ctx, leaseSQL,
				stLeased, newEpoch, newAttempts, expiry, c.id,
			); err != nil {
				return err
			}
			out = append(out, statestore.LeasedMessage{
				ID:       c.id,
				Receipt:  statestore.EncodeReceipt(c.id, newEpoch),
				Body:     c.body,
				Attempts: newAttempts,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Ack implements statestore.Queue.
func (q *queueStore) Ack(ctx context.Context, receipt string) error {
	id, epoch, ok := statestore.DecodeReceipt(receipt)
	if !ok {
		return statestore.ErrInvalidReceipt
	}
	res, err := q.s.exec(ctx,
		`UPDATE state_queue SET state = ?, dedup_key = NULL WHERE id = ? AND state = ? AND epoch = ?`,
		stAcked, id, stLeased, epoch,
	)
	return settleResult(res, err)
}

// Nack implements statestore.Queue: requeue after retryAfter, or dead-letter once
// the attempt budget is spent (invariant Q3).
func (q *queueStore) Nack(ctx context.Context, receipt string, retryAfter time.Duration) error {
	id, epoch, ok := statestore.DecodeReceipt(receipt)
	if !ok {
		return statestore.ErrInvalidReceipt
	}
	return q.s.inTx(ctx, func(tx *sql.Tx) error {
		// Wait for the current delivery before starting the retry delay.
		// SQLite already serializes transactions on its single connection.
		query := `SELECT attempts FROM state_queue WHERE id = ? AND state = ? AND epoch = ?`
		if q.s.dialect.Name == "postgres" {
			query += " FOR UPDATE"
		}
		var attempts int
		err := tx.QueryRowContext(ctx, q.s.rebind(query), id, stLeased, epoch).Scan(&attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return statestore.ErrInvalidReceipt
		}
		if err != nil {
			return err
		}
		if attempts >= q.s.maxAttempts {
			return settleResult(q.s.execOn(ctx, tx,
				`UPDATE state_queue SET state = ?, reason = ?, died_at = ?, dedup_key = NULL
				 WHERE id = ? AND state = ? AND epoch = ?`,
				stDead, statestore.ReasonRetriesExhausted, nowNanos(), id, stLeased, epoch))
		}
		return settleResult(q.s.execOn(ctx, tx,
			`UPDATE state_queue SET state = ?, visible_at = ?
			 WHERE id = ? AND state = ? AND epoch = ?`,
			stQueued, nowNanos()+retryAfter.Nanoseconds(), id, stLeased, epoch))
	})
}

// Kill implements statestore.Queue: dead-letter the current delivery immediately.
func (q *queueStore) Kill(ctx context.Context, receipt string, reason string) error {
	id, epoch, ok := statestore.DecodeReceipt(receipt)
	if !ok {
		return statestore.ErrInvalidReceipt
	}
	res, err := q.s.exec(ctx,
		`UPDATE state_queue SET state = ?, reason = ?, died_at = ?, dedup_key = NULL
		 WHERE id = ? AND state = ? AND epoch = ?`,
		stDead, reason, nowNanos(), id, stLeased, epoch,
	)
	return settleResult(res, err)
}

// settleResult maps an UPDATE result to a settle error: no rows changed means the
// receipt was stale, wrong-epoch, or already settled.
func settleResult(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return statestore.ErrInvalidReceipt
	}
	return nil
}

// DeadLetters implements statestore.Queue.
func (q *queueStore) DeadLetters(ctx context.Context, queue string, page statestore.Page) ([]statestore.DeadMessage, error) {
	if err := q.reap(ctx, q.s.db, queue, nowNanos()); err != nil {
		return nil, err
	}
	col := q.s.dialect.Collate
	query := `SELECT id, body, reason, attempts, enqueued_at, died_at FROM state_queue
		 WHERE queue = ? AND state = ? AND id > ?` + col
	args := []any{queue, stDead, page.Token}
	if page.DeadLetterID != "" {
		query += ` AND id = ?`
		args = append(args, page.DeadLetterID)
	}
	query += ` ORDER BY id` + col
	if page.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, page.Limit)
	}
	rows, err := q.s.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []statestore.DeadMessage
	for rows.Next() {
		var (
			dm         statestore.DeadMessage
			reason     sql.NullString
			enqueuedAt int64
			diedAt     sql.NullInt64
		)
		if err := rows.Scan(&dm.ID, &dm.Body, &reason, &dm.Attempts, &enqueuedAt, &diedAt); err != nil {
			return nil, err
		}
		dm.Reason = reason.String
		dm.EnqueuedAt = unixNanos(enqueuedAt)
		dm.DiedAt = nullableTime(diedAt)
		out = append(out, dm)
	}
	return out, rows.Err()
}

// Redrive implements statestore.Queue: return dead messages to the queue with
// attempts reset.
func (q *queueStore) Redrive(ctx context.Context, queue string, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := []any{stQueued, nowNanos(), queue, stDead}
	for _, id := range ids {
		args = append(args, id)
	}
	res, err := q.s.exec(ctx,
		`UPDATE state_queue SET state = ?, attempts = 0, visible_at = ?, reason = NULL, died_at = NULL
		 WHERE queue = ? AND state = ? AND id IN (`+placeholders+`)`,
		args...,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Purge implements statestore.Queue: delete every dead-lettered row for queue and
// return the count removed. Deleting only dead rows lowers the live-row total
// (Enqueued) and Dead equally, so conservation drift stays zero (invariant T1).
func (q *queueStore) Purge(ctx context.Context, queue string) (int64, error) {
	res, err := q.s.exec(ctx,
		`DELETE FROM state_queue WHERE queue = ? AND state = ?`,
		queue, stDead,
	)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Stats implements statestore.Queue: a read-only aggregate snapshot of the
// queue's backlog. It does not reap expired leases (see statestore.QueueStats),
// so the counts reflect stored state; the dispatcher's lease loop reaps
// continuously, bounding the staleness. The single aggregate row is produced even
// for an unknown queue (all-zero, oldest NULL).
func (q *queueStore) Stats(ctx context.Context, queue string) (statestore.QueueStats, error) {
	now := nowNanos()
	var (
		visible, leased, dead int64
		oldest                sql.NullInt64
	)
	err := q.s.queryRow(ctx,
		`SELECT
		   COALESCE(SUM(CASE WHEN state = ? AND visible_at <= ? THEN 1 ELSE 0 END), 0),
		   COALESCE(SUM(CASE WHEN state = ? THEN 1 ELSE 0 END), 0),
		   COALESCE(SUM(CASE WHEN state = ? THEN 1 ELSE 0 END), 0),
		   MIN(CASE WHEN state = ? AND visible_at <= ? THEN enqueued_at END)
		 FROM state_queue WHERE queue = ?`,
		stQueued, now, stLeased, stDead, stQueued, now, queue,
	).Scan(&visible, &leased, &dead, &oldest)
	if err != nil {
		return statestore.QueueStats{}, err
	}
	st := statestore.QueueStats{Visible: visible, Leased: leased, Dead: dead}
	if oldest.Valid {
		if age := now - oldest.Int64; age > 0 {
			st.OldestVisibleAge = time.Duration(age)
		}
	}
	return st, nil
}

// compile-time guard: the Store (the Capabilities value) is the conservation
// reporter NewScoped registers, so the drift gauge actually observes it.
var _ statestore.ConservationReporter = (*Store)(nil)

// ConservationStats implements statestore.ConservationReporter (invariant T1). On
// a read failure it records a scrape error and returns a zero value: because
// Drift() would then read 0 (the healthy value), the separate scrape-error
// counter is what tells operators the gauge is stale rather than clean.
func (s *Store) ConservationStats(ctx context.Context) statestore.ConservationStats {
	var st statestore.ConservationStats
	rows, err := s.db.QueryContext(ctx, `SELECT state, COUNT(*) FROM state_queue GROUP BY state`)
	if err != nil {
		statestore.RecordConservationScrapeError(ctx)
		return st
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			state string
			count int64
		)
		if err := rows.Scan(&state, &count); err != nil {
			statestore.RecordConservationScrapeError(ctx)
			return statestore.ConservationStats{}
		}
		st.Enqueued += count
		switch state {
		case stQueued:
			st.Queued += count
		case stLeased:
			st.Leased += count
		case stAcked:
			st.Acked += count
		case stDead:
			st.Dead += count
		}
	}
	if err := rows.Err(); err != nil {
		statestore.RecordConservationScrapeError(ctx)
		return statestore.ConservationStats{}
	}
	return st
}
