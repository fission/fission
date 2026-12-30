// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package _package

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/driver/dummy"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestValidateArchiveSources(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		code        string
		srcFiles    []string
		deployFiles []string
		ociImage    string
		srcOCI      string
		wantErr     bool
	}{
		{name: "oci only", ociImage: "ghcr.io/x/y:v1"},
		{name: "deploy only", deployFiles: []string{"a.zip"}},
		{name: "src only", srcFiles: []string{"src.zip"}},
		{name: "code only", code: "hello.js"},
		{name: "none", wantErr: true},
		{name: "oci plus code", code: "hello.js", ociImage: "ghcr.io/x/y:v1", wantErr: true},
		{name: "oci plus deploy", deployFiles: []string{"a.zip"}, ociImage: "ghcr.io/x/y:v1", wantErr: true},
		{name: "oci plus src", srcFiles: []string{"src.zip"}, ociImage: "ghcr.io/x/y:v1", wantErr: true},
		{name: "srcoci only", srcOCI: "ghcr.io/x/src:v1"},
		{name: "srcoci plus deploy", deployFiles: []string{"a.zip"}, srcOCI: "ghcr.io/x/src:v1"},
		{name: "srcoci plus src", srcFiles: []string{"src.zip"}, srcOCI: "ghcr.io/x/src:v1", wantErr: true},
		{name: "srcoci plus code", code: "hello.js", srcOCI: "ghcr.io/x/src:v1", wantErr: true},
		{name: "srcoci plus oci", ociImage: "ghcr.io/x/y:v1", srcOCI: "ghcr.io/x/src:v1", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateArchiveSources(tc.code, tc.srcFiles, tc.deployFiles, tc.ociImage, tc.srcOCI)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestCreatePackageOCI proves --oci builds the Deployment archive inline with
// no file globbing, zipping, or upload (the fake clientset is the only
// dependency touched), per RFC-0001 Phase 1.
func TestCreatePackageOCI(t *testing.T) {
	fc := fissionfake.NewSimpleClientset() //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}
	in := dummy.TestFlagSet()

	meta, err := CreatePackage(in, client, "oci-pkg", "default", "node-env",
		nil, nil, "", "", "", false, "default", "ghcr.io/example/hello-code:v1")
	require.NoError(t, err)
	require.NotNil(t, meta)

	pkg, err := fc.CoreV1().Packages("default").Get(t.Context(), "oci-pkg", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, fv1.ArchiveTypeOCI, pkg.Spec.Deployment.Type)
	require.NotNil(t, pkg.Spec.Deployment.OCI)
	assert.Equal(t, "ghcr.io/example/hello-code:v1", pkg.Spec.Deployment.OCI.Image)
	assert.Empty(t, pkg.Spec.Deployment.URL)
	assert.Empty(t, pkg.Spec.Deployment.Literal)
	assert.True(t, pkg.Spec.Source.IsEmpty(), "source archive must stay empty for --oci")
}

// TestCreatePackageOCIGeneratedName checks the package name derives from the
// image when --name is omitted.
func TestCreatePackageOCIGeneratedName(t *testing.T) {
	fc := fissionfake.NewSimpleClientset() //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}
	in := dummy.TestFlagSet()

	meta, err := CreatePackage(in, client, "", "default", "node-env",
		nil, nil, "", "", "", false, "default", "ghcr.io/example/hello-code:v1")
	require.NoError(t, err)
	assert.Contains(t, meta.Name, "hello-code")
}

// TestGetDeployOCIRefusesCleanly pins the fix for a nil-reader panic: a
// package whose deployment archive is an OCI image has no downloadable
// archive, so `package getdeploy` must return a clear error naming the image
// instead of crashing.
func TestGetDeployOCIRefusesCleanly(t *testing.T) {
	pkg := &fv1.Package{
		Name: "oci-pkg", Namespace: "default",
		Spec: fv1.PackageSpec{
			Deployment: fv1.Archive{
				Type: fv1.ArchiveTypeOCI,
				OCI:  &fv1.OCIArchive{Image: "ghcr.io/example/hello-code:v1"},
			},
		},
	}
	fc := fissionfake.NewSimpleClientset(pkg) //nolint:staticcheck
	cmd.ResetClientsetForTest()
	cmd.SetClientset(cmd.Client{FissionClientSet: fc, Namespace: "default"})
	t.Cleanup(cmd.ResetClientsetForTest)

	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgName, "oci-pkg")

	err := GetDeploy(in)
	require.Error(t, err, "getdeploy on an OCI package must error, not panic")
	assert.Contains(t, err.Error(), "ghcr.io/example/hello-code:v1")
	assert.Contains(t, err.Error(), "no downloadable archive")
}

// TestUpdatePackageOCI covers `package update --oci`: the deployment archive
// is replaced wholesale (literal/url/checksum cleared), the source archive
// survives, and a stale build status from the package's previous life (a
// failed source build, say) resets to none — the fetcher refuses to serve a
// package whose status is failed/pending/running.
func TestUpdatePackageOCI(t *testing.T) {
	pkg := &fv1.Package{
		Name: "conv-pkg", Namespace: "default",
		Spec: fv1.PackageSpec{
			Environment: fv1.EnvironmentReference{Name: "python", Namespace: "default"},
			Source:      fv1.Archive{Type: fv1.ArchiveTypeUrl, URL: "http://storage/src.zip"},
			Deployment: fv1.Archive{
				Type:     fv1.ArchiveTypeUrl,
				URL:      "http://storage/deploy.zip",
				Checksum: fv1.Checksum{Type: fv1.ChecksumTypeSHA256, Sum: "abc"},
			},
		},
		Status: fv1.PackageStatus{BuildStatus: fv1.BuildStatusFailed, BuildLog: "boom"},
	}
	fc := fissionfake.NewSimpleClientset(pkg) //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}

	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgOCI, "ghcr.io/example/hello-code:v2")

	_, err := UpdatePackage(in, client, "", pkg.DeepCopy())
	require.NoError(t, err)

	got, err := fc.CoreV1().Packages("default").Get(t.Context(), "conv-pkg", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, fv1.ArchiveTypeOCI, got.Spec.Deployment.Type)
	require.NotNil(t, got.Spec.Deployment.OCI)
	assert.Equal(t, "ghcr.io/example/hello-code:v2", got.Spec.Deployment.OCI.Image)
	assert.Empty(t, got.Spec.Deployment.URL, "the old deploy URL must be cleared")
	assert.Empty(t, got.Spec.Deployment.Checksum.Sum, "the old checksum must be cleared")
	assert.Equal(t, "http://storage/src.zip", got.Spec.Source.URL, "the source archive must survive")
	assert.Equal(t, fv1.BuildStatusNone, got.Status.BuildStatus,
		"a stale failed status must reset so the fetcher serves the OCI package")
}

