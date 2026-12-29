// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package framework

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWebhookKeepsListener(t *testing.T) {
	t.Parallel()
	f := NewFramework()
	t.Cleanup(func() { _ = f.reg.Close() })
	require.NoError(t, f.bindWebhook(t.Context()))
	t.Cleanup(func() { _ = f.webhookListener.Close() })
	opts := &f.env.WebhookInstallOptions
	require.NoError(t, opts.PrepWithoutInstalling())
	t.Cleanup(func() { require.NoError(t, opts.Cleanup()) })
	addr := f.webhookListener.Addr()
	tcp, ok := addr.(*net.TCPAddr)
	require.True(t, ok)
	require.Equal(t, tcp.Port, opts.LocalServingPort)
	var lc net.ListenConfig
	other, err := lc.Listen(t.Context(), "tcp4", addr.String())
	if other != nil {
		_ = other.Close()
	}
	require.Error(t, err)
	server := f.WebhookServer()
	server.Register("/check", http.NotFoundHandler())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()
	require.NoError(t, server.StartedChecker()(httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)))
	cancel()
	require.NoError(t, <-done)
}
