// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package conditions

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// SetPackageBuild mirrors the legacy BuildStatus enum onto the new
// PackageBuildSucceeded and Ready conditions so `kubectl wait
// --for=condition=Ready package/<name>` works alongside the existing
// BuildStatus string. The mapping follows the same terminal-state semantics
// the buildermgr already uses for BuildStatus.
func SetPackageBuild(s *fv1.PackageStatus, gen int64) {
	var (
		buildStatus, readyStatus metav1.ConditionStatus
		reason, readyMessage     string
	)
	switch s.BuildStatus {
	case fv1.BuildStatusSucceeded:
		buildStatus, readyStatus = metav1.ConditionTrue, metav1.ConditionTrue
		reason = fv1.PackageReasonBuildSucceeded
		readyMessage = "package built and ready to deploy"
	case fv1.BuildStatusFailed:
		buildStatus, readyStatus = metav1.ConditionFalse, metav1.ConditionFalse
		reason = fv1.PackageReasonBuildFailed
		readyMessage = "package build failed; see Package.Status.BuildLog"
	case fv1.BuildStatusNone:
		// Deploy-only packages have nothing to build. They're ready by
		// virtue of the deployment archive being supplied.
		buildStatus, readyStatus = metav1.ConditionTrue, metav1.ConditionTrue
		reason = fv1.PackageReasonNoBuildRequired
		readyMessage = "package has a pre-built deployment archive"
	case fv1.BuildStatusPending:
		buildStatus, readyStatus = metav1.ConditionUnknown, metav1.ConditionFalse
		reason = fv1.PackageReasonBuildPending
		readyMessage = "package build pending"
	case fv1.BuildStatusRunning:
		buildStatus, readyStatus = metav1.ConditionUnknown, metav1.ConditionFalse
		reason = fv1.PackageReasonBuildRunning
		readyMessage = "package build in progress"
	default:
		buildStatus, readyStatus = metav1.ConditionUnknown, metav1.ConditionUnknown
		reason = fv1.PackageReasonUnknown
		readyMessage = "unrecognised BuildStatus value: " + string(s.BuildStatus)
	}
	// Both conditions get the short, fixed-per-status `readyMessage`
	// instead of the raw build log. The full builder output already
	// lives in the builder pod logs. Duplicating Status.BuildLog
	// into Condition.Message would just inflate every Package payload
	// without giving users new information.
	Set(&s.Conditions, metav1.Condition{
		Type:               fv1.PackageConditionBuildSucceeded,
		Status:             buildStatus,
		ObservedGeneration: gen,
		Reason:             reason,
		Message:            readyMessage,
	})
	Set(&s.Conditions, metav1.Condition{
		Type:               fv1.PackageConditionReady,
		Status:             readyStatus,
		ObservedGeneration: gen,
		Reason:             reason,
		Message:            readyMessage,
	})
}

// FunctionPackageFailed reports a negative package observation for this
// revision. A failure for a previous spec must not block a new deployment.
func FunctionPackageFailed(fn *fv1.Function) bool {
	c := Find(fn.Status.Conditions, fv1.FunctionConditionPackageReady)
	return c != nil && c.Status == metav1.ConditionFalse && c.ObservedGeneration == fn.Generation
}
