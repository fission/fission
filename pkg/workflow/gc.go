// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/statestore"
)

const (
	// FinalizerName guards run deletion until the stream and KV scopes are
	// reclaimed — whether the delete came from kubectl, the TTL sweeper, or
	// namespace deletion. Workflows have the CR to hang cleanup on (the hole
	// RFC-0027 had to defer never opens).
	FinalizerName = "fission.io/workflow-gc"

	// WorkflowRefIndex is the field index the sweeper lists runs by.
	WorkflowRefIndex = "spec.workflowRef"

	sweepInterval = 10 * time.Minute
)

// CleanupRun reclaims a deleted run's statestore footprint: every event
// payload (Trim keeps only the stream-head marker — one tiny row, documented
// in the RFC) and the io/checkpoint KV keyspaces.
func (e *Engine) CleanupRun(ctx context.Context, namespace, name string, uid types.UID) error {
	e.invoker.Forget(string(uid))
	stream := streamNameForUID(string(uid))
	head, err := e.closeForCleanup(ctx, stream)
	if err != nil {
		return fmt.Errorf("closing stream for cleanup: %w", err)
	}
	if err := e.el.Trim(ctx, stream, head+1); err != nil {
		return fmt.Errorf("trimming stream: %w", err)
	}
	for _, scope := range []statestore.Scope{ioScope(namespace, name), checkpointScope(namespace, name)} {
		if err := e.deleteRunKeys(ctx, scope, uid); err != nil {
			return err
		}
	}
	return nil
}

// Trim preserves head. Close even an empty stream so a controller
// that fetched the run before deletion cannot append its first event.
func (e *Engine) closeForCleanup(ctx context.Context, stream string) (int64, error) {
	head, err := e.el.Head(ctx, stream)
	if err != nil {
		return 0, err
	}
	for seq := head; seq > 0; seq-- {
		last, err := e.el.Read(ctx, stream, seq-1, 1)
		if err != nil {
			return 0, err
		}
		if len(last) == 0 || isTerminalEvent(EventType(last[0].Type)) {
			return head, nil
		}
		// Older workers could leave trailing timers after a terminal.
		if EventType(last[0].Type) != EvTimerFired {
			break
		}
	}
	return appendGuarded(ctx, e.el, stream, head, Event{Type: EvRunCancelled}, func(ev Event) bool {
		return isTerminalEvent(ev.Type)
	})
}

func (e *Engine) deleteRunKeys(ctx context.Context, scope statestore.Scope, uid types.UID) error {
	prefix := runKeyPrefix(string(uid))
	token := ""
	for {
		page, err := e.kv.List(ctx, scope, "", statestore.Page{Token: token})
		if err != nil {
			return fmt.Errorf("listing %s keyspace: %w", scope.Keyspace, err)
		}
		for _, key := range page.Keys {
			// Older runs used unprefixed keys. Keep collecting those, but
			// never delete another generation's checkpoint or output.
			if strings.HasPrefix(key, "uid/") && !strings.HasPrefix(key, prefix) {
				continue
			}
			if err := e.kv.Delete(ctx, scope, key, 0); err != nil {
				return fmt.Errorf("deleting %s/%s: %w", scope.Keyspace, key, err)
			}
		}
		if page.Next == "" {
			return nil
		}
		token = page.Next
	}
}

// RetentionSweeper deletes finished runs beyond their Workflow's
// HistoryRetention (count and age). Install the cleanup finalizer on older
// runs before requesting deletion so a stale listing cannot trigger cleanup.
type RetentionSweeper struct {
	client client.Client
	engine *Engine
}

// Start implements manager.Runnable (started after cache sync).
func (rs *RetentionSweeper) Start(ctx context.Context) error {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			rs.sweep(ctx)
		}
	}
}

func (rs *RetentionSweeper) sweep(ctx context.Context) {
	logger := rs.engine.logger.WithName("retention")

	var wfs fv1.WorkflowList
	if err := rs.client.List(ctx, &wfs); err != nil {
		logger.Error(err, "listing workflows")
		return
	}
	for _, wf := range wfs.Items {
		if wf.Spec.HistoryRetention == nil {
			continue
		}
		var runs fv1.WorkflowRunList
		if err := rs.client.List(ctx, &runs, client.InNamespace(wf.Namespace),
			client.MatchingFields{WorkflowRefIndex: wf.Name}); err != nil {
			logger.Error(err, "listing runs", "workflow", wf.Name)
			continue
		}

		var finished []fv1.WorkflowRun
		for _, run := range runs.Items {
			if run.Status.Phase.Terminal() && run.DeletionTimestamp == nil {
				finished = append(finished, run)
			}
		}
		// Newest first; retention keeps the head of the list.
		slices.SortFunc(finished, func(a, b fv1.WorkflowRun) int {
			if order := finishedAt(b).Compare(finishedAt(a)); order != 0 {
				return order
			}
			// Replicas can list tied runs in different orders. They must
			// agree on which ones fall outside MaxCount.
			return strings.Compare(a.Name, b.Name)
		})

		ret := wf.Spec.HistoryRetention
		for i, run := range finished {
			expired := ret.MaxAge != nil && time.Since(finishedAt(run)) > ret.MaxAge.Duration
			overCount := ret.MaxCount != nil && i >= int(*ret.MaxCount)
			if !expired && !overCount {
				continue
			}
			if controllerutil.AddFinalizer(&run, FinalizerName) {
				if err := rs.client.Update(ctx, &run); err != nil {
					if !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
						logger.Error(err, "adding retention finalizer", "run", run.Name)
					}
					continue
				}
			}
			// Delete only the exact revision that qualified for retention.
			pre := client.Preconditions{UID: &run.UID, ResourceVersion: &run.ResourceVersion}
			if err := rs.client.Delete(ctx, &run, pre); err != nil {
				if !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
					logger.Error(err, "deleting expired run", "run", run.Name)
				}
				continue
			}
			logger.Info("retention deleted finished run", "workflow", wf.Name, "run", run.Name)
		}
	}
}

func finishedAt(run fv1.WorkflowRun) time.Time {
	if run.Status.FinishedAt != nil {
		return run.Status.FinishedAt.Time
	}
	return run.CreationTimestamp.Time
}

// handleDeletion runs the finalizer protocol; returns true when the
// reconcile should stop (the run is going away).
func (r *WorkflowRunReconciler) handleDeletion(ctx context.Context, run *fv1.WorkflowRun) (bool, error) {
	if run.DeletionTimestamp == nil {
		if controllerutil.AddFinalizer(run, FinalizerName) {
			if err := r.client.Update(ctx, run); err != nil {
				return true, err
			}
		}
		return false, nil
	}
	if !controllerutil.ContainsFinalizer(run, FinalizerName) {
		return true, nil // nothing to do; someone else's finalizer or none
	}
	if err := r.engine.CleanupRun(ctx, run.Namespace, run.Name, run.UID); err != nil {
		return true, err // requeue via error; the CR stays until cleanup lands
	}
	controllerutil.RemoveFinalizer(run, FinalizerName)
	if err := r.client.Update(ctx, run); err != nil {
		return true, err
	}
	return true, nil
}
