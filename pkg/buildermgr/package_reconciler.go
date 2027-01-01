// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package buildermgr

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/go-logr/logr"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/utils"
)

// builderPodPollInterval is how long the package reconciler waits before
// re-checking whether the environment's builder pod has become ready. The wait
// is requeue-based (not a blocking sleep), so it never holds a reconcile worker.
const builderPodPollInterval = 5 * time.Second

// Source edits during a build do not enqueue another build. Delay the
// retry to limit churn when a writer continuously changes the source.
const convergeRequeueInterval = 5 * time.Second

// PackageReconciler builds source-archive packages into deployment archives. It
// replaces the informer-driven packageWatcher: controller-runtime's workqueue
// owns scheduling and serializes reconciles per Package key, which replaces the
// old buildCache (the dedupe of concurrent build goroutines). Builds run
// synchronously inside Reconcile, bounded by the controller's
// MaxConcurrentReconciles.
//
// The rebuild trigger is a status write, not a spec change: callers set
// Status.BuildStatus = pending through the /status subresource. The controller
// is therefore registered with buildTriggerPredicate (NOT
// GenerationChangedPredicate, which would drop that trigger).
type PackageReconciler struct {
	logger           logr.Logger
	client           client.Client
	fissionClient    versioned.Interface
	kubernetesClient kubernetes.Interface
	nsResolver       *utils.NamespaceResolver
	storageSvcUrl    string
	registryCfg      *packageRegistryConfig
	podPollInterval  time.Duration
}

func makePackageReconciler(logger logr.Logger, client client.Client, fissionClient versioned.Interface,
	kubernetesClient kubernetes.Interface, storageSvcUrl string, registryCfg *packageRegistryConfig) *PackageReconciler {
	return &PackageReconciler{
		logger:           logger.WithName("package_reconciler"),
		client:           client,
		fissionClient:    fissionClient,
		kubernetesClient: kubernetesClient,
		nsResolver:       utils.DefaultNSResolver(),
		storageSvcUrl:    storageSvcUrl,
		registryCfg:      registryCfg,
		podPollInterval:  builderPodPollInterval,
	}
}

const emptyPackageLog = "Both deploy and source archive are empty"

