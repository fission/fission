// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package buildermgr

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/fetcher"
	versioned "github.com/fission/fission/pkg/generated/clientset/versioned"
	fClient "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

// newFissionFake builds a fission fake clientset that supports UpdateStatus on
// our CRDs. NewClientset's field-managed tracker can't apply a status update to
// the Package type — no structured-merge schema is registered for fission types
// in unit tests — so these tests use the simple object tracker instead.
func newFissionFake(objs ...runtime.Object) *fClient.Clientset {
	return fClient.NewSimpleClientset(objs...) //nolint:staticcheck // see doc comment above
}

func sourcePkg(name string, status fv1.BuildStatus) *fv1.Package {
	p := &fv1.Package{
		Name: name, Namespace: "default",
		Spec: fv1.PackageSpec{
			Environment: fv1.EnvironmentReference{Name: "go", Namespace: "default"},
			Source:      fv1.Archive{Type: fv1.ArchiveTypeUrl, URL: "http://example/src.zip"},
		},
	}
	p.Status.BuildStatus = status
	return p
}

// TestBuildTriggerPredicate pins the predicate that keeps the package
// reconciler from re-triggering itself: only a Create or a BuildStatus → pending
// transition enqueues a reconcile, so the reconciler's own running/succeeded/
// failed/none status writes are dropped.
func TestBuildTriggerPredicate(t *testing.T) {
	p := buildTriggerPredicate()

	assert.True(t, p.Create(event.CreateEvent{Object: sourcePkg("p", "")}),
		"Create must always enqueue (initial status / resume)")
	assert.False(t, p.Delete(event.DeleteEvent{Object: sourcePkg("p", fv1.BuildStatusSucceeded)}),
		"Delete must be dropped (no builder state to tear down)")
	assert.False(t, p.Generic(event.GenericEvent{Object: sourcePkg("p", fv1.BuildStatusPending)}),
		"Generic must be dropped")

	cases := []struct {
		name     string
		old, new fv1.BuildStatus
		want     bool
	}{
		{"into pending from empty", "", fv1.BuildStatusPending, true},
		{"into pending from succeeded (rebuild trigger)", fv1.BuildStatusSucceeded, fv1.BuildStatusPending, true},
		{"into pending from failed (retrigger)", fv1.BuildStatusFailed, fv1.BuildStatusPending, true},
		{"self write pending->running", fv1.BuildStatusPending, fv1.BuildStatusRunning, false},
		{"self write running->succeeded", fv1.BuildStatusRunning, fv1.BuildStatusSucceeded, false},
		{"self write running->failed", fv1.BuildStatusRunning, fv1.BuildStatusFailed, false},
		{"self write empty->none", "", fv1.BuildStatusNone, false},
		{"already pending, no transition", fv1.BuildStatusPending, fv1.BuildStatusPending, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := p.Update(event.UpdateEvent{
				ObjectOld: sourcePkg("p", tc.old),
				ObjectNew: sourcePkg("p", tc.new),
			})
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestSetInitialBuildStatus covers the derivation of a package's initial status
// from its spec archives: a source archive needs a build (pending), a
// deployment archive does not (none), and an empty spec is unbuildable (failed).
func TestSetInitialBuildStatus(t *testing.T) {
	deployPkg := &fv1.Package{
		Name: "deploy", Namespace: "default",
		Spec: fv1.PackageSpec{
			Deployment: fv1.Archive{Type: fv1.ArchiveTypeUrl, URL: "http://example/deploy.zip"},
		},
	}
	emptyPkg := &fv1.Package{Name: "empty", Namespace: "default"}
	// An OCI-only deployment archive must behave exactly like a tarball
	// deployment archive: nothing to build (RFC-0001; Archive.IsEmpty is the
	// load-bearing check).
	ociPkg := &fv1.Package{
		Name: "oci", Namespace: "default",
		Spec: fv1.PackageSpec{
			Deployment: fv1.Archive{Type: fv1.ArchiveTypeOCI, OCI: &fv1.OCIArchive{Image: "ghcr.io/example/hello-code:v1"}},
		},
	}

	cases := []struct {
		name string
		pkg  *fv1.Package
		want fv1.BuildStatus
	}{
		{"source archive -> pending", sourcePkg("src", ""), fv1.BuildStatusPending},
		{"deployment archive -> none", deployPkg, fv1.BuildStatusNone},
		{"oci deployment archive -> none", ociPkg, fv1.BuildStatusNone},
		{"empty spec -> failed", emptyPkg, fv1.BuildStatusFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newFissionFake(tc.pkg)
			out, err := setInitialBuildStatus(t.Context(), fc, tc.pkg)
			require.NoError(t, err)
			assert.Equal(t, tc.want, out.Status.BuildStatus)
		})
	}
}

func newTestPackageReconciler(t *testing.T, fc versioned.Interface, crObjs ...client.Object) *PackageReconciler {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(crObjs...).
		WithStatusSubresource(&fv1.Package{}).
		Build()
	return &PackageReconciler{
		logger:          loggerfactory.GetLogger(),
		client:          c,
		fissionClient:   fc,
		nsResolver:      utils.DefaultNSResolver(),
		podPollInterval: builderPodPollInterval,
	}
}

// TestPackageReconcileGate exercises the BuildStatus gate that decides whether a
// package is initialised, built, or left alone.
func TestPackageReconcileGate(t *testing.T) {
	req := func(name string) ctrl.Request {
		return ctrl.Request{Name: name, Namespace: "default"}
	}

	t.Run("empty status writes initial pending", func(t *testing.T) {
		pkg := sourcePkg("init", "")
		fc := newFissionFake(pkg)
		r := newTestPackageReconciler(t, fc, sourcePkg("init", ""))

		res, err := r.Reconcile(t.Context(), req("init"))
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)

		got, err := fc.CoreV1().Packages("default").Get(t.Context(), "init", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, fv1.BuildStatusPending, got.Status.BuildStatus,
			"empty-status source package must be initialised to pending")
	})

	t.Run("succeeded is terminal noop", func(t *testing.T) {
		pkg := sourcePkg("done", fv1.BuildStatusSucceeded)
		fc := newFissionFake(pkg)
		r := newTestPackageReconciler(t, fc, sourcePkg("done", fv1.BuildStatusSucceeded))

		res, err := r.Reconcile(t.Context(), req("done"))
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)

		got, err := fc.CoreV1().Packages("default").Get(t.Context(), "done", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, fv1.BuildStatusSucceeded, got.Status.BuildStatus, "terminal status must be left untouched")
	})

	t.Run("pending with missing environment fails terminally", func(t *testing.T) {
		pkg := sourcePkg("noenv", fv1.BuildStatusPending)
		fc := newFissionFake(pkg)
		r := newTestPackageReconciler(t, fc, sourcePkg("noenv", fv1.BuildStatusPending))

		res, err := r.Reconcile(t.Context(), req("noenv"))
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res, "a missing environment is a terminal failure, not a requeue")

		got, err := fc.CoreV1().Packages("default").Get(t.Context(), "noenv", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, fv1.BuildStatusFailed, got.Status.BuildStatus)
		assert.Contains(t, got.Status.BuildLog, "environment does not exist")
	})

	t.Run("deployment replaces running source build", func(t *testing.T) {
		t.Parallel()
		pkg := ociPkg("p", digestA, "")
		pkg.Status.BuildStatus = fv1.BuildStatusRunning
		fc := newFissionFake(pkg, fnForPkg("f", "p", "1", nil))
		r := newTestPackageReconciler(t, fc, pkg.DeepCopy())
		result, err := r.Reconcile(t.Context(), req("p"))
		require.NoError(t, err)
		assert.Empty(t, result)
		got, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, fv1.BuildStatusNone, got.Status.BuildStatus)
		assert.Equal(t, PackageContentHash(pkg.Spec), got.Status.ContentHash)
		fn, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, pkg.ResourceVersion, fn.Spec.Package.PackageRef.ResourceVersion)
	})

	t.Run("deleted package is a noop", func(t *testing.T) {
		fc := newFissionFake()
		r := newTestPackageReconciler(t, fc)
		res, err := r.Reconcile(t.Context(), req("ghost"))
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)
	})
}

