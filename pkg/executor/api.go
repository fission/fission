// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package executor

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	hmacauth "github.com/fission/fission/pkg/auth/hmac"
	"github.com/fission/fission/pkg/crd"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/executor/client"
	"github.com/fission/fission/pkg/executor/executortype"
	"github.com/fission/fission/pkg/executor/fscache"
	"github.com/fission/fission/pkg/utils/correlation"
	"github.com/fission/fission/pkg/utils/httpmux"
	"github.com/fission/fission/pkg/utils/httpsecurity"
	"github.com/fission/fission/pkg/utils/httpserver"
	"github.com/fission/fission/pkg/utils/metrics"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

type admissionPool interface {
	BindAdmission(*fscache.FuncSvc, bool) string
	ConfirmAdmission(crd.CacheKeyUG, string, string, fscache.RouterOwner) bool
	ReleaseAdmission(crd.CacheKeyUG, string, string)
}

type admissionRequest struct{}

func addressContext(r *http.Request) context.Context {
	if r.Header.Get(client.AdmissionHeader) == "1" {
		return context.WithValue(r.Context(), admissionRequest{}, r.Header.Get(client.ConfirmAdmissionHeader) == "1")
	}
	return r.Context()
}

func (executor *Executor) getServiceForFunctionAPI(w http.ResponseWriter, r *http.Request) {
	ctx := addressContext(r)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request", http.StatusInternalServerError)
		return
	}

	// get function metadata
	fn := &fv1.Function{}
	// fv1.Function can embed raw user JSON (ToolConfig.InputSchema); allow
	// degenerate stored schemas that predate admission validation to decode
	// rather than erroring on syntax v1 never checked.
	err = json.Unmarshal(body, &fn, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		http.Error(w, "Failed to parse request", http.StatusBadRequest)
		return
	}

	t := fn.GetExecutorType()
	et := executor.executorTypes[t]
	logger := otelUtils.LoggerWithTraceID(ctx, executor.logger)

	// Check function -> svc cache
	logger.V(1).Info("checking for cached function service",
		"function_name", fn.Name,
		"function_namespace", fn.Namespace)
	result := cacheMiss
	if (t == fv1.ExecutorTypePoolmgr && !fn.Spec.OnceOnly) || t == fv1.ExecutorTypeNewdeploy || t == fv1.ExecutorTypeContainer {
		result = executor.serveFromCache(ctx, w, et, fn)
		if result == cacheResponded {
			return
		}
	}

	svc, err := executor.getServiceForFunction(ctx, fn, result == cacheReserved)
	if err != nil {
		code, msg := ferror.GetHTTPError(err)
		logger.Error(err, "error getting service for function", "function", fn.Name,
			"fission_http_error", msg)
		http.Error(w, msg, code)
		return
	}
	executor.writeResponse(ctx, w, fn, svc)
}

type cacheResult uint8

const (
	cacheMiss cacheResult = iota
	cacheReserved
	cacheResponded
)

// serveFromCache either writes the response or tells the caller whether
// the ensuing specialization owns a pending slot.
func (executor *Executor) serveFromCache(ctx context.Context, w http.ResponseWriter, et executortype.ExecutorType, fn *fv1.Function) cacheResult {
	pool := fn.GetExecutorType() == fv1.ExecutorTypePoolmgr
	logger := otelUtils.LoggerWithTraceID(ctx, executor.logger)

	fsvc, err := et.GetFuncSvcFromCache(ctx, fn)
	if err != nil {
		if !pool {
			return cacheMiss
		}
		code, msg := ferror.GetHTTPError(err)
		if code == http.StatusNotFound {
			// PoolCache reserves one specialization on a 404.
			return cacheReserved
		}
		logger.Error(err, "error getting service for function", "function_name", fn.Name)
		http.Error(w, msg, code)
		return cacheResponded
	}
	// if a pod is already serving request then it already exists else validated
	if et.IsValid(ctx, fsvc) {
		// Cached, return svc address
		logger.V(1).Info("served from cache", "name", fsvc.Name, "address", fsvc.Address)
		executor.writeResponse(ctx, w, fn, fsvc)
		return cacheResponded
	}
	logger.V(1).Info("deleting cache entry for invalid address",
		"function_name", fn.Name,
		"function_namespace", fn.Namespace,
		"address", fsvc.Address)
	et.DeleteFuncSvcFromCache(ctx, fsvc)
	// An invalid hit consumed a request slot on the evicted pod, not a
	// pending specialization. Compete for capacity again before dispatch.
	cr, ok := et.(capacityReserver)
	if !pool || !ok {
		return cacheMiss
	}
	if err := cr.ReserveCapacity(ctx, &fn.ObjectMeta, fn.GetConcurrency()); err != nil {
		code, msg := ferror.GetHTTPError(err)
		http.Error(w, msg, code)
		return cacheResponded
	}
	return cacheReserved
}