// TestUpdatePackageOCIMutualExclusion pins the flag guard.
func TestUpdatePackageOCIMutualExclusion(t *testing.T) {
	pkg := &fv1.Package{
		Name: "conv-pkg", Namespace: "default",
		Spec: fv1.PackageSpec{Environment: fv1.EnvironmentReference{Name: "python", Namespace: "default"}},
	}
	fc := fissionfake.NewSimpleClientset(pkg) //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}

	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgOCI, "ghcr.io/example/hello-code:v2")
	in.SetString(flagkey.PkgCode, "hello.py")

	_, err := UpdatePackage(in, client, "", pkg.DeepCopy())
	require.Error(t, err, "--oci combined with --code must be rejected")
}

func TestIsClusterLocalRef(t *testing.T) {
	cases := map[string]bool{
		"test-registry.default.svc.cluster.local:5000/x/y:v1": true,
		"registry.fission.svc:5000/x":                         true,
		"ghcr.io/org/pkg:v1":                                  false,
		"localhost:30500/x:v1":                                false,
		"10.0.0.5:5000/x":                                     false,
	}
	for ref, want := range cases {
		if got := isClusterLocalRef(ref); got != want {
			t.Errorf("isClusterLocalRef(%q) = %v, want %v", ref, got, want)
		}
	}
}