func (r *PackageReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pkg := &fv1.Package{}
	if err := r.client.Get(ctx, req.NamespacedName, pkg); err != nil {
		if apierrors.IsNotFound(err) {
			// Deleted: nothing to tear down (the deployment archive lives in
			// storagesvc and is pruned independently).
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if pkg.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	if readinessPending(pkg) {
		return ctrl.Result{}, r.resumeReadiness(ctx, pkg)
	}
	// Removing the last archive must not publish an unusable revision.
	// Fresh creates use the same failure in setInitialBuildStatus.
	if pkg.Status.BuildStatus != "" && pkg.Spec.Source.IsEmpty() && pkg.Spec.Deployment.IsEmpty() {
		if pkg.Status.BuildStatus == fv1.BuildStatusFailed && pkg.Status.ContentHash == PackageContentHash(pkg.Spec) {
			return ctrl.Result{}, nil
		}
		return r.failBuild(ctx, r.logger, pkg, emptyPackageLog)
	}
	switch pkg.Status.BuildStatus {
	case "":
		// Freshly applied, or status stripped by the /status subresource on
		// create: derive and write the initial build status. The resulting
		// BuildStatus -> pending transition re-triggers us (via
		// buildTriggerPredicate) when a build is actually needed; deploy-only
		// packages settle on "none" and are not built.
		if _, err := setInitialBuildStatus(ctx, r.fissionClient, pkg); err != nil {
			if apierrors.IsNotFound(err) {
				// Package deleted between our Get and the status write —
				// nothing to initialize.
				return ctrl.Result{}, nil
			}
			return ctrl.Result{}, fmt.Errorf("error setting initial package build status: %w", err)
		}
		return ctrl.Result{}, nil
	case fv1.BuildStatusPending, fv1.BuildStatusRunning, fv1.BuildStatusFailed:
		// A prebuilt deployment replaces an interrupted or failed build.
		// The fetcher rejects all three statuses even after a content change.
		if pkg.Spec.Source.IsEmpty() && !pkg.Spec.Deployment.IsEmpty() {
			return r.recoverPrebuilt(ctx, pkg)
		}
		if pkg.Status.BuildStatus == fv1.BuildStatusFailed {
			return r.reconcileContentChange(ctx, pkg)
		}
		// pending: a build is requested. running: a previous build was
		// interrupted (e.g. a buildermgr restart re-lists this Package as a
		// Create) — re-drive it, the build is idempotent.
		return r.build(ctx, pkg)
	default:
		// none / succeeded are terminal for the BUILD, but not for
		// content: a Git-applied Package whose archive or OCI digest changed
		// must converge without the CLI's status->pending poke (RFC-0029 §3).
		return r.reconcileContentChange(ctx, pkg)
	}
}

// recoverPrebuilt rechecks the build before touching any Function. The
// status write checks it again in case an edit arrived during the restamp.
func (r *PackageReconciler) recoverPrebuilt(ctx context.Context, observed *fv1.Package) (ctrl.Result, error) {
	pkg, err := currentBuild(ctx, r.fissionClient, observed)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pkg == nil {
		return ctrl.Result{RequeueAfter: convergeRequeueInterval}, nil
	}
	fns, err := r.fissionClient.CoreV1().Functions(pkg.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return ctrl.Result{}, err
	}
	followers := slices.DeleteFunc(fns.Items, func(fn fv1.Function) bool {
		return fn.Annotations[fv1.PackageAutoFollowDisabledAnnotation] == "true"
	})
	if _, err := r.restampReferencingFunctions(ctx, pkg, followers, true); err != nil {
		return ctrl.Result{}, err
	}
	updated, err := updatePackage(ctx, r.logger, r.fissionClient, pkg, fv1.BuildStatusNone, "", nil)
	if err != nil {
		return ctrl.Result{}, err
	}
	if updated == nil {
		return ctrl.Result{RequeueAfter: convergeRequeueInterval}, nil
	}
	return ctrl.Result{}, r.publishReadiness(ctx, updated, followers)
}

// reconcileContentChange converges a package whose build status is terminal but
// whose content may have moved underneath it — the GitOps case, where nothing
// pokes the status.
//
// Two shapes, one hash:
//
//   - a SOURCE package re-enters the build queue (status -> pending), which is
//     what the CLI's poke used to do by hand;
//   - a DEPLOY-ONLY or OCI package never builds at all, so there is nothing to
//     re-enter; its referencing Functions are re-stamped directly. That is the
//     digest-pinned-OCI-in-Git path this RFC blesses, and before this it had no
//     propagation whatsoever.
//
// The seeding rule is what keeps an upgrade safe: a package with no recorded
// hash — which is every package on the first reconcile after this ships — has
// its hash written WITHOUT rebuilding or re-stamping. An absent hash must never
// read as "changed", or adopting this feature would rebuild the entire cluster
// at once.
func (r *PackageReconciler) reconcileContentChange(ctx context.Context, pkg *fv1.Package) (ctrl.Result, error) {
	current := PackageContentHash(pkg.Spec)
	interrupted := conditions.IsTrue(pkg.Status.Conditions, fv1.PackageConditionReferencesUpdating)
	if pkg.Status.ContentHash == current && !interrupted {
		return ctrl.Result{}, nil
	}

	logger := r.logger.WithValues("package", pkg.Name, "namespace", pkg.Namespace)
	seeding := pkg.Status.ContentHash == "" && !interrupted
	if seeding {
		// Recorded without propagating. Logged because it is the one path that
		// deliberately swallows a content change, and status is user-writable —
		// an empty ContentHash written by hand suppresses exactly one
		// propagation, and without this line it would do so silently.
		logger.Info("seeding package content hash without propagating (first observation of this package)")
	}

	if !seeding && !pkg.Spec.Source.IsEmpty() {
		// Source changed: re-enter the build queue. updatePackage records the
		// hash on every status write it makes — including this pending one —
		// so a build that then fails is NOT left looking unconverged and
		// re-queued in a loop; the user's next source edit is what re-triggers
		// it.
		logger.Info("package source content changed, re-queuing build")
		updated, err := updatePackage(ctx, logger, r.fissionClient, pkg, fv1.BuildStatusPending, "", nil)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("error re-queuing build after content change: %w", err)
		}
		if updated == nil {
			return ctrl.Result{RequeueAfter: convergeRequeueInterval}, nil
		}
		return ctrl.Result{}, nil
	}

	var ready []fv1.Function
	var versions []string
	if !seeding {
		// Deploy-only / OCI: nothing to build, so propagate directly.
		fnList, err := r.fissionClient.CoreV1().Functions(pkg.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("error listing functions after content change: %w", err)
		}
		// A rollback can restore the recorded hash after only some Functions
		// were updated. Persist intent before the first write so a restart can
		// distinguish that state from a completed deployment.
		target, err := r.beginReferenceUpdate(ctx, pkg)
		if err != nil {
			return ctrl.Result{}, err
		}
		if target == nil {
			return ctrl.Result{RequeueAfter: convergeRequeueInterval}, nil
		}

		// A status write changes resourceVersion. Keep the original target
		// across retries and skip references already updated by the CLI.
		// Older CRDs prune the optional field, so fall back to the current
		// package version until the schema is upgraded.
		stamp := target.DeepCopy()
		if version := target.Status.PendingReferenceVersion; version != "" {
			stamp.ResourceVersion = version
		}
		versions = []string{stamp.ResourceVersion, pkg.ResourceVersion}
		// The CLI may have stamped the current version while the controller
		// was writing the marker. Include those Functions in readiness only.
		followers := fnList.Items[:0]
		for i := range fnList.Items {
			fn := &fnList.Items[i]
			if !fn.ReferencesPackage(pkg) || fn.Annotations[fv1.PackageAutoFollowDisabledAnnotation] == "true" {
				continue
			}
			if fn.Spec.Package.PackageRef.ResourceVersion == pkg.ResourceVersion {
				ready = append(ready, *fn)
			} else {
				followers = append(followers, *fn)
			}
		}
		stamped, err := r.restampReferencingFunctions(ctx, stamp, followers, true)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("error re-stamping functions after content change: %w", err)
		}
		for i := range followers {
			// A conflict can leave the Function on a different stamp.
			if followers[i].Spec.Package.PackageRef.ResourceVersion == stamp.ResourceVersion {
				ready = append(ready, followers[i])
			}
		}
		logger.Info("package content change reconciled", "functions_restamped", stamped)
		pkg = target
	}
	return r.recordContentHash(ctx, pkg, current, ready, versions)
}

