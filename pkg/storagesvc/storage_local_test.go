// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package storagesvc

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLocalObjectStoreRoundTrip exercises the os-based local backend end to
// end: put -> open & compare -> size -> list contains the id -> remove ->
// open returns ErrNotFound. It uses t.TempDir() so no live storage backend is
// required.
func TestLocalObjectStoreRoundTrip(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	store, err := newLocalObjectStore(root, "fission-functions")
	require.NoError(t, err)

	payload := []byte("the quick brown fox jumps over the lazy dog")

	id, err := store.put(t.Context(), "archive-1", bytes.NewReader(payload), int64(len(payload)))
	require.NoError(t, err)
	require.NotEmpty(t, id)

	// the id is the ABSOLUTE path of the stored file, rooted under
	// <root>/<container>.
	assert.True(t, filepath.IsAbs(id), "expected absolute-path id, got %q", id)
	assert.Equal(t, filepath.Join(root, "fission-functions", "archive-1"), id)

	t.Run("open returns stored content", func(t *testing.T) {
		t.Parallel()
		r, err := store.open(t.Context(), id)
		require.NoError(t, err)
		defer r.Close()
		got, err := io.ReadAll(r)
		require.NoError(t, err)
		assert.Equal(t, payload, got)
	})

	t.Run("size matches payload", func(t *testing.T) {
		t.Parallel()
		size, err := store.size(t.Context(), id)
		require.NoError(t, err)
		assert.Equal(t, int64(len(payload)), size)
	})

	t.Run("exists reports true", func(t *testing.T) {
		t.Parallel()
		ok, err := store.exists(t.Context(), id)
		require.NoError(t, err)
		assert.True(t, ok)
	})

	t.Run("list contains the id", func(t *testing.T) {
		t.Parallel()
		infos, err := store.list(t.Context(), "")
		require.NoError(t, err)
		ids := make([]string, 0, len(infos))
		for _, info := range infos {
			ids = append(ids, info.id)
			assert.False(t, info.lastMod.IsZero(), "lastMod should be populated")
		}
		assert.Contains(t, ids, id)
	})
}

// TestLocalObjectStoreRemove verifies remove deletes the object and that a
// subsequent open/size surfaces ErrNotFound, the sentinel the download/info
// handlers translate to HTTP 404.
func TestLocalObjectStoreRemove(t *testing.T) {
	t.Parallel()

	store, err := newLocalObjectStore(t.TempDir(), "fission-functions")
	require.NoError(t, err)

	payload := []byte("ephemeral")
	id, err := store.put(t.Context(), "archive-2", bytes.NewReader(payload), int64(len(payload)))
	require.NoError(t, err)

	require.NoError(t, store.remove(t.Context(), id))

	_, err = store.open(t.Context(), id)
	assert.ErrorIs(t, err, ErrNotFound)

	_, err = store.size(t.Context(), id)
	assert.ErrorIs(t, err, ErrNotFound)

	ok, err := store.exists(t.Context(), id)
	require.NoError(t, err)
	assert.False(t, ok)
}

// TestStorageClientLocalRoundTrip exercises the StorageClient wrapper methods
// the HTTP handlers use (getFileSize, copyFileToStream, exists,
// getItemIDsWithFilter, removeFileByID), seeding an object via the backend
// directly.
func TestStorageClientLocalRoundTrip(t *testing.T) {
	t.Parallel()

	storage := localStorage{
		storageType:   StorageTypeLocal,
		containerName: "fission-functions",
		localPath:     t.TempDir(),
	}
	client, err := MakeStorageClient(logr.Discard(), storage)
	require.NoError(t, err)

	payload := []byte("hello from storagesvc")
	id, err := client.backend.put(t.Context(), "pkg-archive", bytes.NewReader(payload), int64(len(payload)))
	require.NoError(t, err)

	size, err := client.getFileSize(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, int64(len(payload)), size)

	var buf bytes.Buffer
	_, err = client.copyFileToStream(t.Context(), id, &buf)
	require.NoError(t, err)
	assert.Equal(t, payload, buf.Bytes())

	require.NoError(t, client.exists(t.Context(), id))

	ids, err := client.getItemIDsWithFilter(t.Context(), client.filterAllItems)
	require.NoError(t, err)
	assert.Contains(t, ids, id)

	require.NoError(t, client.removeFileByID(t.Context(), id))

	_, err = client.copyFileToStream(t.Context(), id, &buf)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = client.getFileSize(t.Context(), id)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.ErrorIs(t, client.exists(t.Context(), id), ErrNotFound)
}

