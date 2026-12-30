// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package buildermgr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/dchest/uniuri"
	"github.com/go-logr/logr"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/builder"
	builderClient "github.com/fission/fission/pkg/builder/client"
	"github.com/fission/fission/pkg/conditions"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/fetcher"
	fetcherClient "github.com/fission/fission/pkg/fetcher/client"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	storagesvcClient "github.com/fission/fission/pkg/storagesvc/client"
	"github.com/fission/fission/pkg/svcinfo"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/uuid"
)

// builderSigningNamespace decides whether buildermgr signs a builder pod's
// fetcher/builder sidecar calls with that namespace's per-namespace derived key.
// Version-aware, the sibling of the executor's poolmgr.fetcherSigningNamespace:
// only a builder pod stamped with the namespace key-scheme annotation (created by
// createBuilderDeployment while per-namespace keys were in use for its namespace)
// holds the per-namespace keys and verifies with them, so we sign with the builder
// namespace key. Pre-upgrade pods carrying no annotation, and every pod under
// static tenancy, verify with the master-derived key and stay master-signed.
func builderSigningNamespace(pod *apiv1.Pod, builderNs string) (string, bool) {
	if pod != nil && utils.PerNamespaceKeysEnabled() && fv1.HasNamespaceKeyScheme(pod.Annotations) {
		return builderNs, true
	}
	return "", false
}

// Keep a readable prefix and reserve room for the fetcher's .tmp and
// builder's artifact suffix. A Package name can occupy 253 bytes.
func sourceFilename(name string) string {
	return name[:min(len(name), 63)] + "-" + uuid.NewString()
}

