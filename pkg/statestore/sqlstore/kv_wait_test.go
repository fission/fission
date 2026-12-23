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

func TestKVConnectionWait(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"ttl", "overwrite", "create", "update", "delete", "list"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				db := openSQLite(t, ":memory:")
				defer db.Close()
				s, err := Open(ctx, db, sqliteDialect)
				require.NoError(t, err)
				kv, err := s.KV()
				require.NoError(t, err)
				sc := statestore.Scope{Namespace: "ns", Owner: "fn", Keyspace: "space"}
				const ttl = time.Minute
				if op != "ttl" {
					require.NoError(t, kv.Set(ctx, sc, "a", []byte("old"), statestore.SetOptions{TTL: ttl}))
				}
				if op == "list" {
					require.NoError(t, kv.Set(ctx, sc, "b", []byte("live"), statestore.SetOptions{}))
				}

				// Let the old key expire exactly when the only connection becomes available.
				conn, err := db.Conn(ctx)
				require.NoError(t, err)
				waits := db.Stats().WaitCount
				var page statestore.KeyPage
				done := make(chan error, 1)
				go func() {
					var err error
					switch op {
					case "list":
						page, err = kv.List(ctx, sc, "", statestore.Page{Limit: 1})
					case "delete":
						err = kv.Delete(ctx, sc, "a", 1)
					default:
						opts := statestore.SetOptions{}
						switch op {
						case "ttl":
							opts.TTL = ttl
						case "create":
							opts.IfVersion = new(int64)
						case "update":
							opts.IfVersion = new(int64(1))
						}
						err = kv.Set(ctx, sc, "a", []byte("new"), opts)
					}
					done <- err
				}()
				synctest.Wait()
				require.Greater(t, db.Stats().WaitCount, waits)
				time.Sleep(ttl)
				require.NoError(t, conn.Close())
				err = <-done
				switch op {
				case "update", "delete":
					require.ErrorIs(t, err, statestore.ErrVersionConflict)
					_, err = kv.Get(ctx, sc, "a")
					require.ErrorIs(t, err, statestore.ErrNotFound)
				case "list":
					require.NoError(t, err)
					require.Equal(t, statestore.KeyPage{Keys: []string{"b"}}, page)
				default:
					require.NoError(t, err)
					time.Sleep(ttl - time.Nanosecond)
					v, err := kv.Get(ctx, sc, "a")
					require.NoError(t, err)
					require.Equal(t, int64(1), v.Version)
					require.Equal(t, "new", string(v.Data))
					if op == "ttl" {
						time.Sleep(time.Nanosecond)
						_, err = kv.Get(ctx, sc, "a")
						require.ErrorIs(t, err, statestore.ErrNotFound)
					}
				}
			})
		})
	}
}