// beginReferenceUpdate checks the live package before changing any Functions.
// A retry of the same generation reuses the marker and its resource version.
func (r *PackageReconciler) beginReferenceUpdate(ctx context.Context, pkg *fv1.Package) (*fv1.Package, error) {
	live, err := currentBuild(ctx, r.fissionClient, pkg)
	if err != nil || live == nil {
		return nil, err
	}
	if live.Generation != pkg.Generation || live.Status.ContentHash != pkg.Status.ContentHash ||
		conditions.IsTrue(live.Status.Conditions, fv1.PackageConditionReferencesUpdating) != conditions.IsTrue(pkg.Status.Conditions, fv1.PackageConditionReferencesUpdating) {
		return nil, nil
	}
	if !conditions.Set(&live.Status.Conditions, metav1.Condition{
		Type: fv1.PackageConditionReferencesUpdating, Status: metav1.ConditionTrue,
		Reason: "PropagatingDeployment", ObservedGeneration: live.Generation,
		Message: "Updating function references to the deployment archive",
	}) {
		return live, nil
	}
	live.Status.PendingReferenceVersion = live.ResourceVersion
	return r.fissionClient.CoreV1().Packages(live.Namespace).UpdateStatus(ctx, live, metav1.UpdateOptions{})
}

// Commit the hash and clear the marker in a single status write. If the
// package changed during propagation, leave the marker for the next pass.
func (r *PackageReconciler) recordContentHash(ctx context.Context, pkg *fv1.Package, hash string, ready []fv1.Function, versions []string) (ctrl.Result, error) {
	packages := r.fissionClient.CoreV1().Packages(pkg.Namespace)
	var result ctrl.Result
	var committed *fv1.Package
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest, err := packages.Get(ctx, pkg.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if latest.UID != pkg.UID || latest.DeletionTimestamp != nil {
			return nil
		}
		if pkg.Status.ContentHash == "" && !conditions.IsTrue(pkg.Status.Conditions, fv1.PackageConditionReferencesUpdating) {
			// Seed only once. A concurrent edit will compare against this
			// original baseline, but a completed build owns its own hash.
			if latest.Status.ContentHash != "" || conditions.IsTrue(latest.Status.Conditions, fv1.PackageConditionReferencesUpdating) {
				return nil
			}
		} else if latest.Generation != pkg.Generation || PackageContentHash(latest.Spec) != hash ||
			latest.Status.BuildStatus != pkg.Status.BuildStatus || latest.Status.ContentHash != pkg.Status.ContentHash ||
			latest.Status.BuildRequestID != pkg.Status.BuildRequestID ||
			latest.Status.PendingReferenceVersion != pkg.Status.PendingReferenceVersion ||
			!conditions.IsTrue(latest.Status.Conditions, fv1.PackageConditionReferencesUpdating) {
			result.RequeueAfter = convergeRequeueInterval
			return nil
		}
		if conditions.IsTrue(pkg.Status.Conditions, fv1.PackageConditionReferencesUpdating) {
			// This is a supplied deployment, even if the previous revision
			// was built from source. Do not attribute its build to this spec.
			latest.Status = fv1.PackageStatus{
				BuildStatus: fv1.BuildStatusNone, LastUpdateTimestamp: metav1.Now(),
				Conditions: latest.Status.Conditions,
			}
			conditions.Delete(&latest.Status.Conditions, fv1.PackageConditionFunctionReadinessPending)
			conditions.Delete(&latest.Status.Conditions, fv1.PackageConditionOCIPublished)
			conditions.SetPackageBuild(&latest.Status, latest.Generation)
			if len(ready) > 0 {
				queueReadiness(latest, versions...)
			}
		}
		latest.Status.ContentHash = hash
		latest.Status.PendingReferenceVersion = ""
		conditions.Delete(&latest.Status.Conditions, fv1.PackageConditionReferencesUpdating)
		// A failed UpdateStatus can return an empty object. A later retry
		// that detects a rollback must not publish that failed response.
		saved, err := packages.UpdateStatus(ctx, latest, metav1.UpdateOptions{})
		if err == nil {
			committed = saved
		}
		return err
	})
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, fmt.Errorf("error recording package content hash: %w", err)
	}
	if err == nil && committed != nil && len(ready) > 0 {
		return result, r.publishReadiness(ctx, committed, ready)
	}
	return result, nil
}