// buildPackage helps to build source package into deployment package.
// Following is the steps buildPackage function takes to complete the whole process.
// 1. Send fetch request to fetcher to fetch source package.
// 2. Send build request to builder to start a build.
// 3. Send upload request to fetcher to upload deployment package.
// 4. Return upload response and build logs.
// *. Return build logs and error if any one of steps above failed.
// signNamespace selects version-aware signing for the builder pod's sidecars:
// non-empty means sign with that namespace's per-namespace keys (the pod holds
// only those), empty means the master-derived keys. The package reconciler
// computes it from the ready builder pod's key-scheme annotation
// (builderSigningNamespace).
func buildPackage(ctx context.Context, logger logr.Logger, fissionClient versioned.Interface, envBuilderNamespace string,
	signNamespace string, storageSvcUrl string, registryCfg *packageRegistryConfig, pkg *fv1.Package) (uploadResp *fetcher.ArchiveUploadResponse, buildLogs string, err error) {

	// Defence in depth against cross-namespace Environment references; the
	// admission webhook is the user-visible reject, this guard catches
	// objects that bypassed it (GHSA-vjhc-cf4p-72q4).
	if pkg.Spec.Environment.Namespace != "" && pkg.Spec.Environment.Namespace != pkg.Namespace {
		e := fmt.Sprintf("cross-namespace environment reference is not allowed: pkg.namespace=%s env.namespace=%s",
			pkg.Namespace, pkg.Spec.Environment.Namespace)
		return nil, e, ferror.MakeError(ferror.ErrorInvalidArgument, e)
	}

	env, err := fissionClient.CoreV1().Environments(pkg.Namespace).Get(ctx, pkg.Spec.Environment.Name, metav1.GetOptions{})
	if err != nil {
		e := "error getting environment CRD info"
		logger.Error(err, e)
		e = fmt.Sprintf("%s: %v", e, err)
		return nil, e, ferror.MakeError(http.StatusInternalServerError, e)
	}

	buildCmd := pkg.Spec.BuildCommand
	if len(buildCmd) == 0 {
		buildCmd = env.Spec.Builder.Command
	}

	// Protect builds that still run a previous builder image. Its HTTP
	// handler accepts arbitrary commands. Check before staging source.
	if _, _, err := builder.ResolveBuildCommand(buildCmd, env.Spec.Builder.Command); err != nil {
		return nil, err.Error(), ferror.MakeError(ferror.ErrorInvalidArgument, err.Error())
	}

	// Dial address only (never a Service object name — those cannot contain
	// dots). Absolute FQDN so every build's fetcher/builder calls skip the
	// resolv.conf search-path walk; see utils.ServiceFQDN.
	svcName := utils.ServiceFQDN(fmt.Sprintf("%s-%s", env.Name, env.ResourceVersion), envBuilderNamespace)
	srcPkgFilename := sourceFilename(pkg.Name)
	// HMACSecretFromEnv returns nil when internalAuth is disabled; the
	// fetcher / builder clients pass-through unsigned in that case,
	// which matches the corresponding verifier's empty-secret short-
	// circuit on the server side.
	masterSecret := storagesvcClient.HMACSecretFromEnv()
	fetcherURL := fmt.Sprintf("http://%s:%d", svcName, svcinfo.PortFetcher)
	builderURL := fmt.Sprintf("http://%s:%d", svcName, svcinfo.PortBuilder)
	var fetcherC fetcherClient.ClientInterface
	var builderC builderClient.ClientInterface
	if signNamespace != "" {
		fetcherC = fetcherClient.MakeClientNS(logger, fetcherURL, masterSecret, signNamespace)
		builderC = builderClient.MakeClientNS(logger, builderURL, masterSecret, signNamespace)
	} else {
		fetcherC = fetcherClient.MakeClient(logger, fetcherURL, masterSecret)
		builderC = builderClient.MakeClient(logger, builderURL, masterSecret)
	}

	defer func() {
		logger.Info("cleaning src pkg from builder storage", "source_package", srcPkgFilename)
		if errC := cleanPackage(ctx, builderC, srcPkgFilename); errC != nil {
			if ferror.IsNotFound(errC) {
				// Defensive: today's builder Clean never 404s (os.RemoveAll
				// is idempotent), but a future handler that does shouldn't
				// log "already gone" as an error.
				return
			}
			logger.Error(errC, "error cleaning src pkg from builder storage",
				"source_package", srcPkgFilename,
				"package", pkg.Name, "package_namespace", pkg.Namespace)
		}
	}()

	fetchReq := &fetcher.FunctionFetchRequest{
		FetchType:   fv1.FETCH_SOURCE,
		Package:     pkg.ObjectMeta,
		Filename:    srcPkgFilename,
		KeepArchive: false,
	}

	// send fetch request to fetcher
	err = fetcherC.Fetch(ctx, fetchReq)
	if err != nil {
		e := "error fetching source package"
		logger.Error(err, e)
		e = fmt.Sprintf("%s: %v", e, err)
		return nil, e, ferror.MakeError(http.StatusInternalServerError, e)
	}

	pkgBuildReq := &builder.PackageBuildRequest{
		SrcPkgFilename: srcPkgFilename,
		BuildCommand:   buildCmd,
	}

	logger.Info("started building with source package", "source_package", srcPkgFilename)
	// send build request to builder
	buildResp, err := builderC.Build(ctx, pkgBuildReq)
	if err != nil {
		e := fmt.Sprintf("Error building deployment package: %v", err)
		var buildLogs string
		if buildResp != nil {
			buildLogs = buildResp.BuildLogs
		}
		buildLogs += fmt.Sprintf("%v\n", e)
		return nil, buildLogs, ferror.MakeError(http.StatusInternalServerError, e)
	}

	logger.Info("build succeed", "source_package", srcPkgFilename, "deployment_package", buildResp.ArtifactFilename)

	archivePackage := !env.Spec.KeepArchive

	uploadReq := &fetcher.ArchiveUploadRequest{
		Filename:       buildResp.ArtifactFilename,
		StorageSvcUrl:  storageSvcUrl,
		ArchivePackage: archivePackage,
		// RFC-0012 producer: publish the deployment directory as an OCI
		// image when a registry is configured (nil keeps today's tarball).
		OCIPush: registryCfg.ociPushSpecFor(pkg, env),
	}

	logger.Info("started uploading deployment package", "deployment_package", buildResp.ArtifactFilename)
	// ask fetcher to upload the deployment package
	uploadResp, err = fetcherC.Upload(ctx, uploadReq)
	if err != nil {
		e := fmt.Sprintf("Error uploading deployment package: %v", err)
		buildResp.BuildLogs += fmt.Sprintf("%v\n", e)
		return nil, buildResp.BuildLogs, ferror.MakeError(http.StatusInternalServerError, e)
	}
	if uploadResp.OCI != nil && registryCfg != nil && registryCfg.pullSecret != "" {
		// The read credential is stamped control-plane-side: the fetcher
		// only knows the push secret (least privilege, deliberately
		// distinct).
		uploadResp.OCI.ImagePullSecrets = []apiv1.LocalObjectReference{{Name: registryCfg.pullSecret}}
	}
	switch {
	case uploadResp.OCI != nil:
		recordOCIPublish(ctx, "published")
	case uploadResp.OCIPushError != "":
		// The control-plane signal for a degraded producer: the per-package
		// condition and builder-pod logs alone would leave a fleet-wide
		// registry outage invisible on dashboards.
		logger.Error(errors.New(uploadResp.OCIPushError), "OCI publish degraded to the storage tarball",
			"package", pkg.Name, "namespace", pkg.Namespace)
		recordOCIPublish(ctx, "degraded")
		buildResp.BuildLogs += fmt.Sprintf("OCI publish failed (fell back to the storage tarball): %v\n", uploadResp.OCIPushError)
	}

	return uploadResp, buildResp.BuildLogs, nil
}

