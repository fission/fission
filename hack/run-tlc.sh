#!/usr/bin/env bash
# SPDX-FileCopyrightText: The Fission Authors
#
# SPDX-License-Identifier: Apache-2.0

# Model-check the RFC protocol specs with TLC.
#
# The "green" configs must pass; each negative config must FAIL with an
# invariant violation — every negative model documents why a guard exists
# (queue-unguarded → the lease-epoch settle guard; eventlogsub-blindwrite → the
# version-CAS cursor commit; quota-nonatomic → the atomic quota counter;
# aliasgc-norecheck → the delete-time alias re-check).
# See docs/rfc/specs/README.md.

set -euo pipefail

# Optional local analysis. Only execute a checkout selected on the command
# line. CI runs TLC alone and keeps its logs in the temporary work directory.
specular=""
trace_dir=""
local_jar=""
while (( $# )); do
  case "$1" in
    --specular)
      specular="$(cd "${2:?provide a Specular checkout}" && pwd)"
      (cd "${specular}" && python3 -m tools.inv_checking_tool --help >/dev/null)
      shift 2
      ;;
    --jar)
      local_jar="${2:?provide the path to tla2tools.jar}"
      shift 2
      ;;
    --trace-dir)
      trace_dir="${2:?provide a new trace directory}"
      shift 2
      ;;
    *)
      echo "Usage: $0 [--jar PATH] [--specular PATH] [--trace-dir NEW_DIR]" >&2
      exit 2
      ;;
  esac
done

TLA2TOOLS_VERSION="${TLA2TOOLS_VERSION:-1.7.4}"
# SHA256 of the tla2tools.jar attached to the v1.7.4 GitHub release — the
# latest STABLE (non-prerelease) tlaplus release. Its asset has been immutable
# since 2024-08-08. Do NOT move this to v1.8.0: that tag is marked prerelease
# and the tlaplus project re-uploads its assets on every master push (the jar
# manifest carries a build date), so a v1.8.0 pin drifts daily and the job
# fails at this checksum step on unrelated PRs (#3685, #3723, then again the
# same afternoon). The pin stays so an UNEXPECTED artifact still fails loudly
# rather than silently running arbitrary downloaded code.
# Verified before pinning: manifest Main-class tlc2.TLC, Implementation-Title
# "TLA+ Tools", Implementation-Vendor "Microsoft Corp.", Implementation-Version
# "2.0 2024-08-08", X-Git-ShortRevision 5a47802, tlc2/TLC.class present,
# 2274532 bytes, downloaded from the official tlaplus/tlaplus v1.7.4 release
# URL; every green and negative config in this script passes on it.
TLA2TOOLS_SHA256="${TLA2TOOLS_SHA256:-936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SPECS_DIR="${REPO_ROOT}/docs/rfc/specs"
WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT
JAR="${WORK_DIR}/tla2tools.jar"
if [[ -n "${trace_dir}" ]]; then
  mkdir -m 700 -- "${trace_dir}"
  trace_dir="$(cd "${trace_dir}" && pwd)"
else
  trace_dir="${WORK_DIR}"
fi

if [[ -n "${local_jar}" ]]; then
  cp -- "${local_jar}" "${JAR}"
else
  echo "Downloading tla2tools ${TLA2TOOLS_VERSION}..."
  curl -fsSL --retry 3 --retry-delay 2 --retry-all-errors -o "${JAR}" \
    "https://github.com/tlaplus/tlaplus/releases/download/v${TLA2TOOLS_VERSION}/tla2tools.jar"
fi

echo "Verifying checksum..."
if command -v sha256sum >/dev/null 2>&1; then
  echo "${TLA2TOOLS_SHA256}  ${JAR}" | sha256sum -c -
else
  actual="$(shasum -a 256 "${JAR}" | awk '{print $1}')"
  if [[ "${actual}" != "${TLA2TOOLS_SHA256}" ]]; then
    echo "checksum mismatch: got ${actual}, want ${TLA2TOOLS_SHA256}" >&2
    exit 1
  fi
fi

