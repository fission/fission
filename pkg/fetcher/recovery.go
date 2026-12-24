// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	stagePrefix = ".fission-fetch-v1-"
	stageMarker = ".fetch-owner"
)

// markStage holds the lock from before the first payload write through
// removal of the stage. An incomplete marker never authorizes cleanup.
func markStage(stage string) (*os.File, error) {
	marker, err := os.OpenFile(filepath.Join(stage, stageMarker), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	locked, err := tryStageLock(marker)
	if err != nil || !locked {
		return nil, errors.Join(err, marker.Close())
	}
	if _, err := marker.WriteString(filepath.Base(stage)); err != nil {
		return nil, errors.Join(err, releaseStage(marker))
	}
	return marker, nil
}

// recoverStages runs once before serving requests. Only a marked, unlocked
// directory directly under the shared volume is eligible. Older fetchers
// had no ownership marker, so their scratch directories must be left alone.
func recoverStages(volume string) error {
	root, err := os.OpenRoot(volume)
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	var failures error
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), stagePrefix) {
			continue
		}
		if err := recoverStage(root, entry.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = errors.Join(failures, fmt.Errorf("recovering %s: %w", entry.Name(), err))
		}
	}
	return failures
}

func recoverStage(root *os.Root, name string) (result error) {
	path := filepath.Join(name, stageMarker)
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(name)) {
		return err
	}
	marker, err := root.Open(path)
	if err != nil {
		return err
	}
	locked, err := tryStageLock(marker)
	if err != nil || !locked {
		return errors.Join(err, marker.Close())
	}
	defer func() { result = errors.Join(result, releaseStage(marker)) }()
	buf := make([]byte, len(name))
	if _, err := io.ReadFull(marker, buf); err != nil || string(buf) != name {
		return err
	}
	return cleanStage(root, name, marker)
}

// Remove payloads before the marker so another restart can finish cleanup.
// Never recursively delete the staging directory itself or unrelated files.
func cleanStage(root *os.Root, name string, marker *os.File) error {
	before, err := root.Lstat(name)
	if err != nil || !before.IsDir() {
		return err
	}
	stage, err := root.OpenRoot(name)
	if err != nil {
		return err
	}
	defer stage.Close()
	if marker != nil {
		info, err := marker.Stat()
		if err != nil {
			return err
		}
		current, err := stage.Lstat(stageMarker)
		if err != nil || !os.SameFile(info, current) {
			return err
		}
	}
	if err := errors.Join(stage.RemoveAll("archive.tmp"), stage.RemoveAll("unpacked")); err != nil {
		return err
	}
	if err := stage.Remove(stageMarker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	after, err := root.Lstat(name)
	if err != nil || !os.SameFile(before, after) {
		return err
	}
	return root.Remove(name)
}
