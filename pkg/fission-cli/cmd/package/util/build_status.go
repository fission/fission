// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"fmt"
	"reflect"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/utils/uuid"
)

// PrepareBuildStatus decides whether a pending build or a prebuilt deployment
// needs a status write. Callers check UID and generation on each fresh read.
// The decision must always use the original write response as its baseline.
func PrepareBuildStatus(written, live *fv1.Package, requested fv1.BuildStatus) (bool, error) {
	before, cur := &written.Status, &live.Status
	switch requested {
	case fv1.BuildStatusPending:
		// The controller can pick up changed content before the CLI posts
		// pending. Follow that build without taking ownership from the builder.
		if cur.BuildStatus == fv1.BuildStatusPending || cur.BuildStatus == fv1.BuildStatusRunning {
			return false, nil
		}
	case fv1.BuildStatusNone:
		// Only clear an obsolete build when installing a prebuilt archive.
		if cur.BuildStatus != fv1.BuildStatusFailed && cur.BuildStatus != fv1.BuildStatusRunning && cur.BuildStatus != fv1.BuildStatusPending {
			return false, nil
		}
	default:
		return false, fmt.Errorf("unsupported package build status %q", requested)
	}

	// Consecutive failures can share a timestamp. The build condition records
	// which generation the builder observed. Ignore unrelated reference updates.
	prior := conditions.Find(before.Conditions, fv1.PackageConditionBuildSucceeded)
	current := conditions.Find(cur.Conditions, fv1.PackageConditionBuildSucceeded)
	// Older CRDs can drop attempt IDs. As in buildermgr.currentBuild,
	// an intervening write then invalidates a running attempt.
	unknownAttempt := cur.BuildStatus == fv1.BuildStatusRunning && cur.BuildAttemptID == "" && written.ResourceVersion != live.ResourceVersion
	if before.BuildRequestID != cur.BuildRequestID || unknownAttempt || before.BuildStatus != cur.BuildStatus || before.BuildAttemptID != cur.BuildAttemptID ||
		!before.LastUpdateTimestamp.Equal(&cur.LastUpdateTimestamp) || before.BuildLog != cur.BuildLog ||
		!reflect.DeepEqual(prior, current) {
		return false, fmt.Errorf("package %s build changed during update, check the current package and retry", live.Name)
	}
	conditions.Delete(&cur.Conditions, fv1.PackageConditionFunctionReadinessPending)
	cur.ReadinessReferenceVersions = nil
	cur.BuildStatus = requested
	cur.BuildAttemptID = ""
	cur.BuildRequestID = ""
	if requested == fv1.BuildStatusPending {
		cur.BuildRequestID = uuid.NewString()
	}
	cur.BuildLog = ""
	cur.LastUpdateTimestamp = metav1.Now()
	conditions.SetPackageBuild(cur, live.Generation)
	return true, nil
}
