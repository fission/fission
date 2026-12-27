// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"bufio"
	"container/list"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"

	"github.com/go-logr/logr"

	"github.com/fission/fission/pkg/crd"
	ferror "github.com/fission/fission/pkg/error"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

// CPUPollInterval is the normal metrics collection period. Three missed
// periods restore the same admission behavior as an absent metrics API.
const CPUPollInterval = 30 * time.Second

type (
	funcSvcInfo struct {
		websocket       bool
		websocketAt     time.Time
		val             *FuncSvc
		admissions      map[string]poolAdmission // nil timer means confirmed, absent means released
		activeRequests  int                      // number of requests served by function pod
		cpuSampleAt     time.Time
		cpuExpiresAt    time.Time
		currentCPUUsage resource.Quantity // current cpu usage of the specialized function pod
		cpuLimit        resource.Quantity // zero means no configured CPU threshold
	}

	funcSvcGroup struct {
		svcWaiting int
		svcRetain  int
		svcs       map[string]*funcSvcInfo
		queue      *Queue
		deleted    bool
	}

	// PoolCache implements a simple cache implementation having values mapped by two keys [function][address].
	// As of now PoolCache is only used by poolmanager executor.
	//
	// All operations are serialized by lock: it replaces an earlier
	// single-goroutine "actor" (an unbuffered requestChannel drained by one
	// service() loop), so the mutual exclusion is identical — every method runs
	// to completion before another can start — without the per-cache goroutine
	// or the channel round-trip on the tap/specialization hot path.
	PoolCache struct {
		byPodName map[types.NamespacedName]*funcSvcInfo
		byPodUID  map[types.UID]*funcSvcInfo
		lock      sync.Mutex
		cache     map[crd.CacheKeyUG]*funcSvcGroup
		logger    logr.Logger
	}

	svcWait struct {
		svcChannel chan *FuncSvc
		position   *list.Element
		ctx        context.Context
	}
)

// NewPoolCache create a Cache object
func NewPoolCache(logger logr.Logger) *PoolCache {
	return &PoolCache{
		byPodName: make(map[types.NamespacedName]*funcSvcInfo),
		byPodUID:  make(map[types.UID]*funcSvcInfo),
		cache:     make(map[crd.CacheKeyUG]*funcSvcGroup),
		logger:    logger,
	}
}

func NewFuncSvcGroup() *funcSvcGroup {
	return &funcSvcGroup{
		svcs:  make(map[string]*funcSvcInfo),
		queue: NewQueue(),
	}
}

// MarkFuncDeleted marks EVERY cache group belonging to the function's UID as
// deleted, whatever Generation each group is keyed at. Multiple live
// (UID, Generation) groups per function are the steady state under RFC-0025
// (the latest generation plus alias-retained older generations, see
// ListAvailableValue), so stopping at the first UID match would leave the
// other groups unmarked on Function delete — their pods stay reaper-exempt
// (ListAvailableValue keeps honouring the unmarked group's svcRetain floor)
// until an executor restart.
func (c *PoolCache) MarkFuncDeleted(function crd.CacheKeyUG) {
	c.lock.Lock()
	defer c.lock.Unlock()

	for key, group := range c.cache {
		if key.UID == function.UID {
			group.deleted = true
			c.pruneDeletedLocked(key, group)
		}
	}
}

// Keep the source timestamp for ordering even after expiry. A repeated
// metrics response must not extend the lifetime of an old busy reading.
func (svc *funcSvcInfo) recordCPU(usage resource.Quantity, at time.Time) {
	now := time.Now()
	if at.IsZero() || at.After(now) {
		at = now
	}
	svc.cpuExpiresAt = at.Add(3 * CPUPollInterval)
	svc.currentCPUUsage = usage
}

func (svc *funcSvcInfo) cpuAvailable() bool {
	return svc.cpuLimit.IsZero() || svc.currentCPUUsage.Cmp(svc.cpuLimit) <= 0 || !time.Now().Before(svc.cpuExpiresAt)
}

