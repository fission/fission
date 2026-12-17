// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

func TestVerifyChecksum(t *testing.T) {
	t.Parallel()
	sha := func(sum string) *fv1.Checksum { return &fv1.Checksum{Type: fv1.ChecksumTypeSHA256, Sum: sum} }

	require.NoError(t, verifyChecksum(sha("abc"), sha("abc")))
	require.Error(t, verifyChecksum(sha("abc"), sha("def")), "mismatched sums must fail")
	require.Error(t, verifyChecksum(sha("abc"), &fv1.Checksum{Type: "md5", Sum: "abc"}), "unsupported type must fail")
}

func TestWriteSecretOrConfigMap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	data := map[string][]byte{"a": []byte("alpha"), "b": []byte("beta")}
	require.NoError(t, writeSecretOrConfigMap(data, dir, map[string]string{}, "secret ns/a"))

	got, err := os.ReadFile(filepath.Join(dir, "a"))
	require.NoError(t, err)
	assert.Equal(t, "alpha", string(got))

	require.Error(t, writeSecretOrConfigMap(data, filepath.Join(dir, "does", "not", "exist"), map[string]string{}, "secret ns/a"),
		"writing into a missing directory must error")
}

func TestMakeVolumeDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "nested", "vol")
	require.NoError(t, makeVolumeDir(dir))
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.True(t, info.IsDir())
}

func TestPublishFetch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// rename is confined to the shared volume; src and dst live under it.
	f := &Fetcher{logger: loggerfactory.GetLogger(), sharedVolumePath: dir}
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	require.NoError(t, os.WriteFile(src, []byte("x"), 0600))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, f.publishFetch(ctx, src, dst), context.Canceled)
	require.NoFileExists(t, dst)
	require.Error(t, f.publishFetch(t.Context(), filepath.Join(dir, "ghost"), dst), "publishing a missing file must error")
	require.NoError(t, f.publishFetch(t.Context(), src, dst))
	_, err := os.Stat(dst)
	assert.NoError(t, err)

	require.NoError(t, os.WriteFile(src, []byte("later"), 0600))
	require.NoError(t, f.publishFetch(t.Context(), src, dst))
	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "x", string(got))
}

func TestHTTPClientForURL(t *testing.T) {
	t.Parallel()
	storage := &http.Client{}
	general := &http.Client{}
	f := &Fetcher{httpClient: general, storageHTTPClient: storage}

	assert.Same(t, storage, f.httpClientForURL("http://storagesvc/v1/archive?id=1"), "storagesvc archive URL uses the signing client")
	assert.Same(t, general, f.httpClientForURL("http://example.com/code.zip"), "external URL uses the general client")
}

func TestVersionHandler(t *testing.T) {
	t.Parallel()
	f := &Fetcher{logger: loggerfactory.GetLogger()}
	rec := httptest.NewRecorder()
	f.VersionHandler(rec, httptest.NewRequest(http.MethodGet, "/version", nil))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	assert.NotEmpty(t, rec.Body.String())
}

func TestFetchHandlerMethodAndBody(t *testing.T) {
	t.Parallel()
	f := &Fetcher{logger: loggerfactory.GetLogger()}

	rec := httptest.NewRecorder()
	f.FetchHandler(rec, httptest.NewRequest(http.MethodGet, "/fetch", nil))
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)

	rec = httptest.NewRecorder()
	f.FetchHandler(rec, httptest.NewRequest(http.MethodPost, "/fetch", strings.NewReader("not json")))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestSpecializeHandlerMethodAndBody(t *testing.T) {
	t.Parallel()
	f := &Fetcher{logger: loggerfactory.GetLogger()}

	rec := httptest.NewRecorder()
	f.SpecializeHandler(rec, httptest.NewRequest(http.MethodGet, "/specialize", nil))
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)

	rec = httptest.NewRecorder()
	f.SpecializeHandler(rec, httptest.NewRequest(http.MethodPost, "/specialize", strings.NewReader("{bad")))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestFetch(t *testing.T) {
	newFetcher := func(t *testing.T) *Fetcher {
		return &Fetcher{logger: loggerfactory.GetLogger(), sharedVolumePath: t.TempDir()}
	}

	t.Run("literal source archive is written and placed", func(t *testing.T) {
		f := newFetcher(t)
		pkg := &fv1.Package{}
		pkg.Spec.Source = fv1.Archive{Literal: []byte("function-source")}
		req := FunctionFetchRequest{FetchType: fv1.FETCH_SOURCE, Filename: "out"}

		code, err := f.Fetch(t.Context(), pkg, req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, code)

		got, err := os.ReadFile(filepath.Join(f.sharedVolumePath, "out"))
		require.NoError(t, err)
		assert.Equal(t, "function-source", string(got))
	})

	t.Run("unknown fetch type errors", func(t *testing.T) {
		f := newFetcher(t)
		code, err := f.Fetch(t.Context(), &fv1.Package{}, FunctionFetchRequest{FetchType: FetchRequestType(99), Filename: "x"})
		require.Error(t, err)
		assert.Equal(t, http.StatusBadRequest, code)
	})

	t.Run("deployment fetch on an unbuilt package errors", func(t *testing.T) {
		f := newFetcher(t)
		pkg := &fv1.Package{}
		pkg.Status.BuildStatus = fv1.BuildStatusFailed
		code, err := f.Fetch(t.Context(), pkg, FunctionFetchRequest{FetchType: fv1.FETCH_DEPLOYMENT, Filename: "x"})
		require.Error(t, err)
		assert.Equal(t, http.StatusInternalServerError, code)
	})
}

// TestWriteSecretOrConfigMapRefusesCrossObjectOverwrite pins the runtime half
// of RFC-0030 §4's shadowing rule.
//
// Two references can resolve to one directory in ways admission cannot see:
// the filenames are the objects' DATA KEYS, and keys are mutable after the
// Function was admitted. Without this refusal, whichever object is written
// second silently wins and the function reads one object's value under the
// other's name — wrong credentials, no error anywhere.
func TestWriteSecretOrConfigMapRefusesCrossObjectOverwrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	written := map[string]string{}

	first := map[string][]byte{"token": []byte("from-secret-a")}
	require.NoError(t, writeSecretOrConfigMap(first, dir, written, "secret ns/a"))

	// A DIFFERENT object claiming the same key in the same directory.
	second := map[string][]byte{"token": []byte("from-secret-b")}
	err := writeSecretOrConfigMap(second, dir, written, "secret ns/b")
	require.Error(t, err, "a second object must not silently truncate the first object's file")
	assert.Contains(t, err.Error(), "secret ns/a", "the error must name the object that already owns the file")

	// The original value must survive the refusal.
	got, rerr := os.ReadFile(filepath.Join(dir, "token"))
	require.NoError(t, rerr)
	assert.Equal(t, "from-secret-a", string(got))
}

// The SAME object rewriting its own key is normal — a re-specialization
// delivers fresh values to the same paths — and must not be refused.
func TestWriteSecretOrConfigMapAllowsSameObjectRewrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	written := map[string]string{}

	require.NoError(t, writeSecretOrConfigMap(map[string][]byte{"token": []byte("v1")}, dir, written, "secret ns/a"))
	require.NoError(t, writeSecretOrConfigMap(map[string][]byte{"token": []byte("v2")}, dir, written, "secret ns/a"),
		"the same object must be able to rewrite its own key")

	got, err := os.ReadFile(filepath.Join(dir, "token"))
	require.NoError(t, err)
	assert.Equal(t, "v2", string(got))
}
