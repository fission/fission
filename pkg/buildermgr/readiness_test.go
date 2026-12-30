// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package buildermgr

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/event"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
)

func TestResumeReadiness(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"lost commit response", "second function", "lost cleanup response"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pkg := ociPkg("pkg", digestB, "previous")
			pkg.Generation = 2
			req := ctrl.Request{Name: pkg.Name, Namespace: pkg.Namespace}
			fc := newFissionFake(pkg, fnForPkg("a", pkg.Name, "old", nil), fnForPkg("b", pkg.Name, "old", nil))
			packages := fc.CoreV1().Packages(pkg.Namespace)
			writes := map[string]int{}
			specWrites := 0
			interrupted := errors.New("connection closed")
			injected := false
			fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
				obj := updatedObject[*fv1.Package](t, a)
				if injected || obj.Status.ContentHash != PackageContentHash(pkg.Spec) {
					return false, nil, nil
				}
				pending := conditions.IsTrue(obj.Status.Conditions, fv1.PackageConditionFunctionReadinessPending)
				if (point == "lost commit response" && pending) || (point == "lost cleanup response" && !pending) {
					injected = true
					require.NoError(t, fc.Tracker().Update(a.GetResource(), obj, obj.Namespace))
					return true, nil, interrupted
				}
				return false, nil, nil
			})
			fc.PrependReactor("update", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
				if a.GetSubresource() != "status" {
					specWrites++
					return false, nil, nil
				}
				name := updatedObject[*fv1.Function](t, a).Name
				if !injected && point == "second function" && len(writes) == 1 {
					injected = true
					return true, nil, interrupted
				}
				writes[name]++
				return false, nil, nil
			})
			r := newTestPackageReconciler(t, fc, pkg.DeepCopy())
			_, err := r.Reconcile(ctx, req)
			require.ErrorIs(t, err, interrupted)
			require.True(t, injected)
			live, err := packages.Get(ctx, pkg.Name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, point != "lost cleanup response", conditions.IsTrue(live.Status.Conditions, fv1.PackageConditionFunctionReadinessPending))
			restarted := newTestPackageReconciler(t, fc, live.DeepCopy())
			_, err = restarted.Reconcile(ctx, req)
			require.NoError(t, err)
			assert.Equal(t, 2, specWrites)
			assert.Equal(t, map[string]int{"a": 1, "b": 1}, writes)
			done, err := packages.Get(ctx, pkg.Name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Empty(t, done.Status.ReadinessReferenceVersions)
			assert.Nil(t, conditions.Find(done.Status.Conditions, fv1.PackageConditionFunctionReadinessPending))
			assert.Equal(t, fv1.BuildStatusNone, done.Status.BuildStatus)
		})
	}
}

func TestResumeReadinessOwnership(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"both stamps", "failed", "new request", "deleted", "legacy", "already delivered", "new generation"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pkg := ociPkg("pkg", digestB, "")
			pkg.Generation = 2
			pkg.UID = "pkg"
			pkg.Status.ContentHash = PackageContentHash(pkg.Spec)
			queueReadiness(pkg, "controller", "cli")
			if change == "failed" {
				pkg.Status.BuildStatus = fv1.BuildStatusFailed
				pkg.Spec.Deployment = fv1.Archive{}
				pkg.Status.ContentHash = PackageContentHash(pkg.Spec)
				queueReadiness(pkg)
			}
			live := pkg.DeepCopy()
			switch change {
			case "new request":
				live.Status.BuildRequestID = "new"
			case "deleted":
				now := metav1.Now()
				live.DeletionTimestamp = &now
			case "legacy":
				live.Status.ReadinessReferenceVersions = nil
			case "already delivered":
				conditions.Delete(&live.Status.Conditions, fv1.PackageConditionFunctionReadinessPending)
			case "new generation":
				live.Generation++
			}
			fc := newFissionFake(live, fnForPkg("a", pkg.Name, "controller", nil),
				fnForPkg("b", pkg.Name, "cli", nil), fnForPkg("c", pkg.Name, "different", nil))
			r := newTestPackageReconciler(t, fc, pkg.DeepCopy())
			_, err := r.Reconcile(ctx, ctrl.Request{Name: pkg.Name, Namespace: pkg.Namespace})
			require.NoError(t, err)
			for _, name := range []string{"a", "b", "c"} {
				got, err := fc.CoreV1().Functions(pkg.Namespace).Get(ctx, name, metav1.GetOptions{})
				require.NoError(t, err)
				c := conditions.Find(got.Status.Conditions, fv1.FunctionConditionPackageReady)
				switch {
				case change == "failed":
					require.NotNil(t, c)
					assert.Equal(t, metav1.ConditionFalse, c.Status)
				case change == "both stamps" && name != "c":
					require.NotNil(t, c)
					assert.Equal(t, metav1.ConditionTrue, c.Status)
				default:
					assert.Nil(t, c)
				}
			}
			if change == "new request" || change == "new generation" || change == "deleted" {
				got, err := fc.CoreV1().Packages(live.Namespace).Get(ctx, live.Name, metav1.GetOptions{})
				require.NoError(t, err)
				assert.Equal(t, live, got)
			}
		})
	}
}

func TestResumeReadinessTrigger(t *testing.T) {
	t.Parallel()
	p := buildTriggerPredicate()
	done := ociPkg("pkg", digestA, "hash")
	pending := done.DeepCopy()
	queueReadiness(pending, "controller", "controller")
	assert.Equal(t, []string{"controller"}, pending.Status.ReadinessReferenceVersions)
	assert.True(t, p.Update(event.UpdateEvent{ObjectOld: done, ObjectNew: pending}))
	assert.False(t, p.Update(event.UpdateEvent{ObjectOld: pending, ObjectNew: pending.DeepCopy()}))
	assert.False(t, p.Update(event.UpdateEvent{ObjectOld: pending, ObjectNew: done}))
	for _, status := range []fv1.BuildStatus{fv1.BuildStatusPending, fv1.BuildStatusRunning} {
		newBuild := pending.DeepCopy()
		newBuild.Status.BuildStatus = status
		assert.False(t, readinessPending(newBuild))
	}
}
