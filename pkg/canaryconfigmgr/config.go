// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package canaryconfigmgr

import (
	"context"
	"fmt"

	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/go-logr/logr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/controller"
	config "github.com/fission/fission/pkg/featureconfig"
	"github.com/fission/fission/pkg/utils/crmanager"
)

// ConfigureFeatures gets the feature config and configures the features that are enabled
func ConfigureFeatures(ctx context.Context, restConfig *rest.Config, logger logr.Logger, unitTestMode bool) error {
	// set feature enabled to false if unitTestMode
	if unitTestMode {
		return nil
	}

	// get the featureConfig from config map mounted onto the file system
	featureConfig, err := config.GetFeatureConfig(logger)
	if err != nil {
		logger.Error(err, "error getting feature config")
		return err
	}

	// configure respective features
	// in the future when new optional features are added, we need to add corresponding feature handlers and invoke them here

	// Active-passive HA via native controller-runtime leader election: only the
	// elected leader progresses canary rollouts, so two replicas don't both
	// shift HTTPTrigger weights. No-op when LEADER_ELECTION_ENABLED is unset
	// (single-replica default). The reconciler watches through the Manager's
	// namespace-scoped cache and runs only on the elected leader.
	crMgr, err := crmanager.NewLeaderElected(restConfig, "fission-canaryconfig", logger)
	if err != nil {
		return err
	}

	canaryCfgMgr, err := MakeCanaryConfigMgr(logger, crMgr.GetClient(), crMgr.GetAPIReader(), featureConfig.CanaryConfig.PrometheusSvc)
	if err != nil {
		return fmt.Errorf("failed to start canary config manager: %w", err)
	}

	r := &CanaryConfigReconciler{
		logger: logger.WithName("canaryconfig_reconciler"),
		client: crMgr.GetClient(),
		mgr:    canaryCfgMgr,
	}
	if err := controller.RegisterTenantScopedWithPredicates(crMgr, &fv1.CanaryConfig{}, r, "canaryconfig", 0, rolloutEvents()); err != nil {
		return fmt.Errorf("error registering canaryconfig reconciler: %w", err)
	}
	return crMgr.Start(ctx)
}

// The CLI writes the spec and then resets terminal status to pending.
// Enqueue only the reset in that case. Otherwise a worker could read the
// reset from cache for the spec event and step again for the status event.
// Initial and recurring progress writes must also respect the step timer.
func rolloutEvents() predicate.Predicate {
	changed := controller.GenerationOrUIDChanged()
	return predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		old, ok := e.ObjectOld.(*fv1.CanaryConfig)
		if !ok {
			return false
		}
		next, ok := e.ObjectNew.(*fv1.CanaryConfig)
		if !ok || terminalRollout(next.Status.Status) {
			return false
		}
		return changed.Update(e) || (terminalRollout(old.Status.Status) && next.Status.Status == fv1.CanaryConfigStatusPending)
	}}
}
