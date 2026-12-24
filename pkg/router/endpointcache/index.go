// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package endpointcache holds the router's EndpointSlice-fed endpoint index
// (RFC-0002): a sharded, read-mostly map from function to its ready endpoints,
// maintained from slice informer events and read on the proxy hot path with
// only a shard RLock plus an atomic snapshot load (no allocation, no exclusive
// lock). It is the warm-path address source when the cache mode is on.
package endpointcache

import (
	"net"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/types"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

const shardCount = 64

// DefaultQuarantineTTL bounds how long a dial-failed endpoint stays
// unadmissible when NO slice event arrives to clear it. Slice events stay the
// primary (fast) lift; the TTL is the backstop for a steady cluster — without
// it, one transient dial error against a function's only endpoint while the
// executor is down (no slice events, no pod churn) pins the function to the
// executor fallback until the executor returns, which is exactly the outage
// mode the warm path exists to survive. After expiry the endpoint is re-tried;
// a genuinely dead pod just gets re-quarantined by the next dial failure.
const DefaultQuarantineTTL = 30 * time.Second

// dialTimeoutStrikeLimit is how many dial timeouts an address absorbs within
// one TTL window before it is quarantined. A dial timeout is how a
// saturated-but-alive pod presents (SYN backlog full), so a single strike must
// not remove a function's only endpoint — that turns saturation into an
// executor-fallback specialization storm. A truly dead-but-Ready pod still
// quarantines after this many failed dials; connection refusals (port closed,
// pod gone) skip strikes and quarantine immediately.
const dialTimeoutStrikeLimit = 3

// dialStrike is one address's soft-failure record; count resets when the
// window lapses.
type dialStrike struct {
	count  int
	expiry time.Time
}

type (
	// FnKey identifies a function by its CR coordinates plus, when present,
	// the RFC-0025 published version it was specialized for (the labels
	// mirrored from the function's Service onto its slices). Version is ""
	// for the unversioned (live-spec) pool -- today's only pool, until phase
	// 3 starts stamping fission.io/function-version on Function objects --
	// so two versions of one function occupy distinct FnKeys and therefore
	// distinct, independently addressable warm pools.
	FnKey struct {
		Namespace string
		Name      string
		Version   string
	}

	// Endpoint is one slice endpoint, pre-resolved to a dialable address.
	Endpoint struct {
		// Address is host:port, the same form the executor returns for poolmgr
		// (podIP:8888).
		Address string
		// URL is the pre-parsed http URL for Address, built once per slice
		// event instead of per request. Callers must treat it as immutable.
		URL *url.URL
		// PodUID keys per-endpoint accounting across index rebuilds.
		PodUID types.UID
		// Ready mirrors the slice endpoint's ready condition.
		Ready bool
		// inflight is the pod's shared in-flight counter (router-local
		// admission accounting; see Admit). Shared with the entry's counters
		// map so it survives rebuilds.
		inflight *atomic.Int64
	}

	// Index is the sharded endpoint index. Writes (slice events) rebuild one
	// function's endpoint list copy-on-write; reads are a shard RLock plus an
	// atomic pointer load.
	Index struct {
		shards   [shardCount]indexShard
		registry sync.Map // counterKey to weak.Pointer[podCounter]
		// size tracks the number of functions with at least one slice.
		size atomic.Int64
		// quarantineTTL is DefaultQuarantineTTL unless narrowed in tests.
		quarantineTTL time.Duration
	}

	indexShard struct {
		mu sync.RWMutex
		m  map[FnKey]*fnEntry
	}

	fnEntry struct {
		// mu serializes slice-event rebuilds for this function only.
		mu sync.Mutex
		// The registry outlives this entry if the final slice disappears.
		registry *sync.Map
		key      FnKey
		// slices holds each owning slice's endpoints, keyed by slice
		// namespace/name, so per-slice add/update/delete events merge without
		// a lister query.
		slices map[string][]Endpoint
		// counters holds the per-pod in-flight counters, keyed by pod UID so
		// they survive slice-event rebuilds; pruned with the endpoints.
		counters map[types.UID]*atomic.Int64
		// quarantined maps addresses the transport reported dial failures for
		// to their quarantine expiry; skipped by Admit until the next slice
		// event for this function clears them (the slice controller removes
		// dead pods promptly, independent of executor health) or the TTL
		// expires (the backstop when no slice event will come — see
		// DefaultQuarantineTTL). Copy-on-write (like eps) so Admit reads it
		// lock-free; writes happen under mu.
		quarantined atomic.Pointer[map[string]time.Time]
		// strikes counts soft dial failures (timeouts) per address, escalated
		// to a quarantine at dialTimeoutStrikeLimit. Only touched on failure
		// reports (never by Admit), so a plain mu-guarded map suffices;
		// cleared alongside quarantined on slice events.
		strikes map[string]dialStrike
		// eps is the merged endpoint list, swapped copy-on-write. Hot-path
		// readers load it without taking mu.
		eps atomic.Pointer[[]Endpoint]
		// stickyLast is the sticky teleport-detection sketch: per key-hash
		// bucket, the last owner pick as (key fingerprint << 32 | address
		// hash). O(buckets) memory instead of per-key state; lazily allocated
		// on the first sticky admit, nil for the (common) functions that
		// never see a sticky key. Counting semantics live in noteStickyPick.
		stickyLast atomic.Pointer[[stickyBuckets]atomic.Uint64]
	}
)

// NewIndex returns an empty endpoint index.
func NewIndex() *Index {
	ix := &Index{quarantineTTL: DefaultQuarantineTTL}
	for i := range ix.shards {
		ix.shards[i].m = make(map[FnKey]*fnEntry)
	}
	return ix
}

// fnv1a32 is the 32-bit FNV-1a of s; fnv1a32Add continues an in-progress
// hash (shard() feeds multiple segments through it). Plain functions over a
// string instead of hash.Hash32 via fnv.New32a, which would heap-allocate on
// every call of these per-request paths. Shared by shard() and
// noteStickyPick so a checksum-sensitive algorithm exists exactly once.
func fnv1a32(s string) uint32 { return fnv1a32Add(2166136261, s) }

func fnv1a32Add(h uint32, s string) uint32 {
	for i := 0; i < len(s); i++ {
		h = (h ^ uint32(s[i])) * 16777619
	}
	return h
}

func (ix *Index) shard(key FnKey) *indexShard {
	h := fnv1a32(key.Namespace)
	h = (h ^ uint32('/')) * 16777619 // one FNV-1a step for the separator byte
	h = fnv1a32Add(h, key.Name)
	h = (h ^ uint32('/')) * 16777619
	h = fnv1a32Add(h, key.Version)
	return &ix.shards[h%shardCount]
}

// Lookup returns the function's merged endpoint list (nil when unknown). The
// returned slice is immutable — callers must not modify it.
//
// version selects which of a function's warm pools to read (RFC-0025),
// mirroring Admit: "" is the unversioned (live-spec) pool, a non-empty
// version reads only that version's own FnKey entry -- it never falls back
// to, or merges with, another version's endpoints. Callers resolving a
// versioned backend (a Version/Alias trigger reference) pass the resolved
// fv1.FUNCTION_VERSION label; everything else passes "".
func (ix *Index) Lookup(namespace, name, version string) []Endpoint {
	key := FnKey{Namespace: namespace, Name: name, Version: version}
	s := ix.shard(key)
	s.mu.RLock()
	e, ok := s.m[key]
	s.mu.RUnlock()
	if !ok {
		return nil
	}
	eps := e.eps.Load()
	if eps == nil {
		return nil
	}
	return *eps
}

// ReadyCount returns how many ready endpoints the function has.
//
// version selects the warm pool, mirroring Lookup (see its doc comment).
func (ix *Index) ReadyCount(namespace, name, version string) int {
	n := 0
	for _, ep := range ix.Lookup(namespace, name, version) {
		if ep.Ready {
			n++
		}
	}
	return n
}

// Size returns the number of functions currently present in the index.
func (ix *Index) Size() int {
	return int(ix.size.Load())
}

// fnKeyForSlice maps a slice to its function via the labels the EndpointSlice
// controller mirrors from the function's Service. ok=false for slices that do
// not carry function labels (not Fission-managed). Version comes from the
// same mirrored fission.io/function-version label, "" when the Service (and
// so the slice) carries none -- the unversioned pool.
func fnKeyForSlice(es *discoveryv1.EndpointSlice) (FnKey, bool) {
	name := es.Labels[fv1.FUNCTION_NAME]
	namespace := es.Labels[fv1.FUNCTION_NAMESPACE]
	if name == "" || namespace == "" {
		return FnKey{}, false
	}
	version := es.Labels[fv1.FUNCTION_VERSION]
	return FnKey{Namespace: namespace, Name: name, Version: version}, true
}

// endpointsFromSlice flattens one slice into Endpoints. The port is taken from
// the slice's first defined port (the function Services expose exactly one).
func endpointsFromSlice(es *discoveryv1.EndpointSlice) []Endpoint {
	var port int32
	for i := range es.Ports {
		if es.Ports[i].Port != nil {
			port = *es.Ports[i].Port
			break
		}
	}
	if port == 0 {
		return nil
	}
	eps := make([]Endpoint, 0, len(es.Endpoints))
	for i := range es.Endpoints {
		sep := &es.Endpoints[i]
		if len(sep.Addresses) == 0 {
			continue
		}
		ready := sep.Conditions.Ready == nil || *sep.Conditions.Ready
		var podUID types.UID
		if sep.TargetRef != nil && sep.TargetRef.Kind == "Pod" {
			podUID = sep.TargetRef.UID
		}
		address := net.JoinHostPort(sep.Addresses[0], strconv.Itoa(int(port)))
		// Parse once per slice event so the per-request hot path stays
		// allocation-free; address is IP:port, so this cannot fail in
		// practice — a parse error just drops the endpoint.
		u, err := url.Parse("http://" + address)
		if err != nil {
			continue
		}
		eps = append(eps, Endpoint{
			Address: address,
			URL:     u,
			PodUID:  podUID,
			Ready:   ready,
		})
	}
	return eps
}

// ApplySlice upserts one slice's endpoints and atomically swaps the function's
// merged list. Events for one slice arrive in order, but different namespace
// informers may update the same function concurrently.
func (ix *Index) ApplySlice(es *discoveryv1.EndpointSlice) {
	key, ok := fnKeyForSlice(es)
	if !ok {
		return
	}
	sliceKey := es.Namespace + "/" + es.Name
	s := ix.shard(key)

	s.mu.Lock()
	e, exists := s.m[key]
	if !exists {
		e = &fnEntry{
			registry: &ix.registry,
			key:      key,
			slices:   make(map[string][]Endpoint),
			counters: make(map[types.UID]*atomic.Int64),
		}
		s.m[key] = e
		ix.size.Add(1)
	}
	// Lock in the same order as DeleteSlice's recheck and RemoveNamespace.
	// If the shard were unlocked first, either could unlink e before the
	// update, leaving the new slice in a detached entry.
	e.mu.Lock()
	s.mu.Unlock()

	e.slices[sliceKey] = endpointsFromSlice(es)
	// Any slice event for this function lifts quarantines (and pending
	// strikes): dead endpoints have been (or are being) removed by the slice
	// controller, so survivors are trustworthy again.
	e.quarantined.Store(nil)
	e.strikes = nil
	e.rebuildLocked()
	e.mu.Unlock()
}

// DeleteSlice removes one slice's endpoints; the function entry itself is
// dropped once its last slice is gone.
func (ix *Index) DeleteSlice(es *discoveryv1.EndpointSlice) {
	key, ok := fnKeyForSlice(es)
	if !ok {
		return
	}
	sliceKey := es.Namespace + "/" + es.Name
	s := ix.shard(key)

	s.mu.RLock()
	e, exists := s.m[key]
	s.mu.RUnlock()
	if !exists {
		return
	}

	e.mu.Lock()
	delete(e.slices, sliceKey)
	e.quarantined.Store(nil)
	e.strikes = nil
	empty := len(e.slices) == 0
	e.rebuildLocked()
	e.mu.Unlock()

	if empty {
		s.mu.Lock()
		// Re-check under the shard lock: a concurrent ApplySlice may have
		// repopulated the entry.
		if cur, ok := s.m[key]; ok && cur == e {
			cur.mu.Lock()
			if len(cur.slices) == 0 {
				delete(s.m, key)
				ix.size.Add(-1)
			}
			cur.mu.Unlock()
		}
		s.mu.Unlock()
	}
}

// RemoveNamespace drops every slice whose object namespace matches, used when a
// tenant is offboarded and its informer is stopped (nsinformers.go Sync).
// FnKey.Namespace comes from the slice's functionNamespace label and may differ
// from the namespace containing the slice, so cleanup must inspect the stored
// slice keys. Function entries are rebuilt or removed after matching slices are
// deleted.
//
// Two side effects worth noting, neither a bug:
//
//  1. A partially-removed entry (slices in multiple namespaces, only the
//     offboarded one matched) has its quarantined set and strike map cleared
//     for the surviving addresses. The old code never touched surviving
//     entries. This is consistent with the "any slice event lifts quarantines"
//     rule applied by ApplySlice/DeleteSlice, but it is a new side effect for
//     offboard.
//
//  2. The shard lock is held for the full sweep with one entry lock taken per
//     inhabited entry, so on a large index offboard briefly stalls concurrent
//     Lookup/Admit. Acceptable because offboard is rare (a tenant removal), but
//     a caller doing bulk offboard on a hot router should expect a short
//     admission pause proportional to the shard size.
func (ix *Index) RemoveNamespace(ns string) {
	for i := range ix.shards {
		s := &ix.shards[i]
		s.mu.Lock()
		for key, e := range s.m {
			e.mu.Lock()
			removed := false
			for sliceKey := range e.slices {
				sliceNamespace, _, ok := strings.Cut(sliceKey, "/")
				if ok && sliceNamespace == ns {
					delete(e.slices, sliceKey)
					removed = true
				}
			}
			if !removed {
				e.mu.Unlock()
				continue
			}
			e.quarantined.Store(nil)
			e.strikes = nil
			e.rebuildLocked()
			if len(e.slices) == 0 {
				delete(s.m, key)
				ix.size.Add(-1)
			}
			e.mu.Unlock()
		}
		s.mu.Unlock()
	}
}

type counterKey struct {
	fn  FnKey
	uid types.UID
}

// Keep the counter out of the tiny allocator so GC can reclaim it independently.
type podCounter struct {
	active atomic.Int64
	_      [8]byte
}

// Old snapshots and release closures keep the counter alive across a gap
// in slice membership. The index itself holds only a weak reference here.
func (e *fnEntry) counterFor(uid types.UID) *atomic.Int64 {
	key := counterKey{e.key, uid}
	registry := e.registry
	for {
		if old, ok := registry.Load(key); ok {
			if c := old.(weak.Pointer[podCounter]).Value(); c != nil {
				return &c.active
			}
			registry.CompareAndDelete(key, old)
		}
		c := new(podCounter)
		ref := weak.Make(c)
		if _, loaded := registry.LoadOrStore(key, ref); loaded {
			continue
		}
		runtime.AddCleanup(c, func(k counterKey) {
			registry.CompareAndDelete(k, ref)
		}, key)
		return &c.active
	}
}

// rebuildLocked re-merges the per-slice endpoint lists into the copy-on-write
// snapshot, attaching each pod's shared in-flight counter (created on first
// sight, pruned when the pod leaves every slice). Caller holds e.mu.
func (e *fnEntry) rebuildLocked() {
	n := 0
	for _, eps := range e.slices {
		n += len(eps)
	}
	merged := make([]Endpoint, 0, n)
	live := make(map[types.UID]struct{}, n)
	for _, eps := range e.slices {
		for _, ep := range eps {
			if ep.PodUID != "" {
				c, ok := e.counters[ep.PodUID]
				if !ok {
					c = e.counterFor(ep.PodUID)
					e.counters[ep.PodUID] = c
				}
				ep.inflight = c
				live[ep.PodUID] = struct{}{}
			}
			merged = append(merged, ep)
		}
	}
	for uid := range e.counters {
		if _, ok := live[uid]; !ok {
			delete(e.counters, uid)
		}
	}
	e.eps.Store(&merged)
}

// AdmitResult explains an Admit outcome, so the resolver can label its
// fallback metric and logs with the real refusal reason instead of a generic
// "saturated".
type AdmitResult string

const (
	Admitted        AdmitResult = "admitted"
	NoEntry         AdmitResult = "no_entry"
	AllBusy         AdmitResult = "all_busy"
	AllQuarantined  AdmitResult = "all_quarantined"
	NoCountedReady  AdmitResult = "no_counted_ready"
	AdmitContention AdmitResult = "cas_contention"
)

// hrwScore is the rendezvous (highest-random-weight) hash of (key, endpoint):
// a pure function, so every router replica ranks endpoints identically with
// no shared ring state (RFC-0023 S4), and removing an endpoint moves only the
// keys that ranked it first (S5).
//
// Inlined FNV-1a (offset basis 14695981039346656037, prime 1099511628211)
// over a local uint64 accumulator instead of fnv.New64a(): going through
// hash.Hash64 heap-allocates the hasher on every call, and this runs once per
// candidate endpoint per sticky-keyed Admit -- the per-request hot path.
// Byte-for-byte identical to
// fnv.New64a().Write([]byte(key)).Write([]byte{0}).Write([]byte(address)).Sum64()
// for the same inputs (see TestHrwScoreMatchesFNV64a), so existing sticky
// assignments do not shift on deploy. Mirrors the inline pattern documented
// on shard() above, the 64-bit multi-segment analog of the same fix.
func hrwScore(key, address string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	for i := 0; i < len(key); i++ {
		h = (h ^ uint64(key[i])) * prime64
	}
	// FNV-1a step for the 0x00 separator byte: h ^ 0 is always h, so only the
	// multiply survives -- still a required step, not a no-op omission.
	h *= prime64
	for i := 0; i < len(address); i++ {
		h = (h ^ uint64(address[i])) * prime64
	}
	return h
}

// stickyBuckets sizes fnEntry.stickyLast: 256 buckets is 2KiB per
// sticky-using function. The size trades coverage, not accuracy — keys
// sharing a bucket suppress each other's counting (see noteStickyPick).
const stickyBuckets = 256

// noteStickyPick records the admitted address for the sticky key's bucket and
// reports whether THIS key's pick changed (a "teleport"). The bucket stores
// (key fingerprint << 32 | address hash): a bucket last written by a
// different key (fingerprint mismatch) or never written reports false, so
// bucket contention between keys UNDERcounts instead of fabricating
// teleports from interleaved overwrites. The residual failure odds are two
// keys colliding in both bucket index AND 32-bit fingerprint — negligible
// against the churn rates this counter observes.
func noteStickyPick(e *fnEntry, stickyKey, address string) bool {
	buckets := e.stickyLast.Load()
	if buckets == nil {
		e.stickyLast.CompareAndSwap(nil, &[stickyBuckets]atomic.Uint64{})
		buckets = e.stickyLast.Load()
	}
	kh := fnv1a32(stickyKey)
	packed := uint64(kh)<<32 | uint64(fnv1a32(address))
	b := &buckets[kh%stickyBuckets]
	old := b.Load()
	if old == packed {
		// Steady state (same key, same owner): a read, not an atomic RMW, so
		// the hot path doesn't write-invalidate the shared cache line on
		// every sticky admit.
		return false
	}
	if !b.CompareAndSwap(old, packed) {
		// A concurrent admit updated the bucket first; that admit owns the
		// count — reporting true here too would double-count one move.
		return false
	}
	return old != 0 && uint32(old>>32) == kh
}

// Admit picks a ready, non-quarantined endpoint with free capacity (below
// requestsPerPod), increments its in-flight counter, and returns it with a
// release func that the caller MUST invoke when the request completes
// (response done / stream drained). A non-Admitted result names why no
// endpoint was admissible.
//
// The pick: least-outstanding by default; with a non-empty stickyKey
// (RFC-0023 sticky routing) the highest HRW-ranked ADMISSIBLE endpoint
// instead — a branch in this scan, not a strategy object, so the fused
// pick+admit atomicity and the release-closure accounting seam are
// untouched. A saturated sticky winner is simply not admissible: the key
// overflows to its next-ranked endpoint rather than queueing (stickiness is
// an optimization, never a correctness dependency — durable truth lives
// behind the state API).
//
// Enforcement is per-router-replica by design (RFC-0002): worst-case
// over-admission is (replicas-1)×requestsPerPod per pod, degrading to brief
// queueing at the pod. Functions needing exact global accounting use the
// strict-mode annotation, which bypasses this path entirely.
//
// version selects which of a function's warm pools to admit from (RFC-0025):
// "" is the unversioned (live-spec) pool, today's only pool until phase 3
// starts stamping fission.io/function-version. A non-empty version admits
// only from that version's own FnKey entry -- it never falls back to, or
// bleeds into, another version's endpoints.
func (ix *Index) Admit(namespace, name, version string, requestsPerPod int, stickyKey string) (Endpoint, func(), AdmitResult) {
	if requestsPerPod <= 0 {
		requestsPerPod = 1
	}
	key := FnKey{Namespace: namespace, Name: name, Version: version}
	s := ix.shard(key)
	s.mu.RLock()
	e, ok := s.m[key]
	s.mu.RUnlock()
	if !ok {
		return Endpoint{}, nil, NoEntry
	}
	epsp := e.eps.Load()
	if epsp == nil {
		return Endpoint{}, nil, NoEntry
	}

	quarantined := e.quarantined.Load()
	var now time.Time
	if quarantined != nil {
		now = time.Now()
	}

	// Endpoint selection with a bounded CAS retry: the snapshot is
	// immutable, only the counters move.
	result := NoEntry
	for range 4 {
		var best *Endpoint
		var bestLoad int64
		var bestScore uint64
		// ownerAddr is the sticky key's true HRW winner among ready,
		// non-quarantined endpoints INCLUDING saturated ones (an address is
		// never "", so "" doubles as the unset sentinel). The teleport
		// accounting below records a pick only when the admitted endpoint IS
		// the owner, so a busy-owner overflow (and the later snap-back) is
		// load shedding, not a counted teleport.
		var ownerAddr string
		var ownerScore uint64
		counted, quarantinedN, busy := 0, 0, 0
		for i := range *epsp {
			ep := &(*epsp)[i]
			if !ep.Ready || ep.inflight == nil {
				continue
			}
			counted++
			if quarantined != nil {
				if expiry, bad := (*quarantined)[ep.Address]; bad && now.Before(expiry) {
					quarantinedN++
					continue
				}
			}
			load := ep.inflight.Load()
			var score uint64
			if stickyKey != "" {
				score = hrwScore(stickyKey, ep.Address)
				if ownerAddr == "" || score > ownerScore {
					ownerAddr, ownerScore = ep.Address, score
				}
			}
			if load >= int64(requestsPerPod) {
				busy++
				continue
			}
			if stickyKey != "" {
				if best == nil || score > bestScore {
					best, bestLoad, bestScore = ep, load, score
				}
			} else if best == nil || load < bestLoad {
				best, bestLoad = ep, load
			}
		}
		if best == nil {
			switch {
			case counted == 0:
				return Endpoint{}, nil, NoCountedReady
			case quarantinedN == counted:
				return Endpoint{}, nil, AllQuarantined
			default:
				return Endpoint{}, nil, AllBusy
			}
		}
		if best.inflight.CompareAndSwap(bestLoad, bestLoad+1) {
			// Overflow picks (admitted != HRW owner) leave the bucket
			// untouched: neither the detour nor the return counts.
			if stickyKey != "" && best.Address == ownerAddr && noteStickyPick(e, stickyKey, best.Address) {
				RecordStickyTeleport(key.Namespace, key.Name, key.Version)
			}
			counter := best.inflight
			var once sync.Once
			release := func() { once.Do(func() { counter.Add(-1) }) }
			return *best, release, Admitted
		}
		// Lost the CAS to a concurrent admit — re-scan.
		result = AdmitContention
	}
	return Endpoint{}, nil, result
}

// Quarantine marks an address unadmissible until the next slice event for the
// function or the quarantine TTL expires, whichever comes first. The transport
// calls it on the FIRST dial failure of an index-admitted endpoint
// (re-resolving would just re-admit the same dead pod); only the legacy
// executor-resolved path climbs a retry ladder before invalidating. Each new
// (or expired-and-renewed) quarantine is counted in
// fission_router_endpointcache_quarantines_total.
//
// version selects the warm pool to quarantine within, mirroring Admit/Lookup
// (see their doc comments): resolver_fallback's Invalidate passes the
// resolved backend's fv1.FUNCTION_VERSION label, so a dial failure against a
// versioned endpoint quarantines it within its OWN pool rather than silently
// missing (finding no entry under "") or bleeding into the unversioned pool.
func (ix *Index) Quarantine(namespace, name, version, address string) {
	key := FnKey{Namespace: namespace, Name: name, Version: version}
	s := ix.shard(key)
	s.mu.RLock()
	e, ok := s.m[key]
	s.mu.RUnlock()
	if !ok {
		return
	}
	e.mu.Lock()
	stored := e.quarantineLocked(address, time.Now(), ix.quarantineTTL)
	e.mu.Unlock()
	if stored {
		RecordQuarantine()
	}
}

// quarantineLocked writes address into the copy-on-write quarantine map;
// callers hold e.mu. It reports whether a new (or expired-and-renewed)
// quarantine was stored — false means the address was already quarantined
// (idempotent: a dead-pod storm reports the same address from many in-flight
// requests, and only the first copy-and-store matters).
func (e *fnEntry) quarantineLocked(address string, now time.Time, ttl time.Duration) bool {
	// A quarantine consumes any pending strikes for the address: without this
	// a hard quarantine would leave stale strikes behind, and the first soft
	// failure after the TTL expires could escalate off old state.
	delete(e.strikes, address)
	cur := e.quarantined.Load()
	if cur != nil {
		if expiry, already := (*cur)[address]; already && now.Before(expiry) {
			return false
		}
	}
	next := make(map[string]time.Time)
	if cur != nil {
		// Copy only live entries: expired quarantines fall away here instead
		// of accumulating across the entry's lifetime.
		for a, expiry := range *cur {
			if now.Before(expiry) {
				next[a] = expiry
			}
		}
	}
	next[address] = now.Add(ttl)
	e.quarantined.Store(&next)
	return true
}

// ReportDialTimeout records a soft dial failure for an address, quarantining
// only after dialTimeoutStrikeLimit strikes land within one TTL window (see
// that constant for the saturation rationale). Strikes are cleared by slice
// events (like quarantines) and lapse with the window. The return value
// reports whether THIS call stored a new quarantine — false both below the
// limit and when a concurrent report already quarantined the address, so
// callers can log escalations without storm-duplicated noise.
//
// version selects the warm pool, mirroring Quarantine (see its doc comment):
// a dial timeout reported against a versioned endpoint strikes within its
// OWN pool's entry rather than silently recording nothing.
func (ix *Index) ReportDialTimeout(namespace, name, version, address string) bool {
	key := FnKey{Namespace: namespace, Name: name, Version: version}
	s := ix.shard(key)
	s.mu.RLock()
	e, ok := s.m[key]
	s.mu.RUnlock()
	if !ok {
		return false
	}
	now := time.Now()
	e.mu.Lock()
	// Timeouts reported while the address is already quarantined don't count:
	// in-flight requests keep failing after the first quarantine stores, and
	// their strikes would outlive the quarantine window and re-quarantine the
	// endpoint faster than dialTimeoutStrikeLimit once it's admissible again.
	if cur := e.quarantined.Load(); cur != nil {
		if expiry, already := (*cur)[address]; already && now.Before(expiry) {
			e.mu.Unlock()
			return false
		}
	}
	if e.strikes == nil {
		e.strikes = make(map[string]dialStrike)
	}
	rec := e.strikes[address]
	if now.After(rec.expiry) {
		rec.count = 0
	}
	rec.count++
	if rec.count == 1 {
		// The window is anchored at the FIRST strike (fixed, not sliding):
		// refreshing the expiry per strike would let sporadic timeouts —
		// one every ~TTL, never dialTimeoutStrikeLimit within any single
		// window — accumulate forever and quarantine a healthy pod.
		rec.expiry = now.Add(ix.quarantineTTL)
	}
	if rec.count >= dialTimeoutStrikeLimit {
		stored := e.quarantineLocked(address, now, ix.quarantineTTL)
		e.mu.Unlock()
		if stored {
			RecordQuarantine()
		}
		return stored
	}
	e.strikes[address] = rec
	e.mu.Unlock()
	RecordDialTimeoutStrike()
	return false
}