func TestSplitImageDigest(t *testing.T) {
	cases := []struct{ in, image, digest string }{
		{"ghcr.io/org/pkg:v1", "ghcr.io/org/pkg:v1", ""},
		{"ghcr.io/org/pkg:v1@sha256:abc123", "ghcr.io/org/pkg:v1", "sha256:abc123"},
		{"ghcr.io/org/pkg@sha256:abc123", "ghcr.io/org/pkg", "sha256:abc123"},
		{"localhost:30500/p:tag", "localhost:30500/p:tag", ""},
	}
	for _, tc := range cases {
		image, digest := splitImageDigest(tc.in)
		if image != tc.image || digest != tc.digest {
			t.Errorf("splitImageDigest(%q) = (%q,%q), want (%q,%q)", tc.in, image, digest, tc.image, tc.digest)
		}
	}
}

// TestCreatePackageDeploySecret proves --deploysecret attaches the RFC-0031
// SecretRef to a URL deploy archive WITHOUT the anonymous checksum-generation
// download (the URL here resolves nowhere, so any download attempt would
// fail the create).
func TestCreatePackageDeploySecret(t *testing.T) {
	fc := fissionfake.NewSimpleClientset() //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}
	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgDeploySecret, "artifactory-creds")

	_, err := CreatePackage(in, client, "auth-pkg", "default", "node-env",
		nil, []string{"https://repo.example.invalid/a.zip"}, "", "", "", false, "default", "")
	require.NoError(t, err)

	pkg, err := fc.CoreV1().Packages("default").Get(t.Context(), "auth-pkg", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, fv1.ArchiveTypeUrl, pkg.Spec.Deployment.Type)
	require.NotNil(t, pkg.Spec.Deployment.SecretRef)
	assert.Equal(t, "artifactory-creds", pkg.Spec.Deployment.SecretRef.Name)
	assert.Empty(t, pkg.Spec.Deployment.Checksum.Sum, "no anonymous checksum download for credentialed URLs")
}

// TestCreatePackageDeploySecretExplicitChecksum keeps a user-pinned checksum.
func TestCreatePackageDeploySecretExplicitChecksum(t *testing.T) {
	fc := fissionfake.NewSimpleClientset() //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}
	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgDeploySecret, "creds")
	sum := strings.Repeat("a", 64)
	in.SetString(flagkey.PkgDeployChecksum, sum)

	_, err := CreatePackage(in, client, "auth-pkg2", "default", "node-env",
		nil, []string{"https://repo.example.invalid/a.zip"}, "", "", "", false, "default", "")
	require.NoError(t, err)

	pkg, err := fc.CoreV1().Packages("default").Get(t.Context(), "auth-pkg2", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, sum, pkg.Spec.Deployment.Checksum.Sum)
	require.NotNil(t, pkg.Spec.Deployment.SecretRef)
}

// TestCreatePackageSecretRequiresURL pins that credential flags refuse local
// files: those upload to storagesvc, whose internal HMAC transport must never
// mix with external credentials.
func TestCreatePackageSecretRequiresURL(t *testing.T) {
	fc := fissionfake.NewSimpleClientset() //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}
	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgDeploySecret, "creds")

	_, err := CreatePackage(in, client, "auth-pkg3", "default", "node-env",
		nil, []string{"local.zip"}, "", "", "", false, "default", "")
	require.ErrorContains(t, err, flagkey.PkgDeploySecret)
}

// TestCreatePackageSrcSecret covers the source-archive variant (builder path).
func TestCreatePackageSrcSecret(t *testing.T) {
	fc := fissionfake.NewSimpleClientset() //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}
	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgSrcSecret, "src-creds")

	_, err := CreatePackage(in, client, "auth-src-pkg", "default", "node-env",
		[]string{"https://repo.example.invalid/src.zip"}, nil, "", "", "", false, "default", "")
	require.NoError(t, err)

	pkg, err := fc.CoreV1().Packages("default").Get(t.Context(), "auth-src-pkg", metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, pkg.Spec.Source.SecretRef)
	assert.Equal(t, "src-creds", pkg.Spec.Source.SecretRef.Name)
	assert.Equal(t, fv1.BuildStatusPending, pkg.Status.BuildStatus)
}

