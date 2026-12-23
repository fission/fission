// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package publisher

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"golang.org/x/net/context/ctxhttp"

	"github.com/go-logr/logr"

	hmacauth "github.com/fission/fission/pkg/auth/hmac"
	"github.com/fission/fission/pkg/utils/httpx"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

// webhookIdleConnsPerHost sizes the publisher transport's idle pool for its
// single hot upstream, the router internal listener. Each publisher's send
// loop is serialized (see svc), so this is not a concurrency bound — the
// dedicated pool exists so the publisher's keep-alive connection is not
// evicted by unrelated traffic sharing http.DefaultTransport's process-wide
// 2-per-host pool, and a process running several publishers (mqtrigger) still
// has headroom.
const webhookIdleConnsPerHost = 8

// webhookBaseTransport is shared by every publisher in the process so
// per-publisher construction does not grow a fresh idle pool each time; the
// per-publisher signer/otel wrappers are cheap and layer on top of it.
var webhookBaseTransport = httpx.PooledTransport(webhookIdleConnsPerHost)

type (
	// WebhookPublisher for a single URL. Satisfies the Publisher interface.
	WebhookPublisher struct {
		logger logr.Logger

		requestChannel chan *publishRequest
		pending        atomic.Int64

		maxRetries int
		retryDelay time.Duration

		baseURL string
		timeout time.Duration

		// httpClient is the per-publisher transport. We keep it on the
		// struct (rather than reusing the package-level WebhookHttpClient)
		// so each publisher can carry its own HMAC signer configured at
		// construction time.
		httpClient *http.Client
	}
	publishRequest struct {
		ctx        context.Context
		body       string
		headers    map[string]string
		method     string
		target     string
		retries    int
		retryDelay time.Duration
	}
)

// MakeWebhookPublisher creates a WebhookPublisher object for the given
// baseURL. The publisher uses baseURL verbatim; callers that want to
// override with a router-internal address must resolve it themselves
// (typically at fission-bundle dispatch time, where the
// ROUTER_INTERNAL_URL env var is consulted before the routerUrl flag
// is forwarded into kubewatcher / timer / mqtrigger Start). Keeping
// MakeWebhookPublisher deterministic lets unit tests construct a
// publisher against an httptest.Server URL without having to scrub
// env state.
//
// If FISSION_INTERNAL_AUTH_SECRET is set, the publisher's HTTP transport
// is wrapped with hmacauth.ServiceSigner using ServiceRouterInternal,
// so each /fission-function/... invocation carries the X-Fission-Auth-*
// headers that the router's internal-listener verifier expects (with
// the per-service derived key, not the master). An unset secret leaves
// the transport unsigned, matching the verifier's pass-through mode
// for first-deploy installs.
func MakeWebhookPublisher(logger logr.Logger, baseURL string) *WebhookPublisher {
	p := &WebhookPublisher{
		logger:         logger.WithName("webhook_publisher"),
		baseURL:        baseURL,
		httpClient:     newWebhookHTTPClient(),
		requestChannel: make(chan *publishRequest, 32), // buffered channel
		// TODO make this configurable
		timeout: 60 * time.Minute,
		// TODO make this configurable
		maxRetries: 10,
		retryDelay: 500 * time.Millisecond,
	}
	return p
}

// newWebhookHTTPClient constructs the HTTP client used to invoke
// /fission-function/<ns>/<name> on the router's internal listener.
// The transport stack is hmacauth (outermost, when secret set) ->
// otelhttp -> webhookBaseTransport: the signer runs first and
// computes the canonical form over (method, path, body, timestamp);
// otelhttp then injects trace headers on the inner transport. OTEL
// trace headers are intentionally NOT part of the signed canonical
// form, which keeps the signature stable across tracing-config
// changes and avoids re-signing per request retry.
//
// The signing key is derived from the master via HKDF-SHA256 for
// ServiceRouterInternal so a leak of this caller's runtime memory
// cannot forge requests on other Fission internal channels
// (storagesvc, fetcher, builder, executor). See
// docs/internal-auth/00-design.md.
func newWebhookHTTPClient() *http.Client {
	var rt http.RoundTripper = otelhttp.NewTransport(webhookBaseTransport)
	if master := os.Getenv("FISSION_INTERNAL_AUTH_SECRET"); master != "" {
		rt = hmacauth.ServiceSigner([]byte(master), hmacauth.ServiceRouterInternal, rt, time.Now)
	}
	return &http.Client{Transport: rt}
}

// Publish sends a request to the target with payload having given body and headers
func (p *WebhookPublisher) Publish(ctx context.Context, body string, headers map[string]string, method, target string) {
	tracer := otel.Tracer("WebhookPublisher")
	ctx, span := tracer.Start(ctx, "WebhookPublisher/Publish")
	defer span.End()

	// serializing the request gives user a guarantee that the request is sent in sequence order
	p.enqueue(&publishRequest{
		ctx:        ctx,
		body:       body,
		headers:    maps.Clone(headers),
		method:     method,
		target:     target,
		retries:    p.maxRetries,
		retryDelay: p.retryDelay,
	})
}