# Copy the specs into the work dir and run TLC there, so its output (states/,
# error-trace *_TTrace_* files) never lands in the tracked docs/rfc/specs/.
cp "${SPECS_DIR}"/*.tla "${SPECS_DIR}"/*.cfg "${WORK_DIR}/"

# tlc runs one config from the isolated work dir; returns non-zero on an
# invariant violation or error. A failed parse can leave TLC's default
# timestamp directory behind. Give each config its own state directory so
# the next check can start even in the same second.
tlc() {
  ( cd "${WORK_DIR}" && java -XX:+UseParallelGC -jar "${JAR}" -deadlock -metadir "states-${1%.cfg}" -config "$1" "$2" )
}

fail=0

summarize_violation() {
  local log="$1"
  if [[ -n "${specular}" ]] && grep -Eq "Invariant .* is violated" "${log}"; then
    if ! (cd "${specular}" && python3 -m tools.inv_checking_tool "${log}" --summary); then
      echo "FAIL: Specular could not read ${log}" >&2
      fail=1
    fi
  fi
}

# Read the expected failures before starting TLC so that later edits to the
# runner cannot change the list while the copied models are being checked.
negative_controls=(
  "webhookcert-mint:StableAdmission" \
  "webhookcert-expiry:ValidReuse" \
  "webhookcert-names:CorrectHost" \
  "webhookcert-force:RotationHonored" \
  "webhookcert-split:EventualMatch" \
  "workflowwait-reuse:W34IndependentWait" \
  "workflowwait-restore:W34IndependentWait" \
  "workflowwait-head:W35StableWait" \
  "workflowwait-legacy:W36NoEarlyWake" \
  "purgeprogress-steal:NoMiss" \
  "purgemark-blind:KeepNewWrite" \
  "purgemark-version:KeepNewWrite" \
  "purgemark-overwrite:KeepNewWrite" \
  "purgemark-replace:KeepNewWrite" \
  "purgemark-any:KeepNewWrite" \
  "stateindex-manager:ReadyHasClaim" \
  "stateindex-failed:ReadyHasClaim" \
  "stateindex-early:KeepNewerClaim" \
  "stateindex-parallel:KeepNewerClaim" \
  "statecleanup-missing:NoPrematureRelease" \
  "statecleanup-owner:CurrentOwnerOnly" \
  "statecleanup-index:CurrentOwnerOnly" \
  "statecleanup-once:CurrentOwnerOnly" \
  "statecleanup-release:KeepReplacementFinalizer" \
  "watchreplace-run:ObserveCreation" \
  "watchreplace-build:ObserveCreation" \
  "watchreplace-publish:ObserveCreation" \
  "watchreplace-version:ObserveCreation" \
  "watchreplace-finalizer:ObserveDeletion" \
  "watchreplace-tenant:Scoped" \
  "watchreplace-all:Quiet" \
  "workflowpublish-early:W40ReadableEvent" \
  "workflowpublish-legacy:W41AccessibleOutput" \
  "workflowpublish-split:W42AtomicAcceptance" \
  "workflowpublish-start:W43Started" \
  "workflowdeadline-resync:W37BoundedWake" \
  "workflowdeadline-retry:W37BoundedWake" \
  "workflowdeadline-strict:W38ExpireOnTime" \
  "workflowdeadline-zero:W39NoLostWake" \
  "workflowdispatch-head:W31FreshAuthorization" \
  "workflowdispatch-fold:W32ContiguousReplay" \
  "workflowdispatch-retry:W33NoRetryAcrossGap" \
  "workflowlate-skip:W29Reclaimed" \
  "workflowlate-order:W29Reclaimed" \
  "workflowlate-error:W30KeepLive" \
  "workflowretention-tie:W27SameSurvivor" \
  "workflowretention-direct:W28PreserveReplacement" \
  "workflowretention-scope:W28PreserveReplacement" \
  "workflowfold-cas:NoDupSched" \
  "workflowfold-overlap:RetryAfterFail" \
  "workflowfold-zero:ResultHasSched" \
  "workflowbranch-early:JoinAfterAllBranches" \
  "workflowbackoff-always:W25NoBackoffAfterCatch" \
  "workflowbackoff-unbounded:W25NoBackoffAfterCatch" \
  "workflowbackoff-never:W26RetryWaits" \
  "workflowresponse-stop:W22ShutdownReplay" \
  "workflowresponse-deadline:W23CatchTimeout" \
  "workflowdelivery-legacy:W20DistinctAttempts" \
  "workflowdelivery-region:W20DistinctAttempts" \
  "workflowdelivery-head:W21StableRedelivery" \
  "workflowadvance-choice:W18NoRepeatedTransition" \
  "workflowadvance-catch:W18NoRepeatedTransition" \
  "workflowadvance-state:W19AllowChangedInput" \
  "workflowstart-stale:W15OneDecision" \
  "workflowstart-open:W16NoRestart" \
  "workflowstart-spin:W17NoSpin" \
  "workflowtimer-fresh:W12Closed" \
  "workflowtimer-unfenced:W13Reclaimed" \
  "workflowtimer-duplicate:W14OneDelivery" \
  "workflowspill-attempt:W11ReplayWinningBytes" \
  "workflowregion-unordered:W9SameFailure" \
  "workflowregion-shared:W10OwnTimer" \
  "queue-unguarded:NoOrphanedCurrentDelivery" \
  "eventlogsub-blindwrite:CursorMonotonic" \
  "cursorretry-skip:Recovered" \
  "cursoridentity-reuse:OneOwner" \
  "kedarepair-watch:Scheduled" \
  "kedarepair-retry:Scheduled" \
  "kedarepair-scope:InScope" \
  "kedachild-exists:CurrentOwner" \
  "kedachild-owner:SafeDelete" \
  "kedachild-revision:SafeDelete" \
  "mqconsumer-filter:Current" \
  "mqconsumer-uid:Current" \
  "mqconsumer-restart:Stable" \
  "mqconsumer-dead:Running" \
  "mqstatus-uid:Current" \
  "kafkaready-setup:NoSkip" \
  "kafkaready-first:NoSkip" \
  "kafkaready-unbounded:CanAbort" \
  "mqshutdown-reply:NoStrandedReply" \
  "mqshutdown-wait:NoLostWakeup" \
  "mqshutdown-producer:Released" \
  "mqstatus-generation:Current" \
  "mqstatus-release:OwnerWins" \
  "cursoridentity-ahead:NoSkip" \
  "cursoridentity-shared:Independent" \
  "cursorretry-assume:SafeTrim" \
  "cursorretry-blind:Monotonic" \
  "quota-nonatomic:QuotaNeverExceeded" \
  "aliasgc-norecheck:NoDanglingAlias" \
  "endpointadmission-reset:A1PodLimit" \
  "endpointreplay-store:I1ReplayBeforeReady" \
  "endpointreplay-stale:I2SliceOwner" \
  "poolhandoff-extra:P1PodCapacity" \
  "poolhandoff-block:P2CancelableSend" \
  "poollifecycle-zero:NoDisabledPool" \
  "poollifecycle-stale:CurrentCache" \
  "poollifecycle-early:OnlyCurrentImage" \
  "poollifecycle-late:NoStaleRequest" \
  "funcdispatch-miss:LivePreserved" \
  "funcdispatch-retry:RetryPossible" \
  "funcdispatch-switch:ReleasedClean" \
  "funcdispatch-uid:ReplacementProtected" \
  "funcdispatch-drain:DrainSafe" \
  "envdispatch-error:ConfirmedDelete" \
  "envdispatch-miss:NoLostImage" \
  "envdispatch-replace:NoOrphan" \
  "envdispatch-failure:LastSuccess" \
  "imageadoption-orphan:ReclaimIdle" \
  "imageadoption-lost:ReclaimIdle" \
  "imageadoption-attached:KeepAttached" \
  "imageadoption-blind:KeepForeign" \
  "imageadoption-drop:ReclaimIdle" \
  "poolownership-queue:ClaimOwnPool" \
  "poolownership-env:ReapUnused" \
  "poolownership-image:ReapUnused" \
  "poolownership-error:KeepUncertain" \
  "poolclaim-double:C1SingleClaim" \
  "poolclaim-stale:C2SameIncarnation" \
  "readyqueue-blocking:Q1Cancelable" \
  "readyqueue-cancel:Q2Reachable" \
  "readyqueue-batch:Q2Reachable" \
  "readyqueue-extra:Q3Exclusive" \
  "pooldefault-routerdefault:WarmLocal" \
  "pooldefault-executordefault:Accepted" \
  "pooldefault-releasedefault:Balanced" \
  "pooldefault-watchdefault:Rotated" \
  "snapshotrefs-lookup:Updated" \
  "snapshotrefs-verifyowner:Owner" \
  "snapshotrefs-filtergeneration:Scoped" \
  "deployrefresh-useownerns:Updated" \
  "deployrefresh-usemain:Topology" \
  "deployrefresh-keepimage:Runtime" \
  "deployrefresh-checkidentity:Scoped" \
  "deployrefresh-checkrevision:ConcurrentEdit" \
  "deploymarker-includedigest:RollOnChange" \
  "deploymarker-stableorder:NoFalseRoll" \
  "deploymarker-stamponcreate:NoFalseRoll" \
  "deploymarker-stamponrefresh:NoFalseRoll" \
  "configwatch-listenearly:NoLostChange" \
  "configwatch-drain:NoLostChange" \
  "configwatch-leaderonly:SingleWriter" \
  "configwatch-watchadds:NoLostChange" \
  "configwatch-ignoreinitial:NoStartupRoll" \
  "configadopt-capturebefore:Fresh" \
  "configadopt-comparerevision:Fresh" \
  "configadopt-selectsnapshot:KeepWarm" \
  "configadopt-rejectunknown:Verified" \
  "refreshretry-retryfailure:Fresh" \
  "refreshretry-remembersuccess:Once" \
  "refreshretry-checkrevision:Fresh" \
  "streamstart-splittimeout:StreamProgress" \
  "streamstart-honorparent:ParentBound" \
  "streamstart-boundclassic:ClassicBound" \
  "poolrotate-matchenvironment:Fresh" \
  "poolrotate-matchuid:Isolated" \
  "poolrotate-checkpoduid:Preserved" \
  "poolreplay-blind:ReplaySafe" \
  "asyncpin-miss:Pinned" \
  "asyncscope-namespace:RightTarget" \
  "asyncscope-function:RightTarget" \
  "asyncscope-version:RightTarget" \
  "asyncpin-error:Pinned" \
  "asyncpin-marker:SingleCall" \
  "asynclease-reserve:RoomToSettle" \
  "asynclease-late:HasBudget" \
  "asynclease-reply:NoOverlap" \
  "asyncattempts-expiry:BoundedCalls" \
  "dlqredrive-continue:NoFurtherWrites" \
  "dlqredrive-count:Accurate" \
  "dlqredrive-size:Fits" \
  "dlqlookup-scan:Reachable" \
  "queuededup-race:OneActive" \
  "queuewait-lookup:Visible" \
  "queuewait-enqueue:FullWindow" \
  "queuewait-lease:FullWindow" \
  "queuewait-nack:FullWindow" \
  "queuewait-row:FullWindow" \
  "kvwait-update:LiveCAS" \
  "kvrow-existing:Expired" \
  "kvrow-insert:Expired" \
  "kvrow-ttl:FreshTTL" \
  "kvfast-expiry:Equivalent" \
  "kvfast-version:Equivalent" \
  "kvfast-stale:Equivalent" \
  "kvwait-delete:LiveCAS" \
  "kvwait-create:CreateExpired" \
  "kvwait-list:ListLive" \
  "kvwait-overwrite:Restart" \
  "kvwait-ttl:FullTTL" \
  "queuededup-snapshot:OneActive" \
  "dlqlookup-first:Exact" \
  "asyncattempts-redrive:CanLease" \
  "asyncpin-redirect:SingleCall" \
  "archivelist-skipmissingentry:KeepStable" \
  "archivelist-preserverooterror:SurfaceFailure" \
  "archivelist-reportfailure:ValidResponse" \
  "archiveput-stage:Atomic" \
  "archiveput-hidestaging:Private" \
  "archiveput-checksize:Complete" \
  "archiveput-checkcancel:Complete" \
  "archiveput-checkdigest:Complete" \
  "archiveput-checkclose:Complete" \
  "archiveput-cleanfailure:Clean" \
  "uploadretry-keepsource:Retryable" \
  "uploadretry-hashstream:Consistent" \
  "uploadretry-ownstaging:Isolated" \
  "uploadretry-checkid:Identified" \
  "specfiles-honorfiles:Files" \
  "specfiles-honordirs:Trees" \
  "specfiles-requireinput:Input" \
  "specfiles-cleanup:Clean" \
  "specpaths-checkparent:Boundary" \
  "specpaths-relative:Portable" \
  "specpaths-reuse:Unique" \
  "specpaths-literalroot:Correct" \
  "zippublish-literal:Exact" \
  "zippublish-stage:Preserved" \
  "zippublish-checkzip:Finalized" \
  "zippublish-checkfile:Closed" \
  "zippublish-checkcancel:Active" \
  "archivereuse-checkscope:Shared" \
  "archivereuse-checkorigin:Storage" \
  "archivereuse-checkdigest:Matching" \
  "archivereuse-checkexists:Present" \
  "archivedownload-abortstream:Intact" \
  "archivedownload-checkclose:Closed" \
  "archivedownload-noreplace:Preserved" \
  "archivedownload-checkcancel:Cancelled" \
  "archiveprune-checkcancel:Stop" \
  "archiveprune-readafterscan:KeepReferenced" \
  "archiveprune-respectage:KeepRecent" \
  "archiveprune-serialdelete:NoPanic" \
  "prunescope-wideread:CompleteRead" \
  "prunescope-requiresuccess:FailClosed" \
  "prunescope-checkowner:KnownOwner" \
  "archiveref-readsource:Preserve" \
  "archiveref-readdeployment:Preserve" \
  "archiveref-readpath:Preserve" \
  "archiveref-matchbucket:RemoveOrphan" \
  "s3scan-delimit:Directory" \
  "s3scan-validatekey:ArchiveOnly" \
  "s3scan-requirecomplete:Complete" \
  "s3scan-cancelio:Stop" \
  "coldowner-recheck:Generation" \
  "coldowner-matchuid:Owner" \
  "coldowner-checkversion:Snapshot" \
  "coldowner-permitpinned:Available" \
  "buildlog-sender:SmallReply" \
  "buildlog-legacy:FitsStatus" \
  "buildlog-head:Diagnostic" \
  "wsevent-uid:CurrentPod" \
  "wsevent-order:LatestState" \
  "wsevent-end:NoBusyEviction" \
  "wsevent-scan:RecheckHold" \
  "specializeretry-prepare:PreparationRetry" \
  "specializeretry-reader:CompleteBody" \
  "specializeretry-late:InBudget" \
  "specializeretry-connected:SingleLoad" \
  "specializeretry-ambiguous:SingleLoad" \
  "specializeretry-redirect:SingleLoad" \
  "fetchrecovery-active:Protected" \
  "fetchrecovery-foreign:Protected" \
  "fetchrecovery-swap:Protected" \
  "fetchrecovery-early:Reclaimed" \
  "fetchrecovery-inherited:Reclaimed" \
  "fetchstage-shared:StableBytes" \
  "fetchstage-race:FirstWins" \
  "fetchstage-blind:FirstWins" \
  "fetchstage-leak:Released" \
  "buildfiles-length:Fits" \
  "buildfiles-query:Rejected" \
  "buildfiles-temp:Clean" \
  "buildfiles-reuse:Preserved" \
  "buildpipe-serial:CanFinish" \
  "buildpipe-line:Joined" \
  "buildpipe-cancel:Stopped" \
  "buildpipe-wait:Joined" \
  "pluginorder-shadow:Once" \
  "pluginorder-last:Direct" \
  "pluginorder-early:Alias" \
  "localreload-reuse:Isolated" \
  "localreload-lostCleanup:NoOrphans" \
  "localreload-early:Recoverable" \
  "localwatch-late:Pending" \
  "localwatch-overflow:Pending" \
  "localwatch-drain:Coverage" \
  "localwatch-noise:QuietDeadline" \
  "localreload-keep:ExitOwnership" \
  "localreload-cancel:NoAbandonedCreate" \
  "localreload-bindings:BindingLifetime" \
  "localbuilder-host:ImageApproval" \
  "localbuilder-tag:ImageApproval" \
  "pkgcommand-owner:CurrentTarget" \
  "pkgcommand-generation:CurrentTarget" \
  "pkgcommand-failed:CurrentTarget" \
  "pkgcommand-ref:CurrentTarget" \
  "pkgcommand-conflict:CurrentTarget" \
  "prebuilt-recover:Fetchable" \
  "prebuilt-respectinput:NoBuild" \
  "prebuilt-checkrevision:Current" \
  "prebuilt-setready:Ready" \
  "envroll-retry:Converged" \
  "envroll-checkgeneration:Converged" \
  "envroll-skipcurrent:NoRepeat" \
  "envroll-protectscale:ScaleSafe" \
  "envroll-copydefaults:Isolated" \
  "envscope-resolvebuild:BuildScope" \
  "envscope-resolvedelete:InUse" \
  "envscope-resolvewatch:Coverage" \
  "envscope-checklive:Current" \
  "envscope-retrylist:Coverage" \
  "pkgscope-defaultread:Routed" \
  "pkgscope-defaultwatch:Watched" \
  "pkgscope-keepexplicit:Distinct" \
  "pkgscope-recheck:Current" \
  "pkgrollback-intent:Recoverable" \
  "pkgrollback-resume:Converged" \
  "pkgrollback-checkstart:Current" \
  "pkgrollback-checkfinish:Current" \
  "pkgrollback-stabletarget:Stable" \
  "buildresult-input:CurrentBuild" \
  "buildresult-generation:CurrentBuild" \
  "buildresult-attempt:CurrentBuild" \
  "buildresult-owner:CurrentBuild" \
  "buildresult-failed:ChangedInputRetried" \
  "buildresult-conflict:CurrentBuild" \
  "aliasresult-record:Recovered" \
  "aliasresult-fence:Isolated" \
  "aliasresult-waitforstatus:Visible" \
  "canarystep-reuse:CurrentDecision" \
  "canarystep-edit:CurrentDecision" \
  "canarystep-policy:CurrentDecision" \
  "canarystep-blind:CurrentDecision" \
  "addressowner-reuse:NoReuse" \
  "addressowner-evict:PreserveNew" \
  "addressowner-join:PinnedResult" \
  "addressowner-stale:PublishedUnderTarget" \
  "toolstatus-drop:Converged" \
  "toolstatus-stale:Converged" \
  "kafkaack-ack:Prefix" \
  "kafkaack-skip:Prefix" \
  "kafkaack-cancel:NoLateMark" \
  "kafkaack-closed:SafeClose" \
  "watchlife-late:Owned" \
  "watchlife-error:Owned" \
  "watchlife-prune:Scoped" \
  "watchlife-admit:Scoped" \
  "watchlife-exit:Isolated" \
  "cronowner-prune:LiveOnly" \
  "cronowner-late:LiveOnly" \
  "cronowner-cancel:NoOldDelivery" \
  "cronowner-stop:LiveOnly" \
  "publisher-park:IdleExit" \
  "publisher-split:Serialized" \
  "publisher-lost:NoStranding" \
  "tenantreplay-drop:NoLoss" \
  "tenantreplay-lookup:NoStale" \
  "tenantreplay-list:NoStale" \
  "tenantrefresh-order:Converged" \
  "tenantrefresh-callback:Converged" \
  "tenantrefresh-termination:Converged" \
  "tenantrefresh-notify:Converged" \
  "routetenant-late:TableScoped" \
  "routetenant-cache:TableScoped" \
  "routetenant-sweep:TableScoped" \
  "routetenant-signal:MuxConverged" \
  "bundle-startup:OnlyHealthyWaits" \
  "bundle-worker:OnlyHealthyWaits" \
  "bundle-job:OnlyHealthyWaits" \
  "bundle-cancel:CanDrain" \
  "bundle-status:ExitStatus" \
  "tooltenant-finalizer:Membership" \
  "tooltenant-sweep:Withdrawn" \
  "tooltenant-order:Withdrawn" \
  "tooltenant-check:Withdrawn" \
  "toolname-conflict:Winner" \
  "toolname-eviction:Winner" \
  "toolname-wake:Winner" \
  "toolname-clear:Status" \
  "toolname-refresh:Live" \
  "triggerowner-detect:Current" \
  "triggerowner-retire:Current" \
  "triggerowner-index:Indexed" \
  "triggerowner-verify:Current" \
  "triggerowner-guard:Current" \
  "aliasrefresh-cascade:StickyCurrent" \
  "aliasrefresh-sticky:StickyCurrent" \
  "aliasrefresh-internal:SplitCurrent" \
  "aliasrefresh-public:PublicCurrent" \
  "aliasdrift-name:NameMapped" \
  "aliasdrift-target:Converged" \
  "aliasdrift-patch:CurrentWrite" \
  "aliasowner-name:Owned" \
  "aliasowner-digest:Owned" \
  "aliasowner-watch:Owned" \
  "toolqueue-parallel:Current" \
  "toolqueue-sdk:Consistent" \
  "toolqueue-drop:Current" \
  "toolalias-owner:OwnedSnapshot" \
  "toolalias-tool:SafeProjection" \
  "toolalias-uid:SameFunction" \
  "toolalias-alias:SameAlias" \
  "toolalias-withdraw:HideInvalid" \
  "routeowner-public:PublicCurrent" \
  "routeowner-internal:InternalCurrent" \
  "routeowner-pin:DropPin" \
  "routeowner-suffix:DropSuffix" \
  "routeowner-fresh:KeepFresh" \
  "claimcleanup-uid:KeepReplacement" \
  "claimcleanup-retry:KeepReplacement" \
  "claimcleanup-transient:RetireClaim" \
  "claimcleanup-conflict:NoAmbiguousClaim" \
  "podaddress-stamp:StampObserved" \
  "podaddress-uid:RouteObserved" \
  "podaddress-host:ExactAddress" \
  "podaddress-port:ExactAddress" \
  "podpublish-uid:LeaveReplacement" \
  "podpublish-pending:StayDrained" \
  "podpublish-clear:StayDrained" \
  "podpublish-retry:LeaveReplacement" \
  "idledrain-patch:PreserveRouting" \
  "idledrain-delete:PreservePod" \
  "idledrain-retry:PreservePod" \
  "executorsweep-name:PreserveChanges" \
  "executorsweep-uid:PreserveChanges" \
  "executorsweep-abort:FinishSweep" \
  "serviceadoption-blind:RetireOrphan" \
  "serviceadoption-sweep:PreserveUnknown" \
  "serviceadoption-delete:ProtectNewer" \
  "serviceadoption-stamp:ProtectNewer" \
  "versionservice-skip:NoLeak" \
  "versionservice-late:NoLeak" \
  "versionservice-reuse:KeepReplacement" \
  "versionservice-scope:KeepOther" \
  "versionservice-debounce:AllowRepublish" \
  "servicepublish-debounce:NewGenerationScheduled" \
  "servicepublish-stale:NoResurrection" \
  "servicepublish-overlap:NoResurrection" \
  "servicepublish-failure:PreserveNewer" \
  "servicepublish-late:MonotoneSelector" \
  "poolplacement-tenant:PodFound" \
  "poolplacement-reference:ServicePlaced" \
  "poolplacement-owner:KeepReplacement" \
  "poolplacement-race:KeepReplacement" \
  "adoptpass-partial:KeepLive" \
  "adoptpass-cancel:NoLateCleanup" \
  "adoptpass-sync:NoLateReady" \
  "routefamily-pod:NoExtra" \
  "routefamily-address:Addressed" \
  "routecheck-deadline:NoStale" \
  "routecheck-parallel:Isolated" \
  "routecheck-retry:RetryScheduled" \
  "executorha-readiness:RolloutReady" \
  "executorha-leader:NoStandby" \
  "executorha-sync:AfterSync" \
  "executorha-drift:RouteRepaired" \
  "executorha-version:PreserveLeader" \
  "executorha-owner:PreserveLeader" \
  "warmhandoff-gate:NoLateEntry" \
  "warmhandoff-retired:NoRevival" \
  "warmhandoff-cancel:NoLateWrite" \
  "warmhandoff-join:Drained" \
  "warmup-count:Bounded" \
  "warmup-epoch:CurrentLabel" \
  "warmup-cache:CurrentLabel" \
  "warmup-pod:KeepReplacement" \
  "warmup-status:CurrentStatus" \
  "cpuscope-name:LatestCPU" \
  "cpuscope-remove:LatestCPU" \
  "cpuscope-birth:LatestCPU" \
  "cpuscope-order:LatestCPU" \
  "cpuscope-env:LatestCPU" \
  "podcleanup-stale:RetireRoute" \
  "podcleanup-queue:KeepTarget" \
  "podcleanup-cache:KeepService" \
  "podcleanup-delete:KeepPod" \
  "podcleanup-drop:FinishCleanup" \
  "poolselector-mutable:Immutable" \
  "poolselector-overlap:Isolated" \
  "poolselector-legacy:Immutable" \
  "poolselector-hash:Routing" \
  "pooldeployment-adopt:P1KeepReplacement" \
  "pooldeployment-delete:P1KeepReplacement" \
  "pooldeployment-blind:P2NoLostWrite" \
  "pooldeployment-cached:P3CurrentRead" \
  "pooldeployment-error:P4PublishOnSuccess" \
  "poolenv-reload:E1OneEnvironment" \
  "poolenv-alias:E2NoTemplateWrites" \
  "pooladopt-deployment:D1ClaimedPodsReachable" \
  "pooladopt-early:D1ClaimedPodsReachable" \
  "pooladopt-reset:D2NoFalseIdle" \
  "pooladopt-charge:D3NoPhantomRequest" \
  "poolreap-cleanup:R2SamePod" \
  "poolreap-busy:R1NoBusyEviction" \
  "poolreap-reuse:R2SamePod" \
  "poolreap-split:R3IdleAtEviction" \
  "deploymentcache-single:D1AddressOwners" \
  "deploymentcache-clear:D1AddressOwners" \
  "deploymentcache-reuse:D2KeepReplacement" \
  "deploymentcache-stale:D3KeepTouched" \
  "deploymentcache-hit:D3KeepTouched" \
  "deployhit-checkaddress:Address" \
  "deployhit-requirepair:Complete" \
  "deployhit-matchuid:Identity" \
  "deployhit-checkdeletion:Active" \
  "createrace-trackcreator:OwnedCleanup" \
  "createrace-recheckwinner:Bounds" \
  "createrace-rejectdeleting:Live" \
  "createrace-protectmissing:OwnedCleanup" \
  "createrace-fixtarget:Target" \
  "createrollback-record:OwnsDeletes" \
  "createrollback-uid:PreserveReplacement" \
  "createrollback-context:FinishCleanup" \
  "objectteardown-kind:SelectedKind" \
  "objectteardown-fallback:SelectedKind" \
  "objectteardown-labels:SelectedKind" \
  "objectteardown-uid:SameObject" \
  "objectteardown-version:SameOwner" \
  "scalestart-scaleversion:PreserveScale" \
  "scalestart-specversion:PreserveScale" \
  "scalestart-checkminimum:PreserveScale" \
  "scalestart-checkowner:Owned" \
  "scalestart-checkready:ReadyOwner" \
  "scalestart-safeexit:NoCleanup" \
  "idlescale-touch:S1StillIdle" \
  "idlescale-replace:S2SameDeployment" \
  "idlescale-blind:S3NoLostUpdate" \
  "slicehandoff-detached:H1PublishedSliceReachable" \
  "poolwait-evict:W1HasProvider" \
  "poolwait-hot:W1HasProvider" \
  "poolwait-stranded:W1HasProvider" \
  "routerexit-restart:RestartRecovered" \
  "routerexit-process:NoForeignRelease" \
  "routerexit-empty:NoForeignRelease" \
  "routerexit-disabled:TerminalRecovered" \
  "routerexit-uid:NoForeignRelease" \
  "routerexit-unknown:NoForeignRelease" \
  "routerexit-reuse:NoForeignRelease" \
  "routerdrain-manager:NoEarlyExit" \
  "routerdrain-upgrade:NoEarlyExit" \
  "routerdrain-untap:NoEarlyExit" \
  "routerdrain-cleanup:NoEarlyExit" \
  "routerdrain-reset:OneBudget" \
  "tapbatch-stall:BoundedWait" \
  "tapbatch-overlap:SingleFlight" \
  "tapbatch-retire:HasWorker" \
  "slotconfirm-lost:NoOrphan" \
  "slotconfirm-timer:OwnBeforeDial" \
  "slotconfirm-late:OwnBeforeDial" \
  "poolrelease-retry:NoForeignRelease" \
  "poolrelease-reuse:NoForeignRelease" \
  "poolrelease-legacy:NoForeignRelease" \
  "routerretry-stream:NoLeak" \
  "routerretry-headers:HeldThroughBody" \
  "routerretry-path:StablePath" \
  "routerescape-width:ExactBoundary" \
  "routerprefix-literal:CorrectSuffix" \
  "routerprefix-separator:CorrectSuffix" \
  "routerescape-retry:PreserveEscapes" \
  "routerretry-stale:ExactOwner" \
  "routerretry-cancel:NoLateLookup" \
  "addressdelivery-failure:NoLeak" \
  "addressdelivery-late:NoForeignRelease" \
  "addressdelivery-reuse:NoForeignRelease" \
  "leaderreserve-leak:L1NoLeak" \
  "leaderreserve-foreign:L2NoForeignRelease"
)

# Every model has a positive configuration with the same base name.
for model in "${WORK_DIR}"/*.tla; do
  spec="${model##*/}"
  cfg="${spec%.tla}.cfg"
  echo "=== TLC (must pass): ${cfg} ==="
  if tlc "${cfg}" "${spec}" 2>&1 | tee "${trace_dir}/${cfg}.out"; then
    echo "PASS: ${cfg}"
  else
    echo "FAIL: ${cfg} reported an error but was expected to pass" >&2
    fail=1
    summarize_violation "${trace_dir}/${cfg}.out"
  fi
