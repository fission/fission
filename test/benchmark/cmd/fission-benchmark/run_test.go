// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/test/benchmark/pkg/harness"
	"github.com/fission/fission/test/benchmark/pkg/report"
	"github.com/fission/fission/test/benchmark/pkg/scenario"
)

type probe struct {
	name string
	run  func(context.Context)
}

func (p probe) Name() string   { return p.name }
func (p probe) Tags() []string { return nil }
func (p probe) Run(ctx context.Context, _ *harness.Scope) (report.ScenarioResult, error) {
	p.run(ctx)
	var r report.ScenarioResult
	r.Add("latency", "ms", report.Lower, 1)
	return r, nil
}

func TestScenarioTimeout(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		env := &harness.Env{ArtifactDir: dir}
		var log bytes.Buffer
		run := report.Run{RunID: "scheduled", GitSHA: "tested", StartedAt: time.Now()}
		attempts := 0
		selected := []scenario.Scenario{
			probe{"slow", func(ctx context.Context) { attempts++; <-ctx.Done() }},
			probe{"next", func(ctx context.Context) {
				require.NoError(t, ctx.Err())
				partial, err := report.ReadRun(filepath.Join(dir, "results.partial.json"))
				require.NoError(t, err)
				assert.Equal(t, run.GitSHA, partial.GitSHA)
				assert.True(t, partial.FinishedAt.IsZero())
				require.Len(t, partial.Scenarios, 1)
				assert.Equal(t, "slow", partial.Scenarios[0].Name)
				assert.Equal(t, context.DeadlineExceeded.Error(), partial.Scenarios[0].Error)
				assert.Empty(t, partial.Scenarios[0].Metrics)
			}},
		}
		require.NoError(t, runSelected(t.Context(), &log, env, selected, 2, time.Minute, &run))
		assert.Equal(t, 1, attempts)
		assert.Equal(t, time.Minute, run.FinishedAt.Sub(run.StartedAt))
		require.Len(t, run.Scenarios, 2)
		assert.Empty(t, run.Scenarios[1].Error)
		assert.Contains(t, log.String(), "starting 2/2 next")
		lower, _ := report.Trend(run)
		require.Len(t, lower, 1)
		assert.Equal(t, "next/latency", lower[0].Name)
	})
}

func TestRunCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	selected := []scenario.Scenario{
		probe{"first", func(context.Context) { cancel() }},
		probe{"second", func(context.Context) { t.Fatal("ran after cancellation") }},
	}
	var run report.Run
	require.ErrorIs(t, runSelected(ctx, io.Discard, &harness.Env{}, selected, 1, 0, &run), context.Canceled)
	assert.True(t, run.FinishedAt.IsZero())
}

func TestCheckpointWriteFailureKeepsPrevious(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "results.partial.json")
	run := report.Run{RunID: "scheduled", Scenarios: []report.ScenarioResult{{Name: "first"}}}
	require.NoError(t, checkpoint(dir, run))
	// Block the temporary write without modifying the previous snapshot.
	require.NoError(t, os.Mkdir(path+".tmp", 0o700))
	run.Scenarios = append(run.Scenarios, report.ScenarioResult{Name: "second"})
	require.Error(t, checkpoint(dir, run))
	previous, err := report.ReadRun(path)
	require.NoError(t, err)
	require.Len(t, previous.Scenarios, 1)
	assert.Equal(t, "first", previous.Scenarios[0].Name)
}
