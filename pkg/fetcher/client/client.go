// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/go-logr/logr"

	hmacauth "github.com/fission/fission/pkg/auth/hmac"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/fetcher"
	"github.com/fission/fission/pkg/utils/correlation"
	"github.com/fission/fission/pkg/utils/httpx"
)

// fetcherIdleConnsPerHost sizes the shared transport's idle pool per target
// fetcher. Specialization fans out across pods (one host each), but buildermgr
// runs concurrent builds of the same environment against a single builder
// pod's fetcher — the stdlib default of 2 idle conns per host churns
// connections there.
const fetcherIdleConnsPerHost = 16

// fetcherBaseTransport is shared by every fetcher client in the process. A
// client is constructed per specialization (see poolmgr's gp_specialize), so
// the underlying transport must be package-level: a per-client transport
// would grow a fresh idle pool on every specialization and reuse nothing. The
// per-client otel/signer wrappers are cheap and layer on top.
var fetcherBaseTransport = httpx.PooledTransport(fetcherIdleConnsPerHost)

type (
	ClientInterface interface {
		Specialize(context.Context, *fetcher.FunctionSpecializeRequest) error
		Fetch(context.Context, *fetcher.FunctionFetchRequest) error
		Upload(context.Context, *fetcher.ArchiveUploadRequest) (*fetcher.ArchiveUploadResponse, error)
	}
	client struct {
		logger     logr.Logger
		url        string
		httpClient *http.Client
	}
)

// MakeClient creates a fetcher client.
//
// masterSecret enables HMAC-SHA256 request signing per the design at
// docs/internal-auth/00-design.md. The master is the chart-installed
// fission-internal-auth/secret value; this client derives the
// per-service signing key for ServiceFetcher internally so a leak of
// one channel's runtime memory cannot forge requests on a different
// channel. The fetcher only enforces signatures when its own copy of
// the master is set on the server, so passing nil (or empty) here is
// backwards compatible with installs that have internalAuth disabled.
//
// Controller pods (buildermgr, executor) should pass
// storagesvcClient.HMACSecretFromEnv() — the same env var
// (FISSION_INTERNAL_AUTH_SECRET) backs every internal channel's
// signing/verification.
func MakeClient(logger logr.Logger, fetcherUrl string, masterSecret []byte) ClientInterface {
	rt := otelhttp.NewTransport(fetcherBaseTransport)
	if len(masterSecret) > 0 {
		rt = hmacauth.ServiceSigner(masterSecret, hmacauth.ServiceFetcher, rt, time.Now)
	}
	return makeClientWithTransport(logger, fetcherUrl, rt)
}

// MakeClientNS is MakeClient for a target fetcher that verifies /specialize with
// its per-namespace derived key rather than the master-derived ServiceFetcher
// key (multi-namespace tenancy). The caller still holds the master and derives
// K(fetcher, namespace) on the fly, so a leak of one tenant pod's key cannot be
// used to specialize another tenant's pod. An empty master yields an unsigned
// client (pass-through), matching MakeClient.
func MakeClientNS(logger logr.Logger, fetcherUrl string, masterSecret []byte, namespace string) ClientInterface {
	rt := otelhttp.NewTransport(fetcherBaseTransport)
	if len(masterSecret) > 0 {
		rt = hmacauth.ServiceSignerNS(masterSecret, hmacauth.ServiceFetcher, namespace, rt, time.Now)
	}
	return makeClientWithTransport(logger, fetcherUrl, rt)
}

func makeClientWithTransport(logger logr.Logger, fetcherUrl string, rt http.RoundTripper) ClientInterface {
	return &client{
		logger:     logger.WithName("fetcher_client"),
		url:        strings.TrimSuffix(fetcherUrl, "/"),
		httpClient: &http.Client{Transport: rt},
	}
}

func (c *client) getSpecializeUrl() string {
	return c.url + "/specialize"
}

func (c *client) getFetchUrl() string {
	return c.url + "/fetch"
}

func (c *client) getUploadUrl() string {
	return c.url + "/upload"
}

