// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/storagesvc"
	storageClient "github.com/fission/fission/pkg/storagesvc/client"
)

func archiveClient(namespace string) cmd.Client {
	return cmd.Client{KubernetesClient: fake.NewClientset(&corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name: "storagesvc", Namespace: namespace, Labels: map[string]string{"application": "fission-storage"},
	}})}
}

// Exercise StorageSvc and its MinIO client against a non-AWS object endpoint.
// The CLI host is reachable only during the command, so it must not be saved.
func TestS3ArchiveRoundTrip(t *testing.T) {
	var objects sync.Map
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSuffix(r.URL.Path, "/") == "/archives" && r.Method == http.MethodHead {
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/archives/team+one/") {
			t.Errorf("unexpected object path %q", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodPut:
			data, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			objects.Store(r.URL.Path, data)
		case http.MethodHead, http.MethodGet:
			v, found := objects.Load(r.URL.Path)
			if !found {
				http.NotFound(w, r)
				return
			}
			data, ok := v.([]byte)
			if !assert.True(t, ok) {
				return
			}
			w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			if r.Method == http.MethodGet {
				_, _ = w.Write(data)
			}
		default:
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(backend.Close)
	t.Setenv("STORAGE_S3_ENDPOINT", backend.URL)
	t.Setenv("STORAGE_S3_BUCKET_NAME", "archives")
	t.Setenv("STORAGE_S3_SUB_DIR", "team+one")
	t.Setenv("STORAGE_S3_REGION", "us-east-1")
	t.Setenv("STORAGE_S3_ACCESS_KEY_ID", "")
	t.Setenv("STORAGE_S3_SECRET_ACCESS_KEY", "")
	t.Setenv("FISSION_NAMESPACE", "control")
	storage, err := storagesvc.MakeStorageClient(logr.Discard(), storagesvc.NewS3Storage())
	require.NoError(t, err)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	t.Setenv("FISSION_INTERNAL_AUTH_SECRET_NAME", "storage-test")
	key := []byte(rand.Text())
	var group errgroup.Group
	group.Go(func() error {
		storagesvc.MakeStorageService(logr.Discard(), storage, key, nil, 0).Start(ctx, &group, 0, ln)
		return nil
	})
	t.Cleanup(func() {
		cancel()
		require.NoError(t, group.Wait())
	})
	t.Setenv("FISSION_STORAGESVC_URL", "http://"+ln.Addr().String())

	cli := archiveClient("control")
	_, err = cli.KubernetesClient.CoreV1().Secrets("control").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "storage-test"},
		Data:       map[string][]byte{"secret": key},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "archive")
	body := bytes.Repeat([]byte("a"), int(fv1.ArchiveLiteralSizeLimit))
	require.NoError(t, os.WriteFile(file, body, 0o600))
	ar, err := UploadArchiveFile(ctx, cli, file, "default")
	require.NoError(t, err)
	u, err := url.Parse(ar.URL)
	require.NoError(t, err)
	require.Equal(t, "storagesvc.control", u.Host)
	require.True(t, fv1.IsStorageServiceURL(ar.URL))
	id := u.Query().Get("id")
	require.True(t, strings.HasPrefix(id, "team+one/_tenant_/default/"))
	for _, ns := range []string{"default", "other"} {
		reader := storageClient.MakeClientNS("http://"+ln.Addr().String(), key, ns)
		resp, err := reader.GetFile(ctx, id)
		require.NoError(t, err)
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, resp.Body.Close())
		require.NoError(t, err)
		if ns == "default" {
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.True(t, bytes.Equal(body, data))
		} else {
			require.Equal(t, http.StatusNotFound, resp.StatusCode)
		}
	}
	stream, err := DownloadStrorageURL(ctx, cli, ar.URL)
	require.NoError(t, err)
	defer stream.Close()
	got, err := io.ReadAll(stream)
	require.NoError(t, err)
	require.True(t, bytes.Equal(body, got))
}