func cleanPackage(ctx context.Context, builderClient builderClient.ClientInterface, srcPkgFileName string) error {
	err := builderClient.Clean(ctx, srcPkgFileName)
	if err != nil {
		return err
	}

	return nil
}

// Both writes re-read the package on every conflict. A nil result means
// the build was superseded and the caller must reconcile the live package.
func currentBuild(ctx context.Context, fissionClient versioned.Interface, pkg *fv1.Package) (*fv1.Package, error) {
	packages := fissionClient.CoreV1().Packages(pkg.Namespace)
	fresh, err := packages.Get(ctx, pkg.Name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if pkg.Status.BuildStatus == fv1.BuildStatusRunning {
		// A resumed build can have identical inputs and status. A conflict
		// must never let its predecessor adopt the new attempt on retry.
		// Source builds intentionally omit the deployment archive from
		// PackageContentHash. Compare generation too so a concurrent edit
		// cannot replace the archive we certify. Publication returns the
		// new generation to the caller before the final status write.
		if fresh.Generation != pkg.Generation || fresh.Status.BuildAttemptID != pkg.Status.BuildAttemptID {
			return nil, nil
		}
		// Older CRDs prune the attempt ID. In that case any intervening
		// Package write requires a new reconciliation.
		if pkg.Status.BuildAttemptID == "" && fresh.ResourceVersion != pkg.ResourceVersion {
			return nil, nil
		}
	}
	if fresh.UID != pkg.UID || fresh.DeletionTimestamp != nil ||
		fresh.Status.BuildStatus != pkg.Status.BuildStatus ||
		fresh.Status.BuildRequestID != pkg.Status.BuildRequestID ||
		fresh.Spec.Environment != pkg.Spec.Environment || fresh.Spec.BuildCommand != pkg.Spec.BuildCommand ||
		PackageContentHash(fresh.Spec) != PackageContentHash(pkg.Spec) {
		return nil, nil
	}
	return fresh, nil
}

// Publish the archive before updating function references. The status
// subresource is written separately with the post-update generation.
func publishDeployment(ctx context.Context, fissionClient versioned.Interface, pkg *fv1.Package, uploadResp *fetcher.ArchiveUploadResponse) (*fv1.Package, error) {
	packages := fissionClient.CoreV1().Packages(pkg.Namespace)
	deployment := fv1.Archive{
		Type:     fv1.ArchiveTypeUrl,
		URL:      uploadResp.ArchiveDownloadUrl,
		Checksum: uploadResp.Checksum,
	}
	if uploadResp.OCI != nil {
		// RFC-0012 producer: the build was published as a digest-pinned
		// OCI image; the Package's deployment archive references it
		// instead of a storagesvc URL.
		deployment = fv1.Archive{
			Type: fv1.ArchiveTypeOCI,
			OCI:  uploadResp.OCI,
		}
	}
	var published *fv1.Package
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh, err := currentBuild(ctx, fissionClient, pkg)
		if err != nil || fresh == nil {
			return err
		}
		fresh.Spec.Deployment = deployment
		result, err := packages.Update(ctx, fresh, metav1.UpdateOptions{})
		if err == nil {
			published = result
		}
		return err
	})
	return published, err
}

func buildRequestID(previous fv1.PackageStatus, next fv1.BuildStatus) string {
	if next == fv1.BuildStatusNone {
		return ""
	}
	// A manager can start directly from a completed or legacy package.
	// Only an in-flight request can carry its identity into another attempt.
	if next != fv1.BuildStatusPending && previous.BuildRequestID != "" &&
		(previous.BuildStatus == fv1.BuildStatusPending || previous.BuildStatus == fv1.BuildStatusRunning) {
		return previous.BuildRequestID
	}
	return uuid.NewString()
}

