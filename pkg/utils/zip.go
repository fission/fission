// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package utils

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mholt/archives"

	"github.com/fission/fission/pkg/utils/uuid"
)

// isZipStream sniffs whether the stream (named filename, used only for the
// extension heuristic) is a zip archive. It performs no filesystem access.
func isZipStream(ctx context.Context, filename string, r io.Reader) (bool, error) {
	result, err := archives.Zip{}.Match(ctx, filename, r)
	if err != nil {
		return false, err
	}
	return result.ByName || result.ByStream, nil
}

func IsZip(ctx context.Context, filename string) (bool, error) {
	f, err := os.Open(filename)
	if err != nil {
		return false, nil
	}
	defer f.Close()
	return isZipStream(ctx, filename, f)
}

// IsZipInRoot is IsZip confined to base: filename is opened through an os.Root
// so an attacker-influenced path cannot escape base (CWE-22). Use this on the
// server-side fetch path where the path derives from request input.
func IsZipInRoot(ctx context.Context, base, filename string) (bool, error) {
	f, err := RootOpen(base, filename)
	if err != nil {
		return false, nil
	}
	defer f.Close()
	return isZipStream(ctx, filename, f)
}

// WriteZip writes the selected entries, including the ZIP central directory.
// The caller owns out and must also check its Close result.
func WriteZip(ctx context.Context, out io.Writer, entries []archives.FileInfo) error {
	if len(entries) == 0 {
		return errors.New("no files to archive")
	}
	zw := zip.NewWriter(out)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := writeZipEntry(zw, entry); err != nil {
			return fmt.Errorf("archive %q: %w", entry.NameInArchive, err)
		}
	}
	// Small ZIPs can remain entirely buffered until this call.
	return errors.Join(zw.Close(), ctx.Err())
}

func writeZipEntry(zw *zip.Writer, entry archives.FileInfo) error {
	header, err := zip.FileInfoHeader(entry)
	if err != nil {
		return err
	}
	header.Name = entry.NameInArchive
	if entry.IsDir() {
		header.Name = strings.TrimSuffix(header.Name, "/") + "/"
	}
	dst, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	switch {
	case entry.IsDir():
		return nil
	case entry.Mode()&os.ModeSymlink != 0:
		_, err = io.WriteString(dst, entry.LinkTarget)
		return err
	case !entry.Mode().IsRegular():
		return fmt.Errorf("unsupported file mode %s", entry.Mode())
	}
	src, err := entry.Open()
	if err != nil {
		return err
	}
	n, err := io.Copy(dst, src)
	if err == nil && n != entry.Size() {
		err = errors.New("file size changed while archiving")
	}
	return errors.Join(err, src.Close())
}

// publishZip stages the complete archive in the destination directory.
// Enumerate sources before creating this file so it cannot include itself.
func publishZip(ctx context.Context, root *os.Root, dst string, entries []archives.FileInfo) error {
	tmp := filepath.Join(filepath.Dir(dst), ".fission-"+uuid.NewString()+".tmp")
	out, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = errors.Join(WriteZip(ctx, out, entries), out.Close(), ctx.Err())
	if err == nil {
		err = root.Rename(tmp, dst)
	}
	if err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	return nil
}

func MakeZipArchiveWithGlobs(ctx context.Context, targetName string, globs ...string) (string, error) {
	paths, err := FindAllGlobs(globs...)
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", fmt.Errorf("no files found for globs: %v", globs)
	}
	files := make(map[string]string, len(paths))
	for _, file := range paths {
		files[file] = ""
	}
	entries, err := archives.FilesFromDisk(ctx, nil, files)
	if err != nil {
		return "", fmt.Errorf("failed to read files from disk: %w", err)
	}
	slices.SortStableFunc(entries, func(a, b archives.FileInfo) int { return strings.Compare(a.NameInArchive, b.NameInArchive) })
	target, err := filepath.Abs(targetName)
	if err != nil {
		return "", err
	}
	if err := publishZipPath(ctx, target, entries); err != nil {
		return "", err
	}
	return target, nil
}

func publishZipPath(ctx context.Context, dst string, entries []archives.FileInfo) error {
	root, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer root.Close()
	return publishZip(ctx, root, filepath.Base(dst), entries)
}

// Archive zips one literal file or the contents of a directory.
func Archive(ctx context.Context, src, dst string) error {
	src, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(src))
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := zipSource(ctx, root, filepath.Base(src))
	if err != nil {
		return err
	}
	return publishZipPath(ctx, dst, entries)
}