// build drives a source package through the environment's builder into a
// deployment archive, updating Package status and dependent Function conditions
// along the way. It returns a RequeueAfter result while the builder pod is not
// yet ready; a build failure is terminal (recorded as BuildStatusFailed, not
// requeued).
func (r *PackageReconciler) build(ctx context.Context, pkg *fv1.Package) (ctrl.Result, error) {
	logger := r.logger.WithValues("package", pkg.Name, "namespace", pkg.Namespace, "resource_version", pkg.ResourceVersion)

	// Defence in depth — the admission webhook should already have rejected a
	// cross-namespace environment reference at submit time, but reconcile loops
	// can still see stale objects on upgraded clusters or on clusters running
	// the webhook with failurePolicy=Ignore (GHSA-vjhc-cf4p-72q4).
	if pkg.Spec.Environment.Namespace != "" && pkg.Spec.Environment.Namespace != pkg.Namespace {
		msg := fmt.Sprintf("cross-namespace environment reference is not allowed: pkg.namespace=%s env.namespace=%s",
			pkg.Namespace, pkg.Spec.Environment.Namespace)
		logger.Info("rejecting cross-namespace environment reference", "env_namespace", pkg.Spec.Environment.Namespace)
		return r.failBuild(ctx, logger, pkg, msg)
	}

	env, err := r.fissionClient.CoreV1().Environments(pkg.Namespace).Get(ctx, pkg.Spec.Environment.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		logger.Info("environment does not exist", "environment", pkg.Spec.Environment.Name)
		return r.failBuild(ctx, logger, pkg, fmt.Sprintf("environment does not exist: %q", pkg.Spec.Environment.Name))
	}
	if err != nil {
		// Transient API error — requeue with the controller's backoff.
		return ctrl.Result{}, fmt.Errorf("error getting environment %q: %w", pkg.Spec.Environment.Name, err)
	}

	builderNs := r.nsResolver.GetBuilderNS(env.Namespace)
	logger = logger.WithValues("environment", env.Name, "builder_namespace", builderNs, "environment_namespace", env.Namespace)

	builderPod, err := r.readyBuilderPod(ctx, env, builderNs)
	if err != nil {
		return ctrl.Result{}, err
	}
	if builderPod == nil {
		// The EnvironmentReconciler owns creating the builder Deployment; here
		// we just wait for its pod to report ready. Requeue rather than block a
		// worker — the Package stays "pending" and is visibly waiting.
		logger.Info("environment builder pod not ready, will retry")
		return ctrl.Result{RequeueAfter: r.podPollInterval}, nil
	}

	logger.Info("starting build for package")
	pkg, err = updatePackage(ctx, logger, r.fissionClient, pkg, fv1.BuildStatusRunning, "", nil)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("error setting package running state: %w", err)
	}

	if pkg == nil {
		return ctrl.Result{RequeueAfter: convergeRequeueInterval}, nil
	}

	// Version-aware signing: sign this builder pod's sidecar calls with the key
	// it actually verifies with (its per-namespace key if it was stamped under
	// dynamic tenancy, else master-derived).
	signNamespace, _ := builderSigningNamespace(builderPod, builderNs)
	uploadResp, buildLogs, err := buildPackage(ctx, logger, r.fissionClient, builderNs, signNamespace, r.storageSvcUrl, r.registryCfg, pkg)
	if err != nil {
		logger.Error(err, "error building package")
		return r.failBuild(ctx, logger, pkg, buildLogs)
	}

	published, err := publishDeployment(ctx, r.fissionClient, pkg, uploadResp)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("publishing deployment archive: %w", err)
	}
	if published == nil {
		return ctrl.Result{RequeueAfter: convergeRequeueInterval}, nil
	}

	// The spec update advances the Package version. Carry that version
	// through both success and failure on clusters with older CRDs.
	pkg = published
	logger.Info("starting package info update")
	fnList, err := r.fissionClient.CoreV1().Functions(pkg.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		e := "error getting function list"
		logger.Error(err, e)
		buildLogs += fmt.Sprintf("%s: %v\n", e, err)
		return r.failBuild(ctx, logger, pkg, buildLogs)
	}

	// A package may be used by multiple functions. Point functions that still
	// reference the old package resource version at the freshly built one.
	if _, err := r.restampReferencingFunctions(ctx, published, fnList.Items, false); err != nil {
		e := "error updating function package resource version"
		logger.Error(err, e)
		buildLogs += fmt.Sprintf("%s: %v\n", e, err)
		return r.failBuild(ctx, logger, pkg, buildLogs)
	}

	updated, err := updatePackage(ctx, logger, r.fissionClient, pkg, fv1.BuildStatusSucceeded, buildLogs, uploadResp)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("publishing package build: %w", err)
	}
	if updated == nil {
		return ctrl.Result{RequeueAfter: convergeRequeueInterval}, nil
	}
	if err := r.publishReadiness(ctx, updated, fnList.Items); err != nil {
		return ctrl.Result{}, err
	}
	logger.Info("completed package build request")
	return ctrl.Result{}, nil
}

