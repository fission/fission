// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRouterProcessMarker(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "termination-log")
	marker, err := recordRouterProcess(path)
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Empty(t, marker)
	var previous string
	for range 2 {
		require.NoError(t, os.WriteFile(path, nil, 0600))
		marker, err = recordRouterProcess(path)
		require.NoError(t, err)
		assert.NotEqual(t, previous, marker)
		assert.Regexp(t, "^fission-router:[A-Z2-7]+$", marker)
		refused, err := recordRouterProcess(path)
		require.Error(t, err)
		assert.Empty(t, refused)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, marker, string(data))
		previous = marker
	}
}