// Before delivery the executor still owns the active pool slot. Local
// cleanup can check pod identity, unlike a remote UnTap by address.
func (executor *Executor) releaseUndelivered(ctx context.Context, fn *fv1.Function, svc *fscache.FuncSvc) {
	if fn.GetExecutorType() != fv1.ExecutorTypePoolmgr {
		return
	}
	et := executor.executorTypes[fv1.ExecutorTypePoolmgr]
	if pool, ok := et.(interface{ ReleaseLocalRequest(*fscache.FuncSvc) }); ok {
		pool.ReleaseLocalRequest(svc)
		return
	}
	et.UnTapService(ctx, svc.Function, svc.Address)
}

func (executor *Executor) writeResponse(ctx context.Context, w http.ResponseWriter, fn *fv1.Function, svc *fscache.FuncSvc) {
	if err := ctx.Err(); err != nil {
		executor.releaseUndelivered(ctx, fn, svc)
		code, msg := ferror.GetHTTPError(addressContextError(err))
		http.Error(w, msg, code)
		return
	}
	var id string
	pool, ok := executor.executorTypes[fv1.ExecutorTypePoolmgr].(admissionPool)
	payload := []byte(svc.Address)
	pending, identified := ctx.Value(admissionRequest{}).(bool)
	if ok && fn.GetExecutorType() == fv1.ExecutorTypePoolmgr && identified {
		id = pool.BindAdmission(svc, pending)
		if id == "" {
			// The pod disappeared before handoff. A legacy address-only
			// response here would let the router release its successor.
			http.Error(w, "pool admission expired", http.StatusServiceUnavailable)
			return
		}
		if pending {
			var err error
			payload, err = json.Marshal(client.PendingAdmission{Address: svc.Address, ID: id})
			if err != nil {
				pool.ReleaseAdmission(crd.CacheKeyUGFromMeta(svc.Function), svc.Address, id)
				http.Error(w, "invalid pool address", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
		} else {
			w.Header().Set(client.AdmissionHeader, id)
		}
	}
	// An explicit length lets the router detect a truncated address.
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	n, err := w.Write(payload)
	if n < len(payload) {
		if id != "" {
			pool.ReleaseAdmission(crd.CacheKeyUGFromMeta(svc.Function), svc.Address, id)
		} else {
			executor.releaseUndelivered(ctx, fn, svc)
		}
		if err == nil {
			err = io.ErrShortWrite
		}
	}
	// After a complete write, negotiated admissions await confirmation.
	// Legacy callers may already be using the address.
	if err != nil {
		executor.logger.Error(err, "error writing HTTP response", "function", fn.Name)
	}
}

func addressContextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return ferror.MakeError(ferror.ErrorRequestTimeout, "service request deadline exceeded")
	}
	return ferror.MakeError(ferror.ErrorClientClosedRequest, "client canceled the service request")
}

// getServiceForFunction dispatches the creation of a service for the function
// (deduplicated per function for newdeploy/container, independent runs for
// poolmgr — see dispatchCreateFuncService) and returns the service for delivery.
func (executor *Executor) getServiceForFunction(ctx context.Context, fn *fv1.Function, reserved bool) (*fscache.FuncSvc, error) {
	et := executor.executorTypes[fn.GetExecutorType()]
	cleanUp := func(svc *fscache.FuncSvc) {
		if svc != nil {
			// Publication already settled the pending reservation.
			executor.releaseUndelivered(ctx, fn, svc)
		} else if reserved {
			et.MarkSpecializationFailure(ctx, &fn.ObjectMeta)
		}
	}
	// Leadership may have changed after either admission path reserved
	// capacity. Settle that reservation even when dispatch never starts.
	if executor.leaderElection && !executor.isLeader.Load() {
		cleanUp(nil)
		return nil, ferror.MakeError(ferror.ErrorServiceUnavailable, "not the leader; retry against the executor service")
	}
	fsvc, err := executor.dispatchCreateFuncService(ctx, fn, reserved)
	if cause := ctx.Err(); cause != nil {
		cleanUp(fsvc)
		return nil, addressContextError(cause)
	}
	if err != nil {
		cleanUp(fsvc)
		return nil, err
	}
	return fsvc, nil
}

