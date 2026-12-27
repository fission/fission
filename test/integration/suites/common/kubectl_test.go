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
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/test/integration/framework"
	"github.com/fission/fission/test/integration/testdata"
)

// TestKubectlApply corrects a broken source URL on the same Package,
// resets its failed status and invokes the rebuilt function.
func TestKubectlApply(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()

	f := framework.Connect(t)
	runtime := f.Images().RequireGo(t)
	builder := f.Images().RequireGoBuilder(t)

	ns := f.NewTestNamespace(t)
	envName := "go-kubectl-" + ns.ID
	pkgName := "pkg-kubectl-" + ns.ID
	fnName := "fn-kubectl-" + ns.ID

	// Use the framework's CreateEnv so the auto-wait for builder Endpoint
	// readiness covers the upcoming source-URL build.
	ns.CreateEnv(t, ctx, framework.EnvOptions{
		Name: envName, Image: runtime, Builder: builder, Period: 5,
	})

	// Stage the checked-in Go example as a deployment to obtain a real
	// tenant-scoped archive URL without triggering a second build.
	fixture := "source-" + ns.ID
	ns.CreatePackage(t, ctx, framework.PackageOptions{Name: fixture, Env: envName, Deploy: goSourceArchive(t)})
	source := ns.GetPackage(t, ctx, fixture).Spec.Deployment
	require.Equal(t, fv1.ArchiveTypeUrl, source.Type)
	require.NotEmpty(t, source.URL)
	// The local backend ends in ?id=<id> and S3 ends in the object key.
	// Keep the same tenant and host, but request an absent object.
	badURL := source.URL + ".missing"

	// Phase 1 — package with bad URL; build should fail.
	pkg := &fv1.Package{
		ObjectMeta: metav1.ObjectMeta{Name: pkgName, Namespace: ns.Name},
		Spec: fv1.PackageSpec{
			Environment: fv1.EnvironmentReference{Name: envName, Namespace: ns.Name},
			Source: fv1.Archive{
				Type: fv1.ArchiveTypeUrl,
				URL:  badURL,
			},
		},
	}
	created, err := f.FissionClient().CoreV1().Packages(ns.Name).Create(ctx, pkg, metav1.CreateOptions{})
	require.NoErrorf(t, err, "create package %q with bad URL", pkgName)
	t.Cleanup(func() {
		dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dcancel()
		_ = f.FissionClient().CoreV1().Packages(ns.Name).Delete(dctx, pkgName, metav1.DeleteOptions{})
	})
	t.Logf("package %q created with bad URL, generation=%d", created.Name, created.Generation)

	ns.WaitForPackageBuildStatus(t, ctx, pkgName, fv1.BuildStatusFailed, 3*time.Minute)

	// Phase 2 — patch URL to the working file. Re-fetch first so we
	// have the latest ResourceVersion, then update Spec.Source.URL.
	//
	// Critical: the buildermgr only triggers a (re)build when
	// Status.BuildStatus == "pending". We point Spec.Source.URL at the good URL
	// (spec Update) and then reset BuildStatus to pending through the /status
	// subresource (UpdateStatus). Both writes are conflict-retried because the
	// buildermgr updates the package status concurrently.
	pkgs := f.FissionClient().CoreV1().Packages(ns.Name)
	current, err := pkgs.Get(ctx, pkgName, metav1.GetOptions{})
	require.NoError(t, err)
	since := current.Status.LastUpdateTimestamp
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh, gerr := pkgs.Get(ctx, pkgName, metav1.GetOptions{})
		if gerr != nil {
			return gerr
		}
		fresh.Spec.Source.URL = source.URL
		_, uerr := pkgs.Update(ctx, fresh, metav1.UpdateOptions{})
		return uerr
	}), "update package %q spec to good URL", pkgName)
	require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh, gerr := pkgs.Get(ctx, pkgName, metav1.GetOptions{})
		if gerr != nil {
			return gerr
		}
		fresh.Status.BuildStatus = fv1.BuildStatusPending
		_, uerr := pkgs.UpdateStatus(ctx, fresh, metav1.UpdateOptions{})
		return uerr
	}), "reset package %q build status to pending", pkgName)

	// The invalid URL failed before compilation, so the Go build cache is still cold.
	ns.WaitForPackageRebuiltSince(t, ctx, pkgName, since, coldGoBuildTimeout)

	// Phase 3 — wire up a Function pointing at the fixed package, no
	// HTTPTrigger needed: the router exposes /fission-function/<fn>
	// internally, which is what `fission fn test` hits.
	ns.CreateFunction(t, ctx, framework.FunctionOptions{
		Name: fnName, Pkg: pkgName, Entrypoint: "Handler",
	})

	body := f.Router(t).GetEventually(t, ctx, "/fission-function/"+fnName,
		framework.BodyContains("Hello"))
	require.True(t, strings.Contains(body, "Hello"),
		"expected /fission-function/%s body to contain Hello, got %q", fnName, body)
}

// Store the fixture without compression and pad it past the CLI inline
// threshold so the builder has to fetch the archive by URL.
func goSourceArchive(t *testing.T) string {
	t.Helper()
	src, err := testdata.FS.ReadFile("go/hello_world/hello.go")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "source.zip")
	file, err := os.Create(path)
	require.NoError(t, err)
	zw := zip.NewWriter(file)
	header := &zip.FileHeader{Name: "hello.go", Method: zip.Store}
	header.SetMode(0o644)
	entry, err := zw.CreateHeader(header)
	require.NoError(t, err)
	_, err = entry.Write(src)
	require.NoError(t, err)
	_, err = entry.Write([]byte("\n//" + strings.Repeat(" ", int(fv1.ArchiveLiteralSizeLimit)) + "\n"))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	require.NoError(t, file.Close())
	return path
}
