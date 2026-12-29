// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	metrics "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func TestControllerNameScope(t *testing.T) {
	t.Parallel()
	cfg := &rest.Config{Host: "http://127.0.0.1:1"}
	opts := ctrl.Options{Metrics: metrics.Options{BindAddress: "0"}}
	plain, err := NewManager(t.Context(), cfg, opts)
	require.NoError(t, err)
	assert.Equal(t, "executor", Name(plain, "executor"))
	ctx := WithNameScope(t.Context(), "first")
	first, err := NewManager(ctx, cfg, opts)
	require.NoError(t, err)
	same, err := NewManager(ctx, cfg, opts)
	require.NoError(t, err)
	second, err := NewManager(WithNameScope(t.Context(), "second"), cfg, opts)
	require.NoError(t, err)
	assert.Equal(t, Name(first, "executor"), Name(same, "executor"))
	assert.NotEqual(t, Name(first, "executor"), Name(second, "executor"))
	assert.NotEqual(t, Name(first, "executor"), Name(first, "router"))
}
