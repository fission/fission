// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/utils/loggerfactory"
)

func TestBuilder(t *testing.T) {
	logger := loggerfactory.GetLogger()

	dir := t.TempDir()
	t.Setenv("FISSION_BUILDER_COMMAND", "/bin/false")
	builder := MakeBuilder(logger, dir)

	// Test VersionHandler
	t.Run("VersionHandler", func(t *testing.T) {
		t.Run("should return version", func(t *testing.T) {
			w := &httptest.ResponseRecorder{}
			r := &http.Request{}
			builder.VersionHandler(w, r)
			if w.Result().StatusCode != http.StatusOK {
				t.Errorf("expected status code %d, got %d", http.StatusOK, w.Result().StatusCode)
			}
			if w.Result().Body == nil {
				t.Error("expected body, got nil")
			}
		})
	})

	// Test BuildHandler
	t.Run("BuildHandler", func(t *testing.T) {
		dir := t.TempDir()
		builder := MakeBuilder(logger, dir)

		for _, test := range []struct {
			name         string
			buildRequest *PackageBuildRequest
			expected     *PackageBuildResponse
			status       int
		}{
			{
				name: "should work with build command without argument",
				buildRequest: &PackageBuildRequest{
					SrcPkgFilename: "test",
					BuildCommand:   "./build.sh",
				},
				expected: &PackageBuildResponse{
					ArtifactFilename: "test",
					BuildLogs:        "",
				},
				status: http.StatusOK,
			},
			{
				name: "should work with build command with argument",
				buildRequest: &PackageBuildRequest{
					SrcPkgFilename: "test1",
					BuildCommand:   "sh build.sh",
				},
				expected: &PackageBuildResponse{
					ArtifactFilename: "test1",
					BuildLogs:        "",
				},
				status: http.StatusOK,
			},
			{
				name: "should reject build command containing shell metacharacters",
				buildRequest: &PackageBuildRequest{
					SrcPkgFilename: "test2",
					BuildCommand:   "ps -ef | grep fission",
				},
				expected: &PackageBuildResponse{
					ArtifactFilename: "test2",
					BuildLogs:        "",
				},
				status: http.StatusBadRequest,
			},
			{
				name: "should reject build command with command-substitution",
				buildRequest: &PackageBuildRequest{
					SrcPkgFilename: "test2sub",
					BuildCommand:   "echo $(whoami)",
				},
				expected: &PackageBuildResponse{
					ArtifactFilename: "test2sub",
					BuildLogs:        "",
				},
				status: http.StatusBadRequest,
			},
			{
				name:         "approved failing wrapper reports build failure",
				buildRequest: &PackageBuildRequest{SrcPkgFilename: "failed", BuildCommand: "/bin/false"},
				status:       http.StatusInternalServerError,
			},
			{
				name: "should fail with invalid build command",
				buildRequest: &PackageBuildRequest{
					SrcPkgFilename: "test3",
					BuildCommand:   "lsalas -la",
				},
				expected: &PackageBuildResponse{
					ArtifactFilename: "test3",
					BuildLogs:        "",
				},
				status: http.StatusBadRequest,
			},
			{
				name: "should reject extra arguments",
				buildRequest: &PackageBuildRequest{
					SrcPkgFilename: "test3",
					BuildCommand:   "/bin/false extra",
				},
				expected: &PackageBuildResponse{
					ArtifactFilename: "test3",
					BuildLogs:        "",
				},
				status: http.StatusBadRequest,
			},
		} {
			t.Run(test.name, func(t *testing.T) {
				src := filepath.Join(dir, test.buildRequest.SrcPkgFilename)
				require.NoError(t, os.MkdirAll(src, 0o755))
				script := "#!/bin/sh\necho script-ok\n"
				require.NoError(t, os.WriteFile(filepath.Join(src, "build.sh"), []byte(script), 0o755))
				body, err := json.Marshal(test.buildRequest)
				require.NoError(t, err)
				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
				builder.Handler(w, r)
				resp := w.Result()
				if resp.StatusCode != test.status {
					t.Errorf("expected status code %d, got %d", test.status, resp.StatusCode)
				}
				body, err = io.ReadAll(resp.Body)
				require.NoError(t, err)
				var buildResp PackageBuildResponse
				err = json.Unmarshal(body, &buildResp)
				require.NoError(t, err)
				if test.status == http.StatusOK {
					if strings.Contains(buildResp.BuildLogs, "error") {
						t.Errorf("expected build logs to not contain error, got %s", buildResp.BuildLogs)
					}
					artifacts := strings.Split(buildResp.ArtifactFilename, "-")
					if len(artifacts) != 2 {
						t.Errorf("expected artifact filename to be of the form <pkgname>-<build-id>, got %s", buildResp.ArtifactFilename)
					}
					if artifacts[0] != test.expected.ArtifactFilename {
						t.Errorf("expected artifact filename to be %s, got %s", test.expected.ArtifactFilename, artifacts[0])
					}
				} else {
					if !strings.Contains(buildResp.BuildLogs, "error") {
						t.Errorf("expected build logs to contain error, got %s", buildResp.BuildLogs)
					}
				}

			})
		}
	})

	// Test CleanHandler
	t.Run("CleanHandler", func(t *testing.T) {
		for _, test := range []struct {
			name           string
			srcPkgFilename string
			handler        func(w http.ResponseWriter, r *http.Request)
			status         int
		}{
			{
				name:           "should fail deleting src pkg: invalid shared volume path",
				srcPkgFilename: "test2",
				handler: func(w http.ResponseWriter, r *http.Request) {
					builder.Clean(w, r)
				},
				status: http.StatusInternalServerError,
			},
			{
				name:           "should fail deleting src pkg: method not allowed",
				srcPkgFilename: "test3",
				handler: func(w http.ResponseWriter, r *http.Request) {
					builder.Handler(w, r)
				},
				status: http.StatusMethodNotAllowed,
			},
		} {
			t.Run(test.name, func(t *testing.T) {
				_, err := os.MkdirTemp(dir, test.srcPkgFilename)
				require.NoError(t, err)
				srcFile, err := os.Create(dir + "/" + test.srcPkgFilename)
				require.NoError(t, err)
				defer srcFile.Close()
				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodDelete, "/clean?name="+url.QueryEscape(test.srcPkgFilename), http.NoBody)
				test.handler(w, r)
				resp := w.Result()
				if resp.StatusCode != test.status {
					t.Errorf("expected status code %d, got %d", test.status, resp.StatusCode)
				}
			})
		}

		for _, query := range []string{"", "name=one&name=two", "name=one&name=%zz"} {
			w := httptest.NewRecorder()
			builder.Clean(w, httptest.NewRequest(http.MethodDelete, "/clean?"+query, http.NoBody))
			require.Equal(t, http.StatusBadRequest, w.Code, query)
		}
		for _, name := range []string{"", ".", "..", "src/..", "nested/src", "../etc/passwd", "../../absolute", "src/../other", "/packages", "/packages/src"} {
			t.Run("should reject invalid cleanup name "+name, func(t *testing.T) {
				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodDelete, "/clean?name="+url.QueryEscape(name), http.NoBody)
				builder.Clean(w, r)
				resp := w.Result()
				if resp.StatusCode != http.StatusBadRequest {
					t.Fatalf("name %q: want 400, got %d", name, resp.StatusCode)
				}
			})
		}
	})
}

