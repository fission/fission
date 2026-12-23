// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mholt/archives"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	pkgutil "github.com/fission/fission/pkg/fission-cli/cmd/package/util"
	"github.com/fission/fission/pkg/fission-cli/cmd/spec/types"
	"github.com/fission/fission/pkg/utils"
)

// Keep generated files until apply finishes uploading or comparing checksums.
// Single-file inputs belong to the caller and never enter this list.
type archiveTemps []string

func (temps *archiveTemps) cleanup() {
	for _, name := range *temps {
		_ = os.Remove(name)
	}
}

// MatchArchiveGlob expands only the pattern. The project directory can
// itself contain glob characters, including brackets.
func MatchArchiveGlob(root, pattern string) ([]string, error) {
	if pattern == "" {
		return nil, errors.New("empty archive pattern")
	}
	// Preserve existing hand-written specs that reference paths outside root.
	if root == "" || filepath.IsAbs(pattern) {
		return utils.FindAllGlobs(pattern)
	}
	if !filepath.IsLocal(pattern) {
		return utils.FindAllGlobs(filepath.Join(root, pattern))
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	matches, err := fs.Glob(os.DirFS(root), filepath.ToSlash(filepath.Clean(pattern)))
	if err != nil {
		return nil, fmt.Errorf("invalid glob %q: %w", pattern, err)
	}
	for i, name := range matches {
		matches[i] = filepath.Join(root, filepath.FromSlash(name))
	}
	return matches, nil
}

func archiveMatches(root string, patterns []string) (map[string]bool, error) {
	matches := make(map[string]bool)
	for _, pattern := range patterns {
		paths, err := MatchArchiveGlob(root, pattern)
		if err != nil {
			return nil, err
		}
		for _, path := range paths {
			matches[path] = true
		}
	}
	return matches, nil
}

func archiveExcluded(path string, excluded map[string]bool) bool {
	for {
		if excluded[path] {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

func (temps *archiveTemps) pack(ctx context.Context, roots []string, excluded map[string]bool) (string, error) {
	var files []archives.FileInfo
	seen := make(map[string]bool)
	hasFile := false
	for _, root := range roots {
		if seen[root] {
			continue
		}
		// FilesFromDisk puts each root's basename at the top of the ZIP.
		entries, err := archives.FilesFromDisk(ctx, nil, map[string]string{root: ""})
		if err != nil {
			return "", err
		}
		for _, entry := range entries {
			path := filepath.Join(filepath.Dir(root), filepath.FromSlash(entry.NameInArchive))
			if archiveExcluded(path, excluded) {
				continue
			}
			seen[path] = true
			files = append(files, entry)
			hasFile = hasFile || !entry.IsDir()
		}
	}
	if !hasFile {
		return "", errors.New("archive is empty")
	}
	slices.SortFunc(files, func(a, b archives.FileInfo) int {
		return strings.Compare(a.NameInArchive, b.NameInArchive)
	})
	for i := 1; i < len(files); i++ {
		if files[i-1].NameInArchive == files[i].NameInArchive {
			return "", fmt.Errorf("duplicate archive path %q", files[i].NameInArchive)
		}
	}
	out, err := os.CreateTemp("", "fission-archive-*.zip")
	if err != nil {
		return "", err
	}
	*temps = append(*temps, out.Name())
	err = errors.Join(utils.WriteZip(ctx, out, files), out.Close())
	return out.Name(), err
}

func (temps *archiveTemps) localArchiveFromSpec(ctx context.Context, specDir string, aus *types.ArchiveUploadSpec) (*fv1.Archive, error) {
	root := aus.RootDir
	if root == "" {
		root = filepath.Join(specDir, "..")
	}
	included, err := archiveMatches(root, aus.IncludeGlobs)
	if err != nil {
		return nil, fmt.Errorf("archive %q include: %w", aus.Name, err)
	}
	excluded, err := archiveMatches(root, aus.ExcludeGlobs)
	if err != nil {
		return nil, fmt.Errorf("archive %q exclude: %w", aus.Name, err)
	}
	for path := range included {
		if archiveExcluded(path, excluded) {
			delete(included, path)
		}
	}
	if len(included) == 0 {
		return nil, fmt.Errorf("archive %q is empty", aus.Name)
	}
	roots := slices.Sorted(maps.Keys(included))
	archiveFileName := roots[0]
	info, err := os.Stat(archiveFileName)
	if err != nil {
		return nil, err
	}
	if len(roots) > 1 || info.IsDir() {
		archiveFileName, err = temps.pack(ctx, roots, excluded)
		if err != nil {
			return nil, fmt.Errorf("archive %q: %w", aus.Name, err)
		}
	}

	size, err := utils.FileSize(archiveFileName)
	if err != nil {
		return nil, err
	}

	// figure out if we're making a literal or a URL-based archive
	if size < fv1.ArchiveLiteralSizeLimit {
		contents, err := pkgutil.GetContents(archiveFileName)
		if err != nil {
			return nil, err
		}
		return &fv1.Archive{
			Type:    fv1.ArchiveTypeLiteral,
			Literal: contents,
		}, nil
	} else {
		// checksum
		csum, err := utils.GetFileChecksum(archiveFileName)
		if err != nil {
			return nil, fmt.Errorf("failed to calculate archive checksum for %v (%v): %v", aus.Name, archiveFileName, err)
		}

		// archive object
		return &fv1.Archive{
			Type: fv1.ArchiveTypeUrl,
			// we should be actually be adding a "file://" prefix, but this archive is only an
			// intermediate step, so just the path works fine.
			URL:      archiveFileName,
			Checksum: *csum,
		}, nil

	}
}
