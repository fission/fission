// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package messageQueue

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadTopicResponse(t *testing.T) {
	t.Parallel()
	t.Run("exact limit", func(t *testing.T) {
		t.Parallel()
		want := strings.Repeat("a", MaxResponseBytes)
		got, err := ReadTopicResponse(strings.NewReader(want))
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	})
	t.Run("overflow stops after one extra byte", func(t *testing.T) {
		t.Parallel()
		reader := strings.NewReader(strings.Repeat("b", MaxResponseBytes+10))
		got, err := ReadTopicResponse(reader)
		require.Error(t, err)
		assert.Nil(t, got)
		assert.Equal(t, 9, reader.Len())
	})
	t.Run("failure at boundary", func(t *testing.T) {
		t.Parallel()
		reader := io.MultiReader(strings.NewReader(strings.Repeat("c", MaxResponseBytes)), iotest.ErrReader(io.ErrUnexpectedEOF))
		got, err := ReadTopicResponse(reader)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.Nil(t, got)
	})
}