// getSvcValue runs the cache-side of GetSvcValue under the lock. When the
// request is parked for capacity it returns a non-nil svcWait; the caller waits
// on its channel *after* the lock is released (the matching setValue send must
// be able to acquire the lock).
func (c *PoolCache) getSvcValue(ctx context.Context, function crd.CacheKeyUG, requestsPerPod int, concurrency int) (*FuncSvc, *svcWait, error) {
	c.lock.Lock()
	defer c.lock.Unlock()

	funcSvcGroup, ok := c.cache[function]
	if !ok {
		// first request for this function, create a new group
		c.cache[function] = NewFuncSvcGroup()
		c.cache[function].svcWaiting++
		return nil, nil, ferror.MakeError(ferror.ErrorNotFound,
			fmt.Sprintf("function Name '%s' not found", function))
	}
	// check if any specialized pod is available
	for addr, info := range funcSvcGroup.svcs {
		if info.activeRequests < requestsPerPod && info.cpuAvailable() {
			// mark active
			info.activeRequests++
			if c.logger.V(1).Enabled() {
				otelUtils.LoggerWithTraceID(ctx, c.logger).V(1).Info("Increase active requests with getValue", "function", function.String(), "address", addr, "activeRequests", info.activeRequests)
			}
			svc := info.val
			svc.Atime = time.Now()
			return new(*svc), nil, nil
		}
	}
	queued := funcSvcGroup.queue.Len()
	pending := funcSvcGroup.svcWaiting - queued
	concurrencyUsed := len(funcSvcGroup.svcs) + pending
	// if concurrency is available then be aggressive and use it as we are not sure if specialization will complete for other requests
	if concurrency > 0 && concurrencyUsed < concurrency {
		funcSvcGroup.svcWaiting++
		return nil, nil, ferror.MakeError(ferror.ErrorNotFound, fmt.Sprintf("function '%s' not found", function))
	}
	// Only SetSvcValue can deliver to a waiter. Each pending pod
	// reserves its first slot for the caller that started it. Spare
	// slots on CPU-limited pods cannot satisfy this queue.
	if pending*(requestsPerPod-1) > queued {
		funcSvcGroup.svcWaiting++
		svcWait := &svcWait{
			svcChannel: make(chan *FuncSvc),
			ctx:        ctx,
		}
		funcSvcGroup.queue.Push(svcWait)
		return nil, svcWait, nil
	}

	// concurrency should not be set to zero and
	// sum of specialization in progress and specialized pods should be less then req.concurrency
	if concurrency > 0 && concurrencyUsed >= concurrency {
		return nil, nil, ferror.MakeError(ferror.ErrorTooManyRequests, fmt.Sprintf("function '%s' concurrency '%d' limit reached.", function, concurrency))
	}
	funcSvcGroup.svcWaiting++
	return nil, nil, ferror.MakeError(ferror.ErrorNotFound, fmt.Sprintf("function '%s' all functions are busy", function))
}

