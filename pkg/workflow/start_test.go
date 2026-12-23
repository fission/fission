// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

func TestW15OneDecision(t *testing.T) {
	t.Parallel()
	h := newHarness(t, waitSpec())
	ctx := t.Context()
	_, err := h.engine.Reconcile(ctx, h.run, h.fetch)
	require.NoError(t, err)
	require.NoError(t, h.engine.FailUnstartable(ctx, h.run, "stale missing reference"))
	assert.Len(t, h.log(t), 1, "a stale error cannot fail a started run")

	other := newHarness(t, waitSpec())
	for range 2 {
		require.NoError(t, other.engine.FailUnstartable(ctx, other.run, "not found"))
	}
	history := other.log(t)
	require.Len(t, history, 1)
	assert.Equal(t, EvRunFailed, history[0].Type)
}

func TestW16NoRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t, waitSpec())
	ctx := t.Context()
	require.NoError(t, h.engine.CleanupRun(ctx, h.run.Namespace, h.run.Name, h.run.UID))
	require.NoError(t, h.engine.FailUnstartable(ctx, h.run, "not found"))
	assert.Empty(t, h.log(t), "late failure recreated a deleted stream")
}

func TestW17NoSpin(t *testing.T) {
	t.Parallel()
	h := newHarness(t, waitSpec())
	ctx := t.Context()
	_, err := h.engine.Reconcile(ctx, h.run, h.fetch)
	require.NoError(t, err)
	require.NoError(t, h.engine.CleanupRun(ctx, h.run.Namespace, h.run.Name, h.run.UID))

	// Bound the old retry loop without a timeout or a leaked goroutine.
	calls := 0
	_, err = h.engine.Reconcile(ctx, h.run, func(context.Context) (*fv1.WorkflowSpec, error) {
		calls++
		if calls > 1 {
			return nil, errors.New("repeated fetch after trim")
		}
		return h.spec, nil
	})
	require.Error(t, err)
	assert.Equal(t, 1, calls)
}
