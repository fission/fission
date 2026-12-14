// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !darwin

package builder

import "os/exec"

// Keep CommandContext's direct process cancellation on other platforms.
func configureBuildProcess(_ *exec.Cmd) {}
