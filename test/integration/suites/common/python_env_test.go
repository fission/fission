// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package common_test

import (
	"archive/zip"
	"context"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"

	"github.com/fission/fission/test/integration/framework"
	"github.com/fission/fission/test/integration/testdata"
)

// TestPythonEnv is the Go port of test/tests/test_environments/test_python_env.sh.
// It exercises the python env's entrypoint resolution against five inputs:
//
//   - v1 api: code-only (no builder).
//   - v2 api with no entrypoint: defaults to main.main.
//   - v2 api with --entrypoint func: resolves to main.func.
//   - v2 api with --entrypoint foo.bar: resolves across modules.
//   - v2 api with --entrypoint sub_mod.altmain.entrypoint: deep dotted path.
//
// All v2 cases share one prebuilt source-archive package.
func TestPythonEnv(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	f := framework.Connect(t)
	runtime := f.Images().RequirePython(t)
	builder := f.Images().RequirePythonBuilder(t)

	ns := f.NewTestNamespace(t)
	envV1 := "python-v1-" + ns.ID
	envV2 := "python-v2-" + ns.ID

	ns.CreateEnv(t, ctx, framework.EnvOptions{Name: envV1, Image: runtime})
	// CreateEnv waits for builder + runtime pods to be Ready when
	// Builder is set, so we can immediately trigger the source build.
	ns.CreateEnv(t, ctx, framework.EnvOptions{Name: envV2, Image: runtime, Builder: builder})

	// Build the shared package from python/env_test/.
	srcZip := zipTestDataTree(t, "python/env_test", "python-src-pkg.zip")
	pkgName := "py-env-pkg-" + ns.ID
	ns.CreatePackage(t, ctx, framework.PackageOptions{Name: pkgName, Env: envV2, Src: srcZip})
	ns.WaitForPackageBuildSucceeded(t, ctx, pkgName)

	// v1 api: hello.py, no builder, default entrypoint resolution.
	helloPath := framework.WriteTestData(t, "python/hello/hello.py")

	// `name` is the t.Run label; `slug` goes into resource names and must
	// be RFC 1123 (lowercase alnum + hyphens — no underscores).
	cases := []struct {
		name       string
		slug       string
		fnSetup    func(t *testing.T, fnName string)
		expectBody string
	}{
		{
			// hello.py returns "Hello, world!\n". Asserting on "world"
			// avoids case-sensitivity (require.Contains is case-sensitive
			// even though BodyContains/router-side polling is not).
			name: "v1-api", slug: "v1api",
			fnSetup: func(t *testing.T, fnName string) {
				ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: fnName, Env: envV1, Code: helloPath})
			},
			expectBody: "world",
		},
		{
			name: "v2-default-entrypoint", slug: "v2default",
			fnSetup: func(t *testing.T, fnName string) {
				ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: fnName, Pkg: pkgName})
			},
			expectBody: "THIS_IS_MAIN_MAIN",
		},
		{
			name: "v2-entrypoint-func", slug: "v2func",
			fnSetup: func(t *testing.T, fnName string) {
				ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: fnName, Pkg: pkgName, Entrypoint: "func"})
			},
			expectBody: "THIS_IS_MAIN_FUNC",
		},
		{
			name: "v2-entrypoint-foo-bar", slug: "v2foobar",
			fnSetup: func(t *testing.T, fnName string) {
				ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: fnName, Pkg: pkgName, Entrypoint: "foo.bar"})
			},
			expectBody: "THIS_IS_FOO_BAR",
		},
		{
			name: "v2-entrypoint-dotted", slug: "v2dotted",
			fnSetup: func(t *testing.T, fnName string) {
				ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: fnName, Pkg: pkgName, Entrypoint: "sub_mod.altmain.entrypoint"})
			},
			expectBody: "THIS_IS_ALTMAIN_ENTRYPOINT",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			fnName := "fn-py-" + tc.slug + "-" + ns.ID
			routePath := "/" + fnName
			tc.fnSetup(t, fnName)
			ns.CreateRoute(t, ctx, framework.RouteOptions{Function: fnName, URL: routePath, Method: "GET"})
			body := f.Router(t).GetEventually(t, ctx, routePath, framework.BodyContains(tc.expectBody))
			require.Contains(t, body, tc.expectBody)
		})
	}
}

