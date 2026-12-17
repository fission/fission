// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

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
