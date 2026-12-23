// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package fetcher

import (
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/crd"
)

func restartFetcher(t *testing.T, volume string) *Fetcher {
	t.Helper()
	info := t.TempDir()
	for _, key := range []string{"name", "namespace"} {
		require.NoError(t, os.WriteFile(filepath.Join(info, key), []byte("test"), 0o600))
	}
	gen := crd.NewClientGeneratorWithRestConfig(&rest.Config{Host: "https://example.invalid"})
	f, err := MakeFetcher(logr.Discard(), gen, volume, t.TempDir(), t.TempDir(), info)
	require.NoError(t, err)
	return f
}

func TestFetchRestart(t *testing.T) {
	t.Parallel()
	const child = "FISSION_TEST_CRASH_FETCH_VOLUME"
	if volume := os.Getenv(child); volume != "" {
		f := &Fetcher{logger: logr.Discard(), sharedVolumePath: volume}
		f.httpClient = &http.Client{Transport: archiveTransport(func(r *http.Request) (*http.Response, error) {
			body := io.MultiReader(strings.NewReader("partial"), readChunk(func([]byte) (int, error) {
				os.Exit(23) // No deferred cleanup. The kernel releases open files.
				return 0, io.EOF
			}))
			return &http.Response{Request: r, StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
		})}
		_, err := f.Fetch(t.Context(), &fv1.Package{}, FunctionFetchRequest{FetchType: fv1.FETCH_URL, Filename: "out", URL: "https://example.invalid/archive"})
		t.Fatalf("expected a process exit during download, got %v", err)
	}

	volume := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFetchRestart$")
	cmd.Env = append(os.Environ(), child+"="+volume)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	require.True(t, errors.As(err, &exit), "%s", output)
	require.Equal(t, 23, exit.ExitCode(), "%s", output)
	entries, err := os.ReadDir(volume)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	partial, err := os.ReadFile(filepath.Join(volume, entries[0].Name(), "archive.tmp"))
	require.NoError(t, err)
	require.Equal(t, "partial", string(partial))
	f := restartFetcher(t, volume)
	entries, err = os.ReadDir(volume)
	require.NoError(t, err)
	require.Empty(t, entries)
	pkg := &fv1.Package{}
	pkg.Spec.Source.Literal = []byte("complete")
	_, err = f.Fetch(t.Context(), pkg, FunctionFetchRequest{FetchType: fv1.FETCH_SOURCE, Filename: "out"})
	require.NoError(t, err)
	restartFetcher(t, volume)
	got, err := os.ReadFile(filepath.Join(volume, "out"))
	require.NoError(t, err)
	assert.Equal(t, "complete", string(got))
}

func TestFetchRecoveryOwnership(t *testing.T) {
	t.Parallel()
	volume := t.TempDir()
	active, err := os.MkdirTemp(volume, stagePrefix)
	require.NoError(t, err)
	marker, err := markStage(active)
	require.NoError(t, err)
	require.NotNil(t, marker)
	t.Cleanup(func() { _ = marker.Close() })
	require.NoError(t, os.Mkdir(filepath.Join(active, "unpacked"), 0o700))
	payload := filepath.Join(active, "unpacked", "file")
	require.NoError(t, os.WriteFile(payload, []byte("active"), 0o600))
	for _, name := range []string{"published", ".fission-fetch-123", stagePrefix + "unknown", stagePrefix + "incomplete", stagePrefix + "wrong"} {
		dir := filepath.Join(volume, name)
		require.NoError(t, os.Mkdir(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "archive.tmp"), []byte("keep"), 0o600))
		if name == stagePrefix+"unknown" {
			continue
		}
		body := name
		if name == stagePrefix+"incomplete" {
			body = ""
		}
		if name == stagePrefix+"wrong" {
			body = strings.Repeat("x", len(name))
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, stageMarker), []byte(body), 0o600))
	}
	linkName := stagePrefix + "link"
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, stageMarker), []byte(linkName), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "archive.tmp"), nil, 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(volume, linkName)))
	require.NoError(t, recoverStages(volume))
	require.FileExists(t, payload)
	require.NoError(t, releaseStage(marker))
	for range 2 {
		require.NoError(t, recoverStages(volume))
	}
	assert.NoDirExists(t, active)
	assert.FileExists(t, filepath.Join(outside, "archive.tmp"))
	entries, err := os.ReadDir(volume)
	require.NoError(t, err)
	require.Len(t, entries, 6)
	for _, entry := range entries {
		assert.FileExists(t, filepath.Join(volume, entry.Name(), "archive.tmp"))
	}
}

