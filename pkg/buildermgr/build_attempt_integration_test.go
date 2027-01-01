// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package buildermgr

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensions "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/fetcher"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

func TestBuildAttemptAPI(t *testing.T) {
	data, err := os.ReadFile("../../crds/v1/fission.io_packages.yaml")
	require.NoError(t, err)
	for _, schema := range []string{"current", "attempt-only", "legacy"} {
		t.Run(schema, func(t *testing.T) {
			var crd apiextensions.CustomResourceDefinition
			require.NoError(t, yaml.Unmarshal(data, &crd))
			fields := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"].Properties
			require.Contains(t, fields, "buildAttemptID")
			require.Contains(t, fields, "buildRequestID")
			require.Contains(t, fields, "readinessReferenceVersions")
			if schema != "current" {
				delete(fields, "buildRequestID")
				delete(fields, "readinessReferenceVersions")
			}
			if schema == "legacy" {
				delete(fields, "buildAttemptID")
			}
			cluster := &envtest.Environment{CRDs: []*apiextensions.CustomResourceDefinition{&crd}}
			cfg, err := cluster.Start()
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, cluster.Stop()) })
			fc, err := versioned.NewForConfig(cfg)
			require.NoError(t, err)
			ctx := t.Context()
			logger := loggerfactory.GetLogger()
			client := fc.CoreV1().Packages("default")
			// The API accepts a DNS subdomain longer than the CLI label limit.
			longName := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 61)
			longPkg, err := client.Create(ctx, sourcePkg(longName, fv1.BuildStatusPending), metav1.CreateOptions{})
			require.NoError(t, err)
			name := sourceFilename(longPkg.Name)
			assert.LessOrEqual(t, len(name)+len("-abcdef"), 255)
			assert.LessOrEqual(t, len(name)+len(".tmp"), 255)
			assert.NotEqual(t, name, sourceFilename(longPkg.Name))

			pkg, err := client.Create(ctx, sourcePkg("attempt", fv1.BuildStatusPending), metav1.CreateOptions{})
			require.NoError(t, err)
			pkg, err = setInitialBuildStatus(ctx, fc, pkg)
			require.NoError(t, err)
			require.NotNil(t, pkg)
			require.Equal(t, fv1.BuildStatusPending, pkg.Status.BuildStatus)
			if schema == "current" {
				require.NotEmpty(t, pkg.Status.BuildRequestID)
			} else {
				require.Empty(t, pkg.Status.BuildRequestID)
			}
			first, err := updatePackage(ctx, logger, fc, pkg, fv1.BuildStatusRunning, "", nil)
			require.NoError(t, err)
			require.NotNil(t, first)
			require.Equal(t, pkg.Status.BuildRequestID, first.Status.BuildRequestID)
			if schema == "legacy" {
				require.Empty(t, first.Status.BuildAttemptID)
			} else {
				require.NotEmpty(t, first.Status.BuildAttemptID)
			}
			pending, err := updatePackage(ctx, logger, fc, first, fv1.BuildStatusPending, "", nil)
			require.NoError(t, err)
			require.NotNil(t, pending)
			second, err := updatePackage(ctx, logger, fc, pending, fv1.BuildStatusRunning, "", nil)
			require.NoError(t, err)
			require.NotNil(t, second)
			require.Equal(t, pending.Status.BuildRequestID, second.Status.BuildRequestID)
			if schema == "current" {
				require.NotEqual(t, first.Status.BuildRequestID, second.Status.BuildRequestID)
				old, err := currentBuild(ctx, fc, first)
				require.NoError(t, err)
				require.Nil(t, old)
			}
			require.NotEqual(t, first.ResourceVersion, second.ResourceVersion)
			upload := &fetcher.ArchiveUploadResponse{ArchiveDownloadUrl: "http://example/result.zip"}
			stale, err := publishDeployment(ctx, fc, first, upload)
			require.NoError(t, err)
			require.Nil(t, stale)
			published, err := publishDeployment(ctx, fc, second, upload)
			require.NoError(t, err)
			require.NotNil(t, published)
			require.NotEqual(t, second.ResourceVersion, published.ResourceVersion)
			late, err := updatePackage(ctx, logger, fc, first, fv1.BuildStatusFailed, "old", nil)
			require.NoError(t, err)
			require.Nil(t, late)
			done, err := updatePackage(ctx, logger, fc, published, fv1.BuildStatusSucceeded, "", upload)
			require.NoError(t, err)
			require.NotNil(t, done)
			assert.Empty(t, done.Status.BuildAttemptID)
			require.True(t, readinessPending(done))
			if schema == "current" {
				assert.Equal(t, []string{published.ResourceVersion}, done.Status.ReadinessReferenceVersions)
			} else {
				assert.Empty(t, done.Status.ReadinessReferenceVersions)
			}
			assert.Equal(t, pending.Status.BuildRequestID, done.Status.BuildRequestID)
			assert.Equal(t, fv1.BuildStatusSucceeded, done.Status.BuildStatus)
			assert.Equal(t, upload.ArchiveDownloadUrl, done.Spec.Deployment.URL)

			// A deployment edit does not change PackageContentHash for
			// source packages. It must still invalidate a pending success.
			third, err := updatePackage(ctx, logger, fc, done, fv1.BuildStatusRunning, "", nil)
			require.NoError(t, err)
			require.NotNil(t, third)
			edit := third.DeepCopy()
			edit.Spec.Deployment.URL = "http://example/replacement.zip"
			_, err = client.Update(ctx, edit, metav1.UpdateOptions{})
			require.NoError(t, err)
			stale, err = updatePackage(ctx, logger, fc, third, fv1.BuildStatusSucceeded, "", upload)
			require.NoError(t, err)
			require.Nil(t, stale, "must not certify a replacement deployment")
		})
	}
}

