// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/go-logr/logr"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/cache"
	ferror "github.com/fission/fission/pkg/error"
	eclient "github.com/fission/fission/pkg/executor/client"
	"github.com/fission/fission/pkg/throttler"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

// executorResolver is the executor-RPC AddressResolver, retained as the
// cold-start path, the strict-mode path, and the universal fallback. With the
// EndpointSlice data plane on (the default; RFC-0002), warm poolmgr traffic is
// admitted from the router's slice-fed endpoint index and never reaches this
// resolver — poolmgr lookups RPC the executor only on cold start, on
// saturation (ensureCapacity), and for strict-concurrency/OnceOnly functions
// (the executor's PoolCache does per-request concurrency-aware dispatch
// there). With the gate off (legacy mode) every poolmgr lookup takes this RPC.
// newdeploy/container lookups hit the router-side address cache first,
// coalescing misses through the throttler.
type executorResolver struct {
	logger logr.Logger
	fmap   *functionServiceMap
	// reader is the Manager's cache-backed client, used to re-read the current
	// Function before asking the executor to specialize it (the resolved
	// function snapshot can be stale — see fromExecutor).
	reader    client.Reader
	executor  eclient.ClientInterface
	throttler *throttler.Throttler
}

type svcEntryRecord struct {
	svcURL   *url.URL
	cacheHit bool
}

// Resolve implements AddressResolver with the historical getServiceEntry
// semantics. The sticky key is ignored: the executor-RPC data plane has no
// endpoint choice to make (documented — legacy mode does not support
// stickiness).
func (r *executorResolver) Resolve(ctx context.Context, fn *fv1.Function, _ string) (ResolvedEntry, error) {
	if fn.GetExecutorType() == fv1.ExecutorTypePoolmgr {
		return r.fromExecutor(ctx, fn)
	}
	// Check if service URL present in cache
	svcURL, err := r.fromCache(fn)
	if err == nil && svcURL != nil {
		return ResolvedEntry{SvcURL: svcURL, FromCache: true}, nil
	} else if err != nil {
		return ResolvedEntry{}, err
	}

	record, err := r.coalescedResolve(ctx, fn)
	if err != nil {
		return ResolvedEntry{}, fmt.Errorf("resolving service entry: %w", err)
	}
	return ResolvedEntry{SvcURL: record.svcURL, FromCache: record.cacheHit}, nil
}

// Invalidate removes the function's service url entry from the cache.
func (r *executorResolver) Invalidate(fn *fv1.Function, addr *url.URL, reason InvalidateReason) {
	if reason == InvalidateRefusedService {
		// A new RPC parses a new URL even if the Service DNS name is unchanged.
		cache.CompareAndDelete(r.fmap.cache, *keyFromMetadata(&fn.ObjectMeta), addr)
		return
	}
	r.fmap.remove(&fn.ObjectMeta)
}

// fromCache returns the function's service url entry from the cache.
func (r *executorResolver) fromCache(fn *fv1.Function) (serviceUrl *url.URL, err error) {
	// cache lookup to get serviceUrl
	serviceUrl, err = r.fmap.lookup(&fn.ObjectMeta)
	if err != nil {
		var errMsg string

		e, ok := err.(ferror.Error)
		if !ok {
			errMsg = fmt.Sprintf("Unknown error when looking up service entry: %v", err)
		} else {
			// Ignore ErrorNotFound error here, it's an expected error,
			// roundTripper will try to get service url later.
			if e.Code == ferror.ErrorNotFound {
				return nil, nil
			}
			errMsg = fmt.Sprintf("Error getting function %v;s service entry from cache: %v", fn.Name, err)
		}
		return nil, ferror.MakeError(http.StatusInternalServerError, errMsg)
	}
	return serviceUrl, nil
}

// currentFunction re-reads the Function from the Manager cache, falling back
// to the given snapshot. The resolved snapshot can be stale: the reference
// resolver caches the resolved function keyed by the *trigger's*
// ResourceVersion, so a `fission fn update --pkg` (which changes the function
// but not the trigger) doesn't invalidate it. Every path that makes the
// executor specialize — fromExecutor AND the fallback resolver's
// ensureCapacity — must use the current spec, or updated functions keep
// getting pods specialized from the old package.
//
// A version-pinned projection is the one exception, returned AS-IS: when the
// resolved fn carries the fv1.FUNCTION_VERSION label it is
// versioning.VersionedFunction's projection of an immutable FunctionVersion
// snapshot (Spec = snapshot, Generation = pinned), so the
// re-read-for-freshness rationale above does not apply — live specs mutate,
// version snapshots cannot, and the pin IS the freshness contract.
// Substituting the live Function here would discard the pinned
// Spec/Generation/version label and make the executor specialize the LIVE
// spec for an alias/version-pinned route — RFC-0025's "silently executes the
// wrong version's code" failure.
func (r *executorResolver) currentFunction(ctx context.Context, fn *fv1.Function) *fv1.Function {
	if fn.Labels[fv1.FUNCTION_VERSION] != "" {
		return fn
	}
	if r.reader == nil {
		return fn
	}
	fresh := &fv1.Function{}
	if gerr := r.reader.Get(ctx, k8stypes.NamespacedName{Namespace: fn.Namespace, Name: fn.Name}, fresh); gerr != nil {
		otelUtils.LoggerWithTraceID(ctx, r.logger).V(1).Info("could not re-read current function; using resolved snapshot",
			"function", fn.Name, "namespace", fn.Namespace, "error", gerr)
		return fn
	}
	return fresh
}

