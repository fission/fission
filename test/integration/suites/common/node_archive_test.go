// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package common_test

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The CLI runs on the test host, while the fetcher runs inside Kubernetes.
// Use public examples when no shared interface is configured (remote clusters).
func nodeArchiveBase(t *testing.T) string {
	t.Helper()
	ip, configured := os.LookupEnv("FISSION_TEST_ARCHIVE_IP")
	if !configured {
		return "https://raw.githubusercontent.com/fission/examples/main/nodejs"
	}
	return serveNodeArchives(t, ip)
}

// Bind only to the selected interface. Each parallel test owns a random port
// and serves only the two function bodies, never files from the checkout.
func serveNodeArchives(t *testing.T, ip string) string {
	t.Helper()
	addr, err := netip.ParseAddr(ip)
	require.NoError(t, err)
	require.True(t, addr.Is4() && (addr.IsPrivate() || addr.IsLoopback()), "expected a private or loopback IPv4 address")
	ln, err := net.Listen("tcp4", net.JoinHostPort(ip, "0"))
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /hello.js", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, `module.exports = async () => ({status: 200, body: "hello"});`)
	})
	mux.HandleFunc("GET /hello-callback.js", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, `module.exports = (context, callback) => callback(200, "callback");`)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		require.NoError(t, srv.Close())
		require.ErrorIs(t, <-done, http.ErrServerClosed)
	})
	return "http://" + ln.Addr().String()
}

func TestNodeArchiveServer(t *testing.T) {
	t.Parallel()
	base := serveNodeArchives(t, "127.0.0.1")
	first := fetchSHA256(t, t.Context(), base+"/hello.js")
	require.NotEqual(t, first, fetchSHA256(t, t.Context(), base+"/hello-callback.js"))
	require.Equal(t, first, fetchSHA256(t, t.Context(), base+"/hello.js"))
}
