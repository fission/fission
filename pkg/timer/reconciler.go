// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package timer

import (
	"context"
	"fmt"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/controller"
)

// TimeTriggerReconciler keeps the in-process cron schedules in sync with the
// TimeTrigger CRDs. It replaces the previous informer + event-handler
// (TimerSync): the controller-runtime controller delivers the same add/update/
// delete events through a rate-limited workqueue. The generation and UID
// predicate drops status updates and admits same-name replacements.
//
// Reads go through the Manager's cache-backed client (the same informer cache
// the watch populates), and status writes go through client.Status().Update.
type TimeTriggerReconciler struct {
	logger logr.Logger
	client client.Client
	timer  *Timer
}

func (r *TimeTriggerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if !r.timer.active(req.Namespace) {
		r.timer.remove(req.NamespacedName)
		return ctrl.Result{}, nil
	}
	tt := &fv1.TimeTrigger{}
	if err := r.client.Get(ctx, req.NamespacedName, tt); err != nil {
		if apierrors.IsNotFound(err) {
			r.timer.remove(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Validate the cron expression here. It needs the robfig/cron parser, which
	// CEL on the CRD cannot express, so instead of rejecting at admission we
	// admit the object and surface an invalid schedule as a Scheduled=False
	// condition (the fission CLI still rejects bad crons client-side; this
	// covers raw kubectl/GitOps writes). Without this the cron was silently
	// dropped and the trigger never fired with no signal to the user.
	if err := fv1.IsValidCronSpec(tt.Spec.Cron); err != nil {
		r.timer.remove(req.NamespacedName) // drop any prior schedule for this trigger
		controller.SetConditions(ctx, r.logger, r.client, tt,
			metav1.Condition{
				Type: fv1.TimeTriggerConditionScheduled, Status: metav1.ConditionFalse,
				Reason:  fv1.TimeTriggerReasonInvalidCron,
				Message: fmt.Sprintf("invalid cron schedule %q: %v", tt.Spec.Cron, err),
			},
			metav1.Condition{
				Type: fv1.TimeTriggerConditionReady, Status: metav1.ConditionFalse,
				Reason:  fv1.TimeTriggerReasonInvalidCron,
				Message: "trigger is not firing: invalid cron schedule",
			},
		)
		return ctrl.Result{}, nil
	}

	scheduled, err := r.timer.addUpdate(tt)
	if err != nil {
		// Only reachable if this parser and IsValidCronSpec's disagree. Report it
		// the same way an invalid spec is reported rather than stamping Ready=True
		// on a trigger that has no cron entry behind it.
		controller.SetConditions(ctx, r.logger, r.client, tt,
			metav1.Condition{
				Type: fv1.TimeTriggerConditionScheduled, Status: metav1.ConditionFalse,
				Reason:  fv1.TimeTriggerReasonInvalidCron,
				Message: fmt.Sprintf("could not schedule cron %q: %v", tt.Spec.Cron, err),
			},
			metav1.Condition{
				Type: fv1.TimeTriggerConditionReady, Status: metav1.ConditionFalse,
				Reason:  fv1.TimeTriggerReasonInvalidCron,
				Message: "trigger is not firing: cron schedule could not be registered",
			},
		)
		return ctrl.Result{}, nil
	}

	if !scheduled {
		return ctrl.Result{}, nil
	}

	// Best-effort Scheduled + Ready conditions. Status writes never gate the
	// schedule; SetConditions skips the write when nothing changed.
	controller.SetConditions(ctx, r.logger, r.client, tt,
		metav1.Condition{
			Type: fv1.TimeTriggerConditionScheduled, Status: metav1.ConditionTrue,
			Reason:  fv1.TimeTriggerReasonCronRegistered,
			Message: "timer registered cron schedule " + tt.Spec.Cron,
		},
		metav1.Condition{
			Type: fv1.TimeTriggerConditionReady, Status: metav1.ConditionTrue,
			Reason:  fv1.TimeTriggerReasonCronRegistered,
			Message: "trigger is firing on schedule",
		},
	)
	return ctrl.Result{}, nil
}