// TestBuilderPodReady checks the readiness gate that the package build waits on.
func TestBuilderPodReady(t *testing.T) {
	env := &fv1.Environment{
		Name: "go", Namespace: "default", ResourceVersion: "42",
	}
	const builderNs = "default"
	podWith := func(name string, statuses ...apiv1.ContainerStatus) *apiv1.Pod {
		return &apiv1.Pod{
			Name:      name,
			Namespace: builderNs,
			Labels: map[string]string{
				LABEL_ENV_NAME:            env.Name,
				LABEL_ENV_NAMESPACE:       builderNs,
				LABEL_ENV_RESOURCEVERSION: env.ResourceVersion,
			},
			Status: apiv1.PodStatus{ContainerStatuses: statuses},
		}
	}

	cases := []struct {
		name string
		pods []*apiv1.Pod
		want bool
	}{
		{"no builder pod", nil, false},
		{"pod with no container status", []*apiv1.Pod{podWith("p")}, false},
		{"pod with unready container", []*apiv1.Pod{podWith("p", apiv1.ContainerStatus{Ready: false})}, false},
		{"pod with all containers ready", []*apiv1.Pod{podWith("p", apiv1.ContainerStatus{Ready: true})}, true},
		{"pod with one unready container", []*apiv1.Pod{podWith("p", apiv1.ContainerStatus{Ready: true}, apiv1.ContainerStatus{Ready: false})}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			objs := make([]runtime.Object, 0, len(tc.pods))
			for _, p := range tc.pods {
				objs = append(objs, p)
			}
			r := &PackageReconciler{
				logger:           loggerfactory.GetLogger(),
				kubernetesClient: k8sfake.NewClientset(objs...),
			}
			pod, err := r.readyBuilderPod(t.Context(), env, builderNs)
			require.NoError(t, err)
			assert.Equal(t, tc.want, pod != nil)
		})
	}
}

const digestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const digestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// ociPkg builds a deploy-only OCI package — the shape that never builds, and
// so had no propagation at all before content-keyed re-stamping.
func ociPkg(name, digest, contentHash string) *fv1.Package {
	p := &fv1.Package{
		Name: name, Namespace: "default", ResourceVersion: "100",
		Spec: fv1.PackageSpec{
			Environment: fv1.EnvironmentReference{Name: "go", Namespace: "default"},
			Deployment: fv1.Archive{
				Type: fv1.ArchiveTypeOCI,
				OCI:  &fv1.OCIArchive{Image: "registry/app:v1", Digest: digest},
			},
		},
	}
	p.Status.BuildStatus = fv1.BuildStatusNone
	p.Status.ContentHash = contentHash
	return p
}

