// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	hmacauth "github.com/fission/fission/pkg/auth/hmac"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/utils/correlation"
	"github.com/fission/fission/pkg/utils/httpretry"
	"github.com/fission/fission/pkg/utils/httpx"
	"github.com/fission/fission/pkg/utils/metrics"
)

// tapFailureEscalation is the consecutive-failure count at which flushTaps
// switches from a V(1) note to an error log (3 failures = ~15s of lost taps).
const tapFailureEscalation = 3

const tapInterval = 5 * time.Second

// executorIdleConnsPerHost sizes the RPC client's idle connection pool. The
// router fires many concurrent RPCs (getServiceForFunction, ensureCapacity,
// batched tap/untap) at the single executor host during cold-start bursts, far
// above http.DefaultTransport's 2 idle conns/host.
const executorIdleConnsPerHost = 128

// tapFlushErrors counts failed tap-flush batches. Each failure drops one 5s
// batch of liveness taps; a sustained non-zero rate means index-admitted pods
// are invisible to the executor's idle reaper and at risk of being reaped
// while serving.
var tapFlushErrors = metrics.Int64Counter(
	"fission_router_tap_flush_errors_total",
	"Failed batched tap flushes from the router to the executor.",
)

// tapFlushNotFound counts tap flushes the executor answered 404 — every
// tapped address had expired or was unknown. Occasional increments are
// routine churn; a sustained rate means the router is tapping addresses the
// executor genuinely should know (an index/registration drift), which the
// idle reaper would otherwise silently let age out. Kept distinct from
// tapFlushErrors so churn doesn't trip the failure alarm while a persistent
// 404 rate stays observable.
var tapFlushNotFound = metrics.Int64Counter(
	"fission_router_tap_flush_notfound_total",
	"Batched tap flushes the executor answered 404 (expired/unknown addresses).",
)

type (
	// ClientInterface is the interface for executor client.
	ClientInterface interface {
		GetServiceForFunction(ctx context.Context, fn *fv1.Function) (string, error)
		TapService(fnMeta metav1.ObjectMeta, executorType fv1.ExecutorType, serviceURL url.URL)
		UnTapService(ctx context.Context, fnMeta metav1.ObjectMeta, executorType fv1.ExecutorType, serviceURL *url.URL) error
		// EnsureCapacity is the RFC-0002 saturation path (POST
		// /v2/ensureCapacity). A 404 from an executor predating it surfaces
		// as an ErrorNotFound ferror; the router degrades to
		// GetServiceForFunction (upgrade-order safety).
		EnsureCapacity(ctx context.Context, fn *fv1.Function, observedReady, observedBusy int) (string, error)
	}
	// client is wrapper on a HTTP client.
	client struct {
		logger      logr.Logger
		executorURL string
		router      RouterIdentity
		tappedByURL map[string]TapServiceRequest
		tapMu       sync.Mutex // protects tappedByURL, nil when the worker is idle
		httpClient  *http.Client
		// consecutive flushTaps failures; with the RFC-0002 warm path these
		// batched taps are the only liveness signal for index-admitted pods,
		// so persistent failure must escalate (see flushTaps).
		tapFailures atomic.Int64
		releases    ReleaseGroup
	}

	// TapServiceRequest represents
	TapServiceRequest struct {
		FnMetadata     metav1.ObjectMeta
		FnExecutorType fv1.ExecutorType
		ServiceURL     string
		AdmissionID    string    `json:"AdmissionID,omitempty"`
		RouterName     string    `json:"RouterName,omitempty"`
		RouterUID      types.UID `json:"RouterUID,omitempty"`
		RouterProcess  string    `json:"RouterProcess,omitempty"`
	}

	// EnsureCapacityRequest is the body of POST /v2/ensureCapacity (RFC-0002):
	// the router reports its observed endpoint counts and asks the executor —
	// still the capacity authority — to specialize one more pod (synchronous
	// address response) or answer 429 at the function's concurrency cap.
	EnsureCapacityRequest struct {
		Function               *fv1.Function `json:"function"`
		ObservedReadyEndpoints int           `json:"observedReadyEndpoints"`
		ObservedBusyEndpoints  int           `json:"observedBusyEndpoints"`
	}
)

