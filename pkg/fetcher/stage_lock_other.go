// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !darwin

package fetcher

import "os"

// Leave unmarked stages alone when the platform has no supported lock.
func tryStageLock(*os.File) (bool, error) { return false, nil }

func releaseStage(marker *os.File) error { return marker.Close() }