func (c *client) Specialize(ctx context.Context, req *fetcher.FunctionSpecializeRequest) error {
	// Following a 307 or 308 would send a second load without a retry decision.
	client := *c.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	url := c.getSpecializeUrl()
	if req.FetchReq.PoolEnv != nil {
		url += "-env"
	}
	body, err := sendRequest(c.logger, ctx, &client, req, url, specializeOnce)
	if err == nil && req.FetchReq.PoolEnv != nil && string(body) != fetcher.PoolEnvAck {
		return errors.New("fetcher did not acknowledge environment injection")
	}
	return err
}

func (c *client) Fetch(ctx context.Context, fr *fetcher.FunctionFetchRequest) error {
	_, err := sendRequest(c.logger, ctx, c.httpClient, fr, c.getFetchUrl(), retryTransient)
	return err
}

func (c *client) Upload(ctx context.Context, fr *fetcher.ArchiveUploadRequest) (*fetcher.ArchiveUploadResponse, error) {
	body, err := sendRequest(c.logger, ctx, c.httpClient, fr, c.getUploadUrl(), retryTransient)
	if err != nil {
		return nil, err
	}

	uploadResp := fetcher.ArchiveUploadResponse{}
	err = json.Unmarshal(body, &uploadResp)
	if err != nil {
		return nil, err
	}

	return &uploadResp, nil
}

type retryPolicy int

const (
	retryTransient retryPolicy = iota
	specializeOnce
)

func sendRequest[Req any](logger logr.Logger, ctx context.Context, httpClient *http.Client, req Req, url string, policy retryPolicy) ([]byte, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	const (
		maxRetries = 20
		minBackoff = 50 * time.Millisecond
		maxBackoff = 2 * time.Second
	)

	var resp *http.Response
	var lastErr error

	for i := range maxRetries {
		// Check context before request
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		attemptCtx := ctx
		var connected atomic.Bool
		if policy == specializeOnce {
			attemptCtx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
				GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
			})
		}
		httpReq, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		// Carry the per-invocation request id (RFC-0015) to the fetcher so a
		// specialization's logs/traces correlate with the triggering request.
		correlation.SetRequestIDHeader(ctx, httpReq)

		resp, err = httpClient.Do(httpReq)

		if err == nil {
			if resp.StatusCode == http.StatusOK {
				respBody, readErr := io.ReadAll(resp.Body)
				resp.Body.Close()
				if readErr != nil {
					logger.Error(readErr, "error reading response body")
					return nil, readErr
				}
				return respBody, nil
			}

			// Only an error response can report a preparation failure.
			// Do not wait for EOF on a protocol upgrade or replay a redirect.
			if policy == specializeOnce && resp.StatusCode < http.StatusBadRequest {
				resp.Body.Close()
				return nil, fmt.Errorf("fetcher did not confirm specialization (HTTP %d)", resp.StatusCode)
			}
			lastErr = ferror.MakeErrorFromHTTP(resp) // closes non-200 responses
			if policy == specializeOnce && resp.Header.Get(fetcher.SpecializeRetryHeader) != fetcher.RetryBeforeLoad {
				// A proxy or an older fetcher cannot confirm whether the
				// runtime has already loaded the function.
				return nil, lastErr
			}

			// Don't retry on client errors (4xx), except 429 Too Many Requests
			if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 429 {
				return nil, lastErr
			}
		} else {
			if policy == specializeOnce && (connected.Load() || !fetcher.SpecializationDialFailure(err)) {
				return nil, err
			}
			lastErr = err
		}

		// Check if we should stop retrying
		if i == maxRetries-1 {
			break
		}

		// Check context deadline specifically if it was the cause
		if errors.Is(lastErr, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			msg := "error specializing function pod, either increase the specialization timeout for function or check function pod log would help."
			wrappedErr := fmt.Errorf("%s: %w", msg, lastErr)
			logger.Error(lastErr, msg, "url", url)
			return nil, wrappedErr
		}

		// Exponential backoff with cap
		backoff := min(time.Duration(50*(1<<i))*time.Millisecond, maxBackoff)

		logger.Info("retrying request",
			"url", url,
			"attempt", i+1,
			"backoff", backoff,
			"error", lastErr.Error())
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
			continue
		}
	}

	logger.Error(lastErr, "request failed after max retries", "url", url, "attempts", maxRetries)
	return nil, lastErr
}