// MakeClient initializes and returns a Client instance.
//
// masterSecret enables HMAC-SHA256 request signing per the design at
// docs/internal-auth/00-design.md. The master is the chart-installed
// fission-internal-auth/secret value; this client derives the
// per-service signing key for ServiceExecutor internally so a leak of
// one channel's runtime memory cannot forge requests on a different
// channel. The executor only enforces signatures when its own copy of
// the master is set on the server, so passing nil (or empty) here is
// backwards compatible with installs that have internalAuth disabled.
//
// The router (the only in-cluster caller) should pass
// storagesvcClient.HMACSecretFromEnv(); the same env var
// (FISSION_INTERNAL_AUTH_SECRET) backs every internal channel.
func MakeClient(logger logr.Logger, executorURL string, masterSecret []byte) ClientInterface {
	return MakeRouterClient(logger, executorURL, masterSecret, RouterIdentity{})
}

// MakeRouterClient identifies the router pod in confirmation requests.
// Empty ownership fields preserve the legacy client behavior.
func MakeRouterClient(logger logr.Logger, executorURL string, masterSecret []byte, router RouterIdentity) ClientInterface {
	var rt http.RoundTripper = otelhttp.NewTransport(httpx.PooledTransport(executorIdleConnsPerHost))
	if len(masterSecret) > 0 {
		rt = hmacauth.ServiceSigner(masterSecret, hmacauth.ServiceExecutor, rt, time.Now)
	}
	// Retry is the outermost transport so the signer re-signs each attempt with
	// a fresh timestamp (replaces hashicorp/go-retryablehttp).
	rt = httpretry.New(rt, httpretry.DefaultOptions())
	hc := &http.Client{Transport: rt}
	c := &client{
		logger:      logger.WithName("executor_client"),
		executorURL: strings.TrimSuffix(executorURL, "/"),
		router:      router,
		httpClient:  hc,
	}
	return c
}

// executorWireOpts pins the executor RPC request emission to exact v1 bytes.
// The compat fixtures (jsonwire_compat_test.go, testdata/) byte-pin this wire,
// and v2 defaults move it (zero ints/bools appear under omitempty, empty
// structs vanish, nil slices become []). DefaultOptionsV1 also subsumes the
// leniency a degenerate stored ToolConfig.InputSchema needs to marshal at all
// (duplicate keys / invalid UTF-8 that predate admission validation), with
// verbatim raw passthrough instead of U+FFFD substitution.
var executorWireOpts = jsonv1.DefaultOptionsV1()

// AdmissionHeader negotiates per-request release IDs without changing
// the address body that older routers parse as a host.
const AdmissionHeader = "X-Fission-Admission"

// ConfirmAdmissionHeader opts into a pending slot that expires if
// delivery fails before the router can acknowledge it.
const ConfirmAdmissionHeader = "X-Fission-Confirm-Admission"

// PendingAdmission keeps the address and ID together. Losing a response
// header cannot silently turn a pending slot into a legacy address.
type PendingAdmission struct {
	Address string
	ID      string
}

type admissionKey struct{}

// WithAdmission opts one address RPC into identified release. The client
// fills id synchronously on success. Pass the same value to UnTapService
// in its independent timeout context. An older executor leaves id empty.
func WithAdmission(ctx context.Context, id *string) context.Context {
	return context.WithValue(ctx, admissionKey{}, id)
}

func requestAdmission(req *http.Request) *string {
	id, _ := req.Context().Value(admissionKey{}).(*string)
	if id != nil {
		req.Header.Set(AdmissionHeader, "1")
		req.Header.Set(ConfirmAdmissionHeader, "1")
	}
	return id
}

