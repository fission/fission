// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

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
	_, err := spill(t.Context(), h.kv, h.run.Namespace, h.run.Name, []byte(`"blob"`))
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
