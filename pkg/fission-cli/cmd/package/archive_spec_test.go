// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package _package

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/fission-cli/cliwrapper/driver/dummy"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/fission-cli/cmd/spec"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	"github.com/fission/fission/pkg/fission-cli/util"
)

func TestArchiveSpecPaths(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "specs"), 0700))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "src"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "specs", "fission-deployment-config.yaml"), []byte("kind: DeploymentConfig\nname: test\nuid: example\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "src", "handler.js"), []byte("hello"), 0600))
	sibling := filepath.Join(base, "project-other")
	require.NoError(t, os.Mkdir(sibling, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(sibling, "handler.js"), []byte("wrong"), 0600))
	t.Chdir(root)
	in := dummy.TestFlagSet()
	in.SetBool(flagkey.SpecSave, true)
	save := func(path string) (string, error) {
		ar, err := CreateArchive(cmd.Client{}, in, []string{path}, false, false, "", "specs", "package-test.yaml", "default")
		if err != nil {
			return "", err
		}
		return ar.URL, nil
	}
	initial, err := save("src/*.js")
	require.NoError(t, err)
	t.Run("repeat", func(t *testing.T) {
		again, err := save("./src/*.js")
		require.NoError(t, err)
		assert.Equal(t, initial, again)
	})
	t.Run("absolute", func(t *testing.T) {
		absolute, err := save(filepath.Join(root, "src", "*.js"))
		require.NoError(t, err)
		assert.Equal(t, initial, absolute)
	})
	t.Run("sibling", func(t *testing.T) {
		_, err := save("../project-other/handler.js")
		require.Error(t, err)
	})
	t.Chdir(base)
	moved := filepath.Join(base, "moved")
	require.NoError(t, os.Rename(root, moved))
	fr, err := spec.ReadSpecs(filepath.Join(moved, "specs"), util.SPEC_IGNORE_FILE, false)
	require.NoError(t, err)
	require.Len(t, fr.ArchiveUploadSpecs, 1)
	patterns := fr.ArchiveUploadSpecs[0].IncludeGlobs
	require.Equal(t, []string{"src/*.js"}, patterns)
	paths, err := spec.MatchArchiveGlob(moved, patterns[0])
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(moved, "src", "handler.js")}, paths)
}