// GetServiceForFunction returns the service name for a given function.
func (c *client) GetServiceForFunction(ctx context.Context, fn *fv1.Function) (string, error) {
	executorURL := c.executorURL + "/v2/getServiceForFunction"

	body, err := json.Marshal(fn, executorWireOpts)
	if err != nil {
		return "", fmt.Errorf("could not marshal request body for getting service for function: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", executorURL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("could not create request for getting service for function: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	correlation.SetRequestIDHeader(ctx, req)
	id := requestAdmission(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("error posting to getting service for function: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return "", ferror.MakeErrorFromHTTP(resp)
	}

	svcName, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("error reading response body from getting service for function: %w", err)
	}

	return c.acceptAddress(ctx, fn, id, resp.Header.Get(AdmissionHeader), string(svcName))
}

// EnsureCapacity asks the executor to specialize one more pod for the
// function (RFC-0002): the router calls it when every endpoint it knows is
// saturated by its local admission accounting. Returns the new pod's address;
// a 429 (concurrency cap) or 404 (older executor without the endpoint)
// surfaces as a ferror with the corresponding code so the caller can degrade.
func (c *client) EnsureCapacity(ctx context.Context, fn *fv1.Function, observedReady, observedBusy int) (string, error) {
	executorURL := c.executorURL + "/v2/ensureCapacity"

	body, err := json.Marshal(EnsureCapacityRequest{
		Function:               fn,
		ObservedReadyEndpoints: observedReady,
		ObservedBusyEndpoints:  observedBusy,
	}, executorWireOpts)
	if err != nil {
		return "", fmt.Errorf("could not marshal request body for ensuring capacity for function: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", executorURL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("could not create request for ensuring capacity for function: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	correlation.SetRequestIDHeader(ctx, req)
	id := requestAdmission(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("error posting to ensuring capacity for function: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return "", ferror.MakeErrorFromHTTP(resp)
	}

	svcName, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("error reading response body from ensuring capacity for function: %w", err)
	}

	return c.acceptAddress(ctx, fn, id, resp.Header.Get(AdmissionHeader), string(svcName))
}

// A successful write to the executor's HTTP buffer does not prove that
// the router received an address. Confirm before exposing it to a dial.
func (c *client) acceptAddress(ctx context.Context, fn *fv1.Function, id *string, legacyID, addr string) (string, error) {
	if !strings.HasPrefix(addr, "{") {
		if id != nil {
			*id = legacyID
		}
		return addr, nil
	}
	var offer PendingAdmission
	if id == nil || json.Unmarshal([]byte(addr), &offer) != nil || offer.ID == "" || offer.Address == "" {
		return "", fmt.Errorf("invalid pending pool admission")
	}
	target, err := url.Parse("http://" + offer.Address)
	if err != nil || target.Host != offer.Address {
		return "", fmt.Errorf("invalid pending pool address")
	}
	req := TapServiceRequest{
		FnMetadata:     metav1.ObjectMeta{UID: fn.UID, Generation: fn.Generation},
		FnExecutorType: fv1.ExecutorTypePoolmgr, ServiceURL: offer.Address, AdmissionID: offer.ID,
		RouterName:    c.router.Name,
		RouterUID:     c.router.UID,
		RouterProcess: c.router.Process,
	}
	if err := c.postAdmission(ctx, "confirmAdmission", req); err != nil {
		// Confirmation may have succeeded even if the reply was lost.
		// Never dial after an ambiguous result. Return the ID independently
		// of the canceled request. A duplicate release is harmless.
		c.releases.Go(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if releaseErr := c.postAdmission(cleanup, "unTapService", req); releaseErr != nil {
				c.logger.Error(releaseErr, "failed to return unconfirmed admission")
			}
		})
		return "", fmt.Errorf("confirming pool admission: %w", err)
	}
	*id = offer.ID
	return offer.Address, nil
}

// UnTapService sends a request to /v2/unTapService.
func (c *client) UnTapService(ctx context.Context, fnMeta metav1.ObjectMeta, executorType fv1.ExecutorType, serviceURL *url.URL) error {
	tapSvc := TapServiceRequest{
		FnMetadata:     fnMeta,
		FnExecutorType: executorType,
		ServiceURL:     strings.TrimPrefix(serviceURL.String(), "http://"),
	}

	if id, _ := ctx.Value(admissionKey{}).(*string); id != nil {
		tapSvc.AdmissionID = *id
	}
	return c.postAdmission(ctx, "unTapService", tapSvc)
}

func (c *client) postAdmission(ctx context.Context, operation string, tapSvc TapServiceRequest) error {
	url := c.executorURL + "/v2/" + operation
	body, err := json.Marshal(tapSvc, executorWireOpts)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", operation, err)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create %s request: %w", operation, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("post %s: %w", operation, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return ferror.MakeErrorFromHTTP(resp)
	}

	return nil
}

// Drain one batch per interval. Producers fill the next map during the
// RPC. Serial delivery keeps failure accounting in order and bounds the
// number of outstanding requests even if the executor stops responding.
func (c *client) service(ticker *time.Ticker) {
	defer ticker.Stop()
	for range ticker.C {
		c.tapMu.Lock()
		batch := c.tappedByURL
		c.tappedByURL = make(map[string]TapServiceRequest)
		c.tapMu.Unlock()

		c.flushTaps(batch)

		c.tapMu.Lock()
		if len(c.tappedByURL) == 0 {
			// Retire under the producer lock so a new tap either keeps this
			// worker alive or starts another. No permanent client goroutine.
			c.tappedByURL = nil
			c.tapMu.Unlock()
			return
		}
		c.tapMu.Unlock()
	}
}

// flushTaps sends one accumulated batch of tap requests to the executor.
// Best-effort: a 404 just means some entries expired on the executor side.
// A failed batch is dropped, not requeued — acceptable for one interval, but
// with the RFC-0002 warm path these taps are the ONLY liveness signal for
// index-admitted pods (the router never RPCs the executor for them), so a
// persistently failing flush would let the idle reaper age out pods that are
// actively serving. Sustained failure therefore escalates to an error log and
// is always counted in fission_router_tap_flush_errors_total.
func (c *client) flushTaps(urls map[string]TapServiceRequest) {
	svcReqs := []TapServiceRequest{}
	for _, req := range urls {
		svcReqs = append(svcReqs, req)
	}
	c.logger.V(1).Info("tapped services in batch", "service_count", len(urls))
	ctx, cancel := context.WithTimeout(context.Background(), tapInterval)
	defer cancel()
	err := c._tapService(ctx, svcReqs)
	if err == nil {
		c.tapFailures.Store(0)
		return
	}
	// A 404 is routine churn, not a liveness failure: it means some tapped
	// addresses already expired/were deleted on the executor side (the
	// executor logs this at V(1) for the same reason). The executor can't be
	// about to wrongly reap a pod it no longer tracks, so a NotFound must NOT
	// count toward the "taps failing, serving pods at risk" escalation —
	// otherwise normal function churn trips a misleading Error alarm. Only
	// genuine failures (unreachable executor, timeout, 5xx) escalate.
	if ferror.IsNotFound(err) {
		c.tapFailures.Store(0)
		tapFlushNotFound.Add(context.Background(), 1)
		c.logger.V(1).Info("tap flush skipped expired entries", "error", err.Error())
		return
	}
	tapFlushErrors.Add(context.Background(), 1)
	if failures := c.tapFailures.Add(1); failures >= tapFailureEscalation {
		c.logger.Error(err, "tap flush failing persistently; idle reaper may reap serving pods",
			"consecutive_failures", failures, "service_count", len(urls))
	} else {
		c.logger.V(1).Info("error tapping function service address", "error", err.Error())
	}
}

// TapService coalesces liveness updates by address without waiting for HTTP.
func (c *client) TapService(fnMeta metav1.ObjectMeta, executorType fv1.ExecutorType, serviceURL url.URL) {
	tap := TapServiceRequest{
		FnMetadata: metav1.ObjectMeta{
			Name:            fnMeta.Name,
			Namespace:       fnMeta.Namespace,
			ResourceVersion: fnMeta.ResourceVersion,
			UID:             fnMeta.UID,
		},
		FnExecutorType: executorType,
		// service url is for executor to know which
		// pod/service is currently used to serve user function.
		ServiceURL: serviceURL.String(),
	}
	c.tapMu.Lock()
	defer c.tapMu.Unlock()
	if c.tappedByURL == nil {
		c.tappedByURL = make(map[string]TapServiceRequest)
		go c.service(time.NewTicker(tapInterval))
	}
	c.tappedByURL[tap.ServiceURL] = tap
}

func (c *client) _tapService(ctx context.Context, tapSvcReqs []TapServiceRequest) error {
	executorURL := c.executorURL + "/v2/tapServices"

	body, err := json.Marshal(tapSvcReqs, executorWireOpts)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, "POST", executorURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("could not create request for tap service request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return ferror.MakeErrorFromHTTP(resp)
	}
	return nil
}
