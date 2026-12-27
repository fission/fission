// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	apiv1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/go-logr/logr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/cache"
	"github.com/fission/fission/pkg/crd"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/executor/metrics"
	"github.com/fission/fission/pkg/executor/util"
)

type (
	// FuncSvc represents a function service
	FuncSvc struct {
		Name              string                  // Name of object
		Function          *metav1.ObjectMeta      // function this pod/service is for
		Environment       *fv1.Environment        // function's environment
		Address           string                  // Host:Port or IP:Port that the function's service can be reached at.
		KubernetesObjects []apiv1.ObjectReference // Kubernetes Objects (within the function namespace)
		Executor          fv1.ExecutorType
		CPULimit          resource.Quantity

		Ctime time.Time
		Atime time.Time

		// A deployment snapshot keeps the identity of its cache insertion.
		// Neither the Service address nor a clock reading is unique.
		entryID uint64
	}

	// addressActivity is shared by all entries for one deployment Service.
	addressActivity struct {
		owners int
		atime  time.Time
		// A scale write covers the generations sharing this Service when
		// the write starts. A later cache insertion is a separate decision.
		scaling        chan struct{}
		invalidThrough uint64
	}

	// FunctionServiceCache represents the function service cache
	FunctionServiceCache struct {
		logger     logr.Logger
		byFunction *cache.Cache[crd.CacheKeyUG, *FuncSvc]
		// Live generations can share one Service. Router taps identify
		// only the address, so every owner needs the same refresh.
		byAddress   map[string]*addressActivity
		nextEntryID uint64
		// byFunctionUG is the UID-scoped secondary index over byFunction,
		// keyed — like byFunction itself — by (UID, Generation). It must NOT
		// collapse to a bare-UID key: RFC-0025 versioned projections share the
		// live Function's UID while pinning distinct Generations, each backed
		// by its own entry (and, for newdeploy/container, its own
		// Deployment/Service/HPA). A single-entry-per-UID index made a
		// version-pinned lookup return whichever generation's fsvc was written
		// last (wrong code served), and deleting one generation's entry
		// destroyed the index entry every sibling generation depended on
		// (survivors invisible to ListOld, so never idle-reaped).
		byFunctionUG      *cache.Cache[crd.CacheKeyUG, metav1.ObjectMeta]
		connFunctionCache *PoolCache // function-key -> funcSvc : map[string]*funcSvc
		PodToFsvc         sync.Map   // pod-name -> funcSvc: map[string]*FuncSvc
		WebsocketFsvc     sync.Map   // pod-name -> *FuncSvc with an active websocket
		// lock protects the three deployment indexes as a unit and any
		// access to the mutable timestamps of the services they contain.
		// PoolCache has its own lock. Never hold this lock while waiting
		// for a pool reservation or calling Kubernetes.
		lock sync.Mutex
	}
)

// IsNotFoundError checks if err is ErrorNotFound.
func IsNotFoundError(err error) bool {
	if fe, ok := err.(ferror.Error); ok {
		return fe.Code == ferror.ErrorNotFound
	}
	return false
}

// IsNameExistError checks if err is ErrorNameExists.
func IsNameExistError(err error) bool {
	if fe, ok := err.(ferror.Error); ok {
		return fe.Code == ferror.ErrorNameExists
	}
	return false
}

// MakeFunctionServiceCache starts and returns an instance of FunctionServiceCache.
func MakeFunctionServiceCache(logger logr.Logger) *FunctionServiceCache {
	return &FunctionServiceCache{
		logger:            logger.WithName("function_service_cache"),
		byFunction:        cache.MakeCache[crd.CacheKeyUG, *FuncSvc](0, 0),
		byAddress:         make(map[string]*addressActivity),
		byFunctionUG:      cache.MakeCache[crd.CacheKeyUG, metav1.ObjectMeta](0, 0),
		connFunctionCache: NewPoolCache(logger.WithName("conn_function_cache")),
	}
}

