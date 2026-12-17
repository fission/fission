// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/statestore/memory"
)

func TestWaitRunDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		store, err := memory.New()
		require.NoError(t, err)
		defer func() { _ = store.Close() }()
		el, err := store.EventLog()
		require.NoError(t, err)
		kv, err := store.KV()
		require.NoError(t, err)
		q, err := store.Queue()
		require.NoError(t, err)
		engine := NewEngine(EngineOptions{EventLog: el, KV: kv, Queue: q, Invoker: NewInvoker(InvokerOptions{EventLog: el, KV: kv})})
		wf := &fv1.Workflow{Namespace: "default", Name: "wf", Spec: *waitSpec()}
		const timeout = 3 * time.Second
		wf.Spec.Timeout = &metav1.Duration{Duration: timeout}
		require.NoError(t, wf.Spec.Validate())
		run := &fv1.WorkflowRun{Namespace: wf.Namespace, Name: "short", UID: "short-id", Spec: fv1.WorkflowRunSpec{WorkflowRef: wf.Name}}
		c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithStatusSubresource(run).WithObjects(wf, run).Build()
		r := &WorkflowRunReconciler{engine: engine, client: c}
		req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(run)}
		for remaining := timeout; remaining > 0; remaining -= time.Second {
			result, err := r.Reconcile(ctx, req)
			require.NoError(t, err)
			assert.Equal(t, remaining, result.RequeueAfter)
			time.Sleep(time.Second) // virtual time, including two unrelated wakes
		}
		result, err := r.Reconcile(ctx, req)
		require.NoError(t, err)
		assert.Zero(t, result)
		require.NoError(t, c.Get(ctx, req.NamespacedName, run))
		assert.Equal(t, fv1.WorkflowRunTimedOut, run.Status.Phase)
		assert.Equal(t, fv1.WorkflowErrTimeout, run.Status.ErrorType)
	})
}

func TestWorkflowNextCheck(t *testing.T) {
	t.Parallel()
	r := &WorkflowRunReconciler{engine: NewEngine(EngineOptions{})}
	s := &RunState{StartedAt: time.Now(), Spec: waitSpec()}
	assert.Equal(t, runResyncInterval, r.nextCheck(s, runResyncInterval).RequeueAfter)
	s.StartedAt = s.StartedAt.Add(-fv1.DefaultWorkflowTimeout)
	assert.Positive(t, r.nextCheck(s, runResyncInterval).RequeueAfter)
	assert.Equal(t, time.Nanosecond, r.nextCheck(s, 5*time.Second).RequeueAfter)
	s.Terminal = fv1.WorkflowRunTimedOut
	assert.Equal(t, 5*time.Second, r.nextCheck(s, 5*time.Second).RequeueAfter)
}

func TestImmediateWorkflowStatus(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	spec := &fv1.WorkflowSpec{StartAt: "done", States: map[string]fv1.WorkflowState{"done": {Type: fv1.WorkflowStateSucceed}}}
	require.NoError(t, spec.Validate())
	h := newHarness(t, spec)
	run := h.run
	run.Generation = 1
	run.Spec.Input = &apiextensionsv1.JSON{Raw: []byte(`{"payload":"` + strings.Repeat("x", spillThreshold) + `"}`)}
	require.NoError(t, run.Spec.Validate())
	wf := &fv1.Workflow{Name: run.Spec.WorkflowRef, Namespace: run.Namespace, Spec: *spec}
	writes := 0
	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithStatusSubresource(run).WithObjects(wf, run).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, cl client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				writes++
				if writes > 1 {
					return assert.AnError
				}
				return cl.SubResource(sub).Update(ctx, obj, opts...)
			},
		}).Build()
	r := &WorkflowRunReconciler{engine: h.engine, client: c}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(run)}
	for range 2 {
		result, err := r.Reconcile(ctx, req)
		require.NoError(t, err)
		require.Zero(t, result)
	}
	var got fv1.WorkflowRun
	require.NoError(t, c.Get(ctx, req.NamespacedName, &got))
	assert.Equal(t, fv1.WorkflowRunSucceeded, got.Status.Phase)
	assert.Equal(t, 1, writes)
	assert.NotNil(t, got.Status.StartedAt)
	assert.NotNil(t, got.Status.FinishedAt)
	assert.Nil(t, got.Status.Output)
	assert.NotEmpty(t, got.Status.OutputRef)
	require.Len(t, got.Status.Conditions, 1)
	assert.Equal(t, metav1.ConditionTrue, got.Status.Conditions[0].Status)
	assert.Equal(t, got.Generation, got.Status.Conditions[0].ObservedGeneration)
	history := h.log(t)
	require.Len(t, history, 2)
	assert.Empty(t, history[1].Output)
	require.Equal(t, got.Status.OutputRef, history[1].OutputRef)
	data, err := h.newEngine().derefFor(run)(got.Status.OutputRef)
	require.NoError(t, err)
	assert.JSONEq(t, string(run.Spec.Input.Raw), string(data))
}