// GetSvcValue returns a function service with status in Active else return error
func (c *PoolCache) GetSvcValue(ctx context.Context, function crd.CacheKeyUG, requestsPerPod int, concurrency int) (*FuncSvc, error) {
	for {
		value, waiter, err := c.getSvcValue(ctx, function, requestsPerPod, concurrency)
		if waiter == nil {
			return value, err
		}
		select {
		case <-ctx.Done():
			// The setter may already have popped this waiter. Only the
			// operation that removes it owns the waiting count.
			c.lock.Lock()
			if grp := c.cache[function]; grp != nil && grp.queue.remove(waiter.position) {
				grp.svcWaiting--
			}
			c.lock.Unlock()
			return nil, ctx.Err()
		case svc, ok := <-waiter.svcChannel:
			if ok {
				return svc, nil
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			// The final specialization ended without a slot for us.
			// Re-enter admission so a retry still respects concurrency.
		}
	}
}

// wakeStranded runs with the pool lock held. When the last specialization
// finishes, no sender remains for any callers left in the queue. Closing
// their channels lets them compete for a new reservation without holding
// the lock or granting extra capacity.
func (grp *funcSvcGroup) wakeStranded() {
	if grp.svcWaiting != grp.queue.Len() {
		return
	}
	for grp.svcWaiting > 0 {
		waiter := grp.queue.Pop()
		grp.svcWaiting--
		close(waiter.svcChannel)
	}
}

// ReserveCapacity atomically checks the function's concurrency cap against
// its specialized pod count plus in-flight specializations and reserves one
// in-flight specialization slot, or returns a TooManyRequests ferror at the
// cap (RFC-0002 ensureCapacity). The reservation must be released exactly
// once: by setValue on a successful specialization, or
// MarkSpecializationFailure on a failed one.
//
// The check-and-reserve runs under the lock exactly like the GetSvcValue arm,
// so concurrent capacity requests cannot race past the function's concurrency
// cap. The svcWaiting reservation is symmetric with GetSvcValue's: a
// successful specialization decrements it in SetSvcValue, a failed one in
// MarkSpecializationFailure.
// maxPending additionally bounds specializations in flight at once,
// independently of the concurrency cap (a total-pods budget); 0 disables.
// Exceeding either bound returns ErrorTooManyRequests, which the router
// relays to the client as a fast 429. Sizing rationale lives on
// poolmgr.defaultMaxPendingSpecializations.
func (c *PoolCache) ReserveCapacity(function crd.CacheKeyUG, concurrency, maxPending int) error {
	c.lock.Lock()
	defer c.lock.Unlock()

	grp, ok := c.cache[function]
	if !ok {
		grp = NewFuncSvcGroup()
		c.cache[function] = grp
	}
	pending := grp.svcWaiting - grp.queue.Len()
	concurrencyUsed := len(grp.svcs) + pending
	if concurrency > 0 && concurrencyUsed >= concurrency {
		return ferror.MakeError(ferror.ErrorTooManyRequests, fmt.Sprintf("function '%s' concurrency '%d' limit reached.", function, concurrency))
	}
	if maxPending > 0 && pending >= maxPending {
		return ferror.MakeError(ferror.ErrorTooManyRequests, fmt.Sprintf("function '%s' already has %d specializations in flight (cap %d).", function, pending, maxPending))
	}
	grp.svcWaiting++
	return nil
}

// TouchByAddress refreshes the Atime of pool-cache entries serving the given
// address (the router's batched tap path for poolmgr; RFC-0002). The router's
// batched taps are poolmgr's only liveness signal once the warm path stops
// calling the executor per request, and the idle reaper ages on exactly this
// Atime (ListAvailableValue).
func (c *PoolCache) TouchByAddress(address string) error {
	c.lock.Lock()
	defer c.lock.Unlock()

	found := false
	for _, grp := range c.cache {
		if info, ok := grp.svcs[address]; ok {
			info.val.Atime = time.Now()
			found = true
		}
	}
	if !found {
		return ferror.MakeError(ferror.ErrorNotFound,
			fmt.Sprintf("address %s not found in pool cache", address))
	}
	return nil
}

// ListAvailableValue returns a list of the available function services stored
// in the Cache. retained exempts a non-latest generation from the "drain
// everything but the latest generation" rule below when it reports true for
// that (UID, Generation) — the RFC-0025 "warm rollback" correction: a
// generation a live FunctionAlias still points at must not be treated as
// unconditionally disposable just because a newer generation exists. deleted
// groups are unaffected by retained — a function whose CR was removed always
// drains, alias-referenced or not. Pass nil to keep the pre-RFC-0025 behaviour
// (every non-latest generation forced to svcRetain=0).
//
// Retention is asymmetric between the latest and a retained-non-latest
// generation, and deliberately so. The latest generation's svcRetain is left
// exactly as configured (RetainPods, possibly 0): it sits on the router's
// live traffic path, so it self-warms — losing every pod costs one cold
// start, then real requests refill it. A retained-but-non-latest generation
// has NO organic traffic (the alias moved away from it), so its configured
// svcRetain is never re-achieved once drained to 0 — a zero floor there is
// not "less warm," it is a guaranteed cold start on the very next rollback,
// defeating the RFC's headline promise for every function left at the CLI's
// RetainPods=0 default. Flooring a retained-non-latest generation's
// svcRetain at 1 keeps exactly one pod alive as insurance against that,
// without overriding an explicit RetainPods > 1 the operator configured.
func (c *PoolCache) ListAvailableValue(retained func(uid types.UID, gen int64) bool) []*FuncSvc {
	c.lock.Lock()
	defer c.lock.Unlock()

	vals := make([]*FuncSvc, 0)
	latestFuncGen := make(map[types.UID]int64, len(c.cache))

	// find the latest generation of each function
	for key := range c.cache {
		if currentFuncGen, ok := latestFuncGen[key.UID]; ok {
			if key.Generation > currentFuncGen {
				latestFuncGen[key.UID] = key.Generation
			}
		} else {
			latestFuncGen[key.UID] = key.Generation
		}
	}

	for key1, values := range c.cache {
		svcRetain := values.svcRetain
		// If the function is not latest generation, we don't need to retain any
		// pods for it UNLESS a live FunctionAlias still references this exact
		// generation (retained). deleted always forces a drain regardless — an
		// alias pointing at a generation whose Function CR was removed has
		// nothing left to serve.
		isLatest := latestFuncGen[key1.UID] == key1.Generation
		switch {
		case values.deleted:
			svcRetain = 0
		case !isLatest:
			// retained() is only meaningful (and only called) for a
			// non-latest generation — a latest-generation entry is never
			// drained here regardless of alias retention, so evaluating
			// retained() for it would be discarded work on every reap tick.
			if retained != nil && retained(key1.UID, key1.Generation) {
				if svcRetain < 1 {
					// See the asymmetry note above: floor at one warm pod,
					// never lower a larger explicitly-configured RetainPods.
					svcRetain = 1
				}
			} else {
				svcRetain = 0
			}
		}
		svcCleanQuota := len(values.svcs) - svcRetain
		if svcCleanQuota <= 0 {
			continue
		}
		for key2, value := range values.svcs {
			debugLevel := c.logger.V(1).Enabled()
			if debugLevel {
				otelUtils.LoggerWithTraceID(context.Background(), c.logger).V(1).Info("Reading active requests", "function", key1.String(), "address", key2, "activeRequests", value.activeRequests)
			}
			if value.activeRequests == 0 && svcCleanQuota > 0 {
				if debugLevel {
					otelUtils.LoggerWithTraceID(context.Background(), c.logger).V(1).Info("Function service with no active requests", "function", key1.String(), "address", key2, "activeRequests", value.activeRequests)
				}
				// A tap can refresh the cached service as soon as we unlock.
				vals = append(vals, new(*value.val))
				svcCleanQuota--
			}
		}
	}
	return vals
}

// SetSvcValue marks the value at key [function][address] as active(begin used)
func (c *PoolCache) SetSvcValue(ctx context.Context, function crd.CacheKeyUG, address string, value *FuncSvc, cpuLimit resource.Quantity, requestsPerPod, svcsRetain int) {
	c.setSvcValue(ctx, function, address, value, cpuLimit, requestsPerPod, svcsRetain, true)
}

func (c *PoolCache) setSvcValue(ctx context.Context, function crd.CacheKeyUG, address string, value *FuncSvc, cpuLimit resource.Quantity, requestsPerPod, svcsRetain int, reserved bool) {
	c.lock.Lock()
	defer c.lock.Unlock()

	if _, ok := c.cache[function]; !ok {
		c.cache[function] = NewFuncSvcGroup()
	}
	// A reassigned address must not inherit requests or CPU measurements.
	if existing := c.cache[function].svcs[address]; existing == nil || !samePoolPod(existing.val, value) {
		c.unindexPod(existing)
		c.cache[function].svcs[address] = &funcSvcInfo{val: value}
		c.indexPod(c.cache[function].svcs[address])
	}
	c.cache[function].svcRetain = svcsRetain
	c.cache[function].svcs[address].val = value
	c.cache[function].svcs[address].activeRequests++
	grp := c.cache[function]
	if reserved && grp.svcWaiting > grp.queue.Len() {
		grp.svcWaiting--
		info := grp.svcs[address]
		for info.activeRequests < requestsPerPod {
			waiter := grp.queue.Pop()
			if waiter == nil {
				break
			}
			grp.svcWaiting--
			if waiter.ctx.Err() != nil {
				continue
			}
			// The receiver can exit at any point after enqueue. Pair the
			// unbuffered send with cancellation so it cannot strand the
			// pool mutex. Only a completed rendezvous consumes a slot.
			select {
			case waiter.svcChannel <- new(*value):
				info.activeRequests++
			case <-waiter.ctx.Done():
			}
		}
		grp.wakeStranded()
	}
	if c.logger.V(1).Enabled() {
		otelUtils.LoggerWithTraceID(ctx, c.logger).V(1).Info("SetSvcValue",
			"function", function.String(),
			"address", address,
			"uid", function.UID,
			"generation", function.Generation,
			"activeRequests", c.cache[function].svcs[address].activeRequests)
	}
	c.cache[function].svcs[address].cpuLimit = cpuLimit
}

// SetCPUUtilization updates/sets the CPU utilization limit for the pod
func (c *PoolCache) SetCPUUtilization(function crd.CacheKeyUG, address string, cpuUsage resource.Quantity) {
	c.lock.Lock()
	defer c.lock.Unlock()

	if group := c.cache[function]; group != nil {
		if svc := group.svcs[address]; svc != nil {
			svc.recordCPU(cpuUsage, time.Time{})
		}
	}
}

// MarkAvailable marks the value at key [function][address] as available
func (c *PoolCache) MarkAvailable(function crd.CacheKeyUG, address string) {
	c.markAvailable(function, address, nil, "")
}

// ReleaseLocalRequest returns an executor-owned request slot. A delayed
// write failure must not decrement a replacement pod at the same address.
func (c *PoolCache) ReleaseLocalRequest(svc *FuncSvc) {
	c.markAvailable(crd.CacheKeyUGFromMeta(svc.Function), svc.Address, svc, "")
}

// BindAdmission attaches a fresh ID to one already charged request.
// The ID lives only until release or pod eviction. A replacement at the
// same address cannot inherit the original pod's outstanding IDs.
func (c *PoolCache) BindAdmission(svc *FuncSvc, pending bool) string {
	id := rand.Text()
	c.lock.Lock()
	defer c.lock.Unlock()
	key := crd.CacheKeyUGFromMeta(svc.Function)
	group := c.cache[key]
	if group == nil {
		return ""
	}
	info := group.svcs[svc.Address]
	if info == nil || !samePoolPod(info.val, svc) || info.activeRequests <= len(info.admissions) {
		return ""
	}
	if info.admissions == nil {
		info.admissions = make(map[string]poolAdmission)
	}
	var timer *time.Timer
	if pending {
		address := svc.Address
		timer = time.AfterFunc(30*time.Second, func() {
			c.lock.Lock()
			defer c.lock.Unlock()
			// Stop may race with a callback already waiting for this lock.
			// A confirmed ID must survive even if that callback runs.
			if info.admissions[id].timer != nil {
				c.markAvailableLocked(key, address, nil, id)
			}
		})
	}
	info.admissions[id] = poolAdmission{timer: timer}
	return id
}

// ConfirmAdmission transfers a pending slot to the router. A retry
// after a lost reply is safe. An expired ID cannot be resurrected.
func (c *PoolCache) ConfirmAdmission(key crd.CacheKeyUG, address, id string, owner RouterOwner) bool {
	c.lock.Lock()
	defer c.lock.Unlock()
	group := c.cache[key]
	if group == nil || group.svcs[address] == nil {
		return false
	}
	ids := group.svcs[address].admissions
	slot, ok := ids[id]
	if !ok {
		return false
	}
	if slot.timer == nil {
		return slot.owner == owner
	}
	slot.timer.Stop()
	ids[id] = poolAdmission{owner: owner}
	return true
}

// ReleaseAdmission consumes an ID at most once, including across RPC retries.
func (c *PoolCache) ReleaseAdmission(key crd.CacheKeyUG, address, id string) {
	if id != "" {
		c.markAvailable(key, address, nil, id)
	}
}

func (c *PoolCache) markAvailable(function crd.CacheKeyUG, address string, expected *FuncSvc, id string) {
	c.lock.Lock()
	defer c.lock.Unlock()

	c.markAvailableLocked(function, address, expected, id)
}

func (c *PoolCache) markAvailableLocked(function crd.CacheKeyUG, address string, expected *FuncSvc, id string) {
	funcSvcGroup, ok := c.cache[function]
	if !ok {
		return
	}
	svcInfo, ok := funcSvcGroup.svcs[address]
	if !ok || (expected != nil && !samePoolPod(svcInfo.val, expected)) {
		return
	}
	if id != "" {
		if slot, ok := svcInfo.admissions[id]; !ok {
			return
		} else if slot.timer != nil {
			slot.timer.Stop()
		}
		delete(svcInfo.admissions, id)
	} else if len(svcInfo.admissions) > 0 && svcInfo.activeRequests <= len(svcInfo.admissions) {
		// Local cleanup and legacy callers can only return unidentified slots.
		return
	}
	if svcInfo.activeRequests > 0 {
		svcInfo.activeRequests--
		if c.logger.V(1).Enabled() {
			otelUtils.LoggerWithTraceID(context.Background(), c.logger).V(1).Info("MarkAvailable: decreased active requests",
				"function", function.String(),
				"address", address,
				"activeRequests", svcInfo.activeRequests)
		}
	} else {
		otelUtils.LoggerWithTraceID(context.Background(), c.logger).Error(nil, "MarkAvailable: invalid request to decrease active requests (already 0)",
			"function", function.String(), "address", address)
	}
}

// DeleteValue deletes the value at key composed of [function][address]
func (c *PoolCache) DeleteValue(ctx context.Context, function crd.CacheKeyUG, address string) error {
	c.lock.Lock()
	defer c.lock.Unlock()

	c.deleteLocked(function, address)
	return nil
}

// Poolmgr records the pod as the first Kubernetes object. Older entries
// without an object reference can only be compared by name. Ctime differs
// between the pod index and the copy stored by addFunc.
func samePoolPod(a, b *FuncSvc) bool {
	if a.Name != b.Name {
		return false
	}
	if len(a.KubernetesObjects) == 0 || len(b.KubernetesObjects) == 0 {
		return len(a.KubernetesObjects) == len(b.KubernetesObjects)
	}
	return a.KubernetesObjects[0].UID == b.KubernetesObjects[0].UID
}

// The pool lock protects both indexes. Metrics identify pods by namespace
// and name. Cleanup and WebSocket events identify one incarnation by UID.
func (c *PoolCache) indexPod(info *funcSvcInfo) {
	if len(info.val.KubernetesObjects) == 0 {
		return
	}
	ref := info.val.KubernetesObjects[0]
	if ref.UID != "" {
		c.byPodUID[ref.UID] = info
	}
	if ref.Namespace != "" && info.val.Name != "" {
		c.byPodName[types.NamespacedName{Namespace: ref.Namespace, Name: info.val.Name}] = info
	}
}

func (c *PoolCache) unindexPod(info *funcSvcInfo) {
	if info != nil {
		for _, slot := range info.admissions {
			if slot.timer != nil {
				slot.timer.Stop()
			}
		}
		info.admissions = nil
	}
	if info == nil || info.val == nil || len(info.val.KubernetesObjects) == 0 {
		return
	}
	ref := info.val.KubernetesObjects[0]
	if c.byPodUID[ref.UID] == info {
		delete(c.byPodUID, ref.UID)
	}
	key := types.NamespacedName{Namespace: ref.Namespace, Name: info.val.Name}
	if c.byPodName[key] == info {
		delete(c.byPodName, key)
	}
}

func (c *PoolCache) deletePod(candidate *FuncSvc) {
	c.lock.Lock()
	defer c.lock.Unlock()

	key := crd.CacheKeyUGFromMeta(candidate.Function)
	if group := c.cache[key]; group != nil {
		if info := group.svcs[candidate.Address]; info != nil && samePoolPod(info.val, candidate) {
			c.deleteLocked(key, candidate.Address)
		}
	}
}

// deleteIdle validates a scan candidate under the same lock as admission,
// taps and deletion. A long request can outlive the idle threshold, and a
// new pod can reuse the same address between the scan and this call.
func (c *PoolCache) deleteIdle(candidate *FuncSvc, minAge time.Duration) bool {
	c.lock.Lock()
	defer c.lock.Unlock()

	key := crd.CacheKeyUGFromMeta(candidate.Function)
	group := c.cache[key]
	if group == nil {
		return false
	}
	info := group.svcs[candidate.Address]
	if info == nil || info.activeRequests != 0 || info.websocket {
		return false
	}
	current := info.val
	if !samePoolPod(current, candidate) || !current.Ctime.Equal(candidate.Ctime) || time.Since(current.Atime) < minAge {
		return false
	}
	c.deleteLocked(key, candidate.Address)
	return true
}

func (c *PoolCache) deleteLocked(function crd.CacheKeyUG, address string) {
	if group := c.cache[function]; group != nil {
		c.unindexPod(group.svcs[address])
		delete(group.svcs, address)
		c.pruneDeletedLocked(function, group)
	}
}

// The last pod can disappear while a specialization still owns the
// group's queue. Keep the queue and deletion flag until it finishes.
func (c *PoolCache) pruneDeletedLocked(function crd.CacheKeyUG, group *funcSvcGroup) {
	if group.deleted && len(group.svcs) == 0 && group.svcWaiting == 0 {
		delete(c.cache, function)
	}
}

// MarkSpecializationFailure reduces the svcWaiting count
func (c *PoolCache) MarkSpecializationFailure(function crd.CacheKeyUG) {
	c.lock.Lock()
	defer c.lock.Unlock()

	// Guarded lookup: the ensureCapacity path can fail before the function ever
	// had a GetSvcValue (which is what historically created the group) — an
	// unguarded index here nil-panics and takes the whole executor down.
	if grp, ok := c.cache[function]; ok {
		if grp.svcWaiting > grp.queue.Len() {
			grp.svcWaiting--
			grp.wakeStranded()
			c.pruneDeletedLocked(function, grp)
		}
	}
}

func (c *PoolCache) LogFnSvcGroup(ctx context.Context, file io.Writer) error {
	c.lock.Lock()
	defer c.lock.Unlock()

	datawriter := bufio.NewWriter(file)

	writefnSvcGrp := func(svcGrp *funcSvcGroup) error {
		_, err := fmt.Fprintf(datawriter, "svc_waiting:%d\tqueue_len:%d", svcGrp.svcWaiting, svcGrp.queue.Len())
		if err != nil {
			return err
		}

		if len(svcGrp.svcs) == 0 {
			_, err := datawriter.WriteString("\n")
			if err != nil {
				return err
			}
		}

		for addr, fnSvc := range svcGrp.svcs {
			_, err := fmt.Fprintf(datawriter, "\tfunction_name:%s\tfn_svc_address:%s\tactive_req:%d\tcurrent_cpu_usage:%v\tcpu_limit:%v\n",
				fnSvc.val.Function.Name, addr, fnSvc.activeRequests, fnSvc.currentCPUUsage, fnSvc.cpuLimit)
			if err != nil {
				return err
			}
		}
		return nil
	}

	var err error
	for _, fnSvcGrp := range c.cache {
		if e := writefnSvcGrp(fnSvcGrp); e != nil {
			err = e
			break
		}
	}
	if e := datawriter.Flush(); e != nil {
		err = errors.Join(err, e)
	}
	return err
}
