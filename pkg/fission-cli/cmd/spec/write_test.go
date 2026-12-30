// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestSpecWriteConflict(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"replace", "transfer", "delete", "edit", "labels", "status"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			original := fn("hello", "old", true)
			original.UID = "original"
			original.ResourceVersion = "one"
			original.Finalizers = []string{"example.org/cleanup"}
			original.OwnerReferences = []metav1.OwnerReference{{Name: "parent", UID: "parent"}}
			fc := fissionfake.NewSimpleClientset(&original) //nolint:staticcheck
			attempts := 0
			fc.PrependReactor("update", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
				attempts++
				if attempts > 1 {
					return false, nil, nil
				}
				next := original.DeepCopy()
				next.ResourceVersion = "two"
				switch change {
				case "replace":
					next.UID = "replacement"
				case "transfer":
					next.Annotations[FISSION_DEPLOYMENT_UID_KEY] = "other"
				case "labels":
					next.Labels = map[string]string{"new": "label"}
				case "delete":
					now := metav1.Now()
					next.DeletionTimestamp = &now
				case "edit":
					next.Generation++
				}
				require.NoError(t, fc.Tracker().Update(a.GetResource(), next, next.Namespace))
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), original.Name, errors.New("changed"))
			})
			_, _, err := applyFunctions(t.Context(), cmd.Client{FissionClientSet: fc}, frWith(fn("hello", "new", false)), false, true, false)
			got, getErr := fc.CoreV1().Functions(original.Namespace).Get(t.Context(), original.Name, metav1.GetOptions{})
			require.NoError(t, getErr)
			if change != "status" {
				require.Error(t, err)
				assert.Equal(t, 1, attempts)
				assert.Equal(t, "old", got.Spec.Environment.Name)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 2, attempts)
			assert.Equal(t, "new", got.Spec.Environment.Name)
			assert.Equal(t, original.Finalizers, got.Finalizers)
			assert.Equal(t, original.OwnerReferences, got.OwnerReferences)
			assert.Equal(t, original.UID, got.UID)
		})
	}
}

func TestSpecWritePackageStatus(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"replace", "transfer", "edit", "running", "new failure", "status"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				pkg := fv1.Package{Name: "pkg", Namespace: "default", UID: "original", ResourceVersion: "one", Generation: 1, Annotations: map[string]string{FISSION_DEPLOYMENT_UID_KEY: testDeployUID}}
				pkg.Status.BuildStatus = fv1.BuildStatusFailed
				fr := frWith()
				desired := pkg.DeepCopy()
				desired.ObjectMeta = metav1.ObjectMeta{Name: pkg.Name, Namespace: pkg.Namespace}
				desired.Spec.BuildCommand = "make"
				desired.Spec.Source = fv1.Archive{Type: fv1.ArchiveTypeLiteral, Literal: []byte("source")}
				fr.Packages = []fv1.Package{*desired}
				fc := fissionfake.NewSimpleClientset(&pkg) //nolint:staticcheck
				writes := 0
				fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
					u, ok := a.(ktesting.UpdateAction)
					require.True(t, ok)
					body, ok := u.GetObject().(*fv1.Package)
					require.True(t, ok)
					if a.GetSubresource() == "" {
						saved := body.DeepCopy()
						saved.ResourceVersion = "two"
						saved.UID = pkg.UID
						saved.Generation = 2
						saved.Status = pkg.Status
						require.NoError(t, fc.Tracker().Update(a.GetResource(), saved, saved.Namespace))
						return true, saved, nil
					}
					writes++
					if writes > 1 {
						return false, nil, nil
					}
					next := body.DeepCopy()
					next.Status = pkg.Status
					next.ResourceVersion = "three"
					next.Status.PendingReferenceVersion = "other"
					switch change {
					case "replace":
						next.UID = "other"
					case "transfer":
						next.Annotations[FISSION_DEPLOYMENT_UID_KEY] = "other"
					case "edit":
						next.Generation++
					case "new failure":
						next.Status.BuildLog = "new failure"
					case "running":
						next.Status.BuildStatus = fv1.BuildStatusRunning
						next.Status.BuildAttemptID = "new"
					}
					require.NoError(t, fc.Tracker().Update(a.GetResource(), next, next.Namespace))
					return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), pkg.Name, errors.New("changed"))
				})
				_, _, err := applyPackages(t.Context(), cmd.Client{FissionClientSet: fc}, fr, []fv1.Package{pkg}, false, false, false)
				got, getErr := fc.CoreV1().Packages(pkg.Namespace).Get(t.Context(), pkg.Name, metav1.GetOptions{})
				require.NoError(t, getErr)
				if change == "status" {
					require.NoError(t, err)
					assert.Equal(t, 2, writes)
					assert.Equal(t, "other", got.Status.PendingReferenceVersion)
					assert.Equal(t, fv1.BuildStatusPending, got.Status.BuildStatus)
					ready := conditions.Find(got.Status.Conditions, fv1.PackageConditionReady)
					require.NotNil(t, ready)
					assert.Equal(t, metav1.ConditionFalse, ready.Status)
					assert.Equal(t, got.Generation, ready.ObservedGeneration)
					return
				}
				if change == "running" {
					require.NoError(t, err)
					assert.Equal(t, "new", got.Status.BuildAttemptID)
				} else {
					require.Error(t, err)
				}
				assert.Equal(t, 1, writes)
				assert.NotEqual(t, fv1.BuildStatusPending, got.Status.BuildStatus)
			})
		})
	}
}

func TestSpecWritePackageWait(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"cancel", "edit", "published", "timeout"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				pkg := fv1.Package{Name: "pkg", Namespace: "default", UID: "original", Generation: 1, Annotations: map[string]string{FISSION_DEPLOYMENT_UID_KEY: testDeployUID}}
				pkg.Spec.Source = fv1.Archive{Type: fv1.ArchiveTypeLiteral, Literal: []byte("source")}
				pkg.Status.BuildStatus = fv1.BuildStatusRunning
				live := pkg.DeepCopy()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				switch change {
				case "cancel":
					cancel()
				case "published", "edit":
					live.Generation++
					live.Spec.Deployment = fv1.Archive{Type: fv1.ArchiveTypeLiteral, Literal: []byte("result")}
					live.Status.BuildStatus = fv1.BuildStatusSucceeded
					if change == "edit" {
						live.Spec.BuildCommand = "other"
					}
				}
				fc := fissionfake.NewSimpleClientset(live) //nolint:staticcheck
				fr := frWith()
				fr.Packages = []fv1.Package{{Name: pkg.Name, Namespace: pkg.Namespace}}
				_, _, err := applyPackages(ctx, cmd.Client{FissionClientSet: fc}, fr, []fv1.Package{pkg}, false, false, false)
				if change == "published" {
					require.NoError(t, err)
					got, err := fc.CoreV1().Packages(pkg.Namespace).Get(ctx, pkg.Name, metav1.GetOptions{})
					require.NoError(t, err)
					assert.True(t, got.Spec.Source.IsEmpty())
					return
				}
				require.Error(t, err)
				if change == "cancel" {
					assert.ErrorIs(t, err, context.Canceled)
				}
				if change == "timeout" {
					assert.ErrorIs(t, err, context.DeadlineExceeded)
				}
				for _, a := range fc.Actions() {
					assert.NotEqual(t, "update", a.GetVerb())
				}
			})
		})
	}
}