func TestSourceNameLimits(t *testing.T) {
	t.Parallel()
	for _, size := range []int{248, 249, 251, 252} {
		name := strings.Repeat("s", size)
		require.Equal(t, size <= 248, validSourceName(name))
		require.Equal(t, size <= 251, validVolumeName(name, len(".tmp")))
	}
}

func TestResolveBuildCommand(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		wantCmd string
		wantArg []string
		wantErr bool
	}{
		{name: "empty falls back to default", input: "", wantCmd: defaultBuildCommand, wantArg: nil},
		{name: "root", input: "/build", wantCmd: "/build"},
		{name: "image", input: "build", wantCmd: "/usr/local/bin/build"},
		{name: "absolute", input: "/usr/local/bin/build", wantCmd: "/usr/local/bin/build"},
		{name: "script", input: "./build.sh", wantCmd: "./build.sh"},
		{name: "shell script", input: "sh build.sh", wantCmd: "/bin/sh", wantArg: []string{"./build.sh"}},
		{name: "approved", input: "/opt/wrapper", wantCmd: "/opt/wrapper"},
		{name: "unexpected argument", input: "/opt/wrapper extra", wantErr: true},
		{name: "unapproved", input: "/opt/other", wantErr: true},
		{name: "interpreter", input: "sh -c id", wantErr: true},
		{name: "alternate script", input: "sh other.sh", wantErr: true},
		{name: "whitespace", input: " build ", wantErr: true},
		{name: "rejects pipe", input: "ls | grep .", wantErr: true},
		{name: "rejects semicolon", input: "ls; rm -rf /", wantErr: true},
		{name: "rejects backtick", input: "ls `whoami`", wantErr: true},
		{name: "rejects command-substitution", input: "ls $(whoami)", wantErr: true},
		{name: "rejects redirect", input: "ls > /etc/passwd", wantErr: true},
		{name: "rejects newline", input: "ls\nrm /", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, args, err := ResolveBuildCommand(tc.input, "/opt/wrapper")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got cmd=%q args=%v", cmd, args)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cmd != tc.wantCmd {
				t.Errorf("cmd: want %q, got %q", tc.wantCmd, cmd)
			}
			if len(args) != len(tc.wantArg) {
				t.Errorf("args: want %v, got %v", tc.wantArg, args)
				return
			}
			for i := range args {
				if args[i] != tc.wantArg[i] {
					t.Errorf("args[%d]: want %q, got %q", i, tc.wantArg[i], args[i])
				}
			}
		})
	}
}