func fnForPkg(name, pkgName, pkgRV string, annotations map[string]string) *fv1.Function {
	return &fv1.Function{
		Name: name, Namespace: "default", Annotations: annotations,
		Spec: fv1.FunctionSpec{Package: fv1.FunctionPackageRef{
			PackageRef: fv1.PackageRef{Name: pkgName, Namespace: "default", ResourceVersion: pkgRV},
		}},
	}
}

// TestReconcileContentChange covers the branch that makes a Git-applied
// package converge without the CLI (RFC-0029 §3). The seeding case is the one
// that protects the upgrade: an absent hash must never read as "changed".
func TestReconcileContentChange(t *testing.T) {
	t.Parallel()

	t.Run("unchanged content is a no-op", func(t *testing.T) {
		t.Parallel()
		pkg := ociPkg("p", digestA, "")
		pkg.Status.ContentHash = PackageContentHash(pkg.Spec)
		fn := fnForPkg("f", "p", "1", nil)
		fc := newFissionFake(pkg, fn)
		r := newTestPackageReconciler(t, fc, pkg)

		_, err := r.reconcileContentChange(t.Context(), pkg)
		require.NoError(t, err)

		got, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1", got.Spec.Package.PackageRef.ResourceVersion, "no content change must not restamp")
	})

	t.Run("absent hash seeds without acting", func(t *testing.T) {
		t.Parallel()
		// Every package looks like this on the first reconcile after the
		// feature ships. Acting here would rebuild the whole cluster at once.
		pkg := ociPkg("p", digestA, "")
		fn := fnForPkg("f", "p", "1", nil)
		fc := newFissionFake(pkg, fn)
		r := newTestPackageReconciler(t, fc, pkg)

		_, err := r.reconcileContentChange(t.Context(), pkg)
		require.NoError(t, err)

		got, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1", got.Spec.Package.PackageRef.ResourceVersion, "seeding must not restamp")

		gotPkg, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, PackageContentHash(pkg.Spec), gotPkg.Status.ContentHash, "seeding must record the hash")
	})

	t.Run("deploy-only content change restamps referencing functions", func(t *testing.T) {
		t.Parallel()
		// The digest-pinned-OCI-in-Git golden path: no build ever runs, so
		// this is the only thing that moves the pods.
		staleHash := PackageContentHash(ociPkg("p", digestA, "").Spec)
		pkg := ociPkg("p", digestB, staleHash)
		fn := fnForPkg("f", "p", "1", nil)
		other := fnForPkg("other", "different-pkg", "1", nil)
		fc := newFissionFake(pkg, fn, other)
		r := newTestPackageReconciler(t, fc, pkg)

		_, err := r.reconcileContentChange(t.Context(), pkg)
		require.NoError(t, err)

		got, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, pkg.ResourceVersion, got.Spec.Package.PackageRef.ResourceVersion,
			"a referencing function must be restamped onto the new package RV")

		untouched, err := fc.CoreV1().Functions("default").Get(t.Context(), "other", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1", untouched.Spec.Package.PackageRef.ResourceVersion,
			"a function referencing a different package must not be touched")

		gotPkg, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, PackageContentHash(pkg.Spec), gotPkg.Status.ContentHash)
	})

	t.Run("records the hash even when the CLI already stamped the functions", func(t *testing.T) {
		t.Parallel()
		// Nothing to re-stamp is the CONVERGED state, and the hash must still
		// be recorded there. Skipping the write on this path would leave the
		// recorded hash a revision behind the spec, which is what the revert
		// case below detects.
		staleHash := PackageContentHash(ociPkg("p", digestA, "").Spec)
		pkg := ociPkg("p", digestB, staleHash)
		fn := fnForPkg("f", "p", pkg.ResourceVersion, nil)
		fc := newFissionFake(pkg, fn)
		r := newTestPackageReconciler(t, fc, pkg)

		_, err := r.reconcileContentChange(t.Context(), pkg)
		require.NoError(t, err)

		gotPkg, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, PackageContentHash(pkg.Spec), gotPkg.Status.ContentHash,
			"the converged state must be recorded, or a later revert to this content reads as no change")
	})

	t.Run("a revert to previously-recorded content still propagates", func(t *testing.T) {
		t.Parallel()
		// The rollback case RFC-0029 G4 requires: content A was recorded, the
		// spec moved to B, and the operator reverts to A. The reconciler must
		// re-stamp. This fails the moment any path stops recording the hash on
		// a converged reconcile, since the recorded value then lags the spec
		// and the revert compares equal.
		hashA := PackageContentHash(ociPkg("p", digestA, "").Spec)
		// Spec is back at A while the recorded hash says B.
		pkg := ociPkg("p", digestA, PackageContentHash(ociPkg("p", digestB, "").Spec))
		fn := fnForPkg("f", "p", "stale-rv", nil)
		fc := newFissionFake(pkg, fn)
		r := newTestPackageReconciler(t, fc, pkg)

		_, err := r.reconcileContentChange(t.Context(), pkg)
		require.NoError(t, err)

		got, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, pkg.ResourceVersion, got.Spec.Package.PackageRef.ResourceVersion,
			"reverting to known-good content must re-stamp, not be swallowed")

		gotPkg, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, hashA, gotPkg.Status.ContentHash)
	})

	t.Run("opt-out annotation is honored on the content path", func(t *testing.T) {
		t.Parallel()
		staleHash := PackageContentHash(ociPkg("p", digestA, "").Spec)
		pkg := ociPkg("p", digestB, staleHash)
		fn := fnForPkg("f", "p", "1", map[string]string{fv1.PackageAutoFollowDisabledAnnotation: "true"})
		fc := newFissionFake(pkg, fn)
		r := newTestPackageReconciler(t, fc, pkg)

		_, err := r.reconcileContentChange(t.Context(), pkg)
		require.NoError(t, err)

		got, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "1", got.Spec.Package.PackageRef.ResourceVersion,
			"an opted-out function must keep its pinned package RV")
	})

	// The two call sites pass honorOptOut deliberately differently: the
	// content path respects the annotation (above), the BUILD path ignores it.
	// A build only runs because the user asked for one, and a function left on
	// a package whose bytes were just replaced would serve code that no longer
	// exists anywhere. Pinned here so a future "why two call sites" cleanup
	// cannot flatten the bool and silently strand functions on stale code.
	t.Run("opt-out annotation is ignored on the build path", func(t *testing.T) {
		t.Parallel()
		pkg := ociPkg("p", digestB, "")
		fn := fnForPkg("f", "p", "1", map[string]string{fv1.PackageAutoFollowDisabledAnnotation: "true"})
		fc := newFissionFake(pkg, fn)
		r := newTestPackageReconciler(t, fc, pkg)

		stamped, err := r.restampReferencingFunctions(t.Context(), pkg, []fv1.Function{*fn}, false)
		require.NoError(t, err)
		assert.Equal(t, 1, stamped, "the build path must re-stamp even an opted-out function")

		got, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, pkg.ResourceVersion, got.Spec.Package.PackageRef.ResourceVersion)
	})

	t.Run("source content change re-queues a build", func(t *testing.T) {
		t.Parallel()
		pkg := sourcePkg("s", fv1.BuildStatusSucceeded)
		pkg.Status.ContentHash = "sha256:stale"
		fc := newFissionFake(pkg)
		r := newTestPackageReconciler(t, fc, pkg)

		_, err := r.reconcileContentChange(t.Context(), pkg)
		require.NoError(t, err)

		got, err := fc.CoreV1().Packages("default").Get(t.Context(), "s", metav1.GetOptions{})
		require.NoError(t, err)
		assert.EqualValues(t, fv1.BuildStatusPending, got.Status.BuildStatus,
			"a source package whose content changed must re-enter the build queue")
	})
}

func TestBuildResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*fv1.Package)
	}{
		{"source edit", func(p *fv1.Package) { p.Spec.Source.URL += ".new" }},
		{"deployment edit with unchanged source", func(p *fv1.Package) {
			p.Generation++
			p.Spec.Deployment = fv1.Archive{Type: fv1.ArchiveTypeUrl, URL: "http://example/replacement.zip"}
		}},
		{"replacement", func(p *fv1.Package) { p.UID = "next" }},
		{"new request", func(p *fv1.Package) { p.Status.BuildStatus = fv1.BuildStatusPending }},
		{"deployment only", func(p *fv1.Package) {
			p.Spec.Source = fv1.Archive{}
			p.Spec.Deployment = fv1.Archive{Type: fv1.ArchiveTypeUrl, URL: "http://example/user.zip"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			built := sourcePkg("p", fv1.BuildStatusRunning)
			live := built.DeepCopy()
			tc.change(live)
			fc := newFissionFake(live)
			r := newTestPackageReconciler(t, fc)
			ctx := t.Context()
			updated, err := publishDeployment(ctx, fc, built, &fetcher.ArchiveUploadResponse{ArchiveDownloadUrl: "http://example/output.zip"})
			require.NoError(t, err)
			assert.Nil(t, updated)
			result, err := r.failBuild(ctx, r.logger, built, "failed")
			require.NoError(t, err)
			assert.Equal(t, convergeRequeueInterval, result.RequeueAfter)
			got, err := fc.CoreV1().Packages("default").Get(ctx, "p", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, live, got)
		})
	}
}

func TestBuildStatusConflict(t *testing.T) {
	t.Parallel()
	built := sourcePkg("p", fv1.BuildStatusRunning)
	fc := newFissionFake(built)
	conflicts := 0
	fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "status" || conflicts > 0 {
			return false, nil, nil
		}
		conflicts++
		return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), "p", nil)
	})
	upload := &fetcher.ArchiveUploadResponse{ArchiveDownloadUrl: "http://example/output.zip"}
	published, err := publishDeployment(t.Context(), fc, built, upload)
	require.NoError(t, err)
	require.NotNil(t, published)
	updated, err := updatePackage(t.Context(), loggerfactory.GetLogger(), fc, built, fv1.BuildStatusSucceeded, "", upload)
	require.NoError(t, err)
	require.NotNil(t, updated)
	assert.Equal(t, 1, conflicts)
	assert.Equal(t, PackageContentHash(built.Spec), updated.Status.ContentHash)
	assert.Equal(t, "http://example/output.zip", updated.Spec.Deployment.URL)
}

