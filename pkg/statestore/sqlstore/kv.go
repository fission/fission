// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"

	"github.com/fission/fission/pkg/statestore"
)

type kvStore struct{ s *Store }

// Get implements statestore.KVStore.
func (k *kvStore) Get(ctx context.Context, sc statestore.Scope, key string) (statestore.Value, error) {
	var (
		data    []byte
		version int64
		expires sql.NullInt64
	)
	err := k.s.queryRow(ctx,
		`SELECT value, version, expires_at FROM state_kv WHERE namespace = ? AND owner = ? AND keyspace = ? AND key = ?`,
		sc.Namespace, sc.Owner, sc.Keyspace, key,
	).Scan(&data, &version, &expires)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return statestore.Value{}, statestore.ErrNotFound
	case err != nil:
		return statestore.Value{}, err
	case expiredAt(expires, nowNanos()):
		return statestore.Value{}, statestore.ErrNotFound
	}
	return statestore.Value{Data: data, Version: version}, nil
}

// lockKey waits for the committed row before the caller samples the clock.
// A missing row cannot be locked. For a write that can create a key, reserve
// its unique index entry with an expired row inside this transaction. The
// caller replaces it on success and rolls it back on error.
func lockKey(ctx context.Context, tx *sql.Tx, sc statestore.Scope, key string, reserve bool) error {
	args := []any{sc.Namespace, sc.Owner, sc.Keyspace, key}
	for {
		var version int64
		err := tx.QueryRowContext(ctx, `SELECT version FROM state_kv
			WHERE namespace = $1 AND owner = $2 AND keyspace = $3 AND key = $4 FOR UPDATE`, args...).Scan(&version)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !reserve {
			return statestore.ErrVersionConflict
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO state_kv
			(namespace, owner, keyspace, key, value, version, expires_at)
			VALUES ($1, $2, $3, $4, ''::bytea, 0, 0) ON CONFLICT DO NOTHING`, args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 1 {
			return err
		}
		// Another insert won. READ COMMITTED gives the next lookup a new snapshot.
	}
}

// tryPermanentSet avoids a transaction when neither side has an expiry.
// PostgreSQL checks the predicate on the locked row. Zero changed rows
// leaves the key untouched, so the caller can use the full TTL and CAS path.
func (k *kvStore) tryPermanentSet(ctx context.Context, sc statestore.Scope, key string, val []byte, expected *int64) (bool, error) {
	const insert = `INSERT INTO state_kv (namespace, owner, keyspace, key, value, version)
		VALUES ($1, $2, $3, $4, $5, 1) ON CONFLICT (namespace, owner, keyspace, key) `
	var res sql.Result
	var err error
	switch {
	case expected == nil:
		res, err = k.s.db.ExecContext(ctx, insert+`DO UPDATE SET value = excluded.value,
			version = state_kv.version + 1 WHERE state_kv.expires_at IS NULL`,
			sc.Namespace, sc.Owner, sc.Keyspace, key, val)
	case *expected == 0:
		res, err = k.s.db.ExecContext(ctx, insert+"DO NOTHING", sc.Namespace, sc.Owner, sc.Keyspace, key, val)
	default:
		res, err = k.s.db.ExecContext(ctx, `UPDATE state_kv SET value = $5, version = version + 1
			WHERE namespace = $1 AND owner = $2 AND keyspace = $3 AND key = $4
			  AND version = $6 AND expires_at IS NULL`,
			sc.Namespace, sc.Owner, sc.Keyspace, key, val, *expected)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Set keeps the version predicate in the write itself. PostgreSQL also
// locks the target before computing expiry. SQLite serializes on one connection.
func (k *kvStore) Set(ctx context.Context, sc statestore.Scope, key string, val []byte, o statestore.SetOptions) error {
	if k.s.dialect.Name == "postgres" {
		if o.TTL <= 0 {
			if applied, err := k.tryPermanentSet(ctx, sc, key, val, o.IfVersion); err != nil || applied {
				return err
			}
		}
		return k.s.inTx(ctx, func(tx *sql.Tx) error {
			if err := lockKey(ctx, tx, sc, key, o.IfVersion == nil || *o.IfVersion == 0); err != nil {
				return err
			}
			return k.setOn(ctx, tx, sc, key, val, o)
		})
	}
	// Even a write without a TTL must check whether the old key expired
	// while waiting for a connection before deciding its next version.
	conn, err := k.s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return k.setOn(ctx, conn, sc, key, val, o)
}

// setOn is Set against e (a connection or a transaction), so SetCounted can run
// the identical statements inside its quota transaction.
func (k *kvStore) setOn(ctx context.Context, e execer, sc statestore.Scope, key string, val []byte, o statestore.SetOptions) error {
	now := nowNanos()
	var expires sql.NullInt64
	if o.TTL > 0 {
		expires = nullNanos(now+o.TTL.Nanoseconds(), true)
	}

	switch {
	case o.IfVersion == nil:
		// Unconditional upsert. An expired existing row counts as absent, so its
		// version resets to 1 (parity with the memory driver).
		_, err := k.s.execOn(ctx, e,
			`INSERT INTO state_kv (namespace, owner, keyspace, key, value, version, expires_at)
			 VALUES (?, ?, ?, ?, ?, 1, ?)
			 ON CONFLICT (namespace, owner, keyspace, key) DO UPDATE SET
			   value = excluded.value,
			   version = CASE WHEN state_kv.expires_at IS NOT NULL AND state_kv.expires_at <= ?
			                  THEN 1 ELSE state_kv.version + 1 END,
			   expires_at = excluded.expires_at`,
			sc.Namespace, sc.Owner, sc.Keyspace, key, val, expires, now,
		)
		return err

	case *o.IfVersion == 0:
		// Create-only: succeed if the key is absent or expired; conflict if a live
		// row exists.
		res, err := k.s.execOn(ctx, e,
			`INSERT INTO state_kv (namespace, owner, keyspace, key, value, version, expires_at)
			 VALUES (?, ?, ?, ?, ?, 1, ?)
			 ON CONFLICT (namespace, owner, keyspace, key) DO UPDATE SET
			   value = excluded.value, version = 1, expires_at = excluded.expires_at
			 WHERE state_kv.expires_at IS NOT NULL AND state_kv.expires_at <= ?`,
			sc.Namespace, sc.Owner, sc.Keyspace, key, val, expires, now,
		)
		return conflictIfNoRows(res, err)

	default:
		// CAS on *o.IfVersion: match a live row at exactly that version.
		res, err := k.s.execOn(ctx, e,
			`UPDATE state_kv SET value = ?, version = version + 1, expires_at = ?
			 WHERE namespace = ? AND owner = ? AND keyspace = ? AND key = ?
			   AND version = ? AND (expires_at IS NULL OR expires_at > ?)`,
			val, expires, sc.Namespace, sc.Owner, sc.Keyspace, key, *o.IfVersion, now,
		)
		return conflictIfNoRows(res, err)
	}
}

// SetCounted implements statestore.CountedKV. The transaction first takes a
// row lock on the keyspace's state_quota row, serializing every counted writer
// to that keyspace (Postgres: ON CONFLICT DO UPDATE locks the row under READ
// COMMITTED; SQLite's single writer serializes anyway). Under that lock the
// TTL-filtered live-key COUNT and the write are one atomic step (RFC-0023 S3 /
// quota.tla), and expired rows drop out of the count with no drift. Scopes
// enforcing a budget must funnel all writes through SetCounted (scopedKV
// does); the per-key statements in setOn stay atomic regardless.
func (k *kvStore) SetCounted(ctx context.Context, sc statestore.Scope, key string, val []byte, o statestore.SetOptions, maxKeys int64) error {
	if maxKeys <= 0 {
		return k.Set(ctx, sc, key, val, o)
	}
	return k.s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := k.s.execOn(ctx, tx,
			`INSERT INTO state_quota (namespace, owner, keyspace) VALUES (?, ?, ?)
			 ON CONFLICT (namespace, owner, keyspace) DO UPDATE SET keyspace = excluded.keyspace`,
			sc.Namespace, sc.Owner, sc.Keyspace,
		); err != nil {
			return err
		}

		// The quota row already serializes creators in this scope. Lock the
		// existing key as well before checking its version and expiry.
		query := `SELECT version, expires_at FROM state_kv
			WHERE namespace = ? AND owner = ? AND keyspace = ? AND key = ?`
		if k.s.dialect.Name == "postgres" {
			query += " FOR UPDATE"
		}
		var (
			version int64
			expires sql.NullInt64
		)
		err := tx.QueryRowContext(ctx, k.s.rebind(query),
			sc.Namespace, sc.Owner, sc.Keyspace, key,
		).Scan(&version, &expires)
		now := nowNanos()
		exists := false
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			exists = !expiredAt(expires, now)
		}

		// CAS precedence before the budget check (parity with the memory
		// driver): a write that could never apply is a version conflict, not a
		// quota rejection.
		if o.IfVersion != nil {
			curVersion := int64(0)
			if exists {
				curVersion = version
			}
			if curVersion != *o.IfVersion {
				return statestore.ErrVersionConflict
			}
		}

		if !exists {
			var live int64
			if err := tx.QueryRowContext(ctx, k.s.rebind(
				`SELECT COUNT(*) FROM state_kv
				 WHERE namespace = ? AND owner = ? AND keyspace = ? AND key <> ?
				   AND (expires_at IS NULL OR expires_at > ?)`),
				sc.Namespace, sc.Owner, sc.Keyspace, key, now,
			).Scan(&live); err != nil {
				return err
			}
			if live >= maxKeys {
				return statestore.ErrQuotaExceeded
			}
		}

		return k.setOn(ctx, tx, sc, key, val, o)
	})
}

// conflictIfNoRows maps an atomic write that changed no rows to
// ErrVersionConflict (the CAS/create-only check failed on the committed row).
func conflictIfNoRows(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return statestore.ErrVersionConflict
	}
	return nil
}

// Delete implements statestore.KVStore. ifVersion <= 0 deletes unconditionally
// (idempotent for an absent key); a positive ifVersion is an atomic CAS delete
// (a live row at exactly that version), so a concurrent writer cannot slip
// between a version check and the delete.
func (k *kvStore) Delete(ctx context.Context, sc statestore.Scope, key string, ifVersion int64) error {
	if ifVersion > 0 {
		remove := func(e execer) error {
			res, err := k.s.execOn(ctx, e,
				`DELETE FROM state_kv
			 WHERE namespace = ? AND owner = ? AND keyspace = ? AND key = ?
			   AND version = ? AND (expires_at IS NULL OR expires_at > ?)`,
				sc.Namespace, sc.Owner, sc.Keyspace, key, ifVersion, nowNanos(),
			)
			return conflictIfNoRows(res, err)
		}
		if k.s.dialect.Name == "postgres" {
			return k.s.inTx(ctx, func(tx *sql.Tx) error {
				if err := lockKey(ctx, tx, sc, key, false); err != nil {
					return err
				}
				return remove(tx)
			})
		}
		conn, err := k.s.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		return remove(conn)
	}
	_, err := k.s.exec(ctx,
		`DELETE FROM state_kv WHERE namespace = ? AND owner = ? AND keyspace = ? AND key = ?`,
		sc.Namespace, sc.Owner, sc.Keyspace, key,
	)
	return err
}

// List implements statestore.KVStore: lexicographic (byte-exact) keys under
// prefix, paginated by page.Token (the last key returned), excluding expired
// keys. page.Limit <= 0 returns all matching keys (parity with the memory
// driver). The Collate clause makes ordering byte-exact regardless of DB locale.
func (k *kvStore) List(ctx context.Context, sc statestore.Scope, prefix string, page statestore.Page) (statestore.KeyPage, error) {
	col := k.s.dialect.Collate
	query := `SELECT key FROM state_kv
		 WHERE namespace = ? AND owner = ? AND keyspace = ? AND key LIKE ? ESCAPE '\'
		   AND key > ?` + col + ` AND (expires_at IS NULL OR expires_at > ?)
		 ORDER BY key` + col
	conn, err := k.s.db.Conn(ctx)
	if err != nil {
		return statestore.KeyPage{}, err
	}
	defer conn.Close()
	args := []any{sc.Namespace, sc.Owner, sc.Keyspace, escapeLikePrefix(prefix), page.Token, nowNanos()}
	if page.Limit > 0 {
		// Fetch one extra row to detect whether a further page exists.
		query += ` LIMIT ?`
		args = append(args, page.Limit+1)
	}
	rows, err := conn.QueryContext(ctx, k.s.rebind(query), args...)
	if err != nil {
		return statestore.KeyPage{}, err
	}
	defer func() { _ = rows.Close() }()

	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return statestore.KeyPage{}, err
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return statestore.KeyPage{}, err
	}
	// A (limit+1)th row means there is a further page; its key is the cursor.
	if page.Limit > 0 && len(keys) > page.Limit {
		return statestore.KeyPage{Keys: keys[:page.Limit], Next: keys[page.Limit-1]}, nil
	}
	return statestore.KeyPage{Keys: keys}, nil
}

func (k *kvStore) MarkForPurge(ctx context.Context, sc statestore.Scope) (string, error) {
	for {
		now := nowNanos()
		var existing sql.NullString
		err := k.s.queryRow(ctx, `SELECT purge_mark FROM state_kv
			WHERE namespace = ? AND owner = ? AND keyspace = ?
			AND (expires_at IS NULL OR expires_at > ?) ORDER BY key LIMIT 1`,
			sc.Namespace, sc.Owner, sc.Keyspace, now).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if existing.Valid {
			return existing.String, nil
		}

		// Another replica can mark the same keys between SELECT and UPDATE.
		// Test the mark on the target row as well as in the page selection.
		mark := rand.Text()
		result, err := k.s.exec(ctx, `UPDATE state_kv SET purge_mark = ?
			WHERE namespace = ? AND owner = ? AND keyspace = ? AND purge_mark IS NULL AND key IN (
				SELECT key FROM state_kv WHERE namespace = ? AND owner = ? AND keyspace = ?
				AND purge_mark IS NULL AND (expires_at IS NULL OR expires_at > ?) ORDER BY key LIMIT ?)`,
			mark, sc.Namespace, sc.Owner, sc.Keyspace, sc.Namespace, sc.Owner, sc.Keyspace, now, statestore.PurgePageSize)
		if err != nil {
			return "", err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return "", err
		}
		if n > 0 {
			return mark, nil
		}
		// Losing a race for one page does not prove the keyspace is empty.
	}
}

func (k *kvStore) DeleteMarked(ctx context.Context, sc statestore.Scope, mark string) error {
	if mark == "" {
		return statestore.ErrVersionConflict
	}
	_, err := k.s.exec(ctx, `DELETE FROM state_kv WHERE namespace = ? AND owner = ? AND keyspace = ? AND purge_mark = ?`, sc.Namespace, sc.Owner, sc.Keyspace, mark)
	return err
}
