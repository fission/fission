// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/go-logr/logr"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/controller"
)

// runResyncInterval re-drives Running runs even with no wake: the drift
// guard for lost wakes, and what re-arms a timer lost to the DLQ.
const runResyncInterval = 60 * time.Second

// workflowRefGrace bounds how long a run waits for its Workflow to appear
// (GitOps applies in arbitrary order, but not forever).
const workflowRefGrace = 10 * time.Minute

// terminalFoldRequeueInterval paces the one requeue taken after
// FailUnstartable appends the terminal event, so the next pass folds it into
// status. Bounded by construction: foldTail runs before fetch, so that pass
// terminates the run and no further requeue follows.
const terminalFoldRequeueInterval = time.Second

// WorkflowRunReconciler drives runs through the engine and mirrors the fold
// into status. All correctness lives in the CAS-protected log; status is a
// best-effort view.
type WorkflowRunReconciler struct {
	logger logr.Logger
	client client.Client
	engine *Engine
}

func (r *WorkflowRunReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	run := &fv1.WorkflowRun{}
	if err := r.client.Get(ctx, req.NamespacedName, run); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil // the finalizer already reclaimed the stream/KV
		}
		return ctrl.Result{}, err
	}
	// The deletion/finalizer protocol sits ABOVE the terminal fast-exit:
	// terminal runs are exactly the ones the retention sweeper deletes.
	if done, err := r.handleDeletion(ctx, run); done {
		return ctrl.Result{}, err
	}
	if run.Status.Phase.Terminal() {
		return ctrl.Result{}, nil
	}

	fetch := func(ctx context.Context) (*fv1.WorkflowSpec, error) {
		wf := &fv1.Workflow{}
		key := client.ObjectKey{Namespace: run.Namespace, Name: run.Spec.WorkflowRef}
		if err := r.client.Get(ctx, key, wf); err != nil {
			return nil, fmt.Errorf("fetching workflow %q: %w", run.Spec.WorkflowRef, err)
		}
		return &wf.Spec, nil
	}

	s, err := r.engine.Reconcile(ctx, run, fetch)
	if err != nil {
		// A missing Workflow is GitOps ordering, not a hard failure — but
		// the grace is not infinite: a run whose Workflow never appears is
		// terminally failed so it does not consume a reconcile every minute
		// for the lifetime of the cluster.
		if apierrors.IsNotFound(err) && time.Since(run.CreationTimestamp.Time) > workflowRefGrace {
			if failErr := r.engine.FailUnstartable(ctx, run,
				fmt.Sprintf("workflow %q did not appear within %s of run creation", run.Spec.WorkflowRef, workflowRefGrace)); failErr == nil {
				return ctrl.Result{RequeueAfter: terminalFoldRequeueInterval}, nil // fold the terminal event into status
			}
		}
		controller.SetConditions(ctx, r.logger, r.client, run, metav1.Condition{
			Type: fv1.WorkflowRunConditionAccepted, Status: metav1.ConditionFalse,
			Reason: "EngineError", Message: err.Error(),
		})
		return ctrl.Result{RequeueAfter: runResyncInterval}, nil
	}

	if err := r.writeStatus(ctx, run, s); err != nil {
		// A lost TERMINAL status write has no future wake to heal it (the
		// invoker and timers are done, and terminal runs fast-exit), so it
		// must requeue — otherwise the run displays Running forever.
		r.logger.Error(err, "run status update failed", "run", run.Name, "terminal", s.Terminal != "")
		return r.nextCheck(s, 5*time.Second), nil
	}

	if s.Terminal != "" {
		return ctrl.Result{}, nil
	}
	return r.nextCheck(s, runResyncInterval), nil
}

// A quiet run can have a deadline before the next resync or status
// retry. If the deadline passed during the write, request an immediate
// check with a positive duration. A zero duration disables the requeue.
func (r *WorkflowRunReconciler) nextCheck(s *RunState, interval time.Duration) ctrl.Result {
	if s.Terminal == "" && s.Spec != nil {
		remaining := s.deadline().Sub(r.engine.clock())
		interval = min(interval, max(time.Nanosecond, remaining))
	}
	return ctrl.Result{RequeueAfter: interval}
}

// writeStatus mirrors the fold into the run's status subresource. The log is
// the truth, but the returned error matters: a lost terminal write has no
// future wake to heal it, so the caller requeues on failure.
func (r *WorkflowRunReconciler) writeStatus(ctx context.Context, run *fv1.WorkflowRun, s *RunState) error {
	run.Status.ObservedGeneration = run.Generation
	run.Status.RecentEvents = s.Recent
	previous := run.Status.Phase
	if run.Status.StartedAt == nil && !s.StartedAt.IsZero() {
		run.Status.StartedAt = &metav1.Time{Time: s.StartedAt}
	}

	switch {
	case s.Terminal != "":
		run.Status.Phase = s.Terminal
		if run.Status.FinishedAt == nil {
			now := metav1.Now()
			run.Status.FinishedAt = &now
		}
		run.Status.ActiveStates = nil
		// Older successful events can contain an oversized inline
		// document. Recover it before publishing terminal status.
		if s.Terminal == fv1.WorkflowRunSucceeded {
			result, err := r.engine.successEvent(ctx, run, s.Output, s.OutputRef)
			if err != nil {
				return err
			}
			run.Status.Output = nil
			if len(result.Output) > 0 {
				run.Status.Output = &apiextensionsv1.JSON{Raw: result.Output}
			}
			run.Status.OutputRef = result.OutputRef
		}
		// Failure classification so kubectl answers "why" (bounded; full
		// detail in the history).
		run.Status.ErrorType = s.ErrorType
		if cause := string(s.Cause); len(cause) > 0 {
			if len(cause) > 1024 {
				end := 1021
				for end > 0 && !utf8.RuneStart(cause[end]) {
					end--
				}
				cause = cause[:end] + "..."
			}
			run.Status.Cause = cause
		}
	case s.Spec != nil:
		run.Status.Phase = fv1.WorkflowRunRunning
		if s.Current != "" {
			run.Status.ActiveStates = []string{s.Current}
		} else {
			run.Status.ActiveStates = nil
		}
	default:
		run.Status.Phase = fv1.WorkflowRunPending
	}

	// The terminal fast path skips future status work. Publish the
	// condition and phase together, then count the committed transition.
	conditions.Set(run.GetConditions(), metav1.Condition{
		Type: fv1.WorkflowRunConditionAccepted, Status: metav1.ConditionTrue,
		Reason: fv1.WorkflowRunReasonAccepted, Message: "the workflow controller accepted this run",
		ObservedGeneration: run.Generation,
	})
	if err := r.client.Status().Update(ctx, run); err != nil {
		return err
	}
	if previous != run.Status.Phase {
		if run.Status.Phase == fv1.WorkflowRunRunning {
			recordRunStarted(ctx)
		} else if run.Status.Phase.Terminal() {
			recordRunTerminal(ctx, run.Spec.WorkflowRef, string(run.Status.Phase), previous == fv1.WorkflowRunRunning)
		}
	}
	return nil
}
