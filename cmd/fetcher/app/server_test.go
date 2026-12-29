// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	"k8s.io/client-go/rest"

	"github.com/fission/fission/pkg/crd"
)

func TestReadinessPerFetcher(t *testing.T) {
	// Start installs the process telemetry provider. Run the instances in order.
	for _, specialize := range []bool{false, true} {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "name"), []byte("pod"), 0600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "namespace"), []byte("default"), 0600))
		var lc net.ListenConfig
		ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		opts := Options{Listener: ln, PodInfoMountDir: dir, SharedDir: t.TempDir(), SecretDir: t.TempDir(), ConfigDir: t.TempDir(), SpecializeOnStart: specialize, SpecializePayload: "{"}
		parent, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)
		group, ctx := errgroup.WithContext(parent)
		gen := crd.NewClientGeneratorWithRestConfig(&rest.Config{Host: "http://127.0.0.1:1"})
		group.Go(func() error { return Start(ctx, gen, logr.Discard(), group, opts) })
		want := http.StatusOK
		if specialize {
			want = http.StatusServiceUnavailable
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/readiness-healthz", nil)
		require.NoError(t, err)
		assert.Eventually(t, func() bool {
			resp, err := http.DefaultClient.Do(req.Clone(ctx))
			if err != nil {
				return false
			}
			_ = resp.Body.Close()
			return resp.StatusCode == want
		}, 5*time.Second, 10*time.Millisecond)
		cancel()
		require.NoError(t, group.Wait())
	}
}
