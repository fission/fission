// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package buildermgr

import (
	"context"
	"fmt"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
)

// Record the delivery obligation in the same status write as the outcome.
// Failed builds do not advance Function references.
func queueReadiness(pkg *fv1.Package, versions ...string) {
	pkg.Status.ReadinessReferenceVersions = slices.Compact(slices.Clone(versions))
	conditions.Set(&pkg.Status.Conditions, metav1.Condition{
		Type: fv1.PackageConditionFunctionReadinessPending, Status: metav1.ConditionTrue,
		ObservedGeneration: pkg.Generation, Reason: "PublishingReadiness",
		Message: "Updating readiness on dependent Functions",
	})
}

func readinessPending(pkg *fv1.Package) bool {
	switch pkg.Status.BuildStatus {
	case fv1.BuildStatusSucceeded, fv1.BuildStatusFailed, fv1.BuildStatusNone:
	default:
		return false
	}
	c := conditions.Find(pkg.Status.Conditions, fv1.PackageConditionFunctionReadinessPending)
	return c != nil && c.Status == metav1.ConditionTrue && c.ObservedGeneration == pkg.Generation
}

// resumeReadiness handles a restart or an ambiguous commit response. Never
// replay a cached result after a new build, rollback or completed delivery.
func (r *PackageReconciler) resumeReadiness(ctx context.Context, observed *fv1.Package) error {
	pkg, err := currentBuild(ctx, r.fissionClient, observed)
	if err != nil || pkg == nil || !readinessPending(pkg) || pkg.Generation != observed.Generation {
		return client.IgnoreNotFound(err)
	}
	return r.listAndPublishReadiness(ctx, pkg)
}

func (r *PackageReconciler) listAndPublishReadiness(ctx context.Context, pkg *fv1.Package) error {
	// Older CRDs can prune the version list. Without a proven stamp, do
	// not claim that a newly listed Function uses the successful deployment.
	if pkg.Status.BuildStatus != fv1.BuildStatusFailed && len(pkg.Status.ReadinessReferenceVersions) == 0 {
		return r.publishReadiness(ctx, pkg, nil)
	}
	list, err := r.fissionClient.CoreV1().Functions(pkg.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing Functions for readiness: %w", err)
	}
	return r.publishReadiness(ctx, pkg, list.Items)
}

func (r *PackageReconciler) publishReadiness(ctx context.Context, pkg *fv1.Package, fns []fv1.Function) error {
	succeeded := pkg.Status.BuildStatus != fv1.BuildStatusFailed
	if err := markFunctionsForPackage(ctx, r.logger, r.fissionClient, fns, pkg, succeeded); err != nil {
		return err
	}
	if !readinessPending(pkg) {
		return nil
	}
	// Use the resource version returned by the commit or the recovery GET.
	// On conflict the controller must reconcile the new object, never clear
	// a newer request's marker by retrying this write against a fresh RV.
	done := pkg.DeepCopy()
	conditions.Delete(&done.Status.Conditions, fv1.PackageConditionFunctionReadinessPending)
	done.Status.ReadinessReferenceVersions = nil
	_, err := r.fissionClient.CoreV1().Packages(done.Namespace).UpdateStatus(ctx, done, metav1.UpdateOptions{})
	return client.IgnoreNotFound(err)
}
