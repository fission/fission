// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/fission-cli/cmd/spec/types"
)

func applyTestArchive(t *testing.T, aus types.ArchiveUploadSpec) (fv1.Archive, error) {
	t.Helper()
	fr := &FissionResources{ArchiveUploadSpecs: []types.ArchiveUploadSpec{aus}, Packages: []fv1.Package{{Spec: fv1.PackageSpec{Source: fv1.Archive{URL: ARCHIVE_URL_PREFIX + aus.Name}}}}}
	err := applyArchives(fakeInput{ctx: t.Context()}, cmd.Client{}, "specs", fr, nil, true)
	return fr.Packages[0].Spec.Source, err
}

func TestArchiveSelection(t *testing.T) {
	root := t.TempDir()
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	for _, name := range []string{"src/main.js", "src/local.cfg", "src/cache/output", "src/nested/lib.js", "src/nested/temp.cfg", "skip.txt", "skip.txt.bak"} {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
		require.NoError(t, os.WriteFile(path, []byte(name), 0600))
	}
	aus := types.ArchiveUploadSpec{Name: "files", RootDir: root, IncludeGlobs: []string{"src", "skip*"}, ExcludeGlobs: []string{"skip.txt", "src/*.cfg", "src/cache", "src/nested/*.cfg"}}
	ar, err := applyTestArchive(t, aus)
	require.NoError(t, err)
	z, err := zip.NewReader(bytes.NewReader(ar.Literal), int64(len(ar.Literal)))
	require.NoError(t, err)
	var names []string
	for _, f := range z.File {
		if !f.FileInfo().IsDir() {
			names = append(names, f.Name)
		}
	}
	assert.ElementsMatch(t, []string{"src/main.js", "src/nested/lib.js", "skip.txt.bak"}, names)
	aus.IncludeGlobs = []string{"skip*", "src/main.js", "src"}
	repeated, err := applyTestArchive(t, aus)
	require.NoError(t, err)
	assert.Equal(t, ar.Literal, repeated.Literal)

	fr := &FissionResources{ArchiveUploadSpecs: []types.ArchiveUploadSpec{aus, aus}}
	err = applyArchives(fakeInput{ctx: t.Context()}, cmd.Client{}, "specs", fr, nil, true)
	require.ErrorContains(t, err, "duplicate archive name")
	entries, err := os.ReadDir(temp)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestArchiveSelectionInvalid(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.js"), []byte("a"), 0600))
	for _, tc := range []struct {
		name             string
		include, exclude []string
	}{
		{"empty", nil, nil},
		{"blank", []string{""}, nil},
		{"all excluded", []string{"*.js"}, []string{"a.js"}},
		{"directory contents excluded", []string{"."}, []string{"a.js"}},
		{"bad exclusion", []string{"*.js"}, []string{"["}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.NotPanics(t, func() {
				_, err := applyTestArchive(t, types.ArchiveUploadSpec{Name: "files", RootDir: root, IncludeGlobs: tc.include, ExcludeGlobs: tc.exclude})
				require.Error(t, err)
			})
		})
	}
}

func TestArchiveSelectionRoot(t *testing.T) {
	root := t.TempDir()
	t.Chdir(t.TempDir())
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	_, err := w.Create("other")
	require.NoError(t, err)
	require.NoError(t, w.Close())
	require.NoError(t, os.WriteFile("input.zip", buf.Bytes(), 0600))
	source := filepath.Join(root, "input.zip")
	want := []byte("from the spec root")
	require.NoError(t, os.WriteFile(source, want, 0600))
	ar, err := applyTestArchive(t, types.ArchiveUploadSpec{Name: "file", RootDir: root, IncludeGlobs: []string{"input.zip"}})
	require.NoError(t, err)
	assert.Equal(t, want, ar.Literal)
	assert.FileExists(t, source)
}

func TestArchiveSelectionLarge(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source := filepath.Join(root, "data")
	require.NoError(t, os.WriteFile(source, make([]byte, fv1.ArchiveLiteralSizeLimit), 0600))
	aus := types.ArchiveUploadSpec{Name: "large", RootDir: root, IncludeGlobs: []string{"."}}
	ar, err := applyTestArchive(t, aus)
	require.NoError(t, err)
	assert.Equal(t, fv1.ArchiveTypeUrl, ar.Type)
	assert.NotEmpty(t, ar.Checksum.Sum)
	require.NotEmpty(t, ar.URL)
	assert.NoFileExists(t, ar.URL)

	aus.IncludeGlobs = []string{source}
	ar, err = applyTestArchive(t, aus)
	require.NoError(t, err)
	assert.Equal(t, source, ar.URL)
	assert.FileExists(t, source)
}

func TestArchiveSelectionLiteralRoot(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	for _, name := range []string{"project[1]", "project1"} {
		root := filepath.Join(base, name)
		require.NoError(t, os.Mkdir(root, 0700))
		require.NoError(t, os.WriteFile(filepath.Join(root, "file.js"), []byte(name), 0600))
	}
	specDir := filepath.Join(base, "project[1]", "specs")
	fr := &FissionResources{
		ArchiveUploadSpecs: []types.ArchiveUploadSpec{{Name: "file", IncludeGlobs: []string{"*.js"}}},
		Packages:           []fv1.Package{{Spec: fv1.PackageSpec{Source: fv1.Archive{URL: ARCHIVE_URL_PREFIX + "file"}}}},
	}
	require.NoError(t, applyArchives(fakeInput{ctx: t.Context()}, cmd.Client{}, specDir, fr, nil, true))
	assert.Equal(t, "project[1]", string(fr.Packages[0].Spec.Source.Literal))
}
