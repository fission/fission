// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/statestore"
)

func TestCleanupRunReclaimsStreamAndKV(t *testing.T) {
	t.Parallel()

	h := newHarness(t, pipelineSpec())
	s := h.drive(t, h.engine, 10*time.Second)
	require.Equal(t, fv1.WorkflowRunSucceeded, s.Terminal)

	// Seed a spill + checkpoint entry so the cleanup has something to do.
	_, err := runWriter{h.kv, h.el, h.engine.logger}.spill(t.Context(), h.run.Namespace, h.run.Name, string(h.run.UID), []byte(`"blob"`))
	require.NoError(t, err)

	require.NoError(t, h.engine.CleanupRun(t.Context(), h.run.Namespace, h.run.Name, h.run.UID))

	events, err := h.el.Read(t.Context(), streamName(h.run), 0, 100)
	require.NoError(t, err)
	assert.Empty(t, events, "every event payload reclaimed")

	for _, scope := range []statestore.Scope{
		ioScope(h.run.Namespace, h.run.Name),
		checkpointScope(h.run.Namespace, h.run.Name),
	} {
		page, err := h.kv.List(t.Context(), scope, "", statestore.Page{})
		require.NoError(t, err)
		assert.Empty(t, page.Keys, "keyspace %s reclaimed", scope.Keyspace)
	}
}

func TestRetentionSweeper(t *testing.T) {
	t.Parallel()

	now := metav1.Now()
	old := metav1.NewTime(now.Add(-2 * time.Hour))

	wf := &fv1.Workflow{
		Name: "wf", Namespace: "default",
		Spec: fv1.WorkflowSpec{
			StartAt: "a",
			States:  map[string]fv1.WorkflowState{"a": {Type: fv1.WorkflowStateSucceed}},
			HistoryRetention: &fv1.WorkflowRetentionPolicy{
				MaxCount: new(int32(1)),
			},
		},
	}
	run := func(name string, finished metav1.Time) *fv1.WorkflowRun {
		return &fv1.WorkflowRun{
			Name: name, Namespace: "default", UID: types.UID("uid-" + name),
			Finalizers: []string{FinalizerName},
			Spec:       fv1.WorkflowRunSpec{WorkflowRef: "wf"},
			Status: fv1.WorkflowRunStatus{
				Phase: fv1.WorkflowRunSucceeded, FinishedAt: &finished,
			},
		}
	}

	fc := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(wf, run("newest", now), run("older", old)).
		WithIndex(&fv1.WorkflowRun{}, WorkflowRefIndex, func(obj client.Object) []string {
			// SAFETY: this indexer is registered for &fv1.WorkflowRun{} only.
			return []string{obj.(*fv1.WorkflowRun).Spec.WorkflowRef}
		}).
		Build()

	h := newHarness(t, pipelineSpec())
	rs := &RetentionSweeper{client: fc, engine: h.engine}
	rs.sweep(t.Context())

	var runs fv1.WorkflowRunList
	require.NoError(t, fc.List(t.Context(), &runs))
	names := map[string]bool{}
	for _, r := range runs.Items {
		names[r.Name] = true
		// The fake client leaves finalizer-bearing objects in Terminating;
		// deletion was REQUESTED for the older run.
		if r.Name == "older" {
			assert.NotNil(t, r.DeletionTimestamp, "older run deleted by MaxCount=1")
		}
	}
	assert.True(t, names["newest"], "newest kept")
}

