// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package buildermgr

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
)

func TestDeploymentReadiness(t *testing.T) {
	t.Parallel()
	for _, before := range []fv1.BuildStatus{fv1.BuildStatusNone, fv1.BuildStatusSucceeded, fv1.BuildStatusFailed} {
		t.Run(string(before), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pkg := ociPkg("p", digestB, "old")
			pkg.Generation = 2
			pkg.Status.BuildStatus = before
			if before != fv1.BuildStatusNone {
				pkg.Status.BuildRequestID = "old"
				pkg.Status.BuildLog = "previous build"
				conditions.Set(&pkg.Status.Conditions, metav1.Condition{Type: fv1.PackageConditionOCIPublished, Status: metav1.ConditionTrue, ObservedGeneration: 1})
			}
			conditions.SetPackageBuild(&pkg.Status, 1)
			fn := fnForPkg("f", "p", "old", nil)
			fn.Generation = 3
			cli := fnForPkg("cli", "p", pkg.ResourceVersion, nil)
			cli.Generation = 4
			conditions.Set(&cli.Status.Conditions, metav1.Condition{
				Type: fv1.FunctionConditionReady, Status: metav1.ConditionTrue, Reason: fv1.FunctionReasonReady,
				ObservedGeneration: cli.Generation, Message: "already serving",
			})
			pinned := fnForPkg("pinned", "p", "old", map[string]string{fv1.PackageAutoFollowDisabledAnnotation: "true"})
			fc := newFissionFake(pkg, fn, cli, pinned)
			r := newTestPackageReconciler(t, fc, pkg.DeepCopy())
			_, err := r.Reconcile(ctx, ctrl.Request{Name: pkg.Name, Namespace: pkg.Namespace})
			require.NoError(t, err)
			got, err := fc.CoreV1().Packages(pkg.Namespace).Get(ctx, pkg.Name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, fv1.BuildStatusNone, got.Status.BuildStatus)
			assert.Empty(t, got.Status.BuildRequestID)
			assert.Empty(t, got.Status.BuildLog)
			assert.Nil(t, conditions.Find(got.Status.Conditions, fv1.PackageConditionOCIPublished))
			for _, kind := range []string{fv1.PackageConditionReady, fv1.PackageConditionBuildSucceeded} {
				c := conditions.Find(got.Status.Conditions, kind)
				require.NotNil(t, c)
				assert.Equal(t, got.Generation, c.ObservedGeneration)
				assert.Equal(t, fv1.PackageReasonNoBuildRequired, c.Reason)
				assert.Equal(t, metav1.ConditionTrue, c.Status)
			}
			functions := fc.CoreV1().Functions(pkg.Namespace)
			untouched, err := functions.Get(ctx, pinned.Name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, pinned, untouched)
			for _, name := range []string{fn.Name, cli.Name} {
				f, err := functions.Get(ctx, name, metav1.GetOptions{})
				require.NoError(t, err)
				for _, kind := range []string{fv1.FunctionConditionPackageReady, fv1.FunctionConditionReady} {
					c := conditions.Find(f.Status.Conditions, kind)
					require.NotNil(t, c, name)
					assert.Equal(t, f.Generation, c.ObservedGeneration)
					if name == cli.Name && kind == fv1.FunctionConditionReady {
						assert.Equal(t, fv1.FunctionReasonReady, c.Reason)
						assert.Equal(t, "already serving", c.Message)
					}
					assert.Equal(t, metav1.ConditionTrue, c.Status)
				}
			}
		})
	}
}

func TestDeploymentRemoved(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pkg := ociPkg("p", digestA, "old")
	pkg.Generation = 2
	pkg.Spec.Deployment = fv1.Archive{}
	conditions.SetPackageBuild(&pkg.Status, 1)
	fn := fnForPkg("fn", pkg.Name, "previous", nil)
	fc := newFissionFake(pkg, fn)
	req := ctrl.Request{Name: pkg.Name, Namespace: pkg.Namespace}
	r := newTestPackageReconciler(t, fc, pkg.DeepCopy())
	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	got, err := fc.CoreV1().Packages(pkg.Namespace).Get(ctx, pkg.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, fv1.BuildStatusFailed, got.Status.BuildStatus)
	assert.Contains(t, got.Status.BuildLog, "empty")
	assert.False(t, conditions.IsTrue(got.Status.Conditions, fv1.PackageConditionReady))
	f, err := fc.CoreV1().Functions(pkg.Namespace).Get(ctx, fn.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "previous", f.Spec.Package.PackageRef.ResourceVersion)
	c := conditions.Find(f.Status.Conditions, fv1.FunctionConditionPackageReady)
	require.NotNil(t, c)
	assert.Equal(t, metav1.ConditionFalse, c.Status)
	before := len(fc.Actions())
	_, err = newTestPackageReconciler(t, fc, got).Reconcile(ctx, req)
	require.NoError(t, err)
	assert.Len(t, fc.Actions(), before)
}
