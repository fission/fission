// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package harness

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Scope is a per-scenario resource lifecycle: resources it creates register a
// cleanup, and Cleanup tears them down in reverse order. A scenario gets its own
// Scope so its resources are isolated from and cleaned independently of other
// scenarios sharing the Env.
type Scope struct {
	env   *Env
	label string

	mu       sync.Mutex
	cleanups []namedCleanup
}

type namedCleanup struct {
	name string
	fn   func(context.Context) error
}

// Env returns the shared run context (clients, capturer, router targets).
func (s *Scope) Env() *Env { return s.env }

// SubScope returns a child scope whose label extends this scope's label with
// suffix. Scenarios that create per-iteration scopes must derive them from the
// scope the runner handed them — the runner's label carries the repetition
// index, so re-deriving names from the scenario name alone would collide
// across repetitions (the previous rep's detached cleanup may still be
// deleting same-named resources).
func (s *Scope) SubScope(suffix string) *Scope {
	return &Scope{env: s.env, label: s.label + "-" + suffix}
}

// Name returns a scenario- and run-unique resource name with the given prefix,
// including nested iteration and repetition labels.
func (s *Scope) Name(prefix string) string {
	return resourceName(fmt.Sprintf("%s-%s-%s", prefix, s.label, s.env.RunID))
}

// Preserve short names. Hash the full name so different runs, repetitions
// and iterations stay distinct even when the suffix has to be shortened.
func resourceName(name string) string {
	const limit = validation.DNS1123LabelMaxLength
	if len(name) <= limit {
		return name
	}
	const digestBytes = 8
	sum := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%s-%x", name[:limit-1-2*digestBytes], sum[:digestBytes])
}

func (s *Scope) addCleanup(name string, fn func(context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanups = append(s.cleanups, namedCleanup{name: name, fn: fn})
}

// CleanupDetached runs Cleanup on a context derived from ctx but immune to its
// cancellation (bounded by timeout), so teardown still proceeds when ctx has
// already expired — the common case when a scenario fails or times out.
func (s *Scope) CleanupDetached(ctx context.Context, timeout time.Duration) []error {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	return s.Cleanup(c)
}

// Cleanup runs all registered teardown actions in reverse order, always
// attempting every one, and returns any errors.
func (s *Scope) Cleanup(ctx context.Context) []error {
	s.mu.Lock()
	cleanups := s.cleanups
	s.cleanups = nil
	s.mu.Unlock()

	var errs []error
	for i := len(cleanups) - 1; i >= 0; i-- {
		if err := cleanups[i].fn(ctx); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", cleanups[i].name, err))
		}
	}
	return errs
}
