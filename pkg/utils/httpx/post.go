// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package httpx holds small HTTP helpers shared across Fission.
package httpx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	"golang.org/x/net/context/ctxhttp"

	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/error/network"
)

// SpecializationDialFailure identifies failures before a connection was made.
// HTTP clients wrap the operation in a URL error. A reset or premature EOF
// can follow a successful POST and must not trigger another load.
func SpecializationDialFailure(err error) bool {
	if op, ok := errors.AsType[*net.OpError](err); ok {
		return op.Op == "dial"
	}
	return errors.Is(err, syscall.ECONNREFUSED)
}

// LoadResult consumes a runtime response without environment injection.
// An upgrade does not confirm a load. Accepted means the work may still
// be pending, and the runtime protocol has no operation to poll for it.
func LoadResult(resp *http.Response) (int, error) {
	if resp.StatusCode >= 300 {
		return resp.StatusCode, ferror.MakeErrorFromHTTP(resp)
	}
	resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode == http.StatusAccepted {
		return http.StatusBadGateway, fmt.Errorf("runtime did not confirm specialization (HTTP %d)", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

// PostWithConnRetry submits a runtime load. Only retry a failed dial.
// A redirect, reset or lost response can follow a successful load.
// onAttempt records each attempt in the caller's trace.
func PostWithConnRetry(ctx context.Context, client *http.Client, url, contentType string, body []byte, logger logr.Logger, maxRetries int, onAttempt func()) error {
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	for i := range maxRetries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if onAttempt != nil {
			onAttempt()
		}
		resp, err := ctxhttp.Post(ctx, &direct, url, contentType, bytes.NewReader(body))
		if err == nil {
			if _, err := LoadResult(resp); err != nil {
				return fmt.Errorf("post %s: %w", url, err)
			}
			return nil
		}
		if !connected.Load() && SpecializationDialFailure(err) && i < maxRetries-1 {
			logger.Error(network.Adapter(err), "error connecting, retrying", "url", url)
			if berr := backoff(ctx, i); berr != nil {
				return fmt.Errorf("post %s: %w", url, berr)
			}
			continue
		}

		return fmt.Errorf("post %s: %w", url, err)
	}
	return fmt.Errorf("post %s: no attempts configured", url)
}

// WaitReady polls the container URL until it returns any HTTP response.
func WaitReady(ctx context.Context, client *http.Client, url string, maxRetries int) error {
	return waitHTTP(ctx, client, url, http.MethodGet, maxRetries)
}

// WaitForRuntime probes the server itself before sending a non-idempotent
// load through Docker's port proxy. The proxy can accept TCP and then reset
// the connection before the runtime starts. Even a 405 or 501 proves that
// the HTTP server is listening.
func WaitForRuntime(ctx context.Context, client *http.Client, url string, maxRetries int) error {
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return waitHTTP(ctx, &direct, url, http.MethodOptions, maxRetries)
}

func waitHTTP(ctx context.Context, client *http.Client, url, method string, maxRetries int) error {
	for i := range maxRetries {
		req, err := http.NewRequestWithContext(ctx, method, url, nil)
		if err != nil {
			return err
		}
		if method == http.MethodOptions {
			req.URL.Path = "*"
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			return nil
		}
		if isStartupConnError(err) && i < maxRetries-1 {
			if berr := backoff(ctx, i); berr != nil {
				return fmt.Errorf("%s %s: %w", method, url, berr)
			}
			continue
		}
		return fmt.Errorf("%s %s: %w", method, url, err)
	}
	return fmt.Errorf("%s %s: no attempts configured", method, url)
}

// isStartupConnError reports whether err is the kind of connection-level failure
// a not-yet-ready server produces (refused / dial / reset / premature-EOF), and
// so is worth retrying for an idempotent request.
func isStartupConnError(err error) bool {
	netErr := network.Adapter(err)
	return netErr != nil && (netErr.IsConnRefusedError() || netErr.IsDialError() || netErr.IsConnResetError())
}

// backoff waits the i-th attempt's delay, returning ctx.Err() if canceled first.
func backoff(ctx context.Context, i int) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(500 * time.Duration(2*i+1) * time.Millisecond):
		return nil
	}
}
