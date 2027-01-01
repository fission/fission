// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package router

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
)

// Exercise real status subresource conflicts. A delayed mux result can only
// describe the trigger UID and generation used to build that mux.
func TestTriggerStatusRevision(t *testing.T) {
	cluster := &envtest.Environment{CRDDirectoryPaths: []string{"../../crds/v1/fission.io_httptriggers.yaml"}}
	cfg, err := cluster.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cluster.Stop()) })
	api, err := versioned.NewForConfig(cfg)
	require.NoError(t, err)
	ts := &HTTPTriggerSet{fissionClient: api}
	triggers := api.CoreV1().HTTPTriggers("default")
	for _, change := range []string{"generation", "replacement", "deletion", "condition"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			obj := incrTrigger(change, "default", 1, "/old", "fn")
			obj.UID, obj.ResourceVersion = "", ""
			if change == "deletion" {
				obj.Finalizers = []string{"example.org/hold"}
			}
			old, err := triggers.Create(ctx, obj, metav1.CreateOptions{})
			require.NoError(t, err)
			cur := old.DeepCopy()
			switch change {
			case "generation":
				cur.Spec.RelativeURL = "/new"
				cur, err = triggers.Update(ctx, cur, metav1.UpdateOptions{})
				require.NoError(t, err)
				require.Greater(t, cur.Generation, old.Generation)
			case "replacement":
				require.NoError(t, triggers.Delete(ctx, change, metav1.DeleteOptions{}))
				cur, err = triggers.Create(ctx, obj, metav1.CreateOptions{})
				require.NoError(t, err)
				require.NotEqual(t, old.UID, cur.UID)
			case "deletion":
				require.NoError(t, triggers.Delete(ctx, change, metav1.DeleteOptions{}))
			case "condition":
				conditions.Set(&cur.Status.Conditions, metav1.Condition{Type: "Other", Status: metav1.ConditionTrue, Reason: "Keep"})
				_, err = triggers.UpdateStatus(ctx, cur, metav1.UpdateOptions{})
				require.NoError(t, err)
			}
			ts.markTriggerCondition(ctx, old, metav1.ConditionTrue, fv1.HTTPTriggerReasonRouteAdmitted, "accepted", "serving")
			got, err := triggers.Get(ctx, change, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Empty(t, old.Status.Conditions)
			if change != "condition" {
				assert.Empty(t, got.Status.Conditions)
				return
			}
			requireCondition(t, got, "Other", metav1.ConditionTrue, "Keep")
			for _, typ := range []string{fv1.HTTPTriggerConditionReady, fv1.HTTPTriggerConditionRouteAdmitted} {
				requireCondition(t, got, typ, metav1.ConditionTrue, fv1.HTTPTriggerReasonRouteAdmitted)
				assert.Equal(t, old.Generation, conditions.Find(got.Status.Conditions, typ).ObservedGeneration)
			}
		})
	}
}
