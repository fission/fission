// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package fetcher

import (
	"errors"
	"os"
	"syscall"
)

func tryStageLock(marker *os.File) (bool, error) {
	err := syscall.Flock(int(marker.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.ENOTSUP) {
		return false, nil
	}
	return err == nil, err
}
