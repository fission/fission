// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/ory/dockertest/v3"
	"github.com/ory/dockertest/v3/docker"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/statestore"
	"github.com/fission/fission/pkg/statestore/postgres"
	"github.com/fission/fission/pkg/statestore/sqlstore"
	"github.com/fission/fission/pkg/statestore/statestoretest"
)

// pgDSN returns a Postgres DSN: the STATESTORE_POSTGRES_TEST_DSN env var if set,
// otherwise a throwaway container started via dockertest (Docker required).
func pgDSN(t testing.TB) string {
	t.Helper()
	if dsn := os.Getenv("STATESTORE_POSTGRES_TEST_DSN"); dsn != "" {
		return dsn
	}
	pool, err := dockertest.NewPool("")
	require.NoError(t, err)
	require.NoError(t, pool.Client.Ping())

	resource, err := pool.RunWithOptions(&dockertest.RunOptions{
		Repository: "postgres",
		Tag:        "16-alpine",
		Env: []string{
			"POSTGRES_USER=fission",
			"POSTGRES_PASSWORD=secret",
			"POSTGRES_DB=statestore",
			"listen_addresses = '*'",
		},
	}, func(c *docker.HostConfig) {
		c.AutoRemove = true
		c.RestartPolicy = docker.RestartPolicy{Name: "no"}
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Purge(resource) })

	dsn := fmt.Sprintf("postgres://fission:secret@localhost:%s/statestore?sslmode=disable", resource.GetPort("5432/tcp"))
	pool.MaxWait = 90 * time.Second
	require.NoError(t, pool.Retry(func() error {
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		return db.PingContext(context.Background())
	}))
	return dsn
}

// truncate clears the data tables for a fresh slate between conformance subtests.
func truncate(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	_, err = db.Exec("TRUNCATE state_kv, state_events, state_streams, state_queue")
	require.NoError(t, err)
}

func TestConformance_Postgres(t *testing.T) {
	dsn := pgDSN(t)
	ctx := context.Background()
	factory := func(t *testing.T) statestore.Capabilities {
		caps, err := postgres.New(ctx, dsn)
		require.NoError(t, err)
		truncate(t, dsn) // fresh slate (tables exist after the first migrate)
		t.Cleanup(func() { _ = caps.Close() })
		return caps
	}
	// Postgres does real socket I/O, so it runs the time-independent conformance
	// suite (not the synctest timing suite — that runs against memory/SQLite,
	// which exercise the identical shared sqlstore timing code).
	statestoretest.RunConformance(t, factory)
	statestoretest.RunKVLinearizability(t, factory)
}

// TestPostgres_TimingSmoke verifies TTL and lease expiry against real Postgres
// with short real durations (the synctest timing suite can't run over a socket).
func TestPostgres_TimingSmoke(t *testing.T) {
	dsn := pgDSN(t)
	ctx := context.Background()
	caps, err := postgres.New(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = caps.Close() })
	truncate(t, dsn)

	kv, err := caps.KV()
	require.NoError(t, err)
	sc := statestore.Scope{Namespace: "ns", Owner: "function/smoke", Keyspace: "k"}
	require.NoError(t, kv.Set(ctx, sc, "ttl", []byte("v"), statestore.SetOptions{TTL: 200 * time.Millisecond}))
	_, err = kv.Get(ctx, sc, "ttl")
	require.NoError(t, err)
	time.Sleep(400 * time.Millisecond)
	_, err = kv.Get(ctx, sc, "ttl")
	require.ErrorIs(t, err, statestore.ErrNotFound, "TTL exact on read against real Postgres")

	q, err := caps.Queue()
	require.NoError(t, err)
	_, err = q.Enqueue(ctx, "smoke", statestore.Message{Body: []byte("m")}, statestore.EnqueueOptions{})
	require.NoError(t, err)
	l1, err := q.Lease(ctx, "smoke", 1, 200*time.Millisecond)
	require.NoError(t, err)
	require.Len(t, l1, 1)
	time.Sleep(400 * time.Millisecond) // lease expires
	l2, err := q.Lease(ctx, "smoke", 1, time.Minute)
	require.NoError(t, err)
	require.Len(t, l2, 1)
	require.ErrorIs(t, q.Ack(ctx, l1[0].Receipt), statestore.ErrInvalidReceipt, "stale-epoch settle rejected")
	require.NoError(t, q.Ack(ctx, l2[0].Receipt))
}