func TestFunctionPublicationAPI(t *testing.T) {
	cluster := &envtest.Environment{CRDDirectoryPaths: []string{"../../crds/v1"}, ErrorIfCRDPathMissing: true}
	cfg, err := cluster.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cluster.Stop()) })
	fc, err := versioned.NewForConfig(cfg)
	require.NoError(t, err)
	ctx := t.Context()
	pkg, err := fc.CoreV1().Packages("default").Create(ctx, sourcePkg("source", fv1.BuildStatusRunning), metav1.CreateOptions{})
	require.NoError(t, err)
	r := newTestPackageReconciler(t, fc)
	functions := fc.CoreV1().Functions(pkg.Namespace)
	for _, winner := range []string{"status", "edit", "both"} {
		t.Run("baseline-"+winner, func(t *testing.T) {
			testInitialBaseline(t, fc, winner)
		})
	}
	t.Run("readiness recovery", func(t *testing.T) {
		testReadinessRecovery(t, fc)
	})
	t.Run("deployment edits", func(t *testing.T) {
		testDeploymentEdits(t, fc)
	})
	for _, name := range []string{"generation", "conflict"} {
		t.Run(name, func(t *testing.T) {
			fn := fnForPkg(name, pkg.Name, "1", nil)
			fn.Spec.Environment = pkg.Spec.Environment
			created, err := functions.Create(ctx, fn, metav1.CreateOptions{})
			require.NoError(t, err)
			require.NoError(t, markFunctionsForPackage(ctx, r.logger, fc, []fv1.Function{*created}, pkg, true))
			listed, err := functions.Get(ctx, name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Len(t, listed.Status.Conditions, 2)
			if name == "conflict" {
				edit := listed.DeepCopy()
				edit.Labels = map[string]string{"keep": "yes"}
				_, err = functions.Update(ctx, edit, metav1.UpdateOptions{})
				require.NoError(t, err)
			}
			items := []fv1.Function{*listed}
			n, err := r.restampReferencingFunctions(ctx, pkg, items, false)
			require.NoError(t, err)
			require.Equal(t, 1, n)
			require.NoError(t, markFunctionsForPackage(ctx, r.logger, fc, items, pkg, true))
			got, err := functions.Get(ctx, name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Greater(t, got.Generation, listed.Generation)
			assert.Equal(t, pkg.ResourceVersion, got.Spec.Package.PackageRef.ResourceVersion)
			if name == "conflict" {
				assert.Equal(t, "yes", got.Labels["keep"])
			}
			require.Len(t, got.Status.Conditions, 2)
			for _, c := range got.Status.Conditions {
				assert.Equal(t, got.Generation, c.ObservedGeneration, c.Type)
				assert.Equal(t, metav1.ConditionTrue, c.Status)
			}
		})
	}
}

func testDeploymentEdits(t *testing.T, fc versioned.Interface) {
	t.Helper()
	ctx := t.Context()
	packages := fc.CoreV1().Packages("default")
	functions := fc.CoreV1().Functions("default")
	initial := ociPkg("deployment", digestA, "")
	initial.ResourceVersion = ""
	pkg, err := packages.Create(ctx, initial, metav1.CreateOptions{})
	require.NoError(t, err)
	pkg, err = setInitialBuildStatus(ctx, fc, pkg)
	require.NoError(t, err)
	require.NotNil(t, pkg)
	fn := fnForPkg("consumer", pkg.Name, pkg.ResourceVersion, nil)
	fn.Spec.Environment = pkg.Spec.Environment
	_, err = functions.Create(ctx, fn, metav1.CreateOptions{})
	require.NoError(t, err)
	for _, archive := range []fv1.Archive{ociPkg("p", digestB, "").Spec.Deployment, {}, initial.Spec.Deployment} {
		pkg.Spec.Deployment = archive
		edit, err := packages.Update(ctx, pkg, metav1.UpdateOptions{})
		require.NoError(t, err)
		r := newTestPackageReconciler(t, fc, edit.DeepCopy())
		result, err := r.Reconcile(ctx, ctrl.Request{Name: edit.Name, Namespace: edit.Namespace})
		require.NoError(t, err)
		require.Empty(t, result)
		pkg, err = packages.Get(ctx, edit.Name, metav1.GetOptions{})
		require.NoError(t, err)
		got, err := functions.Get(ctx, fn.Name, metav1.GetOptions{})
		require.NoError(t, err)
		if archive.IsEmpty() {
			require.Equal(t, fv1.BuildStatusFailed, pkg.Status.BuildStatus)
			assert.Equal(t, fn.Spec.Package.PackageRef.ResourceVersion, got.Spec.Package.PackageRef.ResourceVersion)
		} else {
			require.Equal(t, fv1.BuildStatusNone, pkg.Status.BuildStatus)
			assert.Equal(t, edit.ResourceVersion, got.Spec.Package.PackageRef.ResourceVersion)
		}
		ready := conditions.Find(pkg.Status.Conditions, fv1.PackageConditionReady)
		require.NotNil(t, ready)
		assert.Equal(t, pkg.Generation, ready.ObservedGeneration)
		assert.Equal(t, !archive.IsEmpty(), ready.Status == metav1.ConditionTrue)
		for _, kind := range []string{fv1.FunctionConditionReady, fv1.FunctionConditionPackageReady} {
			c := conditions.Find(got.Status.Conditions, kind)
			require.NotNil(t, c)
			assert.Equal(t, got.Generation, c.ObservedGeneration)
			assert.Equal(t, ready.Status, c.Status)
		}
		fn = got
	}
}

func testReadinessRecovery(t *testing.T, fc versioned.Interface) {
	t.Helper()
	ctx := t.Context()
	packages := fc.CoreV1().Packages("default")
	functions := fc.CoreV1().Functions("default")
	initial := ociPkg("resume", digestA, "")
	initial.ResourceVersion = ""
	created, err := packages.Create(ctx, initial, metav1.CreateOptions{})
	require.NoError(t, err)
	// Simulate a process stopping immediately after recording the result.
	done, err := updatePackage(ctx, loggerfactory.GetLogger(), fc, created, fv1.BuildStatusNone, "", nil)
	require.NoError(t, err)
	require.NotNil(t, done)
	require.True(t, readinessPending(done))
	fn := fnForPkg("recover", done.Name, created.ResourceVersion, nil)
	fn.Spec.Environment = created.Spec.Environment
	_, err = functions.Create(ctx, fn, metav1.CreateOptions{})
	require.NoError(t, err)
	r := newTestPackageReconciler(t, fc, done.DeepCopy())
	_, err = r.Reconcile(ctx, ctrl.Request{Name: done.Name, Namespace: done.Namespace})
	require.NoError(t, err)
	got, err := functions.Get(ctx, fn.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionConditionPackageReady))
	clean, err := packages.Get(ctx, done.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.False(t, readinessPending(clean))
	assert.Empty(t, clean.Status.ReadinessReferenceVersions)

	// An old controller cannot acknowledge a newer result.
	again, err := updatePackage(ctx, loggerfactory.GetLogger(), fc, clean, fv1.BuildStatusFailed, "new", nil)
	require.NoError(t, err)
	require.NotNil(t, again)
	err = r.publishReadiness(ctx, done, nil)
	require.True(t, apierrors.IsConflict(err))
	latest, err := packages.Get(ctx, done.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.True(t, readinessPending(latest))
	assert.Equal(t, again.ResourceVersion, latest.ResourceVersion)
}

// An external status writer or a spec edit can beat the first reconcile.
// The first observed deployment must still be the comparison point.
func testInitialBaseline(t *testing.T, fc versioned.Interface, winner string) {
	t.Helper()
	ctx := t.Context()
	packages := fc.CoreV1().Packages("default")
	functions := fc.CoreV1().Functions("default")
	initial := ociPkg("baseline-"+winner, digestA, "")
	initial.ResourceVersion = ""
	observed, err := packages.Create(ctx, initial, metav1.CreateOptions{})
	require.NoError(t, err)
	require.Empty(t, observed.Status.BuildStatus)
	fn := fnForPkg("consumer-"+winner, observed.Name, observed.ResourceVersion, nil)
	fn.Spec.Environment = observed.Spec.Environment
	_, err = functions.Create(ctx, fn, metav1.CreateOptions{})
	require.NoError(t, err)
	live := observed.DeepCopy()
	if winner != "edit" {
		live.Status.BuildStatus = fv1.BuildStatusNone
		live.Status.BuildLog = "external"
		live, err = packages.UpdateStatus(ctx, live, metav1.UpdateOptions{})
		require.NoError(t, err)
	}
	edit := func(pkg *fv1.Package) *fv1.Package {
		pkg.Spec.Deployment = ociPkg("p", digestB, "").Spec.Deployment
		saved, err := packages.Update(ctx, pkg, metav1.UpdateOptions{})
		require.NoError(t, err)
		return saved
	}
	if winner != "status" {
		edit(live)
	}
	_, err = setInitialBuildStatus(ctx, fc, observed)
	require.NoError(t, err)
	live, err = packages.Get(ctx, observed.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, PackageContentHash(initial.Spec), live.Status.ContentHash)
	if winner != "edit" {
		assert.Equal(t, "external", live.Status.BuildLog)
	}
	if winner == "status" {
		live = edit(live)
	}
	r := newTestPackageReconciler(t, fc, live.DeepCopy())
	_, err = r.Reconcile(ctx, ctrl.Request{Name: live.Name, Namespace: live.Namespace})
	require.NoError(t, err)
	got, err := functions.Get(ctx, fn.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, live.ResourceVersion, got.Spec.Package.PackageRef.ResourceVersion)
}
