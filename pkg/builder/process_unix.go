// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package builder

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Build scripts start compilers and package managers. Cancel the process
// group so the script cannot leave those children running in the builder.
func configureBuildProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