// TestCreatePackageSrcOCI proves --srcoci builds a Source OCI archive and
// queues a build (RFC-0031 phase 2).
func TestCreatePackageSrcOCI(t *testing.T) {
	fc := fissionfake.NewSimpleClientset() //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}
	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgSrcOCI, "ghcr.io/example/hello-src:v1")

	_, err := CreatePackage(in, client, "srcoci-pkg", "default", "node-env",
		nil, nil, "", "", "", false, "default", "")
	require.NoError(t, err)

	pkg, err := fc.CoreV1().Packages("default").Get(t.Context(), "srcoci-pkg", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, fv1.ArchiveTypeOCI, pkg.Spec.Source.Type)
	require.NotNil(t, pkg.Spec.Source.OCI)
	assert.Equal(t, "ghcr.io/example/hello-src:v1", pkg.Spec.Source.OCI.Image)
	assert.True(t, pkg.Spec.Deployment.IsEmpty(), "deployment stays empty until the builder writes it")
	assert.Equal(t, fv1.BuildStatusPending, pkg.Status.BuildStatus, "a source archive means the builder must run")
}

// TestCreatePackageSrcOCIWithDeployIsPending pins RFC-0031 phase 2 + review
// finding #6: a package with both a registry source (--srcoci) and a deploy
// archive must record BuildStatusPending — a source means the builder runs,
// and the deploy block must not overwrite that with None.
func TestCreatePackageSrcOCIWithDeployIsPending(t *testing.T) {
	fc := fissionfake.NewSimpleClientset() //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}
	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgSrcOCI, "ghcr.io/example/hello-src:v1")
	in.SetBool(flagkey.PkgInsecure, true) // skip the anonymous checksum download for the deploy URL

	_, err := CreatePackage(in, client, "srcoci-deploy-pkg", "default", "node-env",
		nil, []string{"https://repo.example.invalid/a.zip"}, "", "", "", false, "default", "")
	require.NoError(t, err)

	pkg, err := fc.CoreV1().Packages("default").Get(t.Context(), "srcoci-deploy-pkg", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, fv1.ArchiveTypeOCI, pkg.Spec.Source.Type)
	assert.Equal(t, fv1.BuildStatusPending, pkg.Status.BuildStatus,
		"a source archive means the builder must run; the deploy block must not force None")
}

// TestUpdatePackageSrcSecretRequeuesBuild pins review finding #4: rotating the
// source credential re-queues a failed build (SecretRef is excluded from the
// content hash, so nothing else would).
func TestUpdatePackageSrcSecretRequeuesBuild(t *testing.T) {
	pkg := &fv1.Package{
		Name: "reb-pkg", Namespace: "default",
		Spec: fv1.PackageSpec{
			Environment: fv1.EnvironmentReference{Name: "python", Namespace: "default"},
			Source: fv1.Archive{
				Type:      fv1.ArchiveTypeUrl,
				URL:       "https://repo.example.invalid/src.zip",
				SecretRef: &apiv1.LocalObjectReference{Name: "wrong-creds"},
			},
		},
		Status: fv1.PackageStatus{BuildStatus: fv1.BuildStatusFailed, BuildLog: "401"},
	}
	fc := fissionfake.NewSimpleClientset(pkg) //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}

	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgSrcSecret, "correct-creds")

	_, err := UpdatePackage(in, client, "", pkg.DeepCopy())
	require.NoError(t, err)

	got, err := fc.CoreV1().Packages("default").Get(t.Context(), "reb-pkg", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "correct-creds", got.Spec.Source.SecretRef.Name)
	assert.Equal(t, fv1.BuildStatusPending, got.Status.BuildStatus,
		"rotating the source credential must re-queue the failed build")
}

