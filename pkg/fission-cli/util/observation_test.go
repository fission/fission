// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/driver/dummy"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
)

type waitFunctionGetter func() (*fv1.Function, error)

func (get waitFunctionGetter) Get(context.Context, string, metav1.GetOptions) (*fv1.Function, error) {
	return get()
}

func TestWaitOnObject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, wantErr string
		reads         int
	}{
		{"stale", "", 2},
		{"first missing", "", 2},
		{"replacement", "replaced", 2},
		{"deleted", "deleted", 2},
		{"deleting", "delet", 1},
		{"edited", "", 3},
		{"failed package", "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				reads := 0
				get := waitFunctionGetter(func() (*fv1.Function, error) {
					reads++
					fn := &fv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "fn", UID: "original", Generation: 2}}
					c := metav1.Condition{Type: fv1.FunctionConditionReady, Status: metav1.ConditionTrue, ObservedGeneration: fn.Generation}
					switch tc.name {
					case "first missing", "deleted":
						if tc.name == "first missing" && reads == 1 || tc.name == "deleted" && reads == 2 {
							return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "functions"}, fn.Name)
						}
					case "stale":
						if reads == 1 {
							c.ObservedGeneration--
						}
					case "edited":
						if reads > 1 {
							fn.Generation++
						}
						if reads > 2 {
							c.ObservedGeneration = fn.Generation
						}
					case "replacement":
						if reads > 1 {
							fn.UID = "replacement"
						}
					case "deleting":
						now := metav1.Now()
						fn.DeletionTimestamp = &now
					case "failed package":
						if reads == 1 {
							fn.Status.Conditions = append(fn.Status.Conditions, metav1.Condition{Type: fv1.FunctionConditionPackageReady, Status: metav1.ConditionFalse, ObservedGeneration: fn.Generation})
						}
					}
					if reads == 1 && (tc.name == "deleted" || tc.name == "replacement" || tc.name == "edited") {
						c.Status = metav1.ConditionFalse
					}
					fn.Status.Conditions = append(fn.Status.Conditions, c)
					return fn, nil
				})
				in := dummy.TestFlagSet()
				in.SetString(flagkey.FnName, "fn")
				in.SetString(flagkey.WaitFor, "condition=Ready")
				in.SetDuration(flagkey.WaitTimeout, 5*time.Second)
				err := WaitOn(in, get, "Function", flagkey.FnName)
				if tc.wantErr == "" {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, tc.wantErr)
				}
				assert.Equal(t, tc.reads, reads)
			})
		})
	}
}

func TestWaitOnExplicitStatus(t *testing.T) {
	t.Parallel()
	for _, status := range []metav1.ConditionStatus{metav1.ConditionFalse, metav1.ConditionUnknown, metav1.ConditionTrue} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fn := &fv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "fn", Generation: 2, UID: "one"}}
				reads := 0
				get := waitFunctionGetter(func() (*fv1.Function, error) {
					reads++
					fn.Status.Conditions = []metav1.Condition{{Type: "Custom", Status: status, ObservedGeneration: int64(reads - 1)}}
					return fn, nil
				})
				in := dummy.TestFlagSet()
				in.SetString(flagkey.FnName, fn.Name)
				in.SetString(flagkey.WaitFor, "condition=Custom="+string(status))
				in.SetDuration(flagkey.WaitTimeout, 5*time.Second)
				require.NoError(t, WaitOn(in, get, "Function", flagkey.FnName))
				assert.Equal(t, 3, reads)
			})
		})
	}
}

func TestCurrentConditionStatus(t *testing.T) {
	t.Parallel()
	pkg := &fv1.Package{ObjectMeta: metav1.ObjectMeta{Generation: 2}}
	pkg.Status.Conditions = []metav1.Condition{
		{Type: fv1.PackageConditionReady, Status: metav1.ConditionTrue, ObservedGeneration: 1},
		{Type: fv1.PackageConditionBuildSucceeded, Status: metav1.ConditionUnknown, ObservedGeneration: 2},
	}
	before := pkg.DeepCopy()
	assert.Equal(t, NoneValue, CurrentConditionStatus(pkg, fv1.PackageConditionReady))
	assert.Equal(t, "Unknown", CurrentConditionStatus(pkg, fv1.PackageConditionBuildSucceeded))
	assert.Equal(t, before, pkg)
	now := metav1.Now()
	pkg.DeletionTimestamp = &now
	assert.Equal(t, NoneValue, CurrentConditionStatus(pkg, fv1.PackageConditionBuildSucceeded))
}

func TestWaitForConditionTerminalError(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	denied := apierrors.NewForbidden(schema.GroupResource{Resource: "functions"}, "fn", nil)
	get := func(context.Context) ([]metav1.Condition, error) {
		cancel()
		return nil, denied
	}
	require.ErrorIs(t, WaitForCondition(ctx, get, "Ready", metav1.ConditionTrue, time.Second), denied)
}