func TestSanitizeBuildLogLine(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"plain", "plain"},
		{"with\rcr", `with\rcr`},
		{"with\nlf", `with\nlf`},
		{"both\r\n", `both\r\n`},
		{"", ""},
	}
	for _, tc := range tests {
		if got := sanitizeBuildLogLine(tc.in); got != tc.want {
			t.Errorf("sanitizeBuildLogLine(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuilderBuild_StripsCRLFFromBuildOutput(t *testing.T) {
	// Build script that emits a payload containing CR/LF — simulates a
	// hostile build script trying to inject fake log lines into the
	// builder's stdout.
	script := "#!/bin/sh\nprintf 'real-line\\nFAKE\\rINJECTED\\n'\n"
	dir := t.TempDir()
	buildScript := filepath.Join(dir, "build.sh")
	if err := os.WriteFile(buildScript, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	srcPath := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dstPath := filepath.Join(dir, "deploy.zip")

	// Capture stdout for the duration of the build call.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = old })

	b := MakeBuilder(loggerfactory.GetLogger(), dir)
	logs, err := b.build(context.Background(), buildScript, nil, srcPath, dstPath)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	_ = w.Close()
	out, _ := io.ReadAll(r)

	// Embedded CR must not appear as a literal control char in captured stdout —
	// it should be escaped to "\r" (literal backslash-r).
	if bytes.Contains(out, []byte("FAKE\rINJECTED")) {
		t.Fatalf("stdout contains unsanitised CR: %q", out)
	}
	if !bytes.Contains(out, []byte(`FAKE\rINJECTED`)) {
		t.Fatalf("stdout missing escaped form: %q", out)
	}
	// buildLogs (returned to caller) is also sanitised.
	if !strings.Contains(logs, `FAKE\rINJECTED`) {
		t.Fatalf("buildLogs missing escaped form: %q", logs)
	}
}

func TestBuilderScriptBoundary(t *testing.T) {
	for _, key := range []string{"FISSION_INTERNAL_AUTH_SECRET", "FISSION_INTERNAL_AUTH_SECRET_OLD", "FISSION_BUILDER_KEY", "FISSION_BUILDER_KEY_OLD"} {
		t.Setenv(key, "test-marker")
	}
	dir := t.TempDir()
	b := MakeBuilder(loggerfactory.GetLogger(), dir)
	script := []byte("#!/bin/sh\necho ok-$FISSION_INTERNAL_AUTH_SECRET$FISSION_INTERNAL_AUTH_SECRET_OLD$FISSION_BUILDER_KEY$FISSION_BUILDER_KEY_OLD\n")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "build.sh"), script, 0o755))
	file := filepath.Join(dir, "single")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	for _, input := range []string{"sh build.sh", "./build.sh"} {
		cmd, args, err := ResolveBuildCommand(input, "")
		require.NoError(t, err)
		_, err = b.build(t.Context(), cmd, args, file, filepath.Join(dir, "out"))
		require.ErrorContains(t, err, "requires a source directory")
		logs, err := b.build(t.Context(), cmd, args, dir, filepath.Join(dir, "out"))
		require.NoError(t, err)
		require.Equal(t, "ok-\n", logs)
	}
	for _, name := range []string{"", ".", "..", "../src", "src/other", "/tmp", "a\nb"} {
		require.False(t, validSourceName(name))
	}
}
