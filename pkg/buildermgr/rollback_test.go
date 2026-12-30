// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package buildermgr

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
)

func updatedObject[T runtime.Object](t *testing.T, action ktesting.Action) T {
	t.Helper()
	update, ok := action.(ktesting.UpdateAction)
	require.True(t, ok, "expected an update action, got %T", action)
	obj, ok := update.GetObject().(T)
	require.True(t, ok, "unexpected update object %T", update.GetObject())
	return obj
}

func TestInterruptedPackageRollback(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"second function", "final status"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			first := ociPkg("p", digestA, "")
			hashA := PackageContentHash(first.Spec)
			pkg := ociPkg("p", digestB, hashA)
			pkg.Generation = 2
			pinned := fnForPkg("pinned", "p", "old", map[string]string{fv1.PackageAutoFollowDisabledAnnotation: "true"})
			fc := newFissionFake(pkg, fnForPkg("a", "p", "old", nil), fnForPkg("b", "p", "old", nil), pinned)
			interrupted := errors.New("interrupted write")
			writes := 0
			stop := true
			fc.PrependReactor("update", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
				writes++
				if stop && point == "second function" && writes == 2 {
					return true, nil, interrupted
				}
				return false, nil, nil
			})
			fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
				if stop && point == "final status" && a.GetSubresource() == "status" && updatedObject[*fv1.Package](t, a).Status.ContentHash == PackageContentHash(pkg.Spec) {
					return true, nil, interrupted
				}
				return false, nil, nil
			})
			r := newTestPackageReconciler(t, fc)
			_, err := r.reconcileContentChange(ctx, pkg)
			require.ErrorIs(t, err, interrupted)
			stop = false
			require.Equal(t, 2, writes)
			packages := fc.CoreV1().Packages("default")
			live, err := packages.Get(ctx, "p", metav1.GetOptions{})
			require.NoError(t, err)
			live.Spec = first.Spec
			live.Generation++
			live.ResourceVersion = "rollback"
			live, err = packages.Update(ctx, live, metav1.UpdateOptions{})
			require.NoError(t, err)

			restarted := newTestPackageReconciler(t, fc)
			_, err = restarted.reconcileContentChange(ctx, live)
			require.NoError(t, err)
			for _, name := range []string{"a", "b"} {
				got, err := fc.CoreV1().Functions("default").Get(ctx, name, metav1.GetOptions{})
				require.NoError(t, err)
				assert.Equal(t, "rollback", got.Spec.Package.PackageRef.ResourceVersion)
			}
			kept, err := fc.CoreV1().Functions("default").Get(ctx, pinned.Name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, pinned, kept)
			committed, err := packages.Get(ctx, "p", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, hashA, committed.Status.ContentHash)
			assert.Nil(t, conditions.Find(committed.Status.Conditions, fv1.PackageConditionReferencesUpdating))
			for _, kind := range []string{fv1.PackageConditionBuildSucceeded, fv1.PackageConditionReady} {
				c := conditions.Find(committed.Status.Conditions, kind)
				require.NotNil(t, c)
				assert.Equal(t, committed.Generation, c.ObservedGeneration)
				assert.Equal(t, metav1.ConditionTrue, c.Status)
			}
			assert.Empty(t, committed.Status.PendingReferenceVersion)
			before := len(fc.Actions())
			_, err = restarted.reconcileContentChange(ctx, committed)
			require.NoError(t, err)
			assert.Len(t, fc.Actions(), before)
		})
	}
}

func TestStalePackagePropagation(t *testing.T) {
	t.Parallel()
	stale := ociPkg("p", digestB, "older")
	live := ociPkg("p", digestA, "")
	live.Generation = 3
	live.ResourceVersion = "current"
	live.Status.ContentHash = PackageContentHash(live.Spec)
	fn := fnForPkg("f", "p", "current", nil)
	fc := newFissionFake(live, fn)
	r := newTestPackageReconciler(t, fc)
	_, err := r.reconcileContentChange(t.Context(), stale)
	require.NoError(t, err)
	got, err := fc.CoreV1().Packages("default").Get(t.Context(), "p", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, live.Status.ContentHash, got.Status.ContentHash)
	current, err := fc.CoreV1().Functions("default").Get(t.Context(), "f", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "current", current.Spec.Package.PackageRef.ResourceVersion)
}

func TestRollbackDuringHashCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	previous := ociPkg("p", digestA, "")
	hashA := PackageContentHash(previous.Spec)
	pkg := ociPkg("p", digestB, hashA)
	pkg.Generation = 2
	fc := newFissionFake(pkg, fnForPkg("a", "p", "old", nil))
	r := newTestPackageReconciler(t, fc)
	var conflicted bool
	fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "status" {
			return false, nil, nil
		}
		write := updatedObject[*fv1.Package](t, a)
		if write.Status.ContentHash == hashA || conflicted {
			return false, nil, nil
		}
		conflicted = true
		stored, err := fc.Tracker().Get(a.GetResource(), "default", "p")
		require.NoError(t, err)
		previousPackage, ok := stored.(*fv1.Package)
		require.True(t, ok)
		rollback := previousPackage.DeepCopy()
		rollback.Spec = previous.Spec
		rollback.ResourceVersion = "rollback"
		rollback.Generation++
		require.NoError(t, fc.Tracker().Update(a.GetResource(), rollback, "default"))
		return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), "p", nil)
	})
	result, err := r.reconcileContentChange(ctx, pkg)
	require.NoError(t, err)
	require.True(t, conflicted)
	assert.Equal(t, convergeRequeueInterval, result.RequeueAfter)
	live, err := fc.CoreV1().Packages("default").Get(ctx, "p", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, hashA, live.Status.ContentHash)
	assert.True(t, conditions.IsTrue(live.Status.Conditions, fv1.PackageConditionReferencesUpdating))
	before, err := fc.CoreV1().Functions("default").Get(ctx, "a", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, before.Status.Conditions, "a superseded commit must not publish readiness")
	_, err = r.reconcileContentChange(ctx, live)
	require.NoError(t, err)
	fn, err := fc.CoreV1().Functions("default").Get(ctx, "a", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "rollback", fn.Spec.Package.PackageRef.ResourceVersion)
}

func TestPackageReferenceRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pkg := ociPkg("p", digestB, "older")
	pkg.Generation = 2
	fc := newFissionFake(pkg, fnForPkg("a", "p", "old", nil), fnForPkg("b", "p", "old", nil), fnForPkg("cli", "p", pkg.ResourceVersion, nil))
	r := newTestPackageReconciler(t, fc)
	// The simple tracker doesn't increment resource versions on status writes.
	fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
		write := updatedObject[*fv1.Package](t, a)
		write.ResourceVersion = "marker"
		return false, nil, nil
	})
	interrupted := errors.New("interrupted")
	attempts := map[string]int{}
	statusWrites := map[string]int{}
	fc.PrependReactor("update", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
		name := updatedObject[*fv1.Function](t, a).Name
		if a.GetSubresource() == "status" {
			statusWrites[name]++
			return false, nil, nil
		}
		attempts[name]++
		if name == "b" && attempts[name] == 1 {
			return true, nil, interrupted
		}
		return false, nil, nil
	})
	_, err := r.reconcileContentChange(ctx, pkg)
	require.ErrorIs(t, err, interrupted)
	retry, err := fc.CoreV1().Packages("default").Get(ctx, "p", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "marker", retry.ResourceVersion)
	require.Equal(t, pkg.ResourceVersion, retry.Status.PendingReferenceVersion)
	_, err = r.reconcileContentChange(ctx, retry)
	require.NoError(t, err)
	assert.Equal(t, 1, attempts["a"])
	assert.Equal(t, 2, attempts["b"])
	assert.Zero(t, attempts["cli"])
	assert.Equal(t, map[string]int{"a": 1, "b": 1, "cli": 1}, statusWrites)
}

func TestRollbackWithOlderPackageCRD(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pkg := ociPkg("p", digestA, "")
	pkg.Generation = 3
	pkg.Status.ContentHash = PackageContentHash(pkg.Spec)
	pkg.Status.Conditions = []metav1.Condition{
		{Type: fv1.PackageConditionReferencesUpdating, Status: metav1.ConditionTrue, ObservedGeneration: 2, Reason: "PropagatingDeployment"},
		{Type: fv1.PackageConditionReady, Status: metav1.ConditionTrue, Reason: fv1.PackageReasonNoBuildRequired},
	}
	fc := newFissionFake(pkg, fnForPkg("a", "p", "previous", nil))
	fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
		write := updatedObject[*fv1.Package](t, a)
		write.Status.PendingReferenceVersion = ""
		write.ResourceVersion = "after-status"
		return false, nil, nil
	})
	r := newTestPackageReconciler(t, fc)
	_, err := r.reconcileContentChange(ctx, pkg)
	require.NoError(t, err)
	fn, err := fc.CoreV1().Functions("default").Get(ctx, "a", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "after-status", fn.Spec.Package.PackageRef.ResourceVersion)
	stored, err := fc.CoreV1().Packages("default").Get(ctx, "p", metav1.GetOptions{})
	require.NoError(t, err)
	assert.False(t, conditions.IsTrue(stored.Status.Conditions, fv1.PackageConditionReferencesUpdating))
	assert.True(t, conditions.IsTrue(stored.Status.Conditions, fv1.PackageConditionReady))
}