// A failure is terminal only for the input that failed. Retry the reconcile
// if an edit superseded the build or the API could not persist the failure.
func (r *PackageReconciler) failBuild(ctx context.Context, logger logr.Logger, pkg *fv1.Package, msg string) (ctrl.Result, error) {
	updated, err := updatePackage(ctx, logger, r.fissionClient, pkg, fv1.BuildStatusFailed, msg, nil)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("recording package build failure: %w", err)
	}
	if updated == nil {
		return ctrl.Result{RequeueAfter: convergeRequeueInterval}, nil
	}
	return ctrl.Result{}, r.listAndPublishReadiness(ctx, updated)
}

// readyBuilderPod returns the environment's ready builder pod (matched by the env
// name/namespace/resourceVersion labels), or nil when none is ready yet. A pod
// that has not yet published any container status is treated as not-ready so we
// keep waiting rather than build against a starting pod. The pod itself is
// returned (not just a bool) so the caller can read its key-scheme annotation to
// pick version-aware signing (builderSigningNamespace).
func (r *PackageReconciler) readyBuilderPod(ctx context.Context, env *fv1.Environment, builderNs string) (*apiv1.Pod, error) {
	sel := map[string]string{
		LABEL_ENV_NAME:            env.Name,
		LABEL_ENV_NAMESPACE:       builderNs,
		LABEL_ENV_RESOURCEVERSION: env.ResourceVersion,
	}
	podList, err := r.kubernetesClient.CoreV1().Pods(builderNs).List(ctx, metav1.ListOptions{
		LabelSelector: labels.Set(sel).AsSelector().String(),
	})
	if err != nil {
		return nil, fmt.Errorf("error listing builder pods for environment %q in namespace %s: %w", env.Name, builderNs, err)
	}
	for i := range podList.Items {
		pod := &podList.Items[i]
		if len(pod.Status.ContainerStatuses) == 0 {
			continue
		}
		ready := true
		for _, cStatus := range pod.Status.ContainerStatuses {
			ready = ready && cStatus.Ready
		}
		if ready {
			return pod, nil
		}
	}
	return nil, nil
}

