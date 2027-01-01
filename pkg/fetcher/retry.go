// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"context"
	"time"

	"github.com/fission/fission/pkg/utils/httpx"
)

// Retry policy for the specialization cold path: per-error-class sleep
// schedules for the Package fetch, and the bounded wait for the environment
// container's server to start accepting connections. Kept apart from the
// fetch mechanics in fetcher.go; the schedules are data so tests can pin the
// delay sequences and total-budget invariants.

// pkgNotFoundRetrySchedule is the sleep sequence for the apiserver
// create-then-get race (a Package created moments ago can still 404). The
// first hits are cheap (the race usually resolves within tens of ms) while
// the summed window (≥550ms) covers at least the previous schedule's 500ms.
var pkgNotFoundRetrySchedule = []time.Duration{
	10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond,
	80 * time.Millisecond, 100 * time.Millisecond, 100 * time.Millisecond,
	100 * time.Millisecond, 100 * time.Millisecond,
}

// pkgDialRetrySchedule is the sleep sequence for connection errors on the
// package Get. It exists for istio: envoy blocks all outbound requests during
// the pod's first seconds, so these waits stay deliberately coarse.
// For details, see https://github.com/istio/istio/issues/12187
var pkgDialRetrySchedule = []time.Duration{
	500 * time.Millisecond, 1000 * time.Millisecond,
	1500 * time.Millisecond, 2000 * time.Millisecond,
}

// pkgTransientRetrySchedule is the sleep sequence for every other Get error
// (apiserver timeouts, connection resets, 429/5xx). The pre-reshape loop
// retried any error up to 4 more times back-to-back; keep that resilience but
// space the attempts out instead of hot-looping.
var pkgTransientRetrySchedule = []time.Duration{
	50 * time.Millisecond, 100 * time.Millisecond,
	200 * time.Millisecond, 400 * time.Millisecond,
}

// envSpecializeWaitBudget bounds the total wall-clock time SpecializePod waits
// for the environment container's server to start accepting connections. It
// covers (with margin) the previous schedule's ~406s worst case, so slow-image
// environments that survived before still do.
const envSpecializeWaitBudget = 7 * time.Minute

// envSpecializeRetryDelay bounds the gap between local dial attempts while
// the runtime starts alongside the fetcher. Keep the first two fast retries,
// then poll every 100ms through 975ms before backing off for slow starts.
// The caller stops retrying as soon as a connection has been established.
func envSpecializeRetryDelay(i int) time.Duration {
	switch {
	case i < 2:
		return (25 * time.Millisecond) << i
	case i <= 10:
		return 100 * time.Millisecond
	case i <= 12:
		return (200 * time.Millisecond) << (i - 11)
	default:
		return 500 * time.Millisecond
	}
}

// sleepCtx sleeps for d unless ctx ends first; it reports whether the full
// sleep elapsed (false means the caller should stop retrying).
func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// SpecializationDialFailure uses the same dial classification as direct loads.
func SpecializationDialFailure(err error) bool { return httpx.SpecializationDialFailure(err) }