func TestFailedBuildConflictWithEdit(t *testing.T) {
	t.Parallel()
	built := sourcePkg("p", fv1.BuildStatusRunning)
	fc := newFissionFake(built)
	r := newTestPackageReconciler(t, fc)
	fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
		live := built.DeepCopy()
		live.Spec.Source.URL += ".new"
		require.NoError(t, fc.Tracker().Update(a.GetResource(), live, live.Namespace))
		return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), "p", nil)
	})
	result, err := r.failBuild(t.Context(), r.logger, built, "failed")
	require.NoError(t, err)
	assert.Equal(t, convergeRequeueInterval, result.RequeueAfter)
}

func TestBuildConditionAfterFunctionChange(t *testing.T) {
	t.Parallel()
	pkg := sourcePkg("p", fv1.BuildStatusRunning)
	fn := fnForPkg("f", "p", "1", nil)
	live := fn.DeepCopy()
	live.Spec.Package.PackageRef.Name = "other"
	fc := newFissionFake(live)
	require.NoError(t, markFunctionsForPackage(t.Context(), loggerfactory.GetLogger(), fc, []fv1.Function{*fn}, pkg, false))
	got, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, got.Status.Conditions)
}

func TestPackageStatusBoundsLegacyBuildLog(t *testing.T) {
	t.Parallel()
	for _, status := range []fv1.BuildStatus{fv1.BuildStatusSucceeded, fv1.BuildStatusFailed} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			pkg := sourcePkg("large", fv1.BuildStatusRunning)
			fc := newFissionFake(pkg)
			// Older builder images return the entire log. The manager may also
			// append a final diagnostic after the builder response.
			log := strings.Repeat("x", 2<<20) + "final diagnostic\n"
			got, err := updatePackage(t.Context(), loggerfactory.GetLogger(), fc, pkg, status, log, nil)
			require.NoError(t, err)
			require.NotNil(t, got)
			assert.Equal(t, status, got.Status.BuildStatus)
			assert.LessOrEqual(t, len(got.Status.BuildLog), 128<<10)
			assert.True(t, strings.HasSuffix(got.Status.BuildLog, "final diagnostic\n"))
			assert.Contains(t, got.Status.BuildLog, "Earlier output omitted")
		})
	}
}

func TestPrebuiltRecovery(t *testing.T) {
	t.Parallel()
	for _, hash := range []string{"", "old-source"} {
		t.Run("hash-"+hash, func(t *testing.T) {
			t.Parallel()
			pkg := ociPkg("p", digestA, hash)
			pkg.Generation = 3
			pkg.Status.BuildStatus = fv1.BuildStatusFailed
			pkg.Status.BuildLog = "old failure"
			fn := fnForPkg("f", "p", "1", nil)
			fn.Status.Conditions = []metav1.Condition{{Type: fv1.FunctionConditionPackageReady, Status: metav1.ConditionFalse, Reason: fv1.FunctionReasonPackageFailed}}
			pinned := fnForPkg("pinned", "p", "1", map[string]string{fv1.PackageAutoFollowDisabledAnnotation: "true"})
			fc := newFissionFake(pkg, fn, pinned)
			r := newTestPackageReconciler(t, fc, pkg.DeepCopy())
			res, err := r.Reconcile(t.Context(), ctrl.Request{Name: "p", Namespace: "default"})
			require.NoError(t, err)
			require.Empty(t, res)
			got, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, fv1.BuildStatusNone, got.Status.BuildStatus)
			assert.Empty(t, got.Status.BuildLog)
			assert.Equal(t, PackageContentHash(pkg.Spec), got.Status.ContentHash)
			assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.PackageConditionReady))
			updated, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, pkg.ResourceVersion, updated.Spec.Package.PackageRef.ResourceVersion)
			assert.True(t, conditions.IsTrue(updated.Status.Conditions, fv1.FunctionConditionPackageReady))
			untouched, err := fc.CoreV1().Functions("default").Get(t.Context(), "pinned", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, pinned, untouched)
		})
	}
}

func TestPrebuiltSuperseded(t *testing.T) {
	t.Parallel()
	observed := ociPkg("p", digestA, "old")
	observed.Status.BuildStatus = fv1.BuildStatusFailed
	live := sourcePkg("p", fv1.BuildStatusPending)
	fn := fnForPkg("f", "p", "1", nil)
	fc := newFissionFake(live, fn)
	r := newTestPackageReconciler(t, fc, observed)
	res, err := r.Reconcile(t.Context(), ctrl.Request{Name: "p", Namespace: "default"})
	require.NoError(t, err)
	assert.Equal(t, convergeRequeueInterval, res.RequeueAfter)
	got, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, live, got)
	untouched, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, fn, untouched)
}