// TestLocalObjectStoreRejectsPathTraversal verifies that ids escaping the
// container directory (absolute paths outside it, or "../" traversal) are
// rejected as ErrNotFound and never touch files outside the store. The id
// comes from the request (?id=<id>), so this guards the download/info/delete
// handlers against path traversal.
func TestLocalObjectStoreRejectsPathTraversal(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	// A sentinel file living OUTSIDE the container dir; it must remain
	// untouched no matter what id an attacker supplies.
	secret := filepath.Join(root, "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("top secret"), 0o600))

	store, err := newLocalObjectStore(filepath.Join(root, "store"), "fission-functions")
	require.NoError(t, err)

	traversals := []string{
		secret,        // absolute path outside the container
		"/etc/passwd", // absolute path well outside
		"../secret.txt",
		"../../secret.txt", // resolves to the sentinel file
		"subdir/../../secret.txt",
	}
	for _, id := range traversals {
		t.Run(id, func(t *testing.T) {
			_, err := store.open(t.Context(), id)
			assert.ErrorIs(t, err, ErrNotFound)
			_, err = store.size(t.Context(), id)
			assert.ErrorIs(t, err, ErrNotFound)
			assert.ErrorIs(t, store.remove(t.Context(), id), ErrNotFound)
			ok, err := store.exists(t.Context(), id)
			require.NoError(t, err)
			assert.False(t, ok)
		})
	}

	// The sentinel file outside the store must still exist and be intact.
	got, err := os.ReadFile(secret)
	require.NoError(t, err)
	assert.Equal(t, []byte("top secret"), got)
}

func TestListMissingContainer(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	storage := localStorage{storageType: StorageTypeLocal, containerName: "objects", localPath: root}
	client, err := MakeStorageClient(logr.Discard(), storage)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(root, storage.getContainerName())))
	service := &StorageService{logger: logr.Discard(), storageClient: client}
	w := httptest.NewRecorder()
	service.getOrListHandler(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/archive", nil))
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotEmpty(t, w.Body.String())
	assert.NotContains(t, w.Body.String(), root)
}

func TestListConcurrentDelete(t *testing.T) {
	t.Parallel()
	store, err := newLocalObjectStore(t.TempDir(), "objects")
	require.NoError(t, err)
	stable, err := store.put(t.Context(), "stable", bytes.NewReader(nil), 0)
	require.NoError(t, err)
	ctx := t.Context()
	start := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		<-start
		for range 200 {
			id, err := store.put(ctx, "changing", bytes.NewReader(nil), 0)
			if err != nil {
				done <- err
				return
			}
			if err := store.remove(ctx, id); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	// Join before the test context is cancelled at cleanup.
	defer func() { assert.NoError(t, <-done) }()
	close(start)
	for range 200 {
		items, err := store.list(t.Context(), "")
		require.NoError(t, err)
		var ids []string
		for _, item := range items {
			ids = append(ids, item.id)
		}
		require.Contains(t, ids, stable)
	}
}

func TestLocalUploadPublication(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		size int64
		fail bool
	}{
		{"success", 6, false}, {"interrupted", 6, true}, {"short", 7, false}, {"long", 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, err := newLocalObjectStore(t.TempDir(), "objects")
			require.NoError(t, err)
			const name = "_tenant_/team/archive"
			r, w := io.Pipe()
			defer r.Close()
			type result struct {
				id  string
				err error
			}
			ctx := t.Context()
			done := make(chan result, 1)
			go func() {
				id, err := store.put(ctx, name, r, tc.size)
				done <- result{id, err}
			}()
			_, err = w.Write([]byte("abc"))
			require.NoError(t, err)
			items, err := store.list(t.Context(), "")
			require.NoError(t, err)
			assert.Empty(t, items)
			ok, err := store.exists(t.Context(), name)
			require.NoError(t, err)
			assert.False(t, ok)
			if tc.fail {
				require.NoError(t, w.CloseWithError(assert.AnError))
			} else {
				_, err = w.Write([]byte("def"))
				require.NoError(t, err)
				require.NoError(t, w.Close())
			}
			got := <-done
			entries, err := os.ReadDir(filepath.Join(store.containerPath, "_tenant_", "team"))
			require.NoError(t, err)
			if tc.fail || tc.size != 6 {
				require.Error(t, got.err)
				assert.Empty(t, entries)
				assert.Empty(t, got.id)
				return
			}
			require.NoError(t, got.err)
			require.Len(t, entries, 1)
			assert.Equal(t, filepath.Join(store.containerPath, name), got.id)
			b, err := os.ReadFile(got.id)
			require.NoError(t, err)
			assert.Equal(t, "abcdef", string(b))
		})
	}
}

func TestLocalFailedReplacement(t *testing.T) {
	t.Parallel()
	store, err := newLocalObjectStore(t.TempDir(), "objects")
	require.NoError(t, err)
	id, err := store.put(t.Context(), "archive", bytes.NewBufferString("original"), 8)
	require.NoError(t, err)
	_, err = store.put(t.Context(), "archive", bytes.NewBufferString("truncated"), 42)
	require.Error(t, err)
	data, err := os.ReadFile(id)
	require.NoError(t, err)
	assert.Equal(t, "original", string(data))
	entries, err := os.ReadDir(store.containerPath)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestLocalStagingIsPrivate(t *testing.T) {
	t.Parallel()
	store, err := newLocalObjectStore(t.TempDir(), "objects")
	require.NoError(t, err)
	id := filepath.Join(store.containerPath, uploadPrefix+"test")
	require.NoError(t, os.WriteFile(id, nil, 0600))
	items, err := store.list(t.Context(), "")
	require.NoError(t, err)
	assert.Empty(t, items)
	_, err = store.open(t.Context(), id)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = store.size(t.Context(), id)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.ErrorIs(t, store.remove(t.Context(), id), ErrNotFound)
	ok, err := store.exists(t.Context(), id)
	require.NoError(t, err)
	assert.False(t, ok)
}
