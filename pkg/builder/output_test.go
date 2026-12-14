// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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
			if len(tc.expected) > maxBuildLogBytes {
				require.Len(t, got, maxBuildLogBytes)
				require.True(t, strings.HasPrefix(got, truncatedLog))
				assert.True(t, strings.HasSuffix(tc.expected, got[len(truncatedLog):]))
				return
			}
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

func TestBuildLogTail(t *testing.T) {
	t.Parallel()
	var pod bytes.Buffer
	output := buildOutput{pod: &pod}
	text := strings.Repeat("文", maxBuildLogBytes) + "done"
	for _, part := range []string{text[:19], text[19:], "\r", "\n"} {
		n, err := output.Write([]byte(part))
		require.NoError(t, err)
		require.Equal(t, len(part), n)
		assert.LessOrEqual(t, output.line.Len(), maxLineChunk)
		assert.LessOrEqual(t, output.logs.Len(), maxBuildLogBytes+1)
	}
	require.True(t, pod.String() == text+"\n")
	got := output.tail()
	assert.LessOrEqual(t, len(got), maxBuildLogBytes)
	assert.True(t, utf8.ValidString(got))
	assert.True(t, strings.HasPrefix(got, truncatedLog))
	assert.True(t, strings.HasSuffix(got, "文done\n"))
	assert.NotContains(t, got, "?")
	exact := strings.Repeat("x", maxBuildLogBytes)
	assert.Equal(t, exact, LimitBuildLog(exact))
	assert.Equal(t, "a?b", LimitBuildLog("a\xffb"))
}