// zipTestDataTree packs a recursive embedded directory into a zip, preserving
// relative paths from the embedDir root. Use this for source archives where
// the language runtime needs to import sub-packages (e.g. python sub_mod.*).
// File modes: `*.sh` → 0755, others → 0644 (embed.FS strips file modes).
//
// This sibling to framework.ZipTestDataDir keeps the original tree shape;
// the framework helper flattens with `zip -j` semantics.
func zipTestDataTree(t *testing.T, embedDir, archiveName string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), archiveName)
	out, err := os.Create(dst)
	require.NoError(t, err)
	defer out.Close()
	zw := zip.NewWriter(out)
	require.NoError(t, fs.WalkDir(testdata.FS, embedDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := testdata.FS.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(embedDir, p)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if filepath.Ext(p) == ".sh" {
			mode = 0o755
		}
		fh := &zip.FileHeader{Name: rel, Method: zip.Deflate}
		fh.SetMode(mode)
		w, err := zw.CreateHeader(fh)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	}))
	require.NoError(t, zw.Close())
	return dst
}

// TestPoolRuntimeReplacement stops only the first test runtime. A new
// process in the old pod must not inherit the old pod's serving address.
func TestPoolRuntimeReplacement(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	f := framework.Connect(t)
	runtime := f.Images().RequirePython(t)
	ns := f.NewTestNamespace(t)
	env, fn := "py-restart-"+ns.ID, "fn-restart-"+ns.ID
	ns.CreateEnv(t, ctx, framework.EnvOptions{Name: env, Image: runtime, Poolsize: 1, GracePeriod: 5})
	path := filepath.Join(t.TempDir(), "main.py")
	require.NoError(t, os.WriteFile(path, []byte(`import os
import socket
from flask import request

def main():
    host = socket.gethostname()
    if request.args.get("stop") == host:
        os._exit(1)
    return host
`), 0o600))
	ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: fn, Env: env, Code: path, ExecutorType: "poolmgr"})
	route := "/" + fn
	ns.CreateRoute(t, ctx, framework.RouteOptions{Function: fn, URL: route, Method: "GET"})
	router := f.Router(t)
	first := router.GetEventually(t, ctx, route, func(status int, body string) bool { return status == 200 && strings.HasPrefix(body, "poolmgr-") })
	// A second specialization can win the next request while the first
	// address propagates. Keep targeting only the original hostname until
	// Kubernetes confirms its retirement. Another pod's 200 is insufficient.
	// The installation can override the function pod namespace.
	matches, err := f.KubeClient().CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("metadata.name", first).String(),
		LabelSelector: "functionName=" + fn + ",functionNamespace=" + ns.Name,
	})
	require.NoError(t, err)
	require.Len(t, matches.Items, 1)
	initial := matches.Items[0]
	pods := f.KubeClient().CoreV1().Pods(initial.Namespace)
	stop := route + "?stop=" + url.QueryEscape(first)
	require.Eventually(t, func() bool {
		current, err := pods.Get(ctx, first, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true
		}
		if err != nil {
			return false
		}
		if current.UID != initial.UID {
			return true
		}
		if current.DeletionTimestamp == nil {
			// The targeted process exits without returning an HTTP response.
			_, _, _ = router.Get(ctx, stop)
		}
		return false
	}, 90*time.Second, time.Second, "original runtime pod %s was not retired", first)
	router.GetEventually(t, ctx, route, func(status int, body string) bool {
		return status == 200 && strings.HasPrefix(body, "poolmgr-") && body != first
	})
}