done

# Each negative control must fail on the named invariant.
for pair in "${negative_controls[@]}"; do
  cfg="${pair%%:*}.cfg"
  spec="${pair%%-*}.tla"
  invariant="${pair##*:}"
  echo "=== TLC (must FAIL): ${cfg} ==="
  neg_out="${trace_dir}/${cfg}.out"
  if tlc "${cfg}" "${spec}" >"${neg_out}" 2>&1; then
    echo "FAIL: ${cfg} passed but MUST fail (its guard is not being exercised)" >&2
    cat "${neg_out}" >&2
    fail=1
  elif grep -Fq "Invariant ${invariant} is violated" "${neg_out}"; then
    echo "PASS: ${cfg} failed as expected:"
    grep -E "Invariant .* is violated" "${neg_out}" || true
  else
    echo "FAIL: ${cfg} did not violate ${invariant}" >&2
    cat "${neg_out}" >&2
    fail=1
  fi
  summarize_violation "${neg_out}"
done

# The trace directory is new for each run. A missing log means a config
# was never executed, for example a negative control missing from the list.
for config in "${WORK_DIR}"/*.cfg; do
  cfg="${config##*/}"
  if [[ ! -s "${trace_dir}/${cfg}.out" ]]; then
    echo "FAIL: no TLC result for ${cfg}" >&2
    fail=1
  fi
done

if [[ "${fail}" -ne 0 ]]; then
  echo "TLC model check FAILED" >&2
  exit 1
fi
echo "TLC model check OK: all green configs pass, the negative configs fail as designed."