// buildTriggerPredicate decides which Package events enqueue a reconcile. It
// replaces GenerationChangedPredicate, which would drop the rebuild trigger: a
// rebuild is requested by setting Status.BuildStatus = pending through the
// /status subresource, which leaves Generation unchanged.
//
//   - Create: always enqueue — to set the initial status or build a freshly
//     applied pending package. This also fires for every existing Package when
//     the controller starts and re-lists, so an interrupted build resumes.
//   - Update: treat a new UID as a create. For the same UID, enqueue on a
//     transition into pending, newly pending Function readiness or a
//     content change. The readiness event covers a lost status response.
//     Acknowledging delivery does not enqueue another pass.
//     Compare content hashes because the builder writes spec.Deployment
//     on success. A generation test would enqueue its own output. The
//     content check is suppressed while a build is pending or running. A build
//     already in flight picks up whatever the spec now says. Without it the
//     content-change path (RFC-0029 §3) would be unreachable — applying a new
//     digest changes the spec, not the status, so nothing would enqueue.
//   - Delete / Generic: dropped — a deleted Package has no builder state to
//     tear down.
func buildTriggerPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(event.CreateEvent) bool { return true },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldPkg, ok1 := e.ObjectOld.(*fv1.Package)
			newPkg, ok2 := e.ObjectNew.(*fv1.Package)
			if !ok1 || !ok2 {
				return false
			}
			if oldPkg.UID != newPkg.UID {
				return true
			}
			if readinessPending(newPkg) && !readinessPending(oldPkg) {
				return true
			}
			if newPkg.Status.BuildStatus == fv1.BuildStatusPending &&
				oldPkg.Status.BuildStatus != fv1.BuildStatusPending {
				return true
			}
			// A build already requested or in flight will pick up whatever the
			// spec now says, so a content change must NOT enqueue on top of it.
			// Without this guard the two signals — the status poke and the
			// content change — race: the second reconcile lands while the
			// status is still pending/running, re-enters build(), and the
			// package is built (and its functions re-stamped, and an RFC-0025
			// version minted) twice for one change.
			if newPkg.Status.BuildStatus == fv1.BuildStatusPending ||
				newPkg.Status.BuildStatus == fv1.BuildStatusRunning {
				return false
			}
			// Otherwise a content change enqueues. Comparing hashes rather than
			// Generation is deliberate: the build itself writes spec.Deployment
			// on success, so a Generation test would re-enqueue the reconciler
			// on its own output. The hash ignores the build's output for source
			// packages, so the reconciler cannot trigger itself.
			return PackageContentHash(newPkg.Spec) != PackageContentHash(oldPkg.Spec)
		},
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

