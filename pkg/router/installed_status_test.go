// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestTriggerAdmissionWaitsForInstallation(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"repeat", "rejected", "during build", "cleared conflict"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			fn := incrFn("fn", "default", 1)
			winner := incrTrigger("a", "default", 1, "/dup", "fn")
			loser := incrTrigger("b", "default", 1, "/dup", "fn")
			late := incrTrigger("late", "default", 1, "/late", "fn")
			ts, cl := newIncrementalTS(t, fn, winner, loser, late)
			api := fissionfake.NewClientset(winner, loser, late)
			ts.fissionClient = api
			apply := func(tr *fv1.HTTPTrigger) {
				_, err := ts.applyTriggerIncremental(ctx, tr)
				require.NoError(t, err)
			}
			read := func(tr *fv1.HTTPTrigger) *fv1.HTTPTrigger {
				got, err := api.CoreV1().HTTPTriggers(tr.Namespace).Get(ctx, tr.Name, metav1.GetOptions{})
				require.NoError(t, err)
				return got
			}
			switch stage {
			case "repeat":
				apply(late)
				apply(late)
				assert.Empty(t, read(late).Status.Conditions)
			case "rejected":
				apply(late)
				require.NoError(t, cl.Delete(ctx, fn))
				apply(late)
				ts.materialize(ctx)
				requireCondition(t, read(late), fv1.HTTPTriggerConditionReady, metav1.ConditionFalse, fv1.HTTPTriggerReasonFunctionNotFound)
				return
			case "during build":
				apply(winner)
				apply(loser)
				// The first conflict write runs after the snapshot and swap,
				// before the materializer finishes publishing this batch.
				injected := false
				api.PrependReactor("patch", "httptriggers", func(k8stesting.Action) (bool, runtime.Object, error) {
					if !injected {
						injected = true
						apply(late)
					}
					return false, nil, nil
				})
				ts.materialize(ctx)
				require.True(t, injected)
				assert.Empty(t, read(late).Status.Conditions)
			case "cleared conflict":
				apply(winner)
				apply(loser)
				ts.materialize(ctx)
				require.NoError(t, cl.Delete(ctx, fn))
				apply(loser)
				ts.materialize(ctx)
				requireCondition(t, read(loser), fv1.HTTPTriggerConditionReady, metav1.ConditionFalse, fv1.HTTPTriggerReasonFunctionNotFound)
				return
			}
			ts.materialize(ctx)
			requireCondition(t, read(late), fv1.HTTPTriggerConditionReady, metav1.ConditionTrue, fv1.HTTPTriggerReasonRouteAdmitted)
		})
	}
}

func TestTriggerConflictWinnerChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fn := incrFn("fn", "default", 1)
	a := incrTrigger("a", "default", 1, "/dup", "fn")
	b := incrTrigger("b", "default", 1, "/dup", "fn")
	c := incrTrigger("c", "default", 1, "/dup", "fn")
	ts, cl := newIncrementalTS(t, fn, a, b, c)
	api := fissionfake.NewClientset(a, b, c)
	ts.fissionClient = api
	for _, tr := range []*fv1.HTTPTrigger{a, b, c} {
		_, err := ts.applyTriggerIncremental(ctx, tr)
		require.NoError(t, err)
	}
	ts.materialize(ctx)
	live, err := api.CoreV1().HTTPTriggers("default").Get(ctx, "c", metav1.GetOptions{})
	require.NoError(t, err)
	requireCondition(t, live, fv1.HTTPTriggerConditionReady, metav1.ConditionFalse, fv1.HTTPTriggerReasonRouteConflict)
	require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(c), c))
	c.Status = live.Status
	require.NoError(t, cl.Update(ctx, c))
	ts.deleteTriggerIncremental(client.ObjectKeyFromObject(a))
	ts.materialize(ctx)
	got, err := api.CoreV1().HTTPTriggers("default").Get(ctx, "c", metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, got.Status.Conditions, 2)
	for _, condition := range got.Status.Conditions {
		assert.Contains(t, condition.Message, "default/b")
		assert.Equal(t, metav1.ConditionFalse, condition.Status)
	}
}