func TestRetentionTiedRunsAndLegacyCleanup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, pipelineSpec())
	wf := &fv1.Workflow{Name: "wf", Namespace: "default", Spec: fv1.WorkflowSpec{
		HistoryRetention: &fv1.WorkflowRetentionPolicy{MaxCount: new(int32(1))},
	}}
	finished := metav1.Now()
	legacy := func(name string) *fv1.WorkflowRun {
		return &fv1.WorkflowRun{Name: name, Namespace: wf.Namespace, UID: types.UID("uid-" + name),
			Spec:   fv1.WorkflowRunSpec{WorkflowRef: wf.Name},
			Status: fv1.WorkflowRunStatus{Phase: fv1.WorkflowRunSucceeded, FinishedAt: &finished}}
	}
	first, second := legacy("a"), legacy("b")
	fc := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(wf, first, second).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if runs, ok := list.(*fv1.WorkflowRunList); ok {
					// Force the opposite order to the retention tie-break.
					for _, run := range []*fv1.WorkflowRun{second, first} {
						var item fv1.WorkflowRun
						if err := cl.Get(ctx, client.ObjectKeyFromObject(run), &item); err != nil {
							return err
						}
						runs.Items = append(runs.Items, item)
					}
					return nil
				}
				return cl.List(ctx, list, opts...)
			},
		}).Build()
	scope := ioScope(second.Namespace, second.Name)
	const oldKey = "sha256/legacy"
	require.NoError(t, h.kv.Set(ctx, scope, oldKey, []byte(`"old"`), statestore.SetOptions{}))
	(&RetentionSweeper{client: fc, engine: h.engine}).sweep(ctx)
	var kept, deleting fv1.WorkflowRun
	require.NoError(t, fc.Get(ctx, client.ObjectKeyFromObject(first), &kept))
	require.NoError(t, fc.Get(ctx, client.ObjectKeyFromObject(second), &deleting))
	assert.Nil(t, kept.DeletionTimestamp)
	require.NotNil(t, deleting.DeletionTimestamp)
	require.Contains(t, deleting.Finalizers, FinalizerName)
	data, err := h.engine.derefFor(&deleting)(oldKey)
	require.NoError(t, err)
	assert.JSONEq(t, `"old"`, string(data))
	reconciler := &WorkflowRunReconciler{client: fc, engine: h.engine}
	done, err := reconciler.handleDeletion(ctx, &deleting)
	require.NoError(t, err)
	require.True(t, done)
	_, err = h.kv.Get(ctx, scope, oldKey)
	require.ErrorIs(t, err, statestore.ErrNotFound)
}

func TestRetentionStaleListing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, pipelineSpec())
	current := h.run
	current.ResourceVersion = "10"
	wf := &fv1.Workflow{Name: "wf", Namespace: current.Namespace, Spec: fv1.WorkflowSpec{
		HistoryRetention: &fv1.WorkflowRetentionPolicy{MaxCount: new(int32(0))},
	}}
	old := current.DeepCopy()
	old.UID = "old-uid"
	old.ResourceVersion = "1"
	old.Finalizers = nil
	old.Status.Phase = fv1.WorkflowRunSucceeded
	fc := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(wf, current).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if runs, ok := list.(*fv1.WorkflowRunList); ok {
					runs.Items = []fv1.WorkflowRun{*old}
					return nil
				}
				return cl.List(ctx, list, opts...)
			},
		}).Build()
	// A stale listing must not trigger even legacy cleanup before deletion.
	scope := ioScope(current.Namespace, current.Name)
	require.NoError(t, h.kv.Set(ctx, scope, "legacy", []byte("current"), statestore.SetOptions{}))
	(&RetentionSweeper{client: fc, engine: h.engine}).sweep(ctx)
	_, err := h.kv.Get(ctx, scope, "legacy")
	require.NoError(t, err)
	got := &fv1.WorkflowRun{}
	require.NoError(t, fc.Get(ctx, client.ObjectKeyFromObject(current), got))
	assert.Equal(t, current.UID, got.UID)
	assert.Nil(t, got.DeletionTimestamp)
}

func TestCleanupRunRecreatedName(t *testing.T) {
	t.Parallel()
	h := newHarness(t, pipelineSpec())
	ctx := t.Context()
	run := h.run
	for _, uid := range []string{string(run.UID), "old-uid"} {
		_, err := h.el.Append(ctx, streamNameForUID(uid), 0, wfLog(t, Event{Type: EvRunStarted}))
		require.NoError(t, err)
	}
	ref, err := runWriter{h.kv, h.el, h.engine.logger}.spill(ctx, run.Namespace, run.Name, string(run.UID), []byte(`"replacement"`))
	require.NoError(t, err)
	state := newRunState()
	state.LastSeq = checkpointEvery
	h.engine.saveCheckpoint(ctx, run, state)
	previous := run.DeepCopy()
	previous.UID = "old-uid"
	oldRef, err := runWriter{h.kv, h.el, h.engine.logger}.spill(ctx, run.Namespace, run.Name, string(previous.UID), []byte(`"replacement"`))
	require.NoError(t, err)
	require.NotEqual(t, ref, oldRef)
	h.engine.saveCheckpoint(ctx, previous, state)
	// Another replica can finish cleanup after a new run has reused the name.
	require.NoError(t, h.engine.CleanupRun(ctx, run.Namespace, run.Name, "old-uid"))
	_, err = h.engine.derefFor(previous)(oldRef)
	require.ErrorIs(t, err, statestore.ErrNotFound)
	restored, err := h.engine.loadCheckpoint(ctx, run)
	require.NoError(t, err)
	assert.Equal(t, state.LastSeq, restored.LastSeq)
	data, err := h.engine.derefFor(run)(ref)
	require.NoError(t, err)
	assert.JSONEq(t, `"replacement"`, string(data))
}

func TestCleanupDuringConflictRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, pipelineSpec())
	stream := streamName(h.run)
	events := []Event{{Type: EvRunStarted}}
	for range readBatch {
		events = append(events, Event{Type: EvStepScheduled})
	}
	events = append(events, Event{Type: EvRunCancelled})
	head, err := h.el.Append(ctx, stream, 0, wfLog(t, events...))
	require.NoError(t, err)
	// Trim after the first page has been fetched, before the worker reads
	// the terminal event on the second page.
	trimmed := false
	seq, err := appendGuarded(ctx, h.el, stream, 1, Event{Type: EvTimerFired}, func(ev Event) bool {
		if !trimmed {
			require.NoError(t, h.engine.CleanupRun(ctx, h.run.Namespace, h.run.Name, h.run.UID))
			trimmed = true
		}
		return isTerminalEvent(ev.Type)
	})
	require.NoError(t, err)
	assert.Equal(t, head, seq)
	assert.Empty(t, h.log(t))
}

func TestCleanupLegacyTimerTail(t *testing.T) {
	t.Parallel()
	h := newHarness(t, waitSpec())
	ctx := t.Context()
	stream := streamName(h.run)
	head, err := h.el.Append(ctx, stream, 0, wfLog(t,
		Event{Type: EvRunStarted}, Event{Type: EvRunCancelled}, Event{Type: EvTimerFired},
	))
	require.NoError(t, err)
	require.NoError(t, h.engine.CleanupRun(ctx, h.run.Namespace, h.run.Name, h.run.UID))
	after, err := h.el.Head(ctx, stream)
	require.NoError(t, err)
	assert.Equal(t, head, after, "cleanup must not append a second terminal")
	assert.Empty(t, h.log(t))
}

func TestCleanupRunLateWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, pipelineSpec())
	run := h.run
	stream := streamName(run)
	head, err := h.el.Append(ctx, stream, 0, wfLog(t,
		Event{Type: EvRunStarted}, Event{Type: EvStepScheduled, State: "a", Attempt: 1},
	))
	require.NoError(t, err)
	iv := invocation{
		runKey: client.ObjectKeyFromObject(run), namespace: run.Namespace,
		runUID: string(run.UID), stream: stream, expectedSeq: head,
		state: "a", stateSpec: h.spec.States["a"], attempt: 1,
	}
	require.NoError(t, h.engine.CleanupRun(ctx, run.Namespace, run.Name, run.UID))
	body := []byte(`"` + strings.Repeat("a", spillThreshold+1) + `"`)
	_, err = h.engine.invoker.appendResult(iv, outcome{succeeded: true, body: body})
	require.NoError(t, err)
	state := newRunState()
	state.LastSeq = checkpointEvery
	h.engine.saveCheckpoint(ctx, run, state)
	assert.Empty(t, h.log(t))
	for _, scope := range []statestore.Scope{ioScope(run.Namespace, run.Name), checkpointScope(run.Namespace, run.Name)} {
		page, err := h.kv.List(ctx, scope, "", statestore.Page{})
		require.NoError(t, err)
		assert.Empty(t, page.Keys, "late write recreated %s", scope.Keyspace)
	}
}

type unreadableRunLog struct{ statestore.EventLog }

func (unreadableRunLog) Read(context.Context, string, int64, int) ([]statestore.Event, error) {
	return nil, statestore.ErrClosed
}

func TestLateWriteReadFailurePreservesLiveData(t *testing.T) {
	t.Parallel()
	h := newHarness(t, pipelineSpec())
	ctx := t.Context()
	run := h.run
	_, err := h.el.Append(ctx, streamName(run), 0, wfLog(t, Event{Type: EvRunStarted}))
	require.NoError(t, err)
	w := runWriter{h.kv, h.el, h.engine.logger}
	body := []byte(`"shared"`)
	ref, err := w.spill(ctx, run.Namespace, run.Name, string(run.UID), body)
	require.NoError(t, err)
	// A second worker writes the same bytes but cannot check the log.
	w.el = unreadableRunLog{h.el}
	_, err = w.spill(ctx, run.Namespace, run.Name, string(run.UID), body)
	require.NoError(t, err)
	got, err := h.engine.derefFor(run)(ref)
	require.NoError(t, err)
	assert.JSONEq(t, string(body), string(got))
}