// setInitialBuildStatus sets initial build status to a package if it is empty.
// This normally occurs when the user applies package YAML files that have no
// status field through kubectl.
func setInitialBuildStatus(ctx context.Context, fissionClient versioned.Interface, pkg *fv1.Package) (*fv1.Package, error) {
	packages := fissionClient.CoreV1().Packages(pkg.Namespace)
	// The cached resource version guards the first write. Only a conflict
	// requires a live read. Never mutate the observation used for retries.
	var out *fv1.Package
	candidate := pkg.DeepCopy()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh := candidate
		candidate = nil
		if fresh == nil || fresh.ResourceVersion == "" {
			var err error
			fresh, err = packages.Get(ctx, pkg.Name, metav1.GetOptions{})
			if err != nil {
				return err
			}
		}
		if fresh.UID != pkg.UID || fresh.DeletionTimestamp != nil || !initializePackageStatus(pkg, fresh) {
			return nil
		}
		saved, err := packages.UpdateStatus(ctx, fresh, metav1.UpdateOptions{})
		if err == nil {
			out = saved
		}
		return err
	})
	return out, err
}

// A concurrent writer can set "none" without a hash. That transition
// does not enqueue another reconcile. Preserve its status and seed only
// the missing baseline so the first deployment edit still propagates.
func initializePackageStatus(observed, fresh *fv1.Package) bool {
	if observed.Status.BuildStatus != "" || conditions.IsTrue(fresh.Status.Conditions, fv1.PackageConditionReferencesUpdating) {
		return false
	}
	if fresh.Status.BuildStatus != "" {
		if fresh.Status.BuildStatus != fv1.BuildStatusNone || fresh.Status.ContentHash != "" {
			return false
		}
		fresh.Status.ContentHash = PackageContentHash(observed.Spec)
		return true
	}
	// A supplied deployment needs the original baseline to detect edits.
	// A new build or a failure describes the latest spec instead.
	baseline := fresh
	if !fresh.Spec.Deployment.IsEmpty() {
		baseline = observed
	}
	fresh.Status = fv1.PackageStatus{
		LastUpdateTimestamp: metav1.Time{Time: time.Now().UTC()},
		Conditions:          fresh.Status.Conditions,
		ContentHash:         PackageContentHash(baseline.Spec),
	}
	if !fresh.Spec.Deployment.IsEmpty() {
		// if the deployment archive is not empty,
		// we assume it's a deployable package no matter
		// the source archive is empty or not.
		fresh.Status.BuildStatus = fv1.BuildStatusNone
	} else if !fresh.Spec.Source.IsEmpty() {
		fresh.Status.BuildStatus = fv1.BuildStatusPending
	} else {
		// mark package failed since we cannot do anything with it.
		fresh.Status.BuildStatus = fv1.BuildStatusFailed
		fresh.Status.BuildLog = emptyPackageLog
	}
	fresh.Status.BuildRequestID = buildRequestID(fv1.PackageStatus{}, fresh.Status.BuildStatus)
	conditions.SetPackageBuild(&fresh.Status, fresh.Generation)
	return true
}

