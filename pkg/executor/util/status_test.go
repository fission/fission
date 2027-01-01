// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"testing"
	"testing/synctest"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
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

func TestFunctionReadyConflict(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"metadata", "replacement", "generation", "deleting", "package failure", "already ready"} {
		for _, mode := range []string{"direct", "cached"} {
			t.Run(mode+"/"+change, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					served := &fv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", UID: "served", Generation: 2, ResourceVersion: "10"}}
					live := served.DeepCopy()
					live.ResourceVersion = "11"
					switch change {
					case "replacement":
						live.UID = "new"
					case "generation":
						live.Generation++
					case "deleting":
						now := metav1.Now()
						live.DeletionTimestamp = &now
					case "package failure":
						conditions.Set(&live.Status.Conditions, metav1.Condition{Type: fv1.FunctionConditionPackageReady, Status: metav1.ConditionFalse, ObservedGeneration: 2})
					case "already ready":
						conditions.Set(&live.Status.Conditions, metav1.Condition{Type: fv1.FunctionConditionReady, Status: metav1.ConditionTrue, Reason: fv1.FunctionReasonReady, ObservedGeneration: 2, Message: "winner"})
					}
					fc := fissionfake.NewSimpleClientset(served.DeepCopy()) //nolint:staticcheck
					writes := 0
					fc.PrependReactor("update", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
						writes++
						if writes == 1 {
							require.NoError(t, fc.Tracker().Update(a.GetResource(), live.DeepCopy(), live.Namespace))
							return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), live.Name, nil)
						}
						return false, nil, nil
					})
					if mode == "cached" {
						cache := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(served.DeepCopy()).Build()
						var writer ReadyWriter
						writer.Set(t.Context(), logr.Discard(), fc, cache, served, "serving")
					} else {
						SetFunctionReady(t.Context(), logr.Discard(), fc, served, fv1.FunctionReasonReady, "serving")
					}
					actions := fc.Actions()
					require.GreaterOrEqual(t, len(actions), 2)
					if mode == "cached" {
						assert.Equal(t, "update", actions[0].GetVerb())
						assert.Equal(t, "get", actions[1].GetVerb())
					}

					got, err := fc.CoreV1().Functions(live.Namespace).Get(t.Context(), live.Name, metav1.GetOptions{})
					require.NoError(t, err)
					assert.Equal(t, live.ObjectMeta, got.ObjectMeta)
					if change == "metadata" {
						assert.Equal(t, 2, writes)
						c := conditions.Find(got.Status.Conditions, fv1.FunctionConditionReady)
						require.NotNil(t, c)
						assert.Equal(t, metav1.ConditionTrue, c.Status)
					} else {
						assert.Equal(t, 1, writes)
						assert.Equal(t, live.Status, got.Status)
					}
				})
			})
		}
	}
}

func TestPoolReadyBurst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		live := &fv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", UID: "served", Generation: 2, ResourceVersion: "10"}}
		conditions.Set(&live.Status.Conditions, metav1.Condition{Type: "Other", Status: metav1.ConditionTrue, Reason: "Stored"})
		served := live.DeepCopy()
		served.Status.Conditions[0].Reason = "RPC"
		cache := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(live.DeepCopy()).Build()
		fc := fissionfake.NewSimpleClientset(live.DeepCopy()) //nolint:staticcheck
		release := make(chan struct{})
		fc.PrependReactor("update", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
			<-release
			return false, nil, nil
		})
		var writer ReadyWriter
		for range 32 {
			go writer.Set(t.Context(), logr.Discard(), fc, cache, served, "serving")
		}
		synctest.Wait()
		// The older write is blocked. A new observation can report its
		// own success without waiting for or joining it.
		newer := live.DeepCopy()
		newer.ResourceVersion = "11"
		second := fissionfake.NewSimpleClientset(newer.DeepCopy()) //nolint:staticcheck
		writer.Set(t.Context(), logr.Discard(), second, cache, newer, "new observation")
		nextActions := second.Actions()
		close(release)
		synctest.Wait()
		require.Len(t, nextActions, 2)
		assert.Equal(t, "get", nextActions[0].GetVerb())
		assert.Equal(t, "update", nextActions[1].GetVerb())
		actions := fc.Actions()
		require.Len(t, actions, 1)
		assert.Equal(t, "update", actions[0].GetVerb())
		assert.Equal(t, "status", actions[0].GetSubresource())
		got, err := fc.CoreV1().Functions(live.Namespace).Get(t.Context(), live.Name, metav1.GetOptions{})
		require.NoError(t, err)
		require.NotNil(t, conditions.Find(got.Status.Conditions, fv1.FunctionConditionReady))
		other := conditions.Find(got.Status.Conditions, "Other")
		require.NotNil(t, other)
		assert.Equal(t, "Stored", other.Reason)
		assert.Equal(t, "RPC", served.Status.Conditions[0].Reason)
	})
}
