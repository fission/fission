// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package function

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectArtifact(t *testing.T) {
	t.Parallel()
	shared := t.TempDir()
	outside := t.TempDir()
	for _, dir := range []string{shared, outside} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "app"), []byte("compiled"), 0o644))
	}
	require.NoError(t, os.Symlink(outside, filepath.Join(shared, "other")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "app"), filepath.Join(shared, "file")))
	require.NoError(t, os.Symlink("app", filepath.Join(shared, "alias")))
	for _, name := range []string{".", "other", "other/app", "file", "../app", filepath.Join(outside, "app")} {
		dst := filepath.Join(t.TempDir(), "deploy")
		require.Error(t, collectArtifact(shared, name, dst), name)
		assert.NoFileExists(t, dst)
		assert.NoDirExists(t, dst)
	}
	for _, name := range []string{"app", "alias"} {
		dst := filepath.Join(t.TempDir(), "deploy")
		require.NoError(t, collectArtifact(shared, name, dst))
		data, err := os.ReadFile(dst)
		require.NoError(t, err)
		assert.Equal(t, "compiled", string(data))
	}
}

func TestCopyTree(t *testing.T) {
	t.Run("single file", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "f.txt")
		require.NoError(t, os.WriteFile(src, []byte("hello"), 0o644))
		dst := filepath.Join(dir, "out", "copy.txt")

		require.NoError(t, copyTree(src, dst))
		got, err := os.ReadFile(dst)
		require.NoError(t, err)
		assert.Equal(t, "hello", string(got))
	})

	t.Run("directory tree", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src")
		require.NoError(t, os.MkdirAll(filepath.Join(src, "sub"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("b"), 0o644))
		dst := filepath.Join(dir, "dst")

		require.NoError(t, copyTree(src, dst))
		a, err := os.ReadFile(filepath.Join(dst, "a.txt"))
		require.NoError(t, err)
		assert.Equal(t, "a", string(a))
		b, err := os.ReadFile(filepath.Join(dst, "sub", "b.txt"))
		require.NoError(t, err)
		assert.Equal(t, "b", string(b))
	})
}

func TestCopyTreeConfinesSymlinkEscape(t *testing.T) {
	// A sensitive file outside the source tree.
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("TOP SECRET"), 0o600))

	// A source tree containing a symlink that points outside it — the shape a
	// malicious builder image could plant in its artifact.
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "ok.txt"), []byte("ok"), 0o644))
	require.NoError(t, os.Symlink(secret, filepath.Join(src, "escape")))

	dst := filepath.Join(t.TempDir(), "out")
	err := copyTree(src, dst)

	// The escaping symlink is refused by os.Root, so the outside content never
	// lands in the destination.
	require.Error(t, err)
	leaked, rerr := os.ReadFile(filepath.Join(dst, "escape"))
	if rerr == nil {
		assert.NotEqual(t, "TOP SECRET", string(leaked), "escaping symlink leaked outside content into the deploy")
	}
}

func TestCopyTreeStripsSpecialModeBits(t *testing.T) {
	src := t.TempDir()
	bin := filepath.Join(src, "bin")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, os.Chmod(bin, 0o755|os.ModeSetuid))

	dst := filepath.Join(t.TempDir(), "out")
	require.NoError(t, copyTree(src, dst))

	fi, err := os.Stat(filepath.Join(dst, "bin"))
	require.NoError(t, err)
	assert.Zero(t, fi.Mode()&os.ModeSetuid, "setuid bit must not be carried from a copied artifact")
	assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm())
}