// capacityReserver is the optional executor-type facet ensureCapacity uses to
// enforce the function's concurrency cap: an atomic check-and-reserve inside
// the PoolCache (the capacity authority), so concurrent capacity requests
// cannot race past the cap. The reservation is consumed by the
// specialization's success (setValue) or failure (MarkSpecializationFailure)
// accounting.
type capacityReserver interface {
	ReserveCapacity(ctx context.Context, fnMeta *metav1.ObjectMeta, concurrency int) error
}

// ensureCapacityHandler serves POST /v2/ensureCapacity (RFC-0002): the router
// calls it when every endpoint it knows for a poolmgr function is saturated by
// its local admission accounting. The executor — still the capacity authority —
// either synchronously specializes one more pod (responding with its address,
// the same shape as getServiceForFunction) or answers 429 at the function's
// concurrency cap. Unlike getServiceForFunction it never serves from the
// PoolCache: the router only calls it because the cached pods are busy.
func (executor *Executor) ensureCapacityHandler(w http.ResponseWriter, r *http.Request) {
	ctx := addressContext(r)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request", http.StatusInternalServerError)
		return
	}

	var req client.EnsureCapacityRequest
	// req.Function is a full fv1.Function and can embed raw user JSON
	// (ToolConfig.InputSchema); see the comment in getServiceForFunctionAPI.
	if err := json.Unmarshal(body, &req, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)); err != nil || req.Function == nil {
		http.Error(w, "Failed to parse request", http.StatusBadRequest)
		return
	}
	fn := req.Function
	t := fn.GetExecutorType()
	if t != fv1.ExecutorTypePoolmgr {
		http.Error(w, fmt.Sprintf("ensureCapacity supports poolmgr only, got '%s'", html.EscapeString(string(t))), http.StatusBadRequest)
		return
	}
	et := executor.executorTypes[t]
	logger := otelUtils.LoggerWithTraceID(ctx, executor.logger)

	cr, reserved := et.(capacityReserver)
	if reserved {
		if err := cr.ReserveCapacity(ctx, &fn.ObjectMeta, fn.GetConcurrency()); err != nil {
			code, msg := ferror.GetHTTPError(err)
			logger.V(1).Info("ensureCapacity rejected at concurrency cap",
				"function_name", fn.Name, "function_namespace", fn.Namespace,
				"concurrency", fn.GetConcurrency(),
				"observed_ready", req.ObservedReadyEndpoints, "observed_busy", req.ObservedBusyEndpoints)
			http.Error(w, msg, code)
			return
		}
	}

	svc, err := executor.getServiceForFunction(ctx, fn, reserved)
	if err != nil {
		code, msg := ferror.GetHTTPError(err)
		logger.Error(err, "error ensuring capacity for function", "function", fn.Name,
			"fission_http_error", msg)
		http.Error(w, msg, code)
		return
	}
	executor.writeResponse(ctx, w, fn, svc)
}

