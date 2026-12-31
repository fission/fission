// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestFunctionReadyOwner(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"metadata", "replacement", "generation", "deleting", "version"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			served := &fv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "fn", Namespace: "default", UID: "original", Generation: 1}}
			live := served.DeepCopy()
			live.ResourceVersion = "updated"
			switch change {
			case "replacement":
				live.UID = "other"
			case "generation":
				live.Generation++
			case "deleting":
				now := metav1.Now()
				live.DeletionTimestamp = &now
			case "version":
				served.Labels = map[string]string{fv1.FUNCTION_VERSION: "fn-v1"}
			}
			fc := fissionfake.NewSimpleClientset(live) //nolint:staticcheck
			SetFunctionReady(t.Context(), logr.Discard(), fc, served, fv1.FunctionReasonReady, "serving")
			got, err := fc.CoreV1().Functions(live.Namespace).Get(t.Context(), live.Name, metav1.GetOptions{})
			require.NoError(t, err)
			if change != "metadata" {
				assert.Zero(t, len(got.Status.Conditions))
				return
			}
			c := conditions.Find(got.Status.Conditions, fv1.FunctionConditionReady)
			require.NotNil(t, c)
			assert.Equal(t, served.Generation, c.ObservedGeneration)
			assert.Equal(t, metav1.ConditionTrue, c.Status)
		})
	}
}

func TestFunctionReadyPackageFailure(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		generation int64
		want       metav1.ConditionStatus
	}{
		{"same revision", 2, metav1.ConditionFalse},
		{"prior revision", 1, metav1.ConditionTrue},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			served := &fv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "fn", Namespace: "default", UID: "original", Generation: 2}}
			live := served.DeepCopy()
			for _, kind := range []string{fv1.FunctionConditionPackageReady, fv1.FunctionConditionReady} {
				conditions.Set(&live.Status.Conditions, metav1.Condition{Type: kind, Status: metav1.ConditionFalse,
					ObservedGeneration: test.generation, Reason: fv1.FunctionReasonPackageFailed})
			}
			fc := fissionfake.NewSimpleClientset(live) //nolint:staticcheck
			SetFunctionReady(t.Context(), logr.Discard(), fc, served, fv1.FunctionReasonReady, "delayed")
			got, err := fc.CoreV1().Functions(live.Namespace).Get(t.Context(), live.Name, metav1.GetOptions{})
			require.NoError(t, err)
			c := conditions.Find(got.Status.Conditions, fv1.FunctionConditionReady)
			require.NotNil(t, c)
			assert.Equal(t, test.want, c.Status)
			assert.Equal(t, served.Generation, c.ObservedGeneration)
		})
	}
}
