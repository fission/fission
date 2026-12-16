// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package common_test

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/test/integration/framework"
	"github.com/fission/fission/test/integration/testdata"
)

// A fresh Go builder compiles the standard library for plugin mode.
// Concurrent cold builds on CI runners can exceed the default three minutes.
const coldGoBuildTimeout = 5 * time.Minute

// TestGoEnv is the Go port of test/tests/test_environments/test_go_env.sh.
// Two scenarios share one Environment + builder:
//
//  1. Single-file source: hello.go returns "Hello, world!". Build it,
//     wire up both a poolmgr fn and a newdeploy fn pointing at the same
//     package, hit each via HTTP and assert "Hello".
//  2. Multi-file Go module: zip up module-example/ (main.go + go.mod +
//     go.sum and a file proxy for example.org/stringutil), build it, swap both
//     fns to the new package via `fn update --pkg`, and assert "Vendor".
//
// Two consecutive package builds + a go-mod download in CI; budget the
// test ctx accordingly.
func TestGoEnv(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	f := framework.Connect(t)
	runtime := f.Images().RequireGo(t)
	builder := f.Images().RequireGoBuilder(t)

	ns := f.NewTestNamespace(t)
	envName := "go-" + ns.ID
	fnPM := "fn-go-pm-" + ns.ID
	fnND := "fn-go-nd-" + ns.ID

	// CreateEnv pre-waits for builder + runtime pods Ready when Builder
	// is set, so the immediate-next package build won't race the fetcher.
	ns.CreateEnv(t, ctx, framework.EnvOptions{
		Name: envName, Image: runtime, Builder: builder, Period: 5,
	})

	// Phase 1 — single-file source.
	pkgV1 := "go-pkg-v1-" + ns.ID
	helloPath := framework.WriteTestData(t, "go/hello_world/hello.go")
	ns.CreatePackage(t, ctx, framework.PackageOptions{
		Name: pkgV1, Env: envName, Src: helloPath,
	})
	ns.WaitForPackageBuildStatus(t, ctx, pkgV1, fv1.BuildStatusSucceeded, coldGoBuildTimeout)

	ns.CreateFunction(t, ctx, framework.FunctionOptions{
		Name: fnPM, Env: envName, Pkg: pkgV1, Entrypoint: "Handler",
	})
	ns.CreateFunction(t, ctx, framework.FunctionOptions{
		Name: fnND, Env: envName, Pkg: pkgV1, Entrypoint: "Handler",
		ExecutorType: "newdeploy",
	})
	ns.CreateRoute(t, ctx, framework.RouteOptions{Function: fnPM, URL: "/" + fnPM, Method: "GET"})
	ns.CreateRoute(t, ctx, framework.RouteOptions{Function: fnND, URL: "/" + fnND, Method: "GET"})

	bodyPM := f.Router(t).GetEventually(t, ctx, "/"+fnPM, framework.BodyContains("Hello"))
	require.Contains(t, bodyPM, "Hello")
	bodyND := f.Router(t).GetEventually(t, ctx, "/"+fnND, framework.BodyContains("Hello"))
	require.Contains(t, bodyND, "Hello")

	// Phase 2 exercises the normal Go builder with a local module proxy.
	// The package still requires a module download and checksum validation.
	pkgV2 := "go-pkg-v2-" + ns.ID
	modZip := zipModuleExample(t)
	ns.CreatePackage(t, ctx, framework.PackageOptions{
		Name: pkgV2, Env: envName, Src: modZip, BuildCmd: "sh build.sh",
	})
	ns.WaitForPackageBuildSucceeded(t, ctx, pkgV2)

	ns.CLI(t, ctx, "fn", "update", "--name", fnPM, "--pkg", pkgV2)
	ns.CLI(t, ctx, "fn", "update", "--name", fnND, "--pkg", pkgV2)

	bodyPM = f.Router(t).GetEventually(t, ctx, "/"+fnPM, framework.BodyContains("Vendor"))
	require.Contains(t, bodyPM, "Vendor")
	bodyND = f.Router(t).GetEventually(t, ctx, "/"+fnND, framework.BodyContains("Vendor"))
	require.Contains(t, bodyND, "Vendor")
}

// zipModuleExample includes a one-version file proxy so the builder needs
// no external DNS or network access. Store module files with a .txt suffix
// because go:embed skips nested modules.
func zipModuleExample(t *testing.T) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "module.zip")
	out, err := os.Create(dst)
	require.NoError(t, err)
	defer out.Close()
	zw := zip.NewWriter(out)
	add := func(z *zip.Writer, name string, data []byte) {
		t.Helper()
		w, err := z.Create(name)
		require.NoError(t, err)
		_, err = w.Write(data)
		require.NoError(t, err)
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := testdata.FS.ReadFile("go/module_example/" + name)
		require.NoError(t, err)
		return data
	}
	add(zw, "main.go", read("main.go"))
	add(zw, "go.mod", read("go.mod.txt"))
	add(zw, "go.sum", read("go.sum.txt"))
	add(zw, "build.sh", read("build.sh"))
	const prefix = "proxy/example.org/stringutil/@v/v1.0.0"
	mod := read("dependency/go.mod.txt")
	add(zw, prefix+".mod", mod)
	add(zw, prefix+".info", []byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
	archive, err := zw.Create(prefix + ".zip")
	require.NoError(t, err)
	module := zip.NewWriter(archive)
	add(module, "example.org/stringutil@v1.0.0/go.mod", mod)
	add(module, "example.org/stringutil@v1.0.0/reverse.go", read("dependency/reverse.go.txt"))
	require.NoError(t, module.Close())
	require.NoError(t, zw.Close())
	return dst
}