func updatePackage(ctx context.Context, logger logr.Logger, fissionClient versioned.Interface,
	pkg *fv1.Package, status fv1.BuildStatus, buildLogs string,
	uploadResp *fetcher.ArchiveUploadResponse) (*fv1.Package, error) {

	packages := fissionClient.CoreV1().Packages(pkg.Namespace)
	// Released builders may return unbounded output. The manager can also
	// append upload errors after the builder applies its own limit.
	buildLogs = builder.LimitBuildLog(buildLogs)
	builtHash := PackageContentHash(pkg.Spec)
	requestID := buildRequestID(pkg.Status, status)
	var attempt string
	if status == fv1.BuildStatusRunning {
		attempt = uniuri.NewLen(24)
	}
	var updated *fv1.Package
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh, gerr := currentBuild(ctx, fissionClient, pkg)
		if gerr != nil || fresh == nil {
			return gerr
		}
		// Preserve existing Conditions across the status replacement so
		// transitions aren't accidentally wiped when build outcome changes.
		existingConds := fresh.Status.Conditions
		// Keep the input snapshot across retries. A failed UpdateStatus
		// may return an empty object.
		fresh.Status = fv1.PackageStatus{
			BuildStatus:         status,
			BuildRequestID:      requestID,
			BuildAttemptID:      attempt,
			BuildLog:            buildLogs,
			LastUpdateTimestamp: metav1.Time{Time: time.Now().UTC()},
			Conditions:          existingConds,
			ContentHash:         builtHash,
		}
		// A build or explicit prebuilt recovery supersedes an interrupted deployment.
		conditions.Delete(&fresh.Status.Conditions, fv1.PackageConditionReferencesUpdating)
		conditions.Delete(&fresh.Status.Conditions, fv1.PackageConditionFunctionReadinessPending)
		switch status {
		case fv1.BuildStatusFailed:
			queueReadiness(fresh)
		case fv1.BuildStatusSucceeded, fv1.BuildStatusNone:
			queueReadiness(fresh, pkg.ResourceVersion)
		}
		conditions.SetPackageBuild(&fresh.Status, fresh.Generation)
		if fresh.Spec.Source.IsEmpty() {
			conditions.Delete(&fresh.Status.Conditions, fv1.PackageConditionOCIPublished)
		} else {
			setPackageOCIPublishCondition(&fresh.Status, uploadResp, fresh.Generation)
		}
		result, uerr := packages.UpdateStatus(ctx, fresh, metav1.UpdateOptions{})
		if uerr == nil {
			// With a pruning CRD two starts in one timestamp tick can
			// produce an unchanged status. Wait for a distinct revision.
			if attempt != "" && result.Status.BuildAttemptID == "" && result.ResourceVersion == fresh.ResourceVersion {
				return nil
			}
			updated = result
		}
		return uerr
	}); err != nil {
		e := "error updating package status"
		logger.Error(err, e)
		return nil, fmt.Errorf("%s: %w", e, err)
	}

	// return resource version for function to update function package ref
	return updated, nil
}

