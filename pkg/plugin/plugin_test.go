// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Reuse the test executable as a plugin. Exercise real PATH lookup and
// the metadata argument without running a freshly written shell script.
func TestMain(m *testing.M) {
	if os.Getenv("FISSION_TEST_PLUGIN_CHILD") == "1" {
		if len(os.Args) != 2 || (os.Args[1] != "--plugin" && os.Args[1] != "run") {
			os.Exit(2)
		}
		if os.Args[1] == "--plugin" {
			fmt.Println(`{"name":"foo","version":"1.0.1","aliases":["bar"],"usage":"Usage help"}`)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testPlugin(t *testing.T) *Metadata {
	t.Helper()
	dir := t.TempDir()
	md := &Metadata{Name: "foo", Version: "1.0.1", Usage: "Usage help", Aliases: []string{"bar"}, Path: filepath.Join(dir, Prefix+"foo")}
	exe, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, os.Symlink(exe, md.Path))
	t.Setenv("PATH", dir)
	t.Setenv("FISSION_TEST_PLUGIN_CHILD", "1")
	return md
}

func TestFind(t *testing.T) {
	md := testPlugin(t)
	found, err := Find(t.Context(), md.Name)
	require.NoError(t, err)
	assert.Equal(t, md, found)
}

func TestExec(t *testing.T) {
	require.NoError(t, Exec(testPlugin(t), []string{"run"}))
}

// TestMetadataDecodeLeniency pins the v1-equivalent leniency contract for
// third-party plugin metadata: case-insensitive field matching, duplicate
// keys tolerated last-wins, invalid UTF-8 substituted rather than rejected.
// If metadataDecodeOpts loses an option, this fails instead of plugins
// silently losing fields.
func TestMetadataDecodeLeniency(t *testing.T) {
	t.Parallel()

	t.Run("capitalized field names still match", func(t *testing.T) {
		t.Parallel()
		md := &Metadata{}
		require.NoError(t, json.Unmarshal([]byte(`{"Name":"hank","Version":"1.0"}`), md, metadataDecodeOpts))
		assert.Equal(t, "hank", md.Name)
		assert.Equal(t, "1.0", md.Version)
	})
	t.Run("duplicate keys last-wins", func(t *testing.T) {
		t.Parallel()
		md := &Metadata{}
		require.NoError(t, json.Unmarshal([]byte(`{"name":"a","name":"b"}`), md, metadataDecodeOpts))
		assert.Equal(t, "b", md.Name)
	})
	t.Run("invalid UTF-8 substituted not rejected", func(t *testing.T) {
		t.Parallel()
		md := &Metadata{}
		require.NoError(t, json.Unmarshal([]byte("{\"name\":\"x\xff\"}"), md, metadataDecodeOpts))
		assert.Equal(t, "x�", md.Name)
	})
}

func TestFindCanceled(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Find(ctx, "missing")
	require.ErrorIs(t, err, context.Canceled)
}