// ArchiveInRoot resolves both paths within base and holds the root open
// through enumeration, file reads and publication.
func ArchiveInRoot(ctx context.Context, base, src, dst string) error {
	src, err := relUnderRoot(base, src)
	if err != nil {
		return err
	}
	dst, err = relUnderRoot(base, dst)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := zipSource(ctx, root, src)
	if err != nil {
		return err
	}
	return publishZip(ctx, root, dst, entries)
}

func zipSource(ctx context.Context, root *os.Root, src string) ([]archives.FileInfo, error) {
	tree := root.FS()
	start := filepath.ToSlash(src)
	var entries []archives.FileInfo
	err := fs.WalkDir(tree, start, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == start && d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		relative := strings.TrimPrefix(name, start+"/")
		if name == start {
			relative = d.Name()
		}
		entry := archives.FileInfo{FileInfo: info, NameInArchive: relative, Open: func() (fs.File, error) { return tree.Open(name) }}
		if info.Mode()&os.ModeSymlink != 0 {
			entry.LinkTarget, err = root.Readlink(filepath.FromSlash(name))
			if err != nil {
				return err
			}
		}
		entries = append(entries, entry)
		return nil
	})
	return entries, err
}

// Unarchive unzips the zip file at src into dst.
//
// Extraction is confined to dst through an os.Root: the archive entry name
// arrives from a user-supplied package, so a crafted name (e.g. "../../etc/x"
// or an absolute path) must not write outside dst. os.Root enforces that in the
// kernel; we also reject escaping names and symlink entries up front for a
// clear error (zip-slip / CWE-22).
func Unarchive(ctx context.Context, src string, dst string) error {
	file, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()
	return unarchiveStream(ctx, file, dst)
}

// UnarchiveInRoot is Unarchive with the source archive opened through an
// os.Root rooted at base, so a request-derived src path cannot read a file
// outside base (CWE-22). Extraction into dst is confined exactly as in
// Unarchive.
func UnarchiveInRoot(ctx context.Context, base, src, dst string) error {
	file, err := RootOpen(base, src)
	if err != nil {
		return fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()
	return unarchiveStream(ctx, file, dst)
}

// unarchiveStream extracts the zip stream file into dst. Extraction is confined
// to dst through an os.Root (see Unarchive's doc comment for the threat model).
func unarchiveStream(ctx context.Context, file io.Reader, dst string) error {
	var format archives.Zip

	// The destination must exist before we can open a root on it. Mode 0o755 is
	// required so that other containers in the same pod (running under
	// different UIDs / GIDs — fetcher sidecar at UID 10001 vs. builder
	// running as root) can read this shared /packages volume. Tighter
	// modes break cross-container access for the v2 builder flow.
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return fmt.Errorf("failed to create destination directory: %w", err)
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return fmt.Errorf("failed to open destination root: %w", err)
	}
	defer root.Close()

	return format.Extract(ctx, file, func(ctx context.Context, f archives.FileInfo) error {
		// Confine the archive entry to dst.
		name := filepath.Clean(filepath.FromSlash(f.NameInArchive))
		if name == "." {
			return nil // archive root; dst already exists
		}
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("archive entry %q escapes destination", f.NameInArchive)
		}
		// Refuse symlink entries: function packages have no need for them, and
		// they are an avenue for escaping the extraction root.
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("archive entry %q is a symlink; refusing to extract", f.NameInArchive)
		}

		// check if the file is a directory
		if f.IsDir() {
			return root.MkdirAll(name, f.Mode().Perm())
		}

		// Create the parent directory at 0o755 for the same cross-container
		// access reason as the destination root above.
		if dir := filepath.Dir(name); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("failed to create parent directory: %w", err)
			}
		}

		// Open file in archive
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("failed to open file in archive: %w", err)
		}
		defer rc.Close()

		// Create file in destination with the archive entry's mode applied
		// at create time, so a concurrent observer never sees a wider mode.
		// Same overwrite semantics as os.Create.
		destFile, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC, f.Mode().Perm())
		if err != nil {
			return fmt.Errorf("failed to create file in destination: %w", err)
		}
		defer destFile.Close()

		// Copy file contents
		_, err = io.Copy(destFile, rc)
		if err != nil {
			return fmt.Errorf("failed to copy file contents: %w", err)
		}

		return nil
	})
}