// DumpDebugInfo => dump function service cache data to temporary directory of executor pod.
func (fsc *FunctionServiceCache) DumpDebugInfo(ctx context.Context) error {
	fsc.logger.Info("dumping function service")

	file, err := util.CreateDumpFile(fsc.logger)
	if err != nil {
		fsc.logger.Error(err, "error while creating file/dir", "error", err.Error())
		return err
	}
	defer file.Close()

	err = fsc.connFunctionCache.LogFnSvcGroup(ctx, file)
	if err != nil {
		fsc.logger.Error(nil, "error while logging function service group", "error", err.Error())
		return err
	}

	fsc.logger.Info("dumped function service")
	return nil
}

// GetByFunction gets a function service from cache using function key.
//
// The key is UID+Generation, not ResourceVersion (see #3596): RV moves on
// status-only writes (not just spec changes), and a caller's view of the
// function can lag the writer's (informer cache lag across components) —
// an RV-keyed lookup would miss the entry Add()/DeleteEntry() operate on,
// splitting one function's cache entry across RV churn.
func (fsc *FunctionServiceCache) GetByFunction(m *metav1.ObjectMeta) (*FuncSvc, error) {
	return fsc.GetByFunctionContext(context.Background(), m)
}

// GetByFunctionContext waits only for a scale-to-zero of this Service.
// The informer may still show a ready replica after UpdateScale succeeds.
func (fsc *FunctionServiceCache) GetByFunctionContext(ctx context.Context, m *metav1.ObjectMeta) (*FuncSvc, error) {
	key := crd.CacheKeyUGFromMeta(m)
	for {
		fsc.lock.Lock()
		svc, err := fsc.byFunction.Get(key)
		if err != nil {
			fsc.lock.Unlock()
			return nil, err
		}
		activity := fsc.byAddress[svc.Address]
		if done := activity.scaling; done != nil {
			fsc.lock.Unlock()
			select {
			case <-done:
				continue // Re-read the index in case this entry was replaced.
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if svc.entryID <= activity.invalidThrough {
			// Preserve administrative indexes for teardown until a request needs
			// to replace the entry, just as validation of a zero-replica hit does.
			fsc.removeDeploymentLocked(svc)
			fsc.lock.Unlock()
			return nil, ferror.MakeError(ferror.ErrorNotFound, "deployment needs revalidation")
		}
		activity.atime = time.Now()
		snapshot := fsc.snapshotLocked(svc)
		fsc.lock.Unlock()
		return snapshot, nil
	}
}

// InvalidateDeployment retires the listed entry and older generations on
// its Service. A newer publication can race the reaper's deployment GET.
// Keep the administrative indexes until the next request or teardown.
func (fsc *FunctionServiceCache) InvalidateDeployment(candidate *FuncSvc) {
	fsc.lock.Lock()
	defer fsc.lock.Unlock()
	if activity := fsc.byAddress[candidate.Address]; activity != nil {
		activity.invalidThrough = max(activity.invalidThrough, candidate.entryID)
	}
}

// BeginScaleToZero combines the last idle check and publication of the
// pending write. Call the returned function once with true if the write
// succeeded or its outcome is unknown.
// No cache lock is held during the API call.
func (fsc *FunctionServiceCache) BeginScaleToZero(candidate *FuncSvc, threshold time.Duration) func(bool) {
	fsc.lock.Lock()
	defer fsc.lock.Unlock()
	current := fsc.idleDeploymentLocked(candidate, threshold)
	if current == nil {
		return nil
	}
	activity := fsc.byAddress[current.Address]
	if activity.scaling != nil {
		return nil
	}
	through := fsc.nextEntryID
	activity.scaling = make(chan struct{})
	return func(invalidate bool) {
		fsc.lock.Lock()
		defer fsc.lock.Unlock()
		// Retain the original address record even if its last owner left.
		if invalidate {
			activity.invalidThrough = max(activity.invalidThrough, through)
		}
		close(activity.scaling)
		activity.scaling = nil
	}
}

// ReserveCapacity atomically checks the function's concurrency cap and
// reserves one in-flight specialization in the pool cache (RFC-0002
// ensureCapacity); returns a TooManyRequests ferror at the cap.
func (fsc *FunctionServiceCache) ReserveCapacity(key crd.CacheKeyUG, concurrency, maxPending int) error {
	return fsc.connFunctionCache.ReserveCapacity(key, concurrency, maxPending)
}

// GetFuncSvc gets a function service from pool cache using function key and returns number of active instances of function pod
func (fsc *FunctionServiceCache) GetFuncSvc(ctx context.Context, m *metav1.ObjectMeta, requestsPerPod int, concurrency int) (*FuncSvc, error) {
	key := crd.CacheKeyUGFromMeta(m)

	svc, err := fsc.connFunctionCache.GetSvcValue(ctx, key, requestsPerPod, concurrency)
	if err != nil {
		fsc.logger.Info("Not found in Cache")
	}
	return svc, err
}

// ListByFunctionUID returns every cached function service whose Function
// carries the given UID — one per cached (UID, Generation). With RFC-0025
// a UID can back several entries at once (the live function plus versioned
// projections pinning older Generations), so there is deliberately no
// "get any entry for this UID" accessor: callers that mean a specific
// version's entry must use GetByFunction with that projection's metadata,
// and callers acting on the live function's entry use GetLiveByFunctionUID.
// Entries' Atime is not refreshed — this is an administrative enumeration,
// not a request-path hit.
func (fsc *FunctionServiceCache) ListByFunctionUID(uid types.UID) []*FuncSvc {
	fsc.lock.Lock()
	defer fsc.lock.Unlock()

	index := fsc.byFunctionUG.Copy()
	fsvcs := make([]*FuncSvc, 0, 1)
	for key := range index {
		if key.UID != uid {
			continue
		}
		fsvc, err := fsc.byFunction.Get(key)
		if err != nil {
			continue
		}
		fsvcs = append(fsvcs, fsc.snapshotLocked(fsvc))
	}
	return fsvcs
}

// ListByFunctionVersion returns every cached function service whose Function
// metadata is a versioned projection of the named FunctionVersion: its
// fv1.FUNCTION_VERSION label equals versionName and its namespace (the
// function's own resource namespace, which is also the FunctionVersion CR's
// namespace) equals namespace. Used by the executor's version-GC teardown
// (CleanupFunctionVersion) — when a FunctionVersion CR is deleted, its entry
// must be evicted alongside its per-version Deployment/Service/HPA or the
// idle reaper keeps erroring on the vanished Deployment forever. Entries'
// Atime is not refreshed — administrative enumeration, not a request-path
// hit.
func (fsc *FunctionServiceCache) ListByFunctionVersion(namespace, versionName string) []*FuncSvc {
	fsc.lock.Lock()
	defer fsc.lock.Unlock()

	index := fsc.byFunctionUG.Copy()
	fsvcs := make([]*FuncSvc, 0, 1)
	for key, m := range index {
		if m.Namespace != namespace || m.Labels[fv1.FUNCTION_VERSION] != versionName {
			continue
		}
		fsvc, err := fsc.byFunction.Get(key)
		if err != nil {
			continue
		}
		fsvcs = append(fsvcs, fsc.snapshotLocked(fsvc))
	}
	return fsvcs
}

// GetLiveByFunctionUID gets the function service cached for the UID's LIVE
// function — the entry whose Function metadata carries no
// fv1.FUNCTION_VERSION label. Versioned projections sharing the UID are
// ignored: they are immutable per-version snapshots, and the update/HPA
// paths that call this must never act on one just because it was cached
// last. If live entries exist at several Generations (spec updated, then
// re-specialized), the newest Generation wins.
func (fsc *FunctionServiceCache) GetLiveByFunctionUID(uid types.UID) (*FuncSvc, error) {
	fsc.lock.Lock()
	defer fsc.lock.Unlock()

	index := fsc.byFunctionUG.Copy()
	var liveKey *crd.CacheKeyUG
	for key, m := range index {
		if key.UID != uid || m.Labels[fv1.FUNCTION_VERSION] != "" {
			continue
		}
		if liveKey == nil || key.Generation > liveKey.Generation {
			k := key
			liveKey = &k
		}
	}
	if liveKey == nil {
		return nil, ferror.MakeError(ferror.ErrorNotFound,
			fmt.Sprintf("no live function service cached for function uid %q", uid))
	}

	fsvc, err := fsc.byFunction.Get(*liveKey)
	if err != nil {
		return nil, err
	}

	fsc.byAddress[fsvc.Address].atime = time.Now()
	return fsc.snapshotLocked(fsvc), nil
}

// AdoptPoolPod restores a specialized pod without charging a request or
// consuming an in-flight specialization. A late startup pass must leave
// live request counts and taps intact if the address is already in use.
func (fsc *FunctionServiceCache) AdoptPoolPod(svc FuncSvc, retain int) {
	c := fsc.connFunctionCache
	c.lock.Lock()
	defer c.lock.Unlock()

	key := crd.CacheKeyUGFromMeta(svc.Function)
	group := c.cache[key]
	if group == nil {
		group = NewFuncSvcGroup()
		c.cache[key] = group
	}
	if group.svcs[svc.Address] != nil {
		return
	}
	group.svcRetain = max(group.svcRetain, retain)
	group.svcs[svc.Address] = &funcSvcInfo{val: &svc, cpuLimit: svc.CPULimit}
	c.indexPod(group.svcs[svc.Address])
	// Taps mutate the cached Atime. Keep the pod index snapshot independent.
	fsc.PodToFsvc.Store(svc.Name, new(svc))
}

// AddFunc publishes a specialized pod and settles the caller's reservation.
func (fsc *FunctionServiceCache) AddFunc(ctx context.Context, fsvc FuncSvc, requestsPerPod, svcsRetain int) {
	fsc.addFunc(ctx, fsvc, requestsPerPod, svcsRetain, true)
}

// AddUnreservedFunc publishes a prewarmed or OnceOnly pod. It owns the
// initial active request but cannot consume a pending specialization.
func (fsc *FunctionServiceCache) AddUnreservedFunc(ctx context.Context, fsvc FuncSvc, requestsPerPod, svcsRetain int) {
	fsc.addFunc(ctx, fsvc, requestsPerPod, svcsRetain, false)
}

func (fsc *FunctionServiceCache) addFunc(ctx context.Context, fsvc FuncSvc, requestsPerPod, svcsRetain int, reserved bool) {
	now := time.Now()
	fsvc.Ctime = now
	fsvc.Atime = now
	fsc.connFunctionCache.setSvcValue(ctx, crd.CacheKeyUGFromMeta(fsvc.Function), fsvc.Address, &fsvc, fsvc.CPULimit, requestsPerPod, svcsRetain, reserved)
}

func (fsc *FunctionServiceCache) MarkFuncDeleted(key crd.CacheKeyUG) {
	fsc.connFunctionCache.MarkFuncDeleted(key)
}

// UpdatePodCPU applies the sample to the current pod in the metrics namespace.
func (fsc *FunctionServiceCache) UpdatePodCPU(env types.UID, namespace, name string, usage resource.Quantity) {
	fsc.UpdatePodCPUAt(env, namespace, name, usage, time.Time{})
}

// UpdatePodCPUAt discards measurements taken before this service entered
// the cache or before its latest sample. PodMetrics can omit the pod UID.
func (fsc *FunctionServiceCache) UpdatePodCPUAt(env types.UID, namespace, name string, usage resource.Quantity, at time.Time) {
	c := fsc.connFunctionCache
	c.lock.Lock()
	defer c.lock.Unlock()
	info := c.byPodName[types.NamespacedName{Namespace: namespace, Name: name}]
	if info == nil || info.val.Environment == nil || info.val.Environment.UID != env {
		return
	}
	if !at.IsZero() {
		if at.Before(info.val.Ctime) || !at.After(info.cpuSampleAt) {
			return
		}
		info.cpuSampleAt = at
	}
	info.recordCPU(usage, at)
}

// RetirePoolPod removes the queued incarnation, even if the informer has
// already observed a replacement. Other pods can share its name.
func (fsc *FunctionServiceCache) RetirePoolPod(uid types.UID) {
	c := fsc.connFunctionCache
	c.lock.Lock()
	defer c.lock.Unlock()
	if info := c.byPodUID[uid]; info != nil {
		svc := info.val
		c.deleteLocked(crd.CacheKeyUGFromMeta(svc.Function), svc.Address)
		fsc.forgetPod(svc)
	}
}

// BindAdmission identifies a pool slot for a router that supports release IDs.
func (fsc *FunctionServiceCache) BindAdmission(svc *FuncSvc, pending bool) string {
	return fsc.connFunctionCache.BindAdmission(svc, pending)
}

// ConfirmAdmission transfers a pending slot to its router.
func (fsc *FunctionServiceCache) ConfirmAdmission(key crd.CacheKeyUG, address, id string, owner RouterOwner) bool {
	return fsc.connFunctionCache.ConfirmAdmission(key, address, id, owner)
}

// ReleaseAdmission returns only the matching pool slot.
func (fsc *FunctionServiceCache) ReleaseAdmission(key crd.CacheKeyUG, address, id string) {
	fsc.connFunctionCache.ReleaseAdmission(key, address, id)
}

// ReleaseLocalRequest returns the slot if the original pod still owns the address.
func (fsc *FunctionServiceCache) ReleaseLocalRequest(svc *FuncSvc) {
	fsc.connFunctionCache.ReleaseLocalRequest(svc)
}

// MarkAvailable marks the value at key [function][address] as available.
func (fsc *FunctionServiceCache) MarkAvailable(key crd.CacheKeyUG, svcHost string) {
	fsc.connFunctionCache.MarkAvailable(key, svcHost)
}

func (fsc *FunctionServiceCache) MarkSpecializationFailure(key crd.CacheKeyUG) {
	fsc.connFunctionCache.MarkSpecializationFailure(key)
}

// Add adds a function service to cache if it does not exist already.
func (fsc *FunctionServiceCache) Add(fsvc FuncSvc) (*FuncSvc, error) {
	fsc.lock.Lock()
	defer fsc.lock.Unlock()

	existing, err := fsc.byFunction.Set(crd.CacheKeyUGFromMeta(fsvc.Function), &fsvc)
	if err != nil {
		if IsNameExistError(err) {
			fsc.byAddress[existing.Address].atime = time.Now()
			return fsc.snapshotLocked(existing), nil
		}
		return nil, err
	}
	now := time.Now()
	fsvc.Ctime = now
	fsc.nextEntryID++
	fsvc.entryID = fsc.nextEntryID
	activity := fsc.byAddress[fsvc.Address]
	if activity == nil {
		activity = &addressActivity{}
		fsc.byAddress[fsvc.Address] = activity
	}
	activity.owners++
	activity.atime = now

	// Add to byFunctionUG index. Ignore NameExists errors
	// because of multiple-specialization. See issue #331.
	// Keyed (UID, Generation) like byFunction: a versioned projection's
	// entry must not clobber the live function's index entry (or vice
	// versa) — see the byFunctionUG field doc.
	fsc.byFunctionUG.Upsert(crd.CacheKeyUGFromMeta(fsvc.Function), *fsvc.Function)

	return nil, nil
}

// TouchByAddress makes a TOUCH request to given address. Addresses unknown to
// the byAddress cache fall back to the pool cache: poolmgr registers its
// specialized pods only there (AddFunc), and with the RFC-0002 warm path the
// router's batched taps are those pods' only liveness signal — without this
// fallback every tap 404s and the idle reaper ages serving pods on their
// specialization time.
func (fsc *FunctionServiceCache) TouchByAddress(address string) error {
	fsc.lock.Lock()
	activity := fsc.byAddress[address]
	if activity == nil {
		fsc.lock.Unlock()
		return fsc.connFunctionCache.TouchByAddress(address)
	}
	activity.atime = time.Now()
	fsc.lock.Unlock()
	return nil
}

// snapshotLocked copies the shared access time so a caller never reads a
// timestamp being updated by another generation or router tap.
func (fsc *FunctionServiceCache) snapshotLocked(svc *FuncSvc) *FuncSvc {
	snapshot := *svc
	snapshot.Atime = fsc.byAddress[svc.Address].atime
	return &snapshot
}

// DeleteEntry deletes a function service from cache. The byFunctionUG
// delete is scoped to this fsvc's own (UID, Generation): evicting one
// version's entry must leave sibling generations sharing the UID reachable
// through the index (GetLiveByFunctionUID/ListByFunctionUID/ListOld) — a
// bare-UID delete destroyed the survivors' only index entry, so e.g. a
// still-live minScale-0 Deployment was never idle-reaped again.
func (fsc *FunctionServiceCache) DeleteEntry(fsvc *FuncSvc) {
	fsc.lock.Lock()
	defer fsc.lock.Unlock()

	current, err := fsc.byFunction.Get(crd.CacheKeyUGFromMeta(fsvc.Function))
	if err != nil || current.Address != fsvc.Address {
		return
	}
	// A direct invalidation may supply the original value passed to Add.
	// A cache snapshot must still identify the same insertion.
	if fsvc.entryID != 0 && current.entryID != fsvc.entryID {
		return
	}
	fsc.removeDeploymentLocked(current)
}

func (fsc *FunctionServiceCache) removeDeploymentLocked(svc *FuncSvc) {
	key := crd.CacheKeyUGFromMeta(svc.Function)
	fsc.byFunction.Delete(key)
	fsc.byFunctionUG.Delete(key)
	activity := fsc.byAddress[svc.Address]
	activity.owners--
	if activity.owners == 0 {
		delete(fsc.byAddress, svc.Address)
	}
	metrics.ObserveFunctionRunningSeconds(context.Background(), svc.Function.Name, svc.Function.Namespace, activity.atime.Sub(svc.Ctime).Seconds())
}

// DeleteFunctionSvc removes only the pod that triggered cleanup.
func (fsc *FunctionServiceCache) DeleteFunctionSvc(_ context.Context, fsvc *FuncSvc) {
	fsc.connFunctionCache.deletePod(fsvc)
	fsc.forgetPod(fsvc)
}

// HasWebsocket checks the pod identity because Kubernetes can reuse names.
func (fsc *FunctionServiceCache) HasWebsocket(fsvc *FuncSvc) bool {
	if refs := fsvc.KubernetesObjects; len(refs) > 0 && refs[0].UID != "" {
		c := fsc.connFunctionCache
		c.lock.Lock()
		info := c.byPodUID[refs[0].UID]
		held := info != nil && info.websocket && samePoolPod(info.val, fsvc)
		c.lock.Unlock()
		if held {
			return true
		}
	}
	// Preserve callers that explicitly populate the legacy name index.
	value, _ := fsc.WebsocketFsvc.Load(fsvc.Name)
	current, ok := value.(*FuncSvc)
	return ok && samePoolPod(current, fsvc)
}

func (fsc *FunctionServiceCache) forgetPod(fsvc *FuncSvc) {
	// Each index can be repopulated between lookup and removal.
	for _, index := range []*sync.Map{&fsc.PodToFsvc, &fsc.WebsocketFsvc} {
		value, _ := index.Load(fsvc.Name)
		if current, ok := value.(*FuncSvc); ok && samePoolPod(current, fsvc) {
			index.CompareAndDelete(fsvc.Name, current)
		}
	}
}

// DeleteOld removes an idle deployment snapshot if it is still current.
func (fsc *FunctionServiceCache) DeleteOld(fsvc *FuncSvc, minAge time.Duration) (bool, error) {
	fsc.lock.Lock()
	defer fsc.lock.Unlock()

	current := fsc.idleDeploymentLocked(fsvc, minAge)
	if current == nil {
		return false, nil
	}
	fsc.removeDeploymentLocked(current)
	return true, nil
}

// DeleteOldPoolCache deletes aged function service entries from pool cache.
func (fsc *FunctionServiceCache) DeleteOldPoolCache(_ context.Context, fsvc *FuncSvc, minAge time.Duration) (bool, error) {
	if !fsc.connFunctionCache.deleteIdle(fsvc, minAge) {
		return false, nil
	}
	fsc.forgetPod(fsvc)

	return true, nil
}

// ListOld returns a list of aged function services in cache. The
// byFunctionUG walk enumerates every cached (UID, Generation) entry, so a
// UID with several live generations (RFC-0025 versioned projections) has
// each generation's service aged independently.
func (fsc *FunctionServiceCache) ListOld(age time.Duration) ([]*FuncSvc, error) {
	fsc.lock.Lock()
	defer fsc.lock.Unlock()

	fscs := fsc.byFunctionUG.Copy()
	funcObjects := make([]*FuncSvc, 0, len(fscs))
	for key := range fscs {
		fsvc, err := fsc.byFunction.Get(key)
		if err != nil {
			// A dangling secondary index must not hide other idle entries.
			fsc.logger.Error(err, "error while getting service")
			continue
		}
		if time.Since(fsc.byAddress[fsvc.Address].atime) > age {
			funcObjects = append(funcObjects, fsc.snapshotLocked(fsvc))
		}
	}
	return funcObjects, nil
}

// StillIdle rechecks a deployment snapshot without refreshing its access
// time. A replacement under the same function key invalidates the scan.
func (fsc *FunctionServiceCache) StillIdle(candidate *FuncSvc, threshold time.Duration) bool {
	fsc.lock.Lock()
	defer fsc.lock.Unlock()
	return fsc.idleDeploymentLocked(candidate, threshold) != nil
}

func (fsc *FunctionServiceCache) idleDeploymentLocked(candidate *FuncSvc, threshold time.Duration) *FuncSvc {
	current, err := fsc.byFunction.Get(crd.CacheKeyUGFromMeta(candidate.Function))
	if err != nil || current.entryID != candidate.entryID || current.Address != candidate.Address ||
		time.Since(fsc.byAddress[current.Address].atime) < threshold {
		return nil
	}
	return current
}

// ListOldForPool returns a list of aged function services in cache for
// pooling. retained is forwarded to PoolCache.ListAvailableValue — see its
// doc for the RFC-0025 alias-retain semantics; nil keeps the pre-RFC-0025
// behaviour.
func (fsc *FunctionServiceCache) ListOldForPool(age time.Duration, retained func(uid types.UID, gen int64) bool) ([]*FuncSvc, error) {
	fscs := fsc.connFunctionCache.ListAvailableValue(retained)
	funcObjects := make([]*FuncSvc, 0, len(fscs))
	for _, fsvc := range fscs {
		if time.Since(fsvc.Atime) > age {
			funcObjects = append(funcObjects, fsvc)
		}
	}
	return funcObjects, nil
}

// Log dumps the function service cache contents.
func (fsc *FunctionServiceCache) Log() {
	fsc.logger.Info("--- FunctionService Cache Contents")
	fsc.logger.Info("dumping function service cache")
	fsc.lock.Lock()
	funcCopy := fsc.byFunction.Copy()
	info := []string{}
	for key, fsvc := range funcCopy {
		for _, kubeObj := range fsvc.KubernetesObjects {
			info = append(info, fmt.Sprintf("%v\t%v\t%v", key, kubeObj.Kind, kubeObj.Name))
		}
	}
	fsc.lock.Unlock()
	fsc.logger.Info("function service cache", "item_count", len(funcCopy), "cache", info)
	fsc.logger.Info("--- FunctionService Cache Contents End")
}

func GetAttributesForFuncSvc(fsvc *FuncSvc) []attribute.KeyValue {
	if fsvc == nil {
		return []attribute.KeyValue{}
	}
	var attrs []attribute.KeyValue
	if fsvc.Function != nil {
		attrs = append(attrs,
			attribute.KeyValue{Key: "function-name", Value: attribute.StringValue(fsvc.Function.Name)},
			attribute.KeyValue{Key: "function-namespace", Value: attribute.StringValue(fsvc.Function.Namespace)})
	}
	if fsvc.Environment != nil {
		attrs = append(attrs,
			attribute.KeyValue{Key: "environment-name", Value: attribute.StringValue(fsvc.Environment.Name)},
			attribute.KeyValue{Key: "environment-namespace", Value: attribute.StringValue(fsvc.Environment.Namespace)})
	}
	if fsvc.Address != "" {
		attrs = append(attrs, attribute.KeyValue{Key: "address", Value: attribute.StringValue(fsvc.Address)})
	}
	return attrs
}
