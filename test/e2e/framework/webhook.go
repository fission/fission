// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package framework

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

// Keep the socket open while envtest generates certificates and installs
// admission URLs. A suggested port can be taken by any parallel test.
func (f *Framework) bindWebhook(ctx context.Context) error {
	opts := &f.env.WebhookInstallOptions
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp4", net.JoinHostPort(opts.LocalServingHost, "0"))
	if err != nil {
		return fmt.Errorf("bind test webhook: %w", err)
	}
	f.webhookListener = ln
	// SAFETY: Listen with network tcp4 returns a TCP listener with a *net.TCPAddr.
	opts.LocalServingPort = ln.Addr().(*net.TCPAddr).Port
	return nil
}

// WebhookServer retains controller-runtime registration and routing. Only
// the TLS listener differs because controller-runtime accepts a port number.
func (f *Framework) WebhookServer() webhook.Server {
	opts := f.env.WebhookInstallOptions
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(opts.LocalServingCAData)
	return &boundWebhook{
		Server:   webhook.NewServer(webhook.Options{}),
		listener: f.webhookListener,
		certDir:  opts.LocalServingCertDir,
		roots:    roots,
	}
}

type boundWebhook struct {
	webhook.Server
	listener net.Listener
	certDir  string
	roots    *x509.CertPool
}

func (s *boundWebhook) Start(ctx context.Context) error {
	server := &http.Server{Handler: s.WebhookMux(), ReadHeaderTimeout: 10 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	err := server.ServeTLS(s.listener, filepath.Join(s.certDir, "tls.crt"), filepath.Join(s.certDir, "tls.key"))
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// The embedded server does not start its own listener. Check the socket
// that actually serves the admission handlers.
func (s *boundWebhook) StartedChecker() healthz.Checker {
	return func(req *http.Request) error {
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: &tls.Config{RootCAs: s.roots, MinVersion: tls.VersionTLS12}}
		conn, err := d.DialContext(req.Context(), "tcp", s.listener.Addr().String())
		if err != nil {
			return err
		}
		return conn.Close()
	}
}
