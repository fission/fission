// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package storagesvc

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/go-logr/logr"
	"github.com/minio/minio-go/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStorageRequestCancellation(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"upload", "download", "delete", "info"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			transport := pruneTransport(func(r *http.Request) (*http.Response, error) {
				if op == "download" && r.Method == http.MethodHead {
					return &http.Response{
						StatusCode: http.StatusOK, Request: r, Body: http.NoBody, ContentLength: 7,
						Header: http.Header{"Content-Length": {"7"}, "Last-Modified": {"Tue, 15 Dec 2026 12:00:00 GMT"}},
					}, nil
				}
				cancel()
				assert.ErrorIs(t, r.Context().Err(), context.Canceled)
				return nil, context.Canceled
			})
			client, err := minio.New("localhost:9000", &minio.Options{Region: "us-east-1", Transport: transport, BucketLookup: minio.BucketLookupPath, MaxRetries: 1})
			require.NoError(t, err)
			sc := &StorageClient{logger: logr.Discard(), config: &storageConfig{storage: s3Storage{}}, backend: &s3ObjectStore{client: client, bucket: "archives"}}
			ss := &StorageService{logger: logr.Discard(), storageClient: sc}
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/archive?id=file", nil)
			w := httptest.NewRecorder()
			switch op {
			case "upload":
				req = signedArchiveUpload(t, nil, []byte("payload")).WithContext(ctx)
				ss.uploadHandler(w, req)
				if req.MultipartForm != nil {
					require.NoError(t, req.MultipartForm.RemoveAll())
				}
			case "download":
				ss.downloadHandler(w, req)
			case "delete":
				ss.deleteHandler(w, req)
			case "info":
				ss.infoHandler(w, req)
			}
			assert.ErrorIs(t, ctx.Err(), context.Canceled)
		})
	}
}

// Cancel in the last Read so there is no next Read to observe cancellation.
type cancelOnEOF struct{ cancel context.CancelFunc }

func (r cancelOnEOF) Read(p []byte) (int, error) {
	r.cancel()
	return copy(p, "payload"), io.EOF
}

func TestCancelLocalPublication(t *testing.T) {
	t.Parallel()
	store, err := newLocalObjectStore(t.TempDir(), "objects")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = store.put(ctx, "archive", cancelOnEOF{cancel}, 7)
	require.ErrorIs(t, err, context.Canceled)
	entries, err := os.ReadDir(store.containerPath)
	require.NoError(t, err)
	assert.Empty(t, entries)
}