// Each successful send contributes one unit of work. Concurrent senders
// can increment in a different order from their channel sends. The count
// controls worker ownership only. The channel determines delivery order.
func (p *WebhookPublisher) enqueue(r *publishRequest) {
	select {
	case <-r.ctx.Done():
		return
	case p.requestChannel <- r:
		if p.pending.Add(1) == 1 {
			go p.svc()
		}
	}
}

func (p *WebhookPublisher) svc() {
	for {
		r := <-p.requestChannel
		if r.ctx.Err() == nil {
			p.makeHTTPRequest(r)
		}
		// Only the transition to zero releases ownership. A racing sender
		// either keeps this worker alive or starts the next one.
		if p.pending.Add(-1) == 0 {
			return
		}
	}
}

// WebhookHttpClient is retained for backwards compatibility with any
// external callers that may have referenced it. New code should use a
// *WebhookPublisher (which carries its own per-instance http.Client).
var WebhookHttpClient = &http.Client{
	Transport: otelhttp.NewTransport(http.DefaultTransport),
}

func (p *WebhookPublisher) makeHTTPRequest(r *publishRequest) {
	url := p.baseURL + "/" + strings.TrimPrefix(r.target, "/")

	msg := fmt.Sprintf("making HTTP %s request", r.method)
	msgType := "error"
	logger := otelUtils.LoggerWithTraceID(r.ctx, p.logger).WithValues("url", url, "type", "publish_request")

	// log once for this request
	defer func() {
		switch msgType {
		case "info":
			logger.Info(msg)
		case "retry":
			// A retry is scheduled; quiet per-attempt log. The final
			// give-up (or a terminal failure) logs at error level.
			logger.V(1).Info(msg)
		case "error":
			logger.Error(nil, msg)
		}
	}()

	var buf bytes.Buffer
	buf.WriteString(r.body)

	// Create request
	req, err := http.NewRequest(r.method, url, &buf)
	if err != nil {
		logger = logger.WithValues("error", err)
		return
	}
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	// Make the request
	ctx, cancel := context.WithTimeoutCause(r.ctx, p.timeout, fmt.Errorf("webhook request timed out (%f)s exceeded ", p.timeout.Seconds()))
	defer cancel()
	resp, err := ctxhttp.Do(ctx, p.httpClient, req)
	if err != nil {
		// Transport-level failure (connection refused, timeout, DNS). Attach the
		// real error — r marshals to {} because its fields are unexported, so it
		// carried no information — and retry like the 404 path so a transient
		// blip (router rollout, route still propagating) doesn't flood the error
		// log on every attempt; the final give-up surfaces it once.
		logger = logger.WithValues("error", err)
		msg = "request failed, will retry"
		msgType = "retry"
	} else {
		defer resp.Body.Close()
		var body []byte
		body, err = io.ReadAll(resp.Body)
		if err != nil {
			// Response arrived but its body couldn't be read (e.g. the
			// connection dropped mid-stream). Retry quietly like the transport
			// and 404 paths rather than logging an error on every attempt.
			logger = logger.WithValues("error", err)
			msg = "reading response body failed, will retry"
			msgType = "retry"
		} else {
			logger = logger.WithValues("status_code", resp.StatusCode, "body", string(body))
			if resp.StatusCode >= 200 && resp.StatusCode < 400 {
				msgType = "info"
				return
			} else if resp.StatusCode == http.StatusNotFound {
				// The router returns 404 while a freshly created trigger's
				// route is still propagating to the mux; treat it as
				// transient and retry (bounded by maxRetries) instead of
				// dropping the event. A genuinely deleted function burns
				// the bounded retries and is then dropped, logging a single
				// error on the final attempt — per-attempt logs stay at
				// V(1) to avoid flooding the error log (a deleted function
				// would otherwise emit maxRetries errors per event).
				//
				// NOTE: the router now marks its OWN route-miss 404s with
				// utils.HeaderRouteMiss (and strips it from function
				// responses), so this retry could be tightened to
				// marker-only. Deliberately NOT done here: this bounded
				// retry predates the marker and also re-invokes functions
				// that legitimately return 404 (bounded, unlike the async
				// deliverer's pre-marker same-attempt double-invoke);
				// gating it would change drop semantics for those events
				// and belongs to a follow-up, not this fix.
				msg = "request returned not found, will retry"
				msgType = "retry"
				// fall through to retry scheduling below
			} else if resp.StatusCode < 500 {
				msg = "request returned bad request status code"
				return
			} else {
				msg = "request returned failure status code"
				return
			}
		}
	}

	if r.ctx.Err() != nil {
		return
	}
	// Schedule a retry, or give up if out of retries
	r.retries--
	if r.retries > 0 {
		r.retryDelay *= time.Duration(2)
		time.AfterFunc(r.retryDelay, func() {
			p.enqueue(r)
		})
	} else {
		msg = "final retry failed, giving up"
		msgType = "error" // dropped events always surface at error level
		// Event dropped
	}
}
