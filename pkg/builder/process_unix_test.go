// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package builder

import (
	"context"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCancelBuildProcessGroup(t *testing.T) {
	t.Parallel()
	// The child holds stdout open and blocks on stdin. Killing just the
	// parent would leave the child running and the read below would time out.
	in, feed, err := os.Pipe()
	require.NoError(t, err)
	defer in.Close()
	defer feed.Close()
	out, send, err := os.Pipe()
	require.NoError(t, err)
	defer out.Close()
	defer send.Close()
	require.NoError(t, out.SetReadDeadline(time.Now().Add(10*time.Second)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `/bin/sh -c 'echo ready; read line'; echo unexpected`)
	configureBuildProcess(cmd)
	cmd.Stdin, cmd.Stdout = in, send
	require.NoError(t, cmd.Start())
	require.NoError(t, send.Close())
	ready := make([]byte, len("ready\n"))
	_, readErr := io.ReadFull(out, ready)
	cancel()
	waitErr := cmd.Wait()
	require.NoError(t, readErr)
	require.Equal(t, "ready\n", string(ready))
	require.Error(t, waitErr)
	rest, err := io.ReadAll(out)
	require.NoError(t, err)
	require.Empty(t, rest)
}