func TestWorkflowFailureCauseUTF8(t *testing.T) {
	t.Parallel()
	h := newHarness(t, pipelineSpec())
	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithStatusSubresource(h.run).WithObjects(h.run).Build()
	r := &WorkflowRunReconciler{engine: h.engine, client: c}
	run := &fv1.WorkflowRun{}
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(h.run), run))
	state := &RunState{Terminal: fv1.WorkflowRunFailed, Cause: []byte(`"` + strings.Repeat("x", 1019) + "界界" + `"`)}
	require.NoError(t, r.writeStatus(t.Context(), run, state))
	assert.True(t, utf8.ValidString(run.Status.Cause))
	assert.LessOrEqual(t, len(run.Status.Cause), 1024)
	assert.True(t, strings.HasSuffix(run.Status.Cause, "..."))
}

func TestLegacyWorkflowOutputAfterStatusFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, waitSpec())
	run := h.run
	output := []byte(`"` + strings.Repeat("a", spillThreshold) + `"`)
	_, err := h.el.Append(ctx, streamName(run), 0, wfLog(t,
		Event{Type: EvRunStarted, Spec: h.spec, Input: output},
		Event{Type: EvTimerFired, State: "pause", Attempt: waitAttempt},
		Event{Type: EvRunSucceeded, Output: output},
	))
	require.NoError(t, err)
	fail := true
	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithStatusSubresource(run).WithObjects(run).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, cl client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				if fail {
					fail = false
					return assert.AnError
				}
				return cl.SubResource(sub).Update(ctx, obj, opts...)
			},
		}).Build()
	r := &WorkflowRunReconciler{engine: h.engine, client: c}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(run)}
	result, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.Positive(t, result.RequeueAfter)
	var got fv1.WorkflowRun
	require.NoError(t, c.Get(ctx, req.NamespacedName, &got))
	assert.False(t, got.Status.Phase.Terminal())
	r.engine = h.newEngine()
	result, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.Zero(t, result)
	require.NoError(t, c.Get(ctx, req.NamespacedName, &got))
	require.Equal(t, fv1.WorkflowRunSucceeded, got.Status.Phase)
	require.NotEmpty(t, got.Status.OutputRef)
	data, err := r.engine.derefFor(run)(got.Status.OutputRef)
	require.NoError(t, err)
	assert.JSONEq(t, string(output), string(data))
	assert.Len(t, h.log(t), 3, "status recovery must not rewrite history")
}

func TestWorkflowRunWatch(t *testing.T) {
	t.Parallel()
	old := &fv1.WorkflowRun{Name: "run", UID: "old", Generation: 1}
	p := workflowRunPredicate()
	next := old.DeepCopy()
	next.ResourceVersion = "2"
	next.Status.Phase = fv1.WorkflowRunRunning
	update := event.UpdateEvent{ObjectOld: old, ObjectNew: next}
	assert.False(t, p.Update(update), "status feedback")
	next.UID = "new"
	assert.True(t, p.Update(update), "same-generation replacement")
	next.UID = old.UID
	next.DeletionTimestamp = new(metav1.Now())
	assert.True(t, p.Update(update), "finalizer cleanup")
	next.DeletionTimestamp = nil
	next.Annotations = map[string]string{CancelAnnotation: "true"}
	assert.True(t, p.Update(update), "cancellation")
}