// TestPostgres_QueueWait checks the persisted deadline against a lower bound
// sampled while the operation is demonstrably blocked, without sleep margins.
func TestPostgres_QueueWait(t *testing.T) {
	dsn := pgDSN(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	store, err := sqlstore.Open(ctx, db, postgres.TestDialect)
	require.NoError(t, err)
	q, err := store.Queue()
	require.NoError(t, err)
	truncate(t, dsn)
	const window = time.Minute
	for _, op := range []string{"enqueue", "lease", "nack", "nack-row"} {
		t.Run(op, func(t *testing.T) {
			enqueue := func(delay time.Duration) (string, error) {
				return q.Enqueue(ctx, op, statestore.Message{Body: []byte("work")}, statestore.EnqueueOptions{Delay: delay})
			}
			var id, receipt string
			if op != "enqueue" {
				var err error
				id, err = enqueue(0)
				require.NoError(t, err)
			}
			if op == "nack" || op == "nack-row" {
				batch, err := q.Lease(ctx, op, 1, window)
				require.NoError(t, err)
				require.Len(t, batch, 1)
				receipt = batch[0].Receipt
			}

			blocker := db
			if op == "nack-row" {
				// Hold the row on a separate pool so Nack can start its transaction.
				other, err := sql.Open("pgx", dsn)
				require.NoError(t, err)
				defer other.Close()
				blocker = other
			}
			tx, err := blocker.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }() // Release the blocker if an assertion fails.
			if op == "nack-row" {
				_, err = tx.ExecContext(ctx, "SELECT id FROM state_queue WHERE id = $1 FOR UPDATE", id)
				require.NoError(t, err)
			}
			waits := db.Stats().WaitCount
			done := make(chan error, 1)
			go func() {
				var err error
				switch op {
				case "enqueue":
					id, err = enqueue(window)
				case "lease":
					_, err = q.Lease(ctx, op, 1, window)
				default:
					err = q.Nack(ctx, receipt, window)
				}
				done <- err
			}()
			require.Eventually(t, func() bool {
				if op != "nack-row" {
					return db.Stats().WaitCount > waits
				}
				return hasBlockedWriter(ctx, tx)
			}, 5*time.Second, 10*time.Millisecond)
			earliest := time.Now().Add(window).UnixNano()
			require.NoError(t, tx.Rollback())
			require.NoError(t, <-done)
			var deadline int64
			require.NoError(t, db.QueryRowContext(ctx,
				"SELECT CASE WHEN $1 = 'lease' THEN expiry ELSE visible_at END FROM state_queue WHERE id = $2",
				op, id).Scan(&deadline))
			require.GreaterOrEqual(t, deadline, earliest)
		})
	}
}