func TestRestampImplicitPackageNamespace(t *testing.T) {
	t.Parallel()
	pkg := ociPkg("p", digestB, "old")
	fn := fnForPkg("local", "p", "old", nil)
	fn.Spec.Package.PackageRef.Namespace = ""
	other := fnForPkg("other", "p", "old", nil)
	other.Spec.Package.PackageRef.Namespace = "different"
	fc := newFissionFake(pkg, fn, other)
	r := newTestPackageReconciler(t, fc)
	_, err := r.reconcileContentChange(t.Context(), pkg)
	require.NoError(t, err)
	require.NoError(t, markFunctionsForPackage(t.Context(), r.logger, fc, []fv1.Function{*fn, *other}, pkg, true))
	functions := fc.CoreV1().Functions(pkg.Namespace)
	got, err := functions.Get(t.Context(), "local", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, pkg.ResourceVersion, got.Spec.Package.PackageRef.ResourceVersion)
	assert.Empty(t, got.Spec.Package.PackageRef.Namespace)
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionConditionPackageReady))
	unchanged, err := functions.Get(t.Context(), "other", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, other, unchanged)
}

func TestBuildImplicitEnvironment(t *testing.T) {
	t.Parallel()
	pkg := sourcePkg("source", fv1.BuildStatusPending)
	pkg.Namespace = "team"
	pkg.Spec.Environment.Namespace = ""
	env := &fv1.Environment{Name: "go", Namespace: "team"}
	fc := newFissionFake(pkg, env)
	r := newTestPackageReconciler(t, fc, pkg.DeepCopy())
	r.kubernetesClient = k8sfake.NewClientset()
	result, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: pkg.Namespace, Name: pkg.Name})
	require.NoError(t, err)
	got, err := fc.CoreV1().Packages(pkg.Namespace).Get(t.Context(), pkg.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, fv1.BuildStatusPending, got.Status.BuildStatus, got.Status.BuildLog)
	assert.Equal(t, r.podPollInterval, result.RequeueAfter)
}

func TestSupersededBuildAttempt(t *testing.T) {
	t.Parallel()
	pkg := sourcePkg("p", fv1.BuildStatusPending)
	fc := newFissionFake(pkg)
	ctx := t.Context()
	logger := loggerfactory.GetLogger()
	first, err := updatePackage(ctx, logger, fc, pkg, fv1.BuildStatusRunning, "", nil)
	require.NoError(t, err)
	require.NotNil(t, first)
	// A new manager resumes the same running Package after a leadership change.
	second, err := updatePackage(ctx, logger, fc, first, fv1.BuildStatusRunning, "", nil)
	require.NoError(t, err)
	require.NotNil(t, second)
	stale, err := publishDeployment(ctx, fc, first, &fetcher.ArchiveUploadResponse{ArchiveDownloadUrl: "http://example/old.zip"})
	require.NoError(t, err)
	assert.Nil(t, stale, "a retired attempt published its archive")
	failed, err := updatePackage(ctx, logger, fc, first, fv1.BuildStatusFailed, "old failure", nil)
	require.NoError(t, err)
	assert.Nil(t, failed, "a retired attempt marked its successor failed")
	live, err := fc.CoreV1().Packages(pkg.Namespace).Get(ctx, pkg.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, second, live)
}

func TestAttemptChangesDuringPublish(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"archive", "success", "failure"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			built := sourcePkg("p", fv1.BuildStatusRunning)
			built.Status.BuildAttemptID = "first"
			fc := newFissionFake(built)
			next := built.DeepCopy()
			next.Status.BuildAttemptID = "second"
			writes := 0
			fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
				writes++
				if writes > 1 {
					return false, nil, nil
				}
				require.NoError(t, fc.Tracker().Update(a.GetResource(), next, next.Namespace))
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), built.Name, nil)
			})
			var result *fv1.Package
			var err error
			if step == "archive" {
				result, err = publishDeployment(t.Context(), fc, built, &fetcher.ArchiveUploadResponse{ArchiveDownloadUrl: "http://example/result.zip"})
			} else {
				status := fv1.BuildStatusSucceeded
				if step == "failure" {
					status = fv1.BuildStatusFailed
				}
				result, err = updatePackage(t.Context(), loggerfactory.GetLogger(), fc, built, status, "", nil)
			}
			require.NoError(t, err)
			assert.Nil(t, result)
			assert.Equal(t, 1, writes)
			live, err := fc.CoreV1().Packages(next.Namespace).Get(t.Context(), next.Name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, next, live)
		})
	}
}

func TestPrunedAttemptNeedsNewRevision(t *testing.T) {
	t.Parallel()
	pkg := sourcePkg("p", fv1.BuildStatusRunning)
	pkg.ResourceVersion = "unchanged"
	fc := newFissionFake(pkg)
	fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
		require.Equal(t, "status", a.GetSubresource())
		return true, pkg.DeepCopy(), nil
	})
	got, err := updatePackage(t.Context(), loggerfactory.GetLogger(), fc, pkg, fv1.BuildStatusRunning, "", nil)
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestBuildPackageRejectsUnapprovedCommandBeforeFetch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, envCommand, packageCommand string }{
		{"package override", "build", "/opt/other"},
		{"extra arguments", "/opt/wrapper", "/opt/wrapper extra"},
		{"environment arguments", "sh -c id", ""},
		{"legacy whitespace", "/opt/wrapper\vextra", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pkg := sourcePkg("pkg", fv1.BuildStatusRunning)
			pkg.Spec.BuildCommand = tc.packageCommand
			env := &fv1.Environment{Name: "go", Namespace: pkg.Namespace}
			env.Spec.Builder.Command = tc.envCommand
			client := newFissionFake(env)
			resp, logs, err := buildPackage(t.Context(), loggerfactory.GetLogger(), client, "builders", "", "", nil, pkg)
			require.ErrorContains(t, err, "unsupported build command")
			assert.Nil(t, resp)
			assert.Contains(t, logs, "unsupported build command")
		})
	}
}

