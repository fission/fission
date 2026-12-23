// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package storagesvc

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-logr/logr"
	"github.com/minio/minio-go/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func testS3Store(t *testing.T, handler http.HandlerFunc) *s3ObjectStore {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := minio.New(strings.TrimPrefix(server.URL, "http://"), &minio.Options{Region: "us-east-1", BucketLookup: minio.BucketLookupPath})
	require.NoError(t, err)
	return &s3ObjectStore{client: client, bucket: "archives"}
}

func TestS3PruneBoundary(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"prod", "prod/", "./prod//", "", ".", "/"} {
		t.Run("dir="+dir, func(t *testing.T) {
			t.Parallel()
			config := s3Storage{subDir: dir}
			legacy, err := config.getUploadFileName("")
			require.NoError(t, err)
			scoped, err := config.getUploadFileName("default")
			require.NoError(t, err)
			prefix, base := path.Split(legacy)
			keys := []string{legacy, scoped, prefix, prefix + "notes.txt", prefix + "other/" + legacy, prefix + "_tenant_/default/notes", "prod-backup/" + base, prefix + "_tenant_/invalid_ns/" + base, prefix + "_tenant_/default/sub/" + base}
			var mu sync.Mutex
			var deleted []string
			store := testS3Store(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					got := r.URL.Query().Get("prefix")
					assert.Equal(t, prefix, got)
					w.Header().Set("Content-Type", "application/xml")
					fmt.Fprint(w, "<ListBucketResult><Name>archives</Name><IsTruncated>false</IsTruncated>")
					for _, key := range keys {
						if key != "" && strings.HasPrefix(key, got) {
							fmt.Fprintf(w, "<Contents><Key>%s</Key><LastModified>2020-01-01T00:00:00Z</LastModified><Size>1</Size></Contents>", key)
						}
					}
					fmt.Fprint(w, "</ListBucketResult>")
				case http.MethodDelete:
					mu.Lock()
					deleted = append(deleted, strings.TrimPrefix(r.URL.Path, "/archives/"))
					mu.Unlock()
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected S3 method %s", r.Method)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			sc := &StorageClient{logger: logr.Discard(), config: &storageConfig{storage: config}, backend: store}
			pruner, err := MakeArchivePruner(logr.Discard(), pruneClients{client: fake.NewSimpleClientset()}, sc, 1)
			require.NoError(t, err)
			pruner.getOrphanArchives(t.Context())
			mu.Lock()
			defer mu.Unlock()
			assert.ElementsMatch(t, []string{legacy, scoped}, deleted)
		})
	}
}

func TestS3PruneIncompletePage(t *testing.T) {
	t.Parallel()
	config := s3Storage{subDir: "prod"}
	key, err := config.getUploadFileName("")
	require.NoError(t, err)
	var requests atomic.Int32
	store := testS3Store(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		if requests.Add(1) == 1 {
			fmt.Fprintf(w, "<ListBucketResult><Name>archives</Name><IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken><Contents><Key>%s</Key><LastModified>2020-01-01T00:00:00Z</LastModified><Size>1</Size></Contents></ListBucketResult>", key)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, "<Error><Code>AccessDenied</Code></Error>")
	})
	sc := &StorageClient{logger: logr.Discard(), config: &storageConfig{storage: config}, backend: store}
	fc := fake.NewSimpleClientset()
	pruner, err := MakeArchivePruner(logr.Discard(), pruneClients{client: fc}, sc, 1)
	require.NoError(t, err)
	pruner.getOrphanArchives(t.Context())
	assert.EqualValues(t, 2, requests.Load())
	assert.Empty(t, fc.Actions())
}

type pruneTransport func(*http.Request) (*http.Response, error)

func (f pruneTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestS3PruneCancel(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			config := s3Storage{subDir: "prod"}
			key, err := config.getUploadFileName("")
			require.NoError(t, err)
			transport := pruneTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == method {
					cancel()
					assert.ErrorIs(t, r.Context().Err(), context.Canceled)
					return nil, context.Canceled
				}
				body := fmt.Sprintf("<ListBucketResult><Name>archives</Name><IsTruncated>false</IsTruncated><Contents><Key>%s</Key><LastModified>2020-01-01T00:00:00Z</LastModified><Size>1</Size></Contents></ListBucketResult>", key)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: r}, nil
			})
			client, err := minio.New("localhost:9000", &minio.Options{Region: "us-east-1", Transport: transport, BucketLookup: minio.BucketLookupPath, MaxRetries: 1})
			require.NoError(t, err)
			sc := &StorageClient{logger: logr.Discard(), config: &storageConfig{storage: config}, backend: &s3ObjectStore{client: client, bucket: "archives"}}
			pruner, err := MakeArchivePruner(logr.Discard(), pruneClients{client: fake.NewSimpleClientset()}, sc, 1)
			require.NoError(t, err)
			pruner.getOrphanArchives(ctx)
			assert.ErrorIs(t, ctx.Err(), context.Canceled)
		})
	}
}