// TestPostgres_KVWait expires the row on the only connection after the
// operation has entered the pool wait. No wall-clock sleep controls expiry.
func TestPostgres_KVWait(t *testing.T) {
	dsn := pgDSN(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	store, err := sqlstore.Open(ctx, db, postgres.TestDialect)
	require.NoError(t, err)
	kv, err := store.KV()
	require.NoError(t, err)
	truncate(t, dsn)
	sc := statestore.Scope{Namespace: "ns", Owner: "test", Keyspace: "wait"}
	const ttl = time.Minute
	for _, op := range []string{"write", "delete", "list"} {
		t.Run(op, func(t *testing.T) {
			require.NoError(t, kv.Set(ctx, sc, op, []byte("old"), statestore.SetOptions{}))
			conn, err := db.Conn(ctx)
			require.NoError(t, err)
			defer conn.Close()
			waits := db.Stats().WaitCount
			done := make(chan error, 1)
			var page statestore.KeyPage
			go func() {
				var err error
				switch op {
				case "write":
					err = kv.Set(ctx, sc, op, []byte("new"), statestore.SetOptions{TTL: ttl})
				case "delete":
					err = kv.Delete(ctx, sc, op, 1)
				case "list":
					page, err = kv.List(ctx, sc, op, statestore.Page{})
				}
				done <- err
			}()
			require.Eventually(t, func() bool {
				return db.Stats().WaitCount > waits
			}, 5*time.Second, 10*time.Millisecond)
			_, err = conn.ExecContext(ctx, "UPDATE state_kv SET expires_at = $1 WHERE key = $2", time.Now().UnixNano(), op)
			require.NoError(t, err)
			earliest := time.Now().Add(ttl).UnixNano()
			require.NoError(t, conn.Close())
			err = <-done
			switch op {
			case "write":
				require.NoError(t, err)
				var version, expiry int64
				require.NoError(t, db.QueryRowContext(ctx, "SELECT version, expires_at FROM state_kv WHERE key = $1", op).Scan(&version, &expiry))
				require.Equal(t, int64(1), version)
				require.GreaterOrEqual(t, expiry, earliest)
			case "delete":
				require.ErrorIs(t, err, statestore.ErrVersionConflict)
			case "list":
				require.NoError(t, err)
				require.Empty(t, page.Keys)
			}
		})
	}
}

// TestPostgres_KVRowWait commits an expiry while a writer is blocked. The
// waiting operation must evaluate the committed version and its TTL together.
func TestPostgres_KVRowWait(t *testing.T) {
	dsn := pgDSN(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store, err := postgres.New(ctx, dsn)
	require.NoError(t, err)
	defer store.Close()
	kv, err := store.KV()
	require.NoError(t, err)
	counted := kv.(statestore.CountedKV)
	db, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	defer db.Close()
	truncate(t, dsn)
	sc := statestore.Scope{Namespace: "ns", Owner: "test", Keyspace: "row"}
	const ttl = time.Minute
	for _, op := range []string{"update", "delete", "create", "overwrite", "counted", "insert", "rollback", "permanent", "cas-permanent", "create-permanent"} {
		t.Run(op, func(t *testing.T) {
			inserting := op == "insert" || op == "rollback"
			if !inserting {
				require.NoError(t, kv.Set(ctx, sc, op, []byte("old"), statestore.SetOptions{}))
			}
			tx, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			if inserting {
				_, err = tx.ExecContext(ctx, `INSERT INTO state_kv (namespace, owner, keyspace, key, value, version)
					VALUES ($1, $2, $3, $4, $5, 1)`, sc.Namespace, sc.Owner, sc.Keyspace, op, []byte("old"))
			} else {
				_, err = tx.ExecContext(ctx, "SELECT key FROM state_kv WHERE key = $1 FOR UPDATE", op)
			}
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() {
				opts := statestore.SetOptions{TTL: ttl}
				switch op {
				case "permanent":
					opts.TTL = 0
				case "cas-permanent":
					opts = statestore.SetOptions{IfVersion: new(int64(1))}
				case "create-permanent":
					opts = statestore.SetOptions{IfVersion: new(int64)}
				case "delete":
					done <- kv.Delete(ctx, sc, op, 1)
					return
				case "update":
					opts.IfVersion = new(int64(1))
				case "create":
					opts.IfVersion = new(int64)
				case "counted":
					done <- counted.SetCounted(ctx, sc, op, []byte("new"), opts, 10)
					return
				}
				done <- kv.Set(ctx, sc, op, []byte("new"), opts)
			}()
			require.Eventually(t, func() bool {
				return hasBlockedWriter(ctx, tx)
			}, 5*time.Second, 10*time.Millisecond)
			_, err = tx.ExecContext(ctx, "UPDATE state_kv SET expires_at = $1 WHERE key = $2", time.Now().UnixNano(), op)
			require.NoError(t, err)
			earliest := time.Now().Add(ttl).UnixNano()
			if op == "rollback" {
				require.NoError(t, tx.Rollback())
			} else {
				require.NoError(t, tx.Commit())
			}
			err = <-done
			if op == "update" || op == "delete" || op == "cas-permanent" {
				require.ErrorIs(t, err, statestore.ErrVersionConflict)
				return
			}
			require.NoError(t, err)
			if op == "permanent" || op == "create-permanent" {
				v, err := kv.Get(ctx, sc, op)
				require.NoError(t, err)
				require.Equal(t, int64(1), v.Version)
				require.Equal(t, "new", string(v.Data))
				return
			}
			var version, expiry int64
			require.NoError(t, db.QueryRowContext(ctx, "SELECT version, expires_at FROM state_kv WHERE key = $1", op).Scan(&version, &expiry))
			require.Equal(t, int64(1), version)
			require.GreaterOrEqual(t, expiry, earliest)
		})
	}
}

func hasBlockedWriter(ctx context.Context, tx *sql.Tx) bool {
	var waiting bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
					SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid))
				)`).Scan(&waiting)
	return err == nil && waiting
}

func BenchmarkPostgresKVWrite(b *testing.B) {
	dsn := pgDSN(b)
	db, err := sql.Open("pgx", dsn)
	require.NoError(b, err)
	defer db.Close()
	store, err := postgres.New(b.Context(), dsn)
	require.NoError(b, err)
	defer store.Close()
	kv, err := store.KV()
	require.NoError(b, err)
	value := []byte("payload")
	for _, name := range []string{"overwrite", "cas", "ttl", "create"} {
		b.Run(name, func(b *testing.B) {
			sc := statestore.Scope{Namespace: "bench", Owner: "kv", Keyspace: fmt.Sprint(time.Now().UnixNano())}
			ctx := b.Context()
			defer func() {
				_, err := db.ExecContext(ctx, "DELETE FROM state_kv WHERE namespace = $1 AND owner = $2 AND keyspace = $3",
					sc.Namespace, sc.Owner, sc.Keyspace)
				require.NoError(b, err)
			}()
			key := name
			opts := statestore.SetOptions{}
			version := int64(1)
			if name == "ttl" {
				opts.TTL = time.Hour
			}
			require.NoError(b, kv.Set(ctx, sc, key, value, opts))
			if name == "cas" {
				opts.IfVersion = &version
			}
			if name == "create" {
				opts.IfVersion = new(int64)
			}
			b.ReportAllocs()
			for b.Loop() {
				if name == "create" {
					key = strconv.FormatInt(version, 10)
				}
				if err := kv.Set(ctx, sc, key, value, opts); err != nil {
					b.Fatal(err)
				}
				version++
			}
		})
	}
}