// markFunctionsForPackage writes PackageReady + Ready conditions on every
// Function in fns that references pkg. Used by the buildermgr to propagate
// build outcome onto the dependent Functions' status subresources so users
// can `kubectl wait --for=condition=Ready function/<name>`. Continue after individual failures
// and return them together so the controller can retry incomplete work.
//
// Fast-path: each function's in-memory Conditions are checked first; we
// only Get + UpdateStatus when the new state would actually transition
// (matching the user's "key transitions only" expectation).
func markFunctionsForPackage(ctx context.Context, logger logr.Logger, fissionClient versioned.Interface, fns []fv1.Function, pkg *fv1.Package, succeeded bool) error {
	var failures error
	condStatus := metav1.ConditionFalse
	reason, message := fv1.FunctionReasonPackageFailed, "package build failed; see Package.Status.BuildLog"
	if succeeded {
		condStatus = metav1.ConditionTrue
		reason, message = fv1.FunctionReasonPackageReady, "package built and ready to deploy"
		if pkg.Status.BuildStatus == fv1.BuildStatusNone {
			message = "package has a pre-built deployment archive"
		}
	}
	for i := range fns {
		fn := &fns[i]
		if !fn.ReferencesPackage(pkg) {
			continue
		}
		if versions := pkg.Status.ReadinessReferenceVersions; succeeded && len(versions) > 0 &&
			!slices.Contains(versions, fn.Spec.Package.PackageRef.ResourceVersion) {
			continue
		}
		wantPkg := metav1.Condition{
			Type: fv1.FunctionConditionPackageReady, Status: condStatus,
			ObservedGeneration: fn.Generation, Reason: reason, Message: message,
		}
		wantReady := metav1.Condition{
			Type: fv1.FunctionConditionReady, Status: condStatus,
			ObservedGeneration: fn.Generation, Reason: reason, Message: message,
		}
		if conditions.IsAt(fn.Status.Conditions, wantPkg) && conditions.IsAt(fn.Status.Conditions, wantReady) {
			continue
		}
		functions := fissionClient.CoreV1().Functions(fn.Namespace)
		recheck := false
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			if recheck {
				live, err := currentBuild(ctx, fissionClient, pkg)
				if err != nil || live == nil {
					return err
				}
				if live.Generation != pkg.Generation {
					return nil
				}
			}
			cur, err := functions.Get(ctx, fn.Name, metav1.GetOptions{})
			if err != nil {
				return err
			}
			// Another writer can have installed this exact deployment.
			// Never certify an unrelated stamp, even on the same Package.
			stamp := cur.Spec.Package.PackageRef.ResourceVersion
			sameStamp := stamp == fn.Spec.Package.PackageRef.ResourceVersion ||
				(succeeded && len(pkg.Status.ReadinessReferenceVersions) == 0 && stamp == pkg.ResourceVersion)
			if cur.UID != fn.UID || cur.DeletionTimestamp != nil || !cur.ReferencesPackage(pkg) || !sameStamp ||
				(pkg.Status.BuildStatus == fv1.BuildStatusNone && cur.Annotations[fv1.PackageAutoFollowDisabledAnnotation] == "true") {
				return nil
			}
			wantPkg.ObservedGeneration = cur.Generation
			wantReady.ObservedGeneration = cur.Generation
			// The executor may already have confirmed this revision serves
			// traffic. Keep that stronger evidence on a successful publish.
			available := succeeded && conditions.IsAt(cur.Status.Conditions, metav1.Condition{
				Type: fv1.FunctionConditionReady, Status: metav1.ConditionTrue,
				Reason: fv1.FunctionReasonReady, ObservedGeneration: cur.Generation,
			})
			changed := conditions.Set(&cur.Status.Conditions, wantPkg)
			if !available {
				changed = conditions.Set(&cur.Status.Conditions, wantReady) || changed
			}
			if !changed {
				return nil
			}
			recheck = true
			_, err = functions.UpdateStatus(ctx, cur, metav1.UpdateOptions{})
			return err
		})
		if err != nil && !apierrors.IsNotFound(err) {
			logger.V(1).Info("function status: update failed", "name", fn.Name, "namespace", fn.Namespace, "error", err)
			failures = errors.Join(failures, fmt.Errorf("publishing readiness for %s/%s: %w", fn.Namespace, fn.Name, err))
		}
	}
	return failures
}

// setPackageOCIPublishCondition records the RFC-0012 producer outcome on the
// Package: published (True), degraded to the tarball fallback (False), or —
// when the build did not involve the producer — no change (a stale condition
// from an earlier producer build is cleared so it cannot misrepresent the
// current archive).
func setPackageOCIPublishCondition(s *fv1.PackageStatus, uploadResp *fetcher.ArchiveUploadResponse, gen int64) {
	if uploadResp == nil {
		return
	}
	switch {
	case uploadResp.OCI != nil:
		conditions.Set(&s.Conditions, metav1.Condition{
			Type: fv1.PackageConditionOCIPublished, Status: metav1.ConditionTrue,
			ObservedGeneration: gen, Reason: fv1.PackageReasonOCIPublished,
			Message: fmt.Sprintf("published as %s (%s)", uploadResp.OCI.Image, uploadResp.OCI.Digest),
		})
	case uploadResp.OCIPushError != "":
		conditions.Set(&s.Conditions, metav1.Condition{
			Type: fv1.PackageConditionOCIPublished, Status: metav1.ConditionFalse,
			ObservedGeneration: gen, Reason: fv1.PackageReasonOCIPublishDegraded,
			Message: conditions.TruncateMessage("push failed; the build fell back to the storage tarball: " + uploadResp.OCIPushError),
		})
	default:
		// Tarball build without producer involvement: drop any stale
		// publish condition from a previous registry-enabled build.
		conditions.Delete(&s.Conditions, fv1.PackageConditionOCIPublished)
	}
}