// TestUpdatePackageDeploySecretRotate rotates the credential on an existing
// url package without re-specifying the archive.
func TestUpdatePackageDeploySecretRotate(t *testing.T) {
	pkg := &fv1.Package{
		Name: "rot-pkg", Namespace: "default",
		Spec: fv1.PackageSpec{
			Environment: fv1.EnvironmentReference{Name: "node", Namespace: "default"},
			Deployment: fv1.Archive{
				Type:      fv1.ArchiveTypeUrl,
				URL:       "https://repo.example.invalid/a.zip",
				SecretRef: &apiv1.LocalObjectReference{Name: "creds-v1"},
			},
		},
		Status: fv1.PackageStatus{BuildStatus: fv1.BuildStatusSucceeded},
	}
	fc := fissionfake.NewSimpleClientset(pkg) //nolint:staticcheck
	client := cmd.Client{FissionClientSet: fc, Namespace: "default"}

	in := dummy.TestFlagSet()
	in.SetString(flagkey.PkgDeploySecret, "creds-v2")

	_, err := UpdatePackage(in, client, "", pkg.DeepCopy())
	require.NoError(t, err)

	got, err := fc.CoreV1().Packages("default").Get(t.Context(), "rot-pkg", metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, got.Spec.Deployment.SecretRef)
	assert.Equal(t, "creds-v2", got.Spec.Deployment.SecretRef.Name)
	assert.Equal(t, "https://repo.example.invalid/a.zip", got.Spec.Deployment.URL, "url untouched")
}

func TestPackageUpdateTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*fv1.Package)
	}{
		{"replacement", func(p *fv1.Package) { p.UID = "replacement" }},
		{"spec edit", func(p *fv1.Package) { p.Generation++; p.Spec.BuildCommand = "other" }},
		{"deletion", func(p *fv1.Package) { now := metav1.Now(); p.DeletionTimestamp = &now }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			original := &fv1.Package{Name: "p", Namespace: "default", UID: "original", Generation: 1}
			live := original.DeepCopy()
			tc.change(live)
			fc := fissionfake.NewSimpleClientset(live) //nolint:staticcheck
			in := dummy.TestFlagSet()
			in.SetString(flagkey.PkgBuildCmd, "new")
			_, err := UpdatePackage(in, cmd.Client{FissionClientSet: fc}, "", original)
			require.Error(t, err)
			got, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, live, got)
		})
	}
}

func TestRebuildConflict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status fv1.BuildStatus
		reject bool
	}{
		{"status advanced", fv1.BuildStatusSucceeded, true},
		{"unrelated update", fv1.BuildStatusFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pkg := &fv1.Package{Name: "p", Namespace: "default", Status: fv1.PackageStatus{BuildStatus: fv1.BuildStatusFailed}}
			fc := fissionfake.NewSimpleClientset(pkg) //nolint:staticcheck
			attempts := 0
			fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
				attempts++
				if attempts > 1 {
					return false, nil, nil
				}
				live := pkg.DeepCopy()
				live.Status.BuildStatus = tc.status
				live.Labels = map[string]string{"keep": "yes"}
				require.NoError(t, fc.Tracker().Update(a.GetResource(), live, live.Namespace))
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), "p", nil)
			})
			_, err := updatePackageStatus(t.Context(), cmd.Client{FissionClientSet: fc}, pkg, fv1.BuildStatusPending, fv1.BuildStatusFailed)
			want := fv1.BuildStatusPending
			if tc.reject {
				require.Error(t, err)
				want = tc.status
			} else {
				require.NoError(t, err)
			}
			got, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, want, got.Status.BuildStatus)
			assert.Equal(t, "yes", got.Labels["keep"])
		})
	}
}

func TestPackageReferenceUpdate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*fv1.Function)
		want   string
	}{
		{"unchanged", func(*fv1.Function) {}, "2"},
		{"reassigned", func(f *fv1.Function) { f.Spec.Package.PackageRef.Name = "other" }, "1"},
		{"replaced", func(f *fv1.Function) { f.UID = "other" }, "1"},
		{"newer stamp", func(f *fv1.Function) { f.Spec.Package.PackageRef.ResourceVersion = "3" }, "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fn := &fv1.Function{Name: "f", Namespace: "default", UID: "original"}
			fn.Spec.Package.PackageRef = fv1.PackageRef{Namespace: "default", Name: "p", ResourceVersion: "1"}
			live := fn.DeepCopy()
			tc.change(live)
			fc := fissionfake.NewSimpleClientset(live) //nolint:staticcheck
			meta := &metav1.ObjectMeta{Name: "p", Namespace: "default", ResourceVersion: "2"}
			require.NoError(t, UpdateFunctionPackageResourceVersion(t.Context(), cmd.Client{FissionClientSet: fc}, meta, *fn))
			got, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.Spec.Package.PackageRef.ResourceVersion)
		})
	}
}

func TestPackageUpdateStatusGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit bool
	}{
		{"own generation", false},
		{"concurrent generation", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pkg := &fv1.Package{Name: "p", Namespace: "default", UID: "original", Generation: 1}
			pkg.Status.BuildStatus = fv1.BuildStatusSucceeded
			fc := fissionfake.NewSimpleClientset(pkg) //nolint:staticcheck
			// Emulate the API server incrementing generation and ignoring status
			// on the spec write. A second writer may then change the spec.
			fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
				if a.GetSubresource() != "" {
					return false, nil, nil
				}
				saved := pkg.DeepCopy()
				saved.Generation++
				saved.Spec.BuildCommand = "new"
				live := saved.DeepCopy()
				if tc.edit {
					live.Generation++
					live.Spec.BuildCommand = "other"
				}
				require.NoError(t, fc.Tracker().Update(a.GetResource(), live, live.Namespace))
				return true, saved, nil
			})
			in := dummy.TestFlagSet()
			in.SetString(flagkey.PkgBuildCmd, "new")
			_, err := UpdatePackage(in, cmd.Client{FissionClientSet: fc}, "", pkg.DeepCopy())
			want := fv1.BuildStatusPending
			if tc.edit {
				require.ErrorContains(t, err, "changed during update")
				want = fv1.BuildStatusSucceeded
			} else {
				require.NoError(t, err)
			}
			got, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, want, got.Status.BuildStatus)
		})
	}
}

func TestCreateArchiveCleanup(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "handler.js")
	require.NoError(t, os.WriteFile(source, []byte("handler"), 0600))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/partial" {
			w.Header().Set("Content-Length", "100")
		}
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("package"))
	}))
	defer server.Close()
	for _, tc := range []struct {
		name, input      string
		noZip, wantError bool
	}{
		{"generated ZIP", source, false, false},
		{"caller file", source, true, false},
		{"directory", root, true, false},
		{"checksum", server.URL + "/data", false, false},
		{"download failure", server.URL + "/missing", false, true},
		{"short response", server.URL + "/partial", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			archive, err := CreateArchive(cmd.Client{}, dummy.TestFlagSet(), []string{tc.input}, tc.noZip, false, "", "", "", "default")
			if tc.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				switch tc.input {
				case source:
					if tc.noZip {
						assert.Equal(t, "handler", string(archive.Literal))
					} else {
						assert.True(t, bytes.HasPrefix(archive.Literal, []byte("PK")))
					}
				case root:
					assert.True(t, bytes.HasPrefix(archive.Literal, []byte("PK")))
				default:
					assert.NotEmpty(t, archive.Checksum.Sum)
				}
			}
			assert.FileExists(t, source)
			entries, err := os.ReadDir(tmp)
			require.NoError(t, err)
			assert.Empty(t, entries)
		})
	}
}

func TestPrebuiltUpdate(t *testing.T) {
	t.Parallel()
	digest := "sha256:" + strings.Repeat("b", 64)
	for _, mode := range []string{"deploy", "oci", "oci with environment"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			pkg := &fv1.Package{Name: "p", Namespace: "default", Generation: 2,
				Spec:   fv1.PackageSpec{Source: fv1.Archive{Type: fv1.ArchiveTypeUrl, URL: "https://example.invalid/source"}},
				Status: fv1.PackageStatus{BuildStatus: fv1.BuildStatusFailed, BuildLog: "failure", Conditions: []metav1.Condition{{Type: fv1.PackageConditionReady, Status: metav1.ConditionFalse, Reason: fv1.PackageReasonBuildFailed}}}}
			fc := fissionfake.NewSimpleClientset(pkg) //nolint:staticcheck
			in := dummy.TestFlagSet()
			if mode == "deploy" {
				in.SetStringSlice(flagkey.PkgDeployArchive, []string{"https://example.invalid/deploy"})
				in.SetString(flagkey.PkgDeployChecksum, strings.Repeat("a", 64))
			} else {
				in.SetString(flagkey.PkgOCI, "registry/app:v1@"+digest)
				if mode == "oci with environment" {
					in.SetString(flagkey.PkgEnvironment, "newenv")
				}
			}
			_, err := UpdatePackage(in, cmd.Client{FissionClientSet: fc}, "", pkg.DeepCopy())
			require.NoError(t, err)
			got, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, fv1.BuildStatusNone, got.Status.BuildStatus)
			assert.Empty(t, got.Status.BuildLog)
			assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.PackageConditionReady))
			if mode != "deploy" {
				require.NotNil(t, got.Spec.Deployment.OCI)
				assert.Equal(t, "registry/app:v1", got.Spec.Deployment.OCI.Image)
				assert.Equal(t, digest, got.Spec.Deployment.OCI.Digest)
			}
		})
	}
}