// resolveUncached RPCs the executor for a fresh address — bypassing the
// address cache but still coalescing concurrent callers through the throttler
// (one RPC per function; followers reuse the leader's result) — and updates
// the cache. The fallback resolver's scale-from-zero path uses it: the cached
// Service DNS would dial into a backendless Service, but a thundering herd of
// uncoalesced RPCs is the very thing the throttler exists to prevent.
func (r *executorResolver) resolveUncached(ctx context.Context, fn *fv1.Function) (*url.URL, error) {
	record, err := r.coalescedResolve(ctx, fn)
	if err != nil {
		return nil, err
	}
	return record.svcURL, nil
}

// coalescedResolve asks the executor for fn's address behind the throttler:
// the leader performs the RPC and populates the address cache, and followers
// that arrive while it is in flight read the leader's result back out of the
// cache instead of issuing their own RPC.
//
// Refresh once before choosing a leader. The RPC and the cache must use
// the same snapshot, even if the Function changes while followers wait.
func (r *executorResolver) coalescedResolve(ctx context.Context, fn *fv1.Function) (svcEntryRecord, error) {
	fn = r.currentFunction(ctx, fn)
	if fn.GetExecutorType() == fv1.ExecutorTypePoolmgr {
		// Pool requests require per-request accounting and cannot share an RPC.
		return svcEntryRecord{}, fmt.Errorf("function %s/%s switched to poolmgr during address resolution", fn.Namespace, fn.Name)
	}
	return r.throttler.RunOnce(
		keyFromMetadata(&fn.ObjectMeta).flightKey(),
		func(firstToTheLock bool) (svcEntryRecord, error) {
			if !firstToTheLock {
				svcURL, err := r.fromCache(fn)
				if err != nil {
					return svcEntryRecord{}, err
				}
				if svcURL != nil {
					return svcEntryRecord{svcURL: svcURL, cacheHit: true}, nil
				}
				// The leader failed, or its publication was invalidated before
				// this follower read the cache. Returning a nil URL here sends
				// the transport into a blind backoff loop (previously tens of
				// seconds before a 500, #3183). Resolve directly instead so the
				// follower surfaces the leader's failure or gets a fresh
				// address.
				svcURL, err = r.requestAddress(ctx, fn)
				if err != nil {
					return svcEntryRecord{}, err
				}
				r.fmap.assign(&fn.ObjectMeta, svcURL)
				return svcEntryRecord{svcURL: svcURL, cacheHit: false}, nil
			}
			svcURL, err := r.requestAddress(ctx, fn)
			if err != nil {
				return svcEntryRecord{}, err
			}
			r.fmap.assign(&fn.ObjectMeta, svcURL)
			return svcEntryRecord{svcURL: svcURL, cacheHit: false}, nil
		},
	)
}

// fromExecutor asks the executor for the function's service address
// (specializing a pod / scaling up as needed).
func (r *executorResolver) fromExecutor(ctx context.Context, fn *fv1.Function) (ResolvedEntry, error) {
	current := r.currentFunction(ctx, fn)
	var id string
	svcURL, err := r.requestAddress(eclient.WithAdmission(ctx, &id), current)
	if err != nil {
		return ResolvedEntry{}, err
	}
	return ResolvedEntry{SvcURL: svcURL, executorFunction: current, admissionID: id}, nil
}

// requestAddress sends exactly the snapshot selected by the caller.
func (r *executorResolver) requestAddress(ctx context.Context, fn *fv1.Function) (serviceUrl *url.URL, err error) {
	logger := otelUtils.LoggerWithTraceID(ctx, r.logger)

	// The stream watchdog is already armed before address resolution.
	// Preserve its idle, max-duration and caller cancellation signals.
	// Applying the classic timeout here can cancel every cold start.
	fContext := ctx
	if ctx.Value(streamWatchdogKey{}) == nil && fn.Spec.FunctionTimeout > 0 {
		timeout := time.Second * time.Duration(fn.Spec.FunctionTimeout)
		var cancel context.CancelFunc
		fContext, cancel = context.WithTimeoutCause(ctx, timeout, fmt.Errorf("function service entry timeout (%f)s exceeded", timeout.Seconds()))
		defer cancel()
	}

	service, err := r.executor.GetServiceForFunction(fContext, fn)
	if err != nil {
		// A canceled context is the caller giving up mid-cold-start (client
		// disconnect / its deadline elsewhere), not an executor failure — log
		// it quietly so client churn during specialization doesn't read as a
		// server error. Genuine failures (executor down, 5xx, the cold-start
		// deadline itself) still surface at Error.
		if errors.Is(err, context.Canceled) {
			logger.V(1).Info("GetServiceForFunction canceled by caller", "function", fn.Name, "namespace", fn.Namespace)
			return nil, err
		}
		statusCode, errMsg := ferror.GetHTTPError(err)
		logger.Error(err, "error from GetServiceForFunction", "error_message", errMsg,
			"function", fn,
			"status_code", statusCode)
		return nil, err
	}
	// parse the address into url
	rawURL := fmt.Sprintf("http://%v", service)
	svcURL, err := url.Parse(rawURL)
	if err != nil {
		// svcURL is nil on a parse error — log the raw string, not svcURL.String().
		logger.Error(err, "error parsing service url", "service_url", rawURL)
		return nil, err
	}
	if svcURL.Host == "" {
		err := fmt.Errorf("executor returned an empty service address for function %s/%s", fn.Namespace, fn.Name)
		logger.Error(err, "error parsing service url", "service_url", rawURL)
		return nil, err
	}
	return svcURL, err
}
