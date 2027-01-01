// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/fission/fission/test/benchmark/pkg/harness"
	"github.com/fission/fission/test/benchmark/pkg/report"
	"github.com/fission/fission/test/benchmark/pkg/scenario"
)

func runCmd() *cobra.Command {
	var (
		scenariosCSV, tagsCSV                       string
		apiCallCounts                               bool
		kubeconfig, fissionNS, workNS               string
		routerURL, routerInternalURL, prometheusURL string
		pprofCSV, artifactDir, configPath, outPath  string
		runID, fissionVersion, k8sVersion, gitSHA   string
		duration, warmup, scenarioTimeout           time.Duration
		concurrency, coldIterations, poolsize       int
		repetitions                                 int
		upgradeCmd                                  string
	)

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run benchmark scenarios against a cluster and write results JSON",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if scenarioTimeout < 0 {
				return fmt.Errorf("--scenario-timeout must be nonnegative")
			}

			params, err := loadParams(configPath)
			if err != nil {
				return err
			}
			// Flag overrides take precedence over the config file.
			if duration > 0 {
				params.WarmDuration = scenario.Duration(duration)
			}
			if warmup > 0 {
				params.WarmWarmup = scenario.Duration(warmup)
			}
			if concurrency > 0 {
				params.WarmConcurrency = concurrency
			}
			if coldIterations > 0 {
				params.ColdIterations = coldIterations
			}
			if poolsize > 0 {
				params.Poolsize = poolsize
			}
			if repetitions > 0 {
				params.Repetitions = repetitions
			}
			if upgradeCmd != "" {
				params.UpgradeCmd = upgradeCmd
			}

			selected := scenario.Select(scenario.BuildAll(params), splitCSV(scenariosCSV), splitCSV(tagsCSV))
			if len(selected) == 0 {
				return fmt.Errorf("no scenarios selected")
			}
			if runID == "" {
				runID = fmt.Sprintf("run-%d", time.Now().Unix())
			}

			env, err := harness.New(ctx, harness.Config{
				Kubeconfig:        kubeconfig,
				FissionNamespace:  fissionNS,
				WorkNamespace:     workNS,
				RouterURL:         routerURL,
				RouterInternalURL: routerInternalURL,
				PrometheusURL:     prometheusURL,
				APICallCounts:     apiCallCounts,
				PprofTargets:      parsePprofTargets(pprofCSV),
				ArtifactDir:       artifactDir,
				RunID:             runID,
			})
			if err != nil {
				return err
			}
			if k8sVersion == "" {
				k8sVersion = env.Clients.ServerVersion()
			}

			fmt.Fprintf(os.Stderr, "running %d scenario(s): %v\n", len(selected), scenario.Names(selected))
			run := report.Run{RunID: env.RunID, StartedAt: time.Now(), FissionVersion: fissionVersion, K8sVersion: k8sVersion, GitSHA: gitSHA}
			if err := runSelected(ctx, cmd.ErrOrStderr(), env, selected, params.Repetitions, scenarioTimeout, &run); err != nil {
				return err
			}

			if outPath == "" {
				outPath = "results.json"
			}
			if err := report.WriteRun(outPath, run); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "wrote %s\n", outPath)
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&scenariosCSV, "scenarios", "", "comma-separated scenario names (default: all)")
	f.StringVar(&tagsCSV, "tags", "", "comma-separated tags to select (e.g. smoke,latency)")
	f.StringVar(&kubeconfig, "kubeconfig", "", "path to kubeconfig (default: KUBECONFIG/in-cluster)")
	f.StringVar(&fissionNS, "fission-namespace", "fission", "Fission control-plane namespace")
	f.StringVar(&workNS, "namespace", "default", "namespace for benchmark resources")
	f.StringVar(&routerURL, "router-url", "http://127.0.0.1:8888", "public router base URL")
	f.StringVar(&routerInternalURL, "router-internal-url", "http://127.0.0.1:8889", "router internal listener base URL")
	f.BoolVar(&apiCallCounts, "api-call-counts", false, "read router, executor and buildermgr metrics via the Kubernetes pod proxy at scenario boundaries")
	f.StringVar(&prometheusURL, "prometheus-url", "", "Prometheus base URL for server-side capture (optional)")
	f.StringVar(&pprofCSV, "pprof", "", "pprof targets, e.g. router=http://127.0.0.1:6060,executor=http://127.0.0.1:6061")
	f.StringVar(&artifactDir, "artifact-dir", "", "directory for pprof/range-query dumps (optional)")
	f.StringVar(&configPath, "config", "", "scenario params YAML (optional)")
	f.StringVar(&outPath, "out", "results.json", "results JSON output path")
	f.StringVar(&runID, "run-id", "", "run identifier (default: run-<unix>)")
	f.StringVar(&fissionVersion, "fission-version", "", "Fission version label for the results")
	f.StringVar(&k8sVersion, "k8s-version", "", "Kubernetes version label (default: discovered)")
	f.StringVar(&gitSHA, "git-sha", "", "git commit label for the results")
	f.DurationVar(&scenarioTimeout, "scenario-timeout", 0, "time limit per scenario including repetitions (0 disables the limit)")
	f.DurationVar(&duration, "duration", 0, "measured window for load scenarios (overrides config)")
	f.DurationVar(&warmup, "warmup", 0, "warm-up window discarded before measuring (overrides config)")
	f.IntVar(&concurrency, "concurrency", 0, "warm-path concurrency (overrides config)")
	f.IntVar(&coldIterations, "cold-iterations", 0, "cold-start iterations (overrides config)")
	f.IntVar(&repetitions, "repetitions", 0, "re-run each scenario N times and report per-metric medians (overrides config)")
	f.IntVar(&poolsize, "poolsize", 0, "environment pool size (overrides config)")
	f.StringVar(&upgradeCmd, "upgrade-cmd", "", "shell command upgrade-under-load executes mid-load (the scenario exists only when set)")
	return cmd
}

// Save completed scenarios separately from the report used for gating and trends.
// A hard CI timeout can interrupt a later scenario or its cleanup.
func runSelected(ctx context.Context, log io.Writer, env *harness.Env, selected []scenario.Scenario, repetitions int, timeout time.Duration, run *report.Run) error {
	for i, s := range selected {
		if err := ctx.Err(); err != nil {
			return err
		}
		fmt.Fprintf(log, "starting %d/%d %s\n", i+1, len(selected), s.Name())
		start := time.Now()
		child := ctx
		var cancel context.CancelFunc
		if timeout > 0 {
			child, cancel = context.WithTimeout(ctx, timeout)
		}
		result := scenario.RunScenario(child, env, s, repetitions)
		if cancel != nil {
			cancel()
		}
		run.Scenarios = append(run.Scenarios, result)
		fmt.Fprintf(log, "finished %s in %s (skipped=%t error=%q)\n", s.Name(), time.Since(start).Round(time.Millisecond), result.Skipped, result.Error)
		if err := ctx.Err(); err != nil {
			return err
		}
		if env.ArtifactDir != "" && i+1 < len(selected) {
			if err := checkpoint(env.ArtifactDir, *run); err != nil {
				return fmt.Errorf("save benchmark progress: %w", err)
			}
		}
	}
	run.FinishedAt = time.Now()
	return nil
}

func checkpoint(dir string, run report.Run) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, "results.partial.json")
	tmp := path + ".tmp"
	if err := report.WriteRun(tmp, run); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
