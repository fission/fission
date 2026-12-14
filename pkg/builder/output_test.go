// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildOutput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, script, expected string }{
		{"stderr fills before stdout closes", `awk 'BEGIN { for (i=0;i<2048;i++) printf "%0256d\n",0 }' >&2; echo done`, strings.Repeat(strings.Repeat("0", 256)+"\n", 2048) + "done\n"},
		{"long line", `awk 'BEGIN { for (i=0;i<8192;i++) printf "0123456789" }'`, strings.Repeat("0123456789", 8192) + "\n"},
		{"mixed output", `printf 'a\r\n'; printf 'b\rc\n' >&2; printf 'd'`, "a\nb\\rc\nd\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			got, err := MakeBuilder(logr.Discard(), dir).build(ctx, "/bin/sh", []string{"-c", tc.script}, dir, filepath.Join(dir, "out"))
			require.NoError(t, err)
			require.Len(t, got, len(tc.expected))
			assert.Equal(t, tc.expected, got)
		})
	}
}

func TestCancelledBuild(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := MakeBuilder(logr.Discard(), dir).build(ctx, "/bin/echo", []string{"unexpected"}, dir, filepath.Join(dir, "out"))
	require.ErrorIs(t, err, context.Canceled)
}