func TestFetchReservedStage(t *testing.T) {
	t.Parallel()
	f := &Fetcher{logger: logr.Discard(), sharedVolumePath: t.TempDir()}
	for _, name := range []string{"", ".", "nested/..", stagePrefix + "123", "./" + stagePrefix + "123/archive.tmp"} {
		code, err := f.Fetch(t.Context(), &fv1.Package{}, FunctionFetchRequest{FetchType: fv1.FETCH_SOURCE, Filename: name})
		require.Error(t, err)
		assert.Equal(t, http.StatusBadRequest, code)
	}
}

func TestFetchRecoveryAfterPartialCleanup(t *testing.T) {
	t.Parallel()
	for _, removed := range []string{"archive.tmp", "unpacked"} {
		t.Run(removed, func(t *testing.T) {
			t.Parallel()
			volume := t.TempDir()
			stage, err := os.MkdirTemp(volume, stagePrefix)
			require.NoError(t, err)
			marker, err := markStage(stage)
			require.NoError(t, err)
			require.NotNil(t, marker)
			require.NoError(t, os.WriteFile(filepath.Join(stage, "archive.tmp"), nil, 0o600))
			require.NoError(t, os.Mkdir(filepath.Join(stage, "unpacked"), 0o700))
			// Snapshot the volume at the boundary between removing the two payloads.
			require.NoError(t, os.Remove(filepath.Join(stage, removed)))
			require.NoError(t, releaseStage(marker))
			require.NoError(t, recoverStages(volume))
			assert.NoDirExists(t, stage)
		})
	}
}

func TestFetchRecoveryReplacedDirectory(t *testing.T) {
	t.Parallel()
	volume := t.TempDir()
	stage, err := os.MkdirTemp(volume, stagePrefix)
	require.NoError(t, err)
	marker, err := markStage(stage)
	require.NoError(t, err)
	require.NotNil(t, marker)
	defer func() { assert.NoError(t, releaseStage(marker)) }()
	require.NoError(t, os.Rename(stage, filepath.Join(volume, "moved")))
	require.NoError(t, os.Mkdir(stage, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(stage, stageMarker), []byte(filepath.Base(stage)), 0o600))
	replacement := filepath.Join(stage, "archive.tmp")
	require.NoError(t, os.WriteFile(replacement, []byte("replacement"), 0o600))
	root, err := os.OpenRoot(volume)
	require.NoError(t, err)
	defer root.Close()
	require.NoError(t, cleanStage(root, filepath.Base(stage), marker))
	assert.FileExists(t, replacement)
}

func TestFetchRecoveryInheritedMarker(t *testing.T) {
	t.Parallel()
	volume := t.TempDir()
	stage, err := os.MkdirTemp(volume, stagePrefix)
	require.NoError(t, err)
	marker, err := markStage(stage)
	require.NoError(t, err)
	require.NotNil(t, marker)
	t.Cleanup(func() { _ = marker.Close() })
	// A fork can retain this file description until the child execs.
	duplicate, err := syscall.Dup(int(marker.Fd()))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, syscall.Close(duplicate)) })
	require.NoError(t, recoverStages(volume))
	require.DirExists(t, stage)
	require.NoError(t, releaseStage(marker))
	require.NoError(t, recoverStages(volume))
	assert.NoDirExists(t, stage)
}