func TestPackageReplacementTrigger(t *testing.T) {
	t.Parallel()
	for _, status := range []fv1.BuildStatus{"", fv1.BuildStatusPending, fv1.BuildStatusRunning, fv1.BuildStatusSucceeded} {
		old := sourcePkg("same", status)
		old.UID = "old"
		next := old.DeepCopy()
		next.UID = "new"
		assert.True(t, buildTriggerPredicate().Update(event.UpdateEvent{ObjectOld: old, ObjectNew: next}), "replacement status %q", status)
	}
}

func TestSourceFilename(t *testing.T) {
	t.Parallel()
	longName := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 61)
	name := sourceFilename(longName)
	assert.LessOrEqual(t, len(name)+len("-abcdef"), 255)
	assert.LessOrEqual(t, len(name)+len(".tmp"), 255)
	assert.NotEqual(t, name, sourceFilename(longName))
}

func TestBuildRequestIdentity(t *testing.T) {
	t.Parallel()
	pkg := sourcePkg("request", fv1.BuildStatusPending)
	fc := newFissionFake(pkg)
	logger := loggerfactory.GetLogger()
	write := func(from *fv1.Package, status fv1.BuildStatus) *fv1.Package {
		t.Helper()
		got, err := updatePackage(t.Context(), logger, fc, from, status, "", nil)
		require.NoError(t, err)
		require.NotNil(t, got)
		return got
	}
	first := write(pkg, fv1.BuildStatusRunning)
	require.NotEmpty(t, first.Status.BuildRequestID)
	resumed := write(first, fv1.BuildStatusRunning)
	assert.Equal(t, first.Status.BuildRequestID, resumed.Status.BuildRequestID)
	assert.NotEqual(t, first.Status.BuildAttemptID, resumed.Status.BuildAttemptID)
	failed := write(resumed, fv1.BuildStatusFailed)
	assert.Equal(t, first.Status.BuildRequestID, failed.Status.BuildRequestID)
	queued := write(failed, fv1.BuildStatusPending)
	require.NotEmpty(t, queued.Status.BuildRequestID)
	assert.NotEqual(t, failed.Status.BuildRequestID, queued.Status.BuildRequestID)
	again := write(queued, fv1.BuildStatusFailed)
	assert.Equal(t, queued.Status.BuildRequestID, again.Status.BuildRequestID)
	stale, err := updatePackage(t.Context(), logger, fc, failed, fv1.BuildStatusPending, "", nil)
	require.NoError(t, err)
	assert.Nil(t, stale)
	assert.Empty(t, write(again, fv1.BuildStatusNone).Status.BuildRequestID)
}

func TestFunctionPublicationConflict(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"spec", "status"} {
		for _, change := range []string{"label", "replacement", "deleting", "reassigned", "restamped", "opt-out", "new request", "gone"} {
			t.Run(stage+"/"+change, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				pkg := ociPkg("pkg", digestA, "")
				fn := fnForPkg("fn", pkg.Name, "old", nil)
				fn.UID = "original"
				fn.Generation = 1
				fc := newFissionFake(pkg, fn)
				r := newTestPackageReconciler(t, fc)
				writes := 0
				fc.PrependReactor("update", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
					if (a.GetSubresource() == "status") != (stage == "status") {
						return false, nil, nil
					}
					writes++
					if writes > 1 {
						return false, nil, nil
					}
					live := updatedObject[*fv1.Function](t, a).DeepCopy()
					if stage == "spec" {
						live.Spec.Package.PackageRef = fn.Spec.Package.PackageRef
					}
					live.Status.Conditions = []metav1.Condition{{Type: "Other", Status: metav1.ConditionTrue}}
					live.Labels = map[string]string{"concurrent": "kept"}
					switch change {
					case "replacement":
						live.UID = "replacement"
					case "deleting":
						now := metav1.Now()
						live.DeletionTimestamp = &now
					case "reassigned":
						live.Spec.Package.PackageRef.Name = "elsewhere"
					case "restamped":
						live.Spec.Package.PackageRef.ResourceVersion = "different"
					case "opt-out":
						live.Annotations = map[string]string{fv1.PackageAutoFollowDisabledAnnotation: "true"}
					case "new request":
						other := pkg.DeepCopy()
						other.Status.BuildRequestID = "next"
						other.Status.BuildStatus = fv1.BuildStatusPending
						require.NoError(t, fc.Tracker().Update(fv1.SchemeGroupVersion.WithResource("packages"), other, pkg.Namespace))
					case "gone":
						require.NoError(t, fc.Tracker().Delete(a.GetResource(), live.Namespace, live.Name))
						return true, nil, apierrors.NewNotFound(a.GetResource().GroupResource(), live.Name)
					}
					require.NoError(t, fc.Tracker().Update(a.GetResource(), live, live.Namespace))
					return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), live.Name, nil)
				})
				items := []fv1.Function{*fn}
				if stage == "spec" {
					n, err := r.restampReferencingFunctions(ctx, pkg, items, true)
					require.NoError(t, err)
					assert.Equal(t, change == "label", n == 1)
				} else {
					require.NoError(t, markFunctionsForPackage(ctx, r.logger, fc, items, pkg, true))
				}
				got, err := fc.CoreV1().Functions(fn.Namespace).Get(ctx, fn.Name, metav1.GetOptions{})
				if change == "gone" {
					require.True(t, apierrors.IsNotFound(err))
					return
				}
				require.NoError(t, err)
				assert.Equal(t, "kept", got.Labels["concurrent"])
				assert.True(t, conditions.IsTrue(got.Status.Conditions, "Other"))
				assert.Equal(t, stage == "status" && change == "label", conditions.IsTrue(got.Status.Conditions, fv1.FunctionConditionReady))
				assert.Equal(t, stage == "spec" && change == "label", got.Spec.Package.PackageRef.ResourceVersion == pkg.ResourceVersion)
				assert.Equal(t, change == "label", writes == 2)
			})
		}
	}
}