// restampReferencingFunctions points every Function that references pkg at its
// current ResourceVersion, which is what makes the executor recycle their pods
// onto the new content.
//
// Extracted so the no-build path can share it: a deploy-only or OCI package
// settles at BuildStatusNone and never reaches build(), so keying this on
// build success alone left exactly the digest-pinned-OCI-in-Git golden path
// with no propagation at all (RFC-0029 §3).
// honorOptOut is true only on the content-driven path: the build-success
// re-stamp predates this feature and restamped unconditionally, so applying the
// opt-out there would silently strand a function on pre-rebuild code while
// still reporting PackageReady=True.
func (r *PackageReconciler) restampReferencingFunctions(ctx context.Context, pkg *fv1.Package, fns []fv1.Function, honorOptOut bool) (int, error) {
	stamped := 0
	for i := range fns {
		fn := &fns[i]
		if !fn.ReferencesPackage(pkg) ||
			fn.Spec.Package.PackageRef.ResourceVersion == pkg.ResourceVersion {
			continue
		}
		// Opt-out for anyone who relies on rolling their functions by hand.
		// The supported way to pin code is an RFC-0025 FunctionVersion/alias,
		// which is a first-class object rather than a stale stamp — the
		// annotation exists for installs that predate it.
		if honorOptOut && fn.Annotations[fv1.PackageAutoFollowDisabledAnnotation] == "true" {
			continue
		}
		updated, err := r.stampFunction(ctx, pkg, fn, honorOptOut)
		if err != nil {
			return stamped, err
		}
		if updated != nil {
			// The API advances generation for a spec change. The readiness
			// fast path must compare conditions against that new generation.
			fns[i] = *updated
			stamped++
		}
	}
	return stamped, nil
}

// stampFunction uses the listed resource version on the uncontended path.
// After a conflict, preserve unrelated writes and never take ownership of a
// different Function or replace a concurrent PackageRef.
func (r *PackageReconciler) stampFunction(ctx context.Context, pkg *fv1.Package, listed *fv1.Function, honorOptOut bool) (*fv1.Function, error) {
	functions := r.fissionClient.CoreV1().Functions(listed.Namespace)
	var updated *fv1.Function
	cur := listed.DeepCopy()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if cur == nil {
			live, err := currentBuild(ctx, r.fissionClient, pkg)
			if err != nil || live == nil {
				return err
			}
			if live.Generation != pkg.Generation || live.Status.PendingReferenceVersion != pkg.Status.PendingReferenceVersion {
				return nil
			}
			cur, err = functions.Get(ctx, listed.Name, metav1.GetOptions{})
			if err != nil {
				return client.IgnoreNotFound(err)
			}
			if cur.UID != listed.UID || cur.DeletionTimestamp != nil || !cur.ReferencesPackage(pkg) ||
				(honorOptOut && cur.Annotations[fv1.PackageAutoFollowDisabledAnnotation] == "true") {
				return nil
			}
			if cur.Spec.Package.PackageRef.ResourceVersion == pkg.ResourceVersion {
				// The CLI won the same write. Use its generation for readiness,
				// without counting a second update.
				*listed = *cur
				return nil
			}
			if cur.ResolvedPackageRef() != listed.ResolvedPackageRef() {
				return nil
			}
		}
		if cur.DeletionTimestamp != nil {
			return nil
		}
		cur.Spec.Package.PackageRef.ResourceVersion = pkg.ResourceVersion
		result, err := functions.Update(ctx, cur, metav1.UpdateOptions{})
		if err != nil {
			cur = nil
			return client.IgnoreNotFound(err)
		}
		updated = result
		return nil
	})
	return updated, err
}