func TestLocalBuilderImage(t *testing.T) {
	const wrapper = "/opt/build"
	const approval = "FISSION_BUILDER_COMMAND=" + wrapper
	t.Setenv("FISSION_BUILDER_COMMAND", wrapper)
	for _, command := range []string{"", "build", "/build", "/usr/local/bin/build", "./build.sh", "sh build.sh"} {
		image, err := localBuilderImage(t.Context(), &fakeRuntime{}, "builder:test", command)
		require.NoError(t, err)
		assert.Equal(t, "builder:test", image)
	}
	for _, tc := range []struct {
		name, command, id string
		env               []string
	}{
		{"host approval only", wrapper, "id", nil},
		{"different image command", "/opt/other", "id", []string{approval}},
		{"ambiguous approval", wrapper, "id", []string{approval, "FISSION_BUILDER_COMMAND="}},
		{"missing ID", wrapper, "", []string{approval}},
		{"arguments", "go build", "id", []string{"FISSION_BUILDER_COMMAND=go build"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRuntime{imageID: tc.id, imageEnv: tc.env}
			cfg := runConfig{builderImage: "builder:test", codePath: t.TempDir(), buildCommand: tc.command}
			err := runBuilder(t.Context(), f, cfg, filepath.Join(t.TempDir(), "deploy"), &bytes.Buffer{})
			require.Error(t, err)
			assert.Empty(t, f.lastSpec.Image)
		})
	}
	f := &fakeRuntime{imageID: "sha256:verified", imageEnv: []string{"PATH=/bin", approval}, builderArtifact: "src-out"}
	cfg := runConfig{builderImage: "builder:test", codePath: t.TempDir(), buildCommand: wrapper}
	require.NoError(t, runBuilder(t.Context(), f, cfg, filepath.Join(t.TempDir(), "deploy"), &bytes.Buffer{}))
	assert.Equal(t, f.imageID, f.lastSpec.Image)
}

func TestRunBuilderRunsBuilderServerCommand(t *testing.T) {
	// The builder image's default CMD does not start the server; runBuilder must
	// run it as "/builder /packages" (like buildermgr) and collect the artifact.
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "user.py"), []byte("x"), 0o644))
	dst := filepath.Join(t.TempDir(), "deployarchive")

	f := &fakeRuntime{builderArtifact: "src-out"}
	cfg := runConfig{builderImage: "builder:test", codePath: src, buildCommand: "./build.sh"}

	var stderr bytes.Buffer
	require.NoError(t, runBuilder(t.Context(), f, cfg, dst, &stderr))

	assert.Equal(t, []string{"/builder", "/packages"}, f.lastSpec.Cmd,
		"builder must be started with the server command, not the image default CMD")
	_, err := os.Stat(filepath.Join(dst, "built.txt"))
	require.NoError(t, err, "the build artifact should be collected to the deploy target")
}

func TestPostBuild(t *testing.T) {
	t.Run("success decodes the build response", func(t *testing.T) {
		var gotReq buildRequest
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			_ = json.NewEncoder(w).Encode(buildResponse{ArtifactFilename: "src-abc123", BuildLogs: "built ok"})
		}))
		defer srv.Close()

		resp, err := postBuild(t.Context(), srvPort(t, srv), buildRequest{SrcPkgFilename: "src", BuildCommand: "sh build.sh"})
		require.NoError(t, err)
		assert.Equal(t, "src-abc123", resp.ArtifactFilename)
		assert.Equal(t, "built ok", resp.BuildLogs)
		assert.Equal(t, "src", gotReq.SrcPkgFilename)
		assert.Equal(t, "sh build.sh", gotReq.BuildCommand)
	})

	t.Run("non-2xx surfaces the build error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "compile failed", http.StatusInternalServerError)
		}))
		defer srv.Close()

		_, err := postBuild(t.Context(), srvPort(t, srv), buildRequest{SrcPkgFilename: "src"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "compile failed")
	})
}

// srvPort extracts the TCP port an httptest.Server is listening on.
func srvPort(t *testing.T, srv *httptest.Server) int {
	t.Helper()
	// SAFETY: httptest.Server listens on a TCP loopback address.
	return srv.Listener.Addr().(*net.TCPAddr).Port
}