func TestFunctionPublicationGeneration(t *testing.T) {
	t.Parallel()
	for _, winner := range []string{"builder", "cli"} {
		t.Run(winner, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pkg := ociPkg("pkg", digestA, "")
			fn := fnForPkg("fn", pkg.Name, "old", nil)
			fn.Generation = 1
			for _, kind := range []string{fv1.FunctionConditionReady, fv1.FunctionConditionPackageReady} {
				conditions.Set(&fn.Status.Conditions, metav1.Condition{Type: kind, Status: metav1.ConditionTrue,
					Reason: fv1.FunctionReasonPackageReady, ObservedGeneration: 1})
			}
			fc := newFissionFake(pkg, fn)
			r := newTestPackageReconciler(t, fc)
			fc.PrependReactor("update", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
				if a.GetSubresource() == "status" {
					return false, nil, nil
				}
				live := updatedObject[*fv1.Function](t, a).DeepCopy()
				live.Generation++
				require.NoError(t, fc.Tracker().Update(a.GetResource(), live, live.Namespace))
				if winner == "cli" {
					return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), live.Name, nil)
				}
				return true, live, nil
			})
			listed := []fv1.Function{*fn}
			n, err := r.restampReferencingFunctions(ctx, pkg, listed, false)
			require.NoError(t, err)
			assert.Equal(t, winner == "builder", n == 1)
			require.NoError(t, markFunctionsForPackage(ctx, r.logger, fc, listed, pkg, true))
			got, err := fc.CoreV1().Functions(fn.Namespace).Get(ctx, fn.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Len(t, got.Status.Conditions, 2)
			for _, c := range got.Status.Conditions {
				assert.Equal(t, int64(2), c.ObservedGeneration, c.Type)
			}
		})
	}
}

func TestInitialPackageWrite(t *testing.T) {
	t.Parallel()
	observed := ociPkg("initial", digestA, "")
	observed.Status = fv1.PackageStatus{}
	observed.UID = "original"
	t.Run("current observation", func(t *testing.T) {
		t.Parallel()
		fc := newFissionFake(observed.DeepCopy())
		saved, err := setInitialBuildStatus(t.Context(), fc, observed)
		require.NoError(t, err)
		require.NotNil(t, saved)
		assert.Equal(t, PackageContentHash(observed.Spec), saved.Status.ContentHash)
		assert.Empty(t, observed.Status)
		actions := fc.Actions()
		require.Len(t, actions, 1)
		assert.Equal(t, "update", actions[0].GetVerb())
		assert.Equal(t, "status", actions[0].GetSubresource())
	})
	t.Run("source build uses current input", func(t *testing.T) {
		t.Parallel()
		source := sourcePkg(observed.Name, "")
		require.True(t, initializePackageStatus(observed, source))
		assert.Equal(t, fv1.BuildStatusPending, source.Status.BuildStatus)
		assert.Equal(t, PackageContentHash(source.Spec), source.Status.ContentHash)
	})
	for name, change := range map[string]func(*fv1.Package){
		"replacement":  func(p *fv1.Package) { p.UID = "other" },
		"deleting":     func(p *fv1.Package) { now := metav1.Now(); p.DeletionTimestamp = &now },
		"active build": func(p *fv1.Package) { p.Status.BuildStatus = fv1.BuildStatusRunning },
		"seeded":       func(p *fv1.Package) { p.Status.BuildStatus = fv1.BuildStatusNone; p.Status.ContentHash = "existing" },
		"propagating": func(p *fv1.Package) {
			p.Status.BuildStatus = fv1.BuildStatusNone
			p.Status.Conditions = []metav1.Condition{{Type: fv1.PackageConditionReferencesUpdating, Status: metav1.ConditionTrue}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			live := observed.DeepCopy()
			change(live)
			fc := newFissionFake(live)
			fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), live.Name, nil)
			})
			saved, err := setInitialBuildStatus(t.Context(), fc, observed)
			require.NoError(t, err)
			assert.Nil(t, saved)
			require.Len(t, fc.Actions(), 2)
			assert.Equal(t, "get", fc.Actions()[1].GetVerb())
		})
	}
}
