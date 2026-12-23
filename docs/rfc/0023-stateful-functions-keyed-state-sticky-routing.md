# RFC-0023: Stateful functions — keyed state API and sticky routing

- Status: Implemented ([#3593](https://github.com/fission/fission/pull/3593), merged 2026-07-22; sticky-path allocation follow-up [#3619](https://github.com/fission/fission/pull/3619) — platform phases 1/2/3-sticky in one PR: `StateConfig` CRD + scoped `statesvc` head + atomic quota via driver-native `CountedKV` + fetcher token injection + `fn state` CLI + HRW sticky routing in `Admit`. Deviations and deferrals: the S3 fix landed as the RFC's "value write conditioned on a counted transaction" option, NOT the counter-key CAS — a counter needs a TTL-drift heal whose live recount races in-flight reservations (caught by the mixed-churn race test); the token is derived by the FETCHER (which already holds the master secret) and written to `/userfunc/.fission-state-token` as `{namespace, keyspace, token}` JSON — no env-image contract change needed, improving on the runtime-writes-it sketch; admin scope claims ride the signed query string, not headers (replay-retarget hardening); sticky sources are header/queryparam (PathParam deferred); container-executor functions are rejected by validation (no fetcher to deliver a token), as are functions on an `allowedFunctionsPerContainer: infinite` environment (one shared mount serves many functions, so a single per-pod token file cannot isolate them — the webhook fetches the environment to enforce this). Deferred: env-repo SDK helpers, RFC-0018 local-loop wiring, RFC-0020 bench scenario, `MaxNamespaceBytes` namespace budget, per-function `Backend` driver selection (field validated, semantics later), keyspace `List` remains exposed but mandatorily paginated. **Dynamic/cluster multi-namespace tenancy is not yet supported**: the scoped token is derived from the master internal-auth secret, which by design never reaches function pods in tenant namespaces (they hold per-namespace derived keys) — full support needs the tenant controller to provision a per-namespace state key and statesvc to verify per-namespace, mirroring the fetcher/storage key channels. statesvc's cluster RBAC is already wired for dynamic/cluster mode; only the token derivation remains. Static tenancy — the default — is fully supported.)
- Previous: Proposed (revised 2026-07-19, pre-implementation: design review against the shipped `pkg/statestore`, `pkg/router/endpointcache`, and `pkg/auth/hmac` code — statesvc/statestoresvc reconciliation, the KV CAS surface, the HRW admission seam, the injection target container, and a TLA+-checked quota-race spec)
- Tracking issue: [#3569](https://github.com/fission/fission/issues/3569) (epic [#3566](https://github.com/fission/fission/issues/3566))
- Supersedes: —
- Targets: Fission v1.N+1 (phase 1) / v1.N+2 (sticky routing)
- Requires: RFC-0021 statestore (`KVStore` capability), implemented ([#3574](https://github.com/fission/fission/pull/3574)) — the `scopedCaps`/`scopedKV` wrapper (`NewScoped`), the `statestoresvc` HTTP head (`--statestorePort`), and the `hmac.ServiceStatestore` derivation channel all already exist and are reused here (see Design). Sticky routing additionally leans on the RFC-0002 EndpointSlice index (shipped, default-on).

## Summary

Give functions durable, scoped state without embedding database clients: `FunctionSpec.State` opts a function into a keyed KV API served by a new lightweight `statesvc` head and backed by `statestore.KVStore`, with per-function scoped tokens injected at specialization time.
A second phase adds **sticky routing**: the router consistent-hashes a declared request key onto the function's ready pods, so all requests for one key land on one pod — making in-memory caches coherent and enabling single-writer patterns (sessions, counters, carts, per-entity aggregation, agent memory).
This is Cloudflare Durable Objects / Dapr state territory: a differentiator, not Lambda parity (Lambda still has nothing here).

## Motivation

"FaaS is stateless" is the reason whole workload classes leave the platform: anything needing a session, a per-user counter, a shopping cart, a rate limit, or agent conversation memory must bring its own Redis, hand-wire credentials into every environment image, and re-implement scoping/quota per team.
The platform can do this once: it already injects per-pod configuration at specialization time (fetcher specialize payload), already derives scoped service keys via HKDF (`pkg/auth/hmac`, tenant-controller per-namespace keys), and — after RFC-0021 — owns a KV substrate with tenancy scoping built in.
Function code shrinks to `state.get/set/cas` against a local-cluster HTTP API, portable across environments and across state backends.

## Goals

- A minimal state HTTP API (get/set/delete/cas/list) scoped per function, with TTL, size quota, and namespace isolation enforced platform-side.
- Zero credentials in user code: capability arrives as an injected URL + scoped bearer token.
- Environment SDK helpers (node/python first) that are ~20 lines over plain HTTP, so any environment works without an SDK.
- Phase 3: opt-in sticky routing by request key over the existing ready-pod index, coherent in-memory caching above durable state.
- Works in the RFC-0018 local dev loop via the memory driver.

## Non-goals

- Cross-function shared state in v1 (a keyspace belongs to one function; sharing is a later explicit grant, not a default).
- Transactions across keys, queries/secondary indexes, or large blobs (KV values capped, default 256KiB; blobs belong in object storage).
- Strict single-writer *guarantees* under sticky routing (stickiness is an optimization; durable truth is the state API — see Design).
- Replacing user-owned databases for relational workloads.

## Design

### API surface on the Function CRD

```go
// FunctionSpec gains (presence = opt-in, like Tool and Streaming):
State *StateConfig `json:"state,omitempty"`

type StateConfig struct {
    // Keyspace defaults to the function name; explicit so a function can be
    // renamed without orphaning its data.
    Keyspace     string             `json:"keyspace,omitempty"`
    DefaultTTL   *metav1.Duration   `json:"defaultTTL,omitempty"`
    MaxValueBytes int64             `json:"maxValueBytes,omitempty"` // default 262144
    MaxKeys      int64              `json:"maxKeys,omitempty"`       // default 10000
    Backend      string             `json:"backend,omitempty"`       // "" = default driver; "redis" if deployed
    // Sticky (phase 3): how to extract the routing key from a request.
    Sticky *StickyConfig `json:"sticky,omitempty"`
}

type StickyConfig struct {
    Source StickySource `json:"source"` // Header | PathParam | QueryParam
    Name   string       `json:"name"`   // e.g. "X-Session-Id"
}
```

Webhook validation: keyspace charset, quota bounds, sticky source enum, and `Backend` referencing a configured driver (warning otherwise).

### statesvc — a scoped function-facing head, not a new database server

**Reconcile with what shipped.** RFC-0021 already added a `statestoresvc` head (`--statestorePort`, `pkg/statestore/statestoresvc`) — but that head serves the **raw, unscoped** `KVStore`/`EventLog`/`Queue` to the control-plane HTTP-client *driver* (embedded mode). It must never be reachable by function pods: a function hitting the raw port could read or write any owner's keys. So statesvc is a **separate, scoped** function-facing surface, not a second copy of the substrate:

- It is a `fission-bundle` head (`--stateApiPort`, ClusterIP-only `svc/statesvc`) built on the exact shape the shipped `statestoresvc`/`mcp` heads use: Options-only `Start(ctx, clientGen, logger, mgr, opts)` with an injectable `net.Listener`, `/readyz` gated on `statestore.Capabilities.Ping` (RFC-0021) and Function-cache sync, `/healthz`/`/readyz` bypassing auth.
- It wraps every request's KV access in the shipped `scopedKV` (`statestore.NewScoped(inner, quotaResolver)`), with the scope derived from the verified token — the raw driver `Capabilities` are never handed to a function.
- It reuses the `hmac.ServiceStatestore` derivation family (below) and mirrors the statestore NetworkPolicy conventions rather than inventing new ones.

Routes (JSON over HTTP; ETag-style versions map onto the KV `Value.Version int64` and `SetOptions.IfVersion`):

```
GET    /v1/state/{key}          → 200 {value} + X-Fission-State-Version | 404
PUT    /v1/state/{key}          body=value; If-Match: <version> → Set with IfVersion (412 on conflict); TTL via X-Fission-State-TTL
DELETE /v1/state/{key}          If-Match → Delete with ifVersion
POST   /v1/state/{key}/cas      {expectVersion, value} — explicit CAS for clients without If-Match plumbing
GET    /v1/state?prefix=&cursor= → paged key listing (List)
POST   /v1/eventlog/append      {stream, expectedSeq, events[]} → CAS-only Append (409 carries the current head); at most 64 events, each payload within MaxValueBytes, summed payloads within 4 MiB
POST   /v1/eventlog/read        {stream, fromSeq, limit} → up to min(limit, 500) events (default 100) and at most 32 MiB of stored payload per page (BoundedEventLog); a short page is not end-of-stream, an empty one is
POST   /v1/eventlog/head        {stream} → the stream's head sequence
```

The eventlog routes scope the caller-visible stream under `fnstate/<ns>/<keyspace>/` (`stateapi.StreamName`), so a token reaches only its own keyspace's streams; `expectedSeq < 0` (`AppendAny`) is not reachable through this surface.

Note the KV surface: `statestore.KVStore` is `Get`/`Set`/`Delete`/`List` — **there is no separate `CAS` method**. Compare-and-swap is `Set` with `SetOptions.IfVersion` (`nil` = unconditional, `0` = create-only, `>0` = CAS on that version) and `Delete(..., ifVersion)`. `If-Match: <version>` maps to `IfVersion`; a missing/mismatched version is the 412.

The scope is **not** client-supplied: it is the `scopedKV` `Scope{Namespace, Owner, Keyspace}` derived entirely from the verified token (below), so a function cannot name another function's keyspace.
Quota (`MaxValueBytes`, `MaxKeys`, namespace byte budget) is enforced by `scopedKV.Set` via a live `countKeys`; violations are 413/429 with machine-readable bodies.
`MaxValueBytes` has an admission ceiling (`MaxStateMaxValueBytes`, 4 MiB, in the Go validator and as the CRD `maximum`); a Function stored before the ceiling existed is clamped to it when indexed, so every route and every derived body cap (the bearer path's reader bound, the admin path's HMAC verifier buffer, the embedded transport) enforces one contract.

**Quota-race pin (S3).** `scopedKV.Set`'s current shape — `countKeys` then `Set` — is a check-then-act: two concurrent writers can both read `count = MaxKeys-1`, both pass, and both write, overshooting the budget. `quota.tla` models exactly this and its negative config (`AtomicQuota = FALSE`) produces the trace. The design requirement (and a fix to audit in the shipped `scopedKV`): `MaxKeys` / namespace-byte enforcement must be **atomic with the write** — a KV CAS on a counter key, or the value write conditioned on a counted transaction — never a plain read-check-then-write. This is the same class of guard as the queue's epoch column and the cursor's version-CAS.

### Token derivation and injection

- Per-function token: HKDF derivation via the shipped `pkg/auth/hmac` — the same `hkdf.Key(sha256, master, nil, info, 32)` construction as `DeriveServiceKeyNS`, extended with a keyspace-scoped `info` (`<KeyVersion>:statestore:<ns>:<keyspace>`) on the existing `ServiceStatestore` channel, hex-encoded for env transport with `EncodeKeyForEnv` (the binary-env-var UTF-8 bite from the tenant-controller work applies verbatim — this is why the encode step is not optional).
  statesvc re-derives and compares — stateless verification, no token storage, the same family as `ServiceRouterInternal`/`ServiceStatestore`.
- Injection point — split by what is function-agnostic vs per-function, because a poolmgr generic pod's **user-function container is already running before its function identity is known**, and env vars cannot be added to a running container:
  - `FISSION_STATE_URL` is function-agnostic (the `svc/statesvc` ClusterIP), so it is a plain env var set at generic-pod creation (poolmgr) and at Deployment render (newdeploy/container) — the same place `internalAuthEnvVars` are added today (`pkg/fetcher/config`).
  - `FISSION_STATE_TOKEN` is per-function/keyspace and only derivable at specialize time. For **poolmgr** it therefore cannot be a container env var; it rides the `FunctionSpecializeRequest` (already delivered to the fetcher as the `-specialize-request` CLI arg, `pkg/fetcher/config`) and is surfaced to function code by the environment runtime — written by the runtime's `/v2/specialize` handler to a known tmpfs path the `fission-state` SDK reads (a small addition to the env-image contract). For **newdeploy/container**, the pod is function-specific from creation, so the token is a plain env var at Deployment render.
  This split is a real constraint the review surfaced; a naive "add both as env vars" design silently fails on the poolmgr warm path.
  Rotation of the root secret rotates all tokens on next specialization; a dual-accept window (old+new secret) covers running pods, matching the internal-auth rotation story.
- statesvc joins the NetworkPolicy story: a policy admitting function pods (by the executor-managed pod labels) to statesvc only; statesvc itself is on the DSN allowlist per RFC-0021.

### SDKs and local dev

- `fission-state` helpers in node/python env repos: `get/set/cas/delete/list`, version-aware, reading the two env vars; everything is plain HTTP so unsupported environments lose nothing.
- RFC-0018 `fission function run` wires the memory driver behind a localhost statesvc, so stateful functions work offline with zero setup.
- CLI debugging: `fission fn state get|set|list|delete --name <fn>` (admin path through statesvc with operator JWT, honoring the same scope).

### Phase 3 — sticky routing

Goal: all requests carrying the same key land on the same specialized pod while the pod set is stable, so in-memory caches (above the durable state API) stay coherent and single-writer patterns avoid CAS churn.

- Seam: the EndpointSlice-fed index's admission path, not a pre-admission hook.
  In the shipped data plane, endpoint pick and concurrency admission are **one fused atomic operation**: the resolver (`pkg/router/resolver_fallback.go`, the two `Admit` call sites — the poolmgr warm path and the newdeploy/container endpoint-LB path) calls `endpointcache.Index.Admit(namespace, name, requestsPerPod)`, which returns `(Endpoint, release func(), AdmitResult)`. `Admit` scans the immutable endpoint snapshot, skips not-ready/quarantined/at-capacity endpoints, and today keeps the **least-outstanding** one (lowest in-flight) before a bounded-CAS slot take.
  There is **no pluggable pick interface** to swap — least-outstanding is inlined in `Admit`. Sticky routing therefore adds a *branch* to that scan, not a strategy object: `Admit` gains an optional routing key (threaded from the resolver after extraction per `StickyConfig`); when present, the scan ranks ready endpoints by **rendezvous hash** (HRW) of (key, endpoint) and takes the highest-ranked admissible one instead of the least-outstanding one. HRW gives minimal reshuffle on pod add/remove with no ring state — a pure function of (key, ready endpoints). The `(Endpoint, release, AdmitResult)` return shape is unchanged, so the accounting seam below is untouched.
- Requests missing the key fall back to the default pick (documented; not an error).
- Accounting invariant: because the sticky pick stays inside `Admit`, the router-admitted vs executor-resolved split is untouched — `Release != nil` ⟺ router-admitted still holds, and `pkg/router/transport.go` needs no changes.
  If the hashed-to endpoint is saturated, `Admit` falls back to its normal overflow behavior rather than queueing on the sticky target (stickiness is best-effort under saturation; documented).
- Churn semantics: on scale-up/down or pod replacement, a key's owner may move; because durable truth is the state API and memory is a cache, this is a latency event (cache warm-up), never a correctness event.
  Functions wanting stronger fencing use CAS versions as fencing tokens (documented pattern).
- Cold path: if the index has no endpoints (cold function), the normal executor cold-start RPC path runs unchanged; stickiness applies once endpoints exist.
  Legacy data plane (`endpointSliceCache.mode=off`) does not support stickiness (validated warning), keeping the pinned-legacy CI leg meaningful.

## Invariants & verification

**Invariants.**

- S1 *(scope isolation)*: a token derived for function A can never read or write function B's keyspace — the scope comes from the verified token, never from the request.
- S2 *(no lost updates)*: concurrent CAS writers to one key are linearizable; exactly one writer wins per version.
- S3 *(quota soundness)*: `MaxValueBytes`/`MaxKeys`/namespace budgets are never exceeded, including under concurrent writes racing the counters.
- S4 *(sticky determinism)*: the sticky pick is a pure function of (key, ready endpoint set) — same inputs, same pod, on every router replica independently.
- S5 *(minimal reshuffle)*: removing one pod moves only the keys that mapped to it; adding one pod moves only keys that now map to it (the HRW property).
- S6 *(stickiness is an optimization, never a correctness dependency)*: durable truth lives behind the state API; any request may legally land anywhere.

**Verification.**

- S1 is fuzzed, not just example-tested: `go test -fuzz` mutates valid tokens (bit flips, truncation, scope-field splices, re-encoding) against the verifier and asserts nothing but the exact derived token authenticates — a fuzzer is the right adversary for an HKDF-scope check.
- S2: `porcupine` linearizability checking over recorded concurrent histories driven through the real statesvc HTTP surface (not just the driver), plus the classic get→cas counter integration test asserting zero lost increments under load. The per-key CAS protocol itself (`Set`+`IfVersion`) is already TLC-covered by the substrate (`eventlogsub.tla`'s version-CAS cursor, `workflowfold.tla`'s CAS-append), so statesvc inherits it rather than re-proving it.
- S3 is **TLC-checked**, not just property-tested: `quota.tla` models concurrent writers racing the `MaxKeys` counter, and its negative config (`AtomicQuota = FALSE`) produces the check-then-act overshoot — the design source of truth for "enforce the budget atomically, never read-check-then-write" (and a bug to audit in the shipped `scopedKV.Set`, which does `countKeys` then `Set`). On top of the model, `pgregory.net/rapid` sequences of writes/deletes race the quota boundary against the memory driver.
- S4/S5 are pure-function properties, two-line `rapid` tests: distribution balance within χ² tolerance for N keys over M pods, and the only-removed-pod's-keys-move assertion under random churn sequences.
- TTL behavior and token-rotation dual-accept windows run in `testing/synctest` bubbles (virtual clock, deterministic, no sleeps).
- The sticky resolver path runs under `-race` with concurrent endpoint churn (the same build-vs-serve race family the gorilla `Methods()` bite documented).
- Only the genuinely concurrent claim is modeled: S3 (the quota counter race) is `quota.tla`. S4/S5 are pure-function HRW properties (below) — `rapid`, not TLC. The per-key CAS is the substrate's already-verified protocol. Modeling a stateless scoped proxy end-to-end would add noise for no new insight (see the specs' "Scope and honesty").

## Alternatives considered

- **Dapr sidecar for state** — per-pod sidecar injection conflicts with poolmgr's generic-pool model (pods exist before their function identity is known), and drags a second control plane; rejected as before (RFC-0021).
- **Credentials-to-functions (inject the DSN)** — simplest, but every environment grows DB clients, quota/tenancy become unenforceable, and rotating one leaked function's access means rotating the store; rejected.
- **State facet on the router internal listener** — fewer pods, but couples the request hot path's availability and NetworkPolicy surface to state traffic and widens the GHSA-hardened listener's responsibilities; a separate ClusterIP head is cheap and independently scalable.
- **Session affinity via Kubernetes Service `sessionAffinity: ClientIP`** — wrong key (client IP ≠ logical key), unavailable for the router's direct pod-endpoint dials, and invisible to the resolver's admission accounting.
- **CRDs as the KV backend** — etcd write rates and object caps; rejected (RFC-0021 Motivation).

## Backward compatibility

Additive: optional CRD field (nil = exactly today's behavior), new optional head render-gated on `statestore.enabled`, no changes for functions that do not opt in.
Sticky routing changes endpoint *selection order* only for opted-in functions on the default data plane.

## Rollout phases (one PR each, bisectable)

1. `StateConfig` CRD field + codegen + webhook validation; the scoped `statesvc` head (reusing `NewScoped`/`ServiceStatestore`) with KV routes, token verification, and **atomic** quota enforcement (per `quota.tla`); a Function finalizer for keyspace lifecycle on delete; Helm component + NetworkPolicies (`svc: statesvc` on the statestore inbound policy); CLI `fn state` commands.
2. Executor/fetcher injection (specialize payload + newdeploy/container env), integration tests with a real function reading/writing state.
3. Node + Python SDK helpers; RFC-0018 local-loop wiring (memory driver).
4. Sticky routing: `StickyConfig`, HRW pick in the resolver, metrics (shipped as `fission_router_sticky_requests_total` + `fission_router_sticky_key_missing_total`; per-key `_reshuffles_total` was dropped — counting reshuffles needs per-key router memory, and reshuffle is churn-driven and already observable from pod events), bench scenario. The legacy data plane (`endpointSliceCache.mode=off`) silently ignores the sticky key (the executor-RPC resolver has no endpoint choice) rather than emitting a validated warning — the router cannot see the data-plane mode at admission time; documented here instead.

## Verification / test plan

- statesvc unit tests: token scope forgery attempts (function A's token against keyspace B → 403), CAS conflict matrix, quota rejections, TTL expiry.
- Integration: end-to-end counter function (get→cas loop) under concurrent load asserting no lost updates; specialization injection on poolmgr and env-var path on newdeploy; token rotation dual-accept window.
- Sticky phase: distribution test (N keys over M pods, HRW balance within tolerance), pod-kill reshuffle affects only the killed pod's keys, `-race` on the resolver path under churn (the gorilla-Methods-style build-vs-serve races live here).
- RFC-0020 bench: state-API latency scenario (target p99 < 5ms in-cluster, measured in both embedded mode and against an external Postgres) and sticky cache-hit-rate scenario.

## Keyspace lifecycle on function delete

The state service normally purges the keyspace before releasing the Function finalizer.
Set `fission.io/state-retain: "true"` before deletion to keep the data.
The worker resumes a marked batch or marks up to 500 live keys with a fresh token.
Workers can share a batch so that they do not invalidate each other’s work.
The store never adds keys to an existing batch.
It then lists Functions directly from Kubernetes in the same namespace.
It checks the deleting UID, generation, keyspace, finalizer and retention annotation, and skips deletion if another live Function claims the keyspace.
The store deletes only keys that still have this token.
Each write clears the token, including a write that reuses version one after deletion or expiry.
A retry can finish an abandoned batch after a new ownership check.
An ownership lookup or store failure keeps the finalizer for retry.
Kubernetes and the key store do not share a transaction.
A new claim after the ownership check protects new writes but can still lose unchanged keys on that page.
For a handoff, set retention before deleting the old Function.

Upgrade the state store before the state service.
The internal HTTP API adds `POST /v1/kv/mark-for-purge` and `POST /v1/kv/delete-marked`.
A store without these operations can delay Function deletion.
Only an explicit empty string in `mark` confirms that no live keys remain.
If the field is missing or null, the controller keeps the finalizer and retries.
SQL migration 3 adds a nullable mark and a trigger that clears it even for earlier writers.
Older cleanup workers can still delete unconditionally.
Wait for all state service replicas to finish the upgrade before relying on this protection.

## Open questions

- Admin/global access model for `fission fn state` when authentication is disabled (leaning: require the internal auth secret path, refuse otherwise — fail closed like MCP).
- Whether `Backend: redis` selection is per-function (as drafted) or per-namespace policy (operator-controlled); per-function is more flexible, per-namespace easier to reason about for capacity.
- Key listing pagination limits and whether `List` is even exposed to functions in v1 (needed for cleanup patterns, but it is the most abusable endpoint).