func TestPackageStatusRace(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"pending", "running", "finished", "new failure", "new log", "identical failure", "prebuilt restart", "prebuilt legacy", "prebuilt supersedes", "metadata"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			written := &fv1.Package{Name: "p", Namespace: "default", UID: "first", Generation: 2, ResourceVersion: "one"}
			written.Status.BuildStatus = fv1.BuildStatusFailed
			written.Status.BuildLog = "previous"
			written.Status.BuildRequestID = "original"
			written.Status.ReadinessReferenceVersions = []string{"old"}
			conditions.Set(&written.Status.Conditions, metav1.Condition{
				Type: fv1.PackageConditionFunctionReadinessPending, Status: metav1.ConditionTrue,
			})
			requested := fv1.BuildStatusPending
			if strings.HasPrefix(change, "prebuilt") {
				requested = fv1.BuildStatusNone
				written.Status.BuildStatus = fv1.BuildStatusRunning
				if change != "prebuilt legacy" {
					written.Status.BuildAttemptID = "old"
				}
			}
			conditions.SetPackageBuild(&written.Status, 1)
			fc := fissionfake.NewSimpleClientset(written) //nolint:staticcheck
			writes := 0
			next := written.DeepCopy()
			next.ResourceVersion = "two"
			next.Labels = map[string]string{"keep": "yes"}
			switch change {
			case "pending":
				next.Status.BuildStatus = fv1.BuildStatusPending
			case "running", "prebuilt restart":
				next.Status.BuildStatus = fv1.BuildStatusRunning
				next.Status.BuildAttemptID = "new"
			case "finished":
				next.Status.BuildStatus = fv1.BuildStatusSucceeded
			case "new failure":
				conditions.SetPackageBuild(&next.Status, 2)
			case "identical failure":
				next.Status.BuildRequestID = "later"
			case "new log":
				next.Status.BuildLog = "later failure"
			}
			fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
				require.Equal(t, "status", a.GetSubresource())
				writes++
				if writes > 1 {
					return false, nil, nil
				}
				require.NoError(t, fc.Tracker().Update(a.GetResource(), next, next.Namespace))
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), written.Name, nil)
			})
			saved, err := updatePackageStatus(t.Context(), cmd.Client{FissionClientSet: fc}, written, requested, "")
			got, getErr := fc.CoreV1().Packages(written.Namespace).Get(t.Context(), written.Name, metav1.GetOptions{})
			require.NoError(t, getErr)
			switch change {
			case "prebuilt supersedes", "metadata":
				require.NoError(t, err)
				assert.Equal(t, 2, writes)
				assert.Equal(t, requested, got.Status.BuildStatus)
				assert.Empty(t, got.Status.BuildAttemptID)
				assert.Empty(t, got.Status.ReadinessReferenceVersions)
				assert.Nil(t, conditions.Find(got.Status.Conditions, fv1.PackageConditionFunctionReadinessPending))
				if requested == fv1.BuildStatusNone {
					assert.Empty(t, got.Status.BuildRequestID)
				} else {
					assert.NotEmpty(t, got.Status.BuildRequestID)
					assert.NotEqual(t, written.Status.BuildRequestID, got.Status.BuildRequestID)
				}
				assert.Equal(t, "yes", got.Labels["keep"])
			case "running", "pending":
				require.NoError(t, err)
				assert.Equal(t, 1, writes)
				assert.Equal(t, next, saved)
				assert.Equal(t, next, got)
			default:
				require.Error(t, err)
				assert.Equal(t, 1, writes)
				assert.Equal(t, next, got)
			}
		})
	}
}
