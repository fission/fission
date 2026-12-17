// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package framework

import (
	"strings"
	"testing"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
)

// The CLI helpers change process-wide environment variables and stdout.
func TestCLIOverrideLogging(t *testing.T) {
	var logs strings.Builder
	logger := funcr.NewJSON(func(line string) { logs.WriteString(line) }, funcr.Options{})
	ns := &TestNamespace{Name: "default", f: &Framework{logger: logger}}
	env := map[string]string{"FISSION_INTERNAL_AUTH_SECRET": "override-marker", "OTHER": "second-marker"}
	for name, run := range map[string]func(){
		"CLIWithEnv":       func() { ns.CLIWithEnv(t, t.Context(), env, "--help") },
		"CLICaptureStdout": func() { ns.CLICaptureStdoutWithEnv(t, t.Context(), env, "--help") },
	} {
		logs.Reset()
		run()
		assert.Contains(t, logs.String(), name)
		for _, value := range env {
			assert.NotContains(t, logs.String(), value)
		}
	}
}