// find funcSvc and update its atime
func (executor *Executor) tapServices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := otelUtils.LoggerWithTraceID(ctx, executor.logger)

	body, err := io.ReadAll(r.Body)
	if err != nil {
		logger.Error(err, "failed to read tap service request")
		http.Error(w, "Failed to read request", http.StatusInternalServerError)
		return
	}

	tapSvcReqs := []client.TapServiceRequest{}
	err = json.Unmarshal(body, &tapSvcReqs)
	if err != nil {
		logger.Error(err, "failed to decode tap service request", "request-payload", string(body))
		http.Error(w, "Failed to decode tap service request", http.StatusBadRequest)
		return
	}

	var errs, notFound error
	for _, req := range tapSvcReqs {
		svcHost := strings.TrimPrefix(req.ServiceURL, "http://")

		et, exists := executor.executorTypes[req.FnExecutorType]
		if !exists {
			errs = errors.Join(errs,
				fmt.Errorf("error tapping service due to unknown executor type '%s' found",
					req.FnExecutorType))
			continue
		}

		if err := et.TapService(ctx, svcHost); err != nil {
			wrapped := fmt.Errorf("error tapping function '%s/%s' with executor '%s' and service url '%s': %w", req.FnMetadata.Namespace, req.FnMetadata.Name, req.FnExecutorType, req.ServiceURL, err)
			if ferror.IsNotFound(err) {
				notFound = errors.Join(notFound, wrapped)
			} else {
				errs = errors.Join(errs, wrapped)
			}
		}
	}

	if errs != nil {
		// Genuine tap failures (unknown executor type, internal errors) must be
		// distinguishable on the wire from routine fsvc expiry (404 below): the
		// router's flush treats them identically otherwise, and with the
		// RFC-0002 warm path taps are the pods' only liveness signal.
		logger.Error(errs, "error tapping function service")
		http.Error(w, "error tapping function services", http.StatusInternalServerError)
		return
	}
	if notFound != nil {
		// Expired/deleted fsvcs are routine churn — the router's entry is
		// stale, not broken. Still 404 so the caller knows, but not an
		// error-level log.
		logger.V(1).Info("tap skipped for expired function services", "detail", notFound.Error())
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (executor *Executor) healthHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

// Reject stale connections before the cache-hit, capacity and tap paths.
func (executor *Executor) requireLeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe := r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || r.URL.Path == "/replica-readyz"
		if executor.leaderElection && !probe && (!executor.isLeader.Load() || !executor.cachesSynced.Load()) {
			http.Error(w, "executor leader unavailable", http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (executor *Executor) replicaReadyHandler(w http.ResponseWriter, _ *http.Request) {
	if !executor.replicaReady.Load() {
		http.Error(w, "waiting for the executor leader endpoint", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// readyzHandler reports RPC readiness. In a multi-replica Deployment
// the standby passes /replica-readyz but continues to fail /readyz.
func (executor *Executor) readyzHandler(w http.ResponseWriter, r *http.Request) {
	if executor.leaderElection && !executor.isLeader.Load() {
		http.Error(w, "not leader", http.StatusServiceUnavailable)
		return
	}
	if !executor.cachesSynced.Load() {
		http.Error(w, "caches not synced", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (executor *Executor) confirmAdmission(w http.ResponseWriter, r *http.Request) {
	var req client.TapServiceRequest
	body, err := io.ReadAll(r.Body)
	if err != nil || json.Unmarshal(body, &req) != nil || req.AdmissionID == "" || req.ServiceURL == "" || req.FnExecutorType != fv1.ExecutorTypePoolmgr {
		http.Error(w, "invalid pool admission", http.StatusBadRequest)
		return
	}
	pool, ok := executor.executorTypes[fv1.ExecutorTypePoolmgr].(admissionPool)
	if !ok || !pool.ConfirmAdmission(crd.CacheKeyUGFromMeta(&req.FnMetadata), req.ServiceURL, req.AdmissionID, fscache.RouterOwner{Name: req.RouterName, UID: req.RouterUID, Process: req.RouterProcess}) {
		http.Error(w, "pool admission expired", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (executor *Executor) unTapService(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request", http.StatusInternalServerError)
		return
	}
	tapSvcReq := client.TapServiceRequest{}
	err = json.Unmarshal(body, &tapSvcReq)
	if err != nil {
		http.Error(w, "Failed to parse request", http.StatusBadRequest)
		return
	}
	t := tapSvcReq.FnExecutorType
	if t != fv1.ExecutorTypePoolmgr {
		msg := fmt.Sprintf("Unknown executor type '%s'", t)
		http.Error(w, html.EscapeString(msg), http.StatusBadRequest)
		return
	}

	et := executor.executorTypes[t]

	if tapSvcReq.AdmissionID != "" {
		if pool, ok := et.(admissionPool); ok {
			pool.ReleaseAdmission(crd.CacheKeyUGFromMeta(&tapSvcReq.FnMetadata), tapSvcReq.ServiceURL, tapSvcReq.AdmissionID)
		}
	} else {
		et.UnTapService(ctx, &tapSvcReq.FnMetadata, tapSvcReq.ServiceURL)
	}

	w.WriteHeader(http.StatusOK)
}

// dumpDebugInfo => dump function service for pool cache
func (executor *Executor) dumpDebugInfo(w http.ResponseWriter, r *http.Request) {
	// currently we are considering dumping function only for pool manager
	et := executor.executorTypes[fv1.ExecutorTypePoolmgr]
	if err := et.DumpDebugInfo(r.Context()); err != nil {
		code, msg := ferror.GetHTTPError(err)
		http.Error(w, msg, code)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// GetHandler returns an http.Handler.
func (executor *Executor) GetHandler() http.Handler {
	// The HMAC verifier wraps the whole mux as the OUTERMOST middleware so 401
	// rejections are handled at the auth layer and the per-route metrics see
	// only post-verification requests. The master secret (when set via
	// FISSION_INTERNAL_AUTH_SECRET on the executor pod) is derived per-service
	// for ServiceExecutor so a leak of this executor's runtime memory cannot
	// forge requests on other Fission internal channels (storagesvc, fetcher,
	// builder, router-internal). An empty master means the underlying Verifier
	// short-circuits to pass-through, preserving backwards compatibility for
	// installs with internalAuth disabled. The probe paths are bypassed so
	// kubelet probes continue to pass without signing. See
	// docs/internal-auth/00-design.md.
	master := []byte(os.Getenv("FISSION_INTERNAL_AUTH_SECRET"))
	masterOld := []byte(os.Getenv("FISSION_INTERNAL_AUTH_SECRET_OLD"))
	verifier := hmacauth.ServiceVerifier(master, masterOld, hmacauth.ServiceExecutor, hmacauth.VerifierOpts{
		SkewSec:      60,
		Bypass:       []string{"/healthz", "/readyz", "/replica-readyz"},
		MaxBodyBytes: hmacauth.DefaultMaxBodyBytes,
		Logger:       executor.logger.WithName("hmac"),
	})
	m := httpmux.New(
		httpmux.WithMiddleware(verifier, executor.requireLeader),
		httpmux.WithMetrics(metrics.HTTPRecorder{}),
	)
	m.HandleFunc("/v2/getServiceForFunction", executor.getServiceForFunctionAPI).Methods("POST")
	m.HandleFunc("/v2/ensureCapacity", executor.ensureCapacityHandler).Methods("POST")
	m.HandleFunc("/v2/tapServices", executor.tapServices).Methods("POST")
	m.HandleFunc("/v2/confirmAdmission", executor.confirmAdmission).Methods("POST")
	m.HandleFunc("/v2/unTapService", executor.unTapService).Methods("POST")
	m.HandleFunc("/v2/debugInfo", executor.dumpDebugInfo).Methods("GET")
	m.HandleFunc("/healthz", executor.healthHandler).Methods("GET")
	m.HandleFunc("/readyz", executor.readyzHandler).Methods("GET")
	m.HandleFunc("/replica-readyz", executor.replicaReadyHandler).Methods("GET")
	return m.Handler()
}

// Serve starts an HTTP server.
//
// The handler chain is, from inside out: GetHandler (HMAC verifier +
// metrics + business handlers) → otel → DenyAllCORS → SecurityHeaders.
// Executor has no legitimate browser caller (router-only per
// charts/fission-all/templates/executor/networkpolicy.yaml); the CORS
// deny is defense-in-depth if a future regression exposes this port via
// Ingress.
func (executor *Executor) Serve(ctx context.Context, mgr *errgroup.Group, port int, listener net.Listener) {
	// correlation.Middleware (inside OTEL, outside the HMAC verifier which lives
	// in GetHandler) extracts the inbound X-Fission-Request-ID into the request
	// context so a cold-start specialization and its fetcher call carry the same
	// id as the router request that triggered them (RFC-0015). The verifier signs
	// method + URI + body only, so the header never affects the signature.
	handler := httpsecurity.SecurityHeaders(
		httpsecurity.DenyAllCORS(
			otelUtils.GetHandlerWithOTEL(correlation.Middleware(executor.GetHandler()), "fission-executor", otelUtils.UrlsToIgnore("/healthz")),
		),
	)
	httpserver.Serve(ctx, executor.logger, mgr, httpserver.ServerOptions{
		Name: "executor", Addr: strconv.Itoa(port), Listener: listener, Handler: handler,
	})
}
