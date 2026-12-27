// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package framework

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// FunctionOptions are the inputs to TestNamespace.CreateFunction.
//
// Exactly one of Code (single file), Src (zipped source package), or Pkg
// (existing Package name) must be provided. When Src is set, Entrypoint and
// BuildCmd describe how the builder produces the deploy archive. When Pkg is
// set, Env may be omitted (the package already references its env).
type FunctionOptions struct {
	// Name of the Function CR. Required.
	Name string
	// Env is the Environment name to use. Required unless Pkg is set.
	Env string
	// Code is the local file path to a single source file (e.g. hello.js).
	Code string
	// Src is the local file path to a source archive (e.g. .zip). The
	// environment must have a Builder configured.
	Src string
	// Deploy is the local file path to a *deploy* archive — already built,
	// no builder invocation. Mutually exclusive with Code/Src/Pkg.
	Deploy string
	// Pkg is the name of an existing Package CR. The Function references
	// the package by name; the env is inherited from the package.
	Pkg string
	// Entrypoint identifies the function in the source archive or package
	// (e.g. "user.main").
	Entrypoint string
	// BuildCmd is the command run by the builder (e.g. "./build.sh").
	BuildCmd string
	// FnTimeout, when > 0, is passed as `--fntimeout <n>` (seconds).
	// Sets the function's invocation timeout; default 60s.
	FnTimeout int
	// Streaming, when true, passes `--streaming` so the router streams the
	// response (SSE/chunked/WebSocket) and does not cut it at FnTimeout.
	Streaming bool
	// StreamingProtocol, when set with Streaming, passes `--streamingprotocol`
	// (auto|sse|chunked|websocket).
	StreamingProtocol string
	// StreamingMaxDuration, when > 0 with Streaming, passes
	// `--streamingmaxduration <n>` (seconds) — a hard ceiling on stream lifetime.
	StreamingMaxDuration int
	// ExposeAsMCP, when true, passes `--expose-as-mcp` so the function is
	// advertised as an MCP tool.
	ExposeAsMCP bool
	// ToolDescription, when set with ExposeAsMCP, passes `--tool-description`.
	ToolDescription string
	// ToolName, when set with ExposeAsMCP, passes `--tool-name` (overrides the
	// default <namespace>-<name>).
	ToolName string
	// ToolInputSchema, when set with ExposeAsMCP, passes `--tool-input-schema`
	// (a path to a JSON Schema file).
	ToolInputSchema string
	// ExecutorType, when set, picks the function's executor backend
	// ("poolmgr" — default — or "newdeploy").
	ExecutorType string
	// MinScale / MaxScale, when > 0, control newdeploy autoscaler bounds.
	MinScale int
	MaxScale int
	// ProvisionedConcurrency, when > 0, passes `--provisioned-concurrency <n>`
	// (RFC-0026: keep N poolmgr pods warm). Poolmgr-only; webhook rejects
	// other executor types.
	ProvisionedConcurrency int
	// ProvisionedSchedules, when set, passes `--provisioned-schedule <schedule>`
	// ProvisionedConcurrency must also be set.
	// Multiple schedules can be specified as separate --provisioned-schedule flags.
	ProvisionedSchedules []string
	// IdleTimeout, when > 0, passes `--idletimeout <n>` (seconds before an
	// idle poolmgr pod is reaped).
	IdleTimeout int
	// RetainPods, when > 0, passes `--retainpods <n>` (poolmgr warm-pod floor:
	// PoolCache.ListAvailableValue only offers a generation's pods as idle-reap
	// candidates once its live pod count exceeds this floor, so 0 — the CLI
	// default — means the idle reaper is free to drain every pod once past
	// IdleTimeout regardless of generation; RFC-0025 alias-retention extends the
	// same floor to an alias-referenced non-latest generation instead of
	// unconditionally zeroing it, so exercising that path needs RetainPods > 0).
	RetainPods int
	// TargetCPU is the CPU utilization (%) the autoscaler targets.
	TargetCPU int
	// MinCPU / MaxCPU are millicores (CLI: `--mincpu` / `--maxcpu`).
	MinCPU int
	MaxCPU int
	// MinMemory / MaxMemory are MiB (CLI: `--minmemory` / `--maxmemory`).
	MinMemory int
	MaxMemory int
	// ConfigMaps / Secrets attach a configmap or secret by name to the
	// function pods (CLI: `--configmap` / `--secret`, both repeatable).
	ConfigMaps []string
	Secrets    []string

	// EnvVars are per-function environment variables as "KEY=VALUE"
	// (CLI: `--env-var`, repeatable). RFC-0030.
	EnvVars []string
	// EnvFromSecrets / EnvFromConfigMaps project a same-namespace object into
	// the function's environment: "name" for the whole object, "name/key" for
	// one key, "name/key:ENV" to rename it (CLI: `--env-from-secret` /
	// `--env-from-configmap`, both repeatable). RFC-0030.
	EnvFromSecrets    []string
	EnvFromConfigMaps []string
	// State, when true, opts the function into the RFC-0023 keyed-state API
	// (CLI: `--state`), with the optional knobs below.
	State bool
	// StateKeyspace passes `--state-keyspace` (default: the function name).
	StateKeyspace string
	// StateMaxKeys passes `--state-max-keys` when > 0.
	StateMaxKeys int
	// StateStickySource/StateStickyName pass `--state-sticky-source` /
	// `--state-sticky-name` (sticky routing, RFC-0023 phase 3).
	StateStickySource string
	StateStickyName   string
	// Versioning, when set ("auto"|"manual"|"off"), passes `--versioning
	// <mode>` (RFC-0025 opt-in; pkg/fission-cli/cmd/function/create.go's
	// getVersioningConfig, shared by create and update).
	Versioning string
	// RetainVersions, when > 0, passes `--retain-versions <n>` alongside
	// Versioning (requires Versioning to be auto|manual). Named to disambiguate
	// from RetainPods, which retains specialized pods rather than versions.
	RetainVersions int
}

// CreateFunction creates a Function via the CLI from either Code or Src. The
// CLI also creates a backing Package with a generated name (`<fn>-<uuid>`).
// Cleanup deletes both: the Function explicitly and any Package whose name
// starts with the function name.
func (ns *TestNamespace) CreateFunction(t *testing.T, ctx context.Context, opts FunctionOptions) {
	t.Helper()
	require.NotEmpty(t, opts.Name, "FunctionOptions.Name")
	sources := 0
	if opts.Code != "" {
		sources++
	}
	if opts.Src != "" {
		sources++
	}
	if opts.Deploy != "" {
		sources++
	}
	if opts.Pkg != "" {
		sources++
	}
	require.Equalf(t, 1, sources,
		"FunctionOptions: exactly one of Code, Src, Deploy, or Pkg must be set (got %+v)", opts)
	if opts.Pkg == "" {
		require.NotEmpty(t, opts.Env, "FunctionOptions.Env required unless Pkg is set")
	}

	args := []string{"fn", "create", "--name", opts.Name}
	switch {
	case opts.Pkg != "":
		args = append(args, "--pkg", opts.Pkg)
		if opts.Entrypoint != "" {
			args = append(args, "--entrypoint", opts.Entrypoint)
		}
	case opts.Code != "":
		args = append(args, "--env", opts.Env, "--code", opts.Code)
	case opts.Deploy != "":
		args = append(args, "--env", opts.Env, "--deploy", opts.Deploy)
		if opts.Entrypoint != "" {
			args = append(args, "--entrypoint", opts.Entrypoint)
		}
	default: // Src
		args = append(args, "--env", opts.Env, "--src", opts.Src)
		if opts.Entrypoint != "" {
			args = append(args, "--entrypoint", opts.Entrypoint)
		}
		if opts.BuildCmd != "" {
			args = append(args, "--buildcmd", opts.BuildCmd)
		}
	}
	if opts.FnTimeout > 0 {
		args = append(args, "--fntimeout", strconv.Itoa(opts.FnTimeout))
	}
	if opts.Streaming {
		args = append(args, "--streaming")
		if opts.StreamingProtocol != "" {
			args = append(args, "--streamingprotocol", opts.StreamingProtocol)
		}
		if opts.StreamingMaxDuration > 0 {
			args = append(args, "--streamingmaxduration", strconv.Itoa(opts.StreamingMaxDuration))
		}
	}
	if opts.State {
		args = append(args, "--state")
		if opts.StateKeyspace != "" {
			args = append(args, "--state-keyspace", opts.StateKeyspace)
		}
		if opts.StateMaxKeys > 0 {
			args = append(args, "--state-max-keys", strconv.Itoa(opts.StateMaxKeys))
		}
		if opts.StateStickySource != "" {
			args = append(args, "--state-sticky-source", opts.StateStickySource)
		}
		if opts.StateStickyName != "" {
			args = append(args, "--state-sticky-name", opts.StateStickyName)
		}
	}
	if opts.ExposeAsMCP {
		args = append(args, "--expose-as-mcp")
		if opts.ToolDescription != "" {
			args = append(args, "--tool-description", opts.ToolDescription)
		}
		if opts.ToolName != "" {
			args = append(args, "--tool-name", opts.ToolName)
		}
		if opts.ToolInputSchema != "" {
			args = append(args, "--tool-input-schema", opts.ToolInputSchema)
		}
	}
	if opts.ExecutorType != "" {
		args = append(args, "--executortype", opts.ExecutorType)
	}
	if opts.ProvisionedConcurrency > 0 {
		args = append(args, "--provisioned-concurrency", strconv.Itoa(opts.ProvisionedConcurrency))
	}
	for _, schedule := range opts.ProvisionedSchedules {
		args = append(args, "--provisioned-schedule", schedule)
	}
	if opts.IdleTimeout > 0 {
		args = append(args, "--idletimeout", strconv.Itoa(opts.IdleTimeout))
	}
	if opts.RetainPods > 0 {
		args = append(args, "--retainpods", strconv.Itoa(opts.RetainPods))
	}
	if opts.MinScale > 0 {
		args = append(args, "--minscale", strconv.Itoa(opts.MinScale))
	}
	if opts.MaxScale > 0 {
		args = append(args, "--maxscale", strconv.Itoa(opts.MaxScale))
	}
	if opts.TargetCPU > 0 {
		args = append(args, "--targetcpu", strconv.Itoa(opts.TargetCPU))
	}
	if opts.MinCPU > 0 {
		args = append(args, "--mincpu", strconv.Itoa(opts.MinCPU))
	}
	if opts.MaxCPU > 0 {
		args = append(args, "--maxcpu", strconv.Itoa(opts.MaxCPU))
	}
	if opts.MinMemory > 0 {
		args = append(args, "--minmemory", strconv.Itoa(opts.MinMemory))
	}
	if opts.MaxMemory > 0 {
		args = append(args, "--maxmemory", strconv.Itoa(opts.MaxMemory))
	}
	for _, cm := range opts.ConfigMaps {
		args = append(args, "--configmap", cm)
	}
	for _, s := range opts.Secrets {
		args = append(args, "--secret", s)
	}
	for _, e := range opts.EnvVars {
		args = append(args, "--env-var", e)
	}
	for _, e := range opts.EnvFromSecrets {
		args = append(args, "--env-from-secret", e)
	}
	for _, e := range opts.EnvFromConfigMaps {
		args = append(args, "--env-from-configmap", e)
	}
	if opts.Versioning != "" {
		args = append(args, "--versioning", opts.Versioning)
	}
	if opts.RetainVersions > 0 {
		args = append(args, "--retain-versions", strconv.Itoa(opts.RetainVersions))
	}
	ns.CLI(t, ctx, args...)

	ns.addCleanup("function "+opts.Name, func(c context.Context) error {
		fc := ns.f.fissionClient.CoreV1()
		if err := fc.Functions(ns.Name).Delete(c, opts.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		// The CLI auto-generates a Package named `<fn>-<uuid>`. Find and delete any.
		pkgs, err := fc.Packages(ns.Name).List(c, metav1.ListOptions{})
		if err != nil {
			return err
		}
		for _, p := range pkgs.Items {
			if strings.HasPrefix(p.Name, opts.Name+"-") {
				if delErr := fc.Packages(ns.Name).Delete(c, p.Name, metav1.DeleteOptions{}); delErr != nil && !apierrors.IsNotFound(delErr) {
					return delErr
				}
			}
		}
		return nil
	})
}

// ContainerFunctionOptions are the inputs to CreateContainerFunction.
type ContainerFunctionOptions struct {
	// Name of the Function CR. Required.
	Name string
	// Image is the user container image to run. Required. It must serve HTTP
	// on Port (the container executor invokes it directly, with no env pod).
	Image string
	// Port the image listens on (CLI `--port`); default 8888 when 0.
	Port int
	// ConfigMaps attaches configmaps by name (CLI `--configmap`, repeatable).
	// Their keys are injected as env vars into the container.
	ConfigMaps []string
	// MinScale and GracePeriod use pointers because zero overrides the CLI defaults.
	MinScale    *int
	GracePeriod *int
	MaxScale    int
	IdleTimeout int
}

// CreateContainerFunction creates a container-executor function via
// `fission function run-container`. Unlike CreateFunction this needs no
// environment or package — the user image is the runtime. Cleanup deletes
// the Function.
func (ns *TestNamespace) CreateContainerFunction(t *testing.T, ctx context.Context, opts ContainerFunctionOptions) {
	t.Helper()
	require.NotEmpty(t, opts.Name, "ContainerFunctionOptions.Name")
	require.NotEmpty(t, opts.Image, "ContainerFunctionOptions.Image")

	args := []string{"fn", "run-container", "--name", opts.Name, "--image", opts.Image}
	if opts.Port > 0 {
		args = append(args, "--port", strconv.Itoa(opts.Port))
	}
	if opts.MinScale != nil {
		args = append(args, "--minscale", strconv.Itoa(*opts.MinScale))
	}
	if opts.MaxScale > 0 {
		args = append(args, "--maxscale", strconv.Itoa(opts.MaxScale))
	}
	if opts.IdleTimeout > 0 {
		args = append(args, "--idletimeout", strconv.Itoa(opts.IdleTimeout))
	}
	if opts.GracePeriod != nil {
		args = append(args, "--graceperiod", strconv.Itoa(*opts.GracePeriod))
	}
	for _, cm := range opts.ConfigMaps {
		args = append(args, "--configmap", cm)
	}
	ns.CLI(t, ctx, args...)

	ns.addCleanup("function "+opts.Name, func(c context.Context) error {
		if err := ns.f.fissionClient.CoreV1().Functions(ns.Name).Delete(c, opts.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return nil
	})
}

// WaitForFunction polls until the Function CR exists in the test namespace, or
// the timeout elapses. Use this when the CLI returns before the controller has
// processed the request.
func (ns *TestNamespace) WaitForFunction(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, err := ns.f.fissionClient.CoreV1().Functions(ns.Name).Get(ctx, name, metav1.GetOptions{})
		assert.NoErrorf(c, err, "function %q not visible in namespace %q", name, ns.Name)
	}, 30*time.Second, 500*time.Millisecond)
}

// FunctionLogs returns the combined log output of every specialized pod
// backing this function (selected by `functionName=<fnName>` label), read
// directly via the Kubernetes API. Mirrors `fission function logs --name
// <fn> --detail` for assertion purposes.
//
// We don't go through the CLI here because its `function logs` subcommand
// streams pod logs to os.Stdout, which our in-process CLI helper does not
// capture (it only routes cobra's SetOut/SetErr writers). os.Stdout
// redirection would be unsafe under t.Parallel — pulling logs via kubeClient
// is race-free and matches what the CLI would print.
//
// Pod label notes (verified from Kind 1.34 with skaffold kind-ci):
//   - poolmgr runtime pods: `environmentName=<env>`, `executorType=poolmgr`,
//     and `functionName=<fn>` once specialized.
//   - builder pods (separate deployment): `envName=<env>` (legacy label).
func (ns *TestNamespace) FunctionLogs(t *testing.T, ctx context.Context, fnName string) string {
	t.Helper()
	logs, err := ns.FunctionLogsE(t, ctx, fnName)
	require.NoErrorf(t, err, "FunctionLogs: %s", fnName)
	return logs
}

// FunctionLogsE is FunctionLogs without the fatal require: inside a polling
// closure (require.Eventually and friends) a transient apiserver error must
// surface as "retry", not fail the test from a goroutine the retry loop cannot
// recover. Per-pod stream errors are still tolerated (churned pods).
func (ns *TestNamespace) FunctionLogsE(t *testing.T, ctx context.Context, fnName string) (string, error) {
	t.Helper()
	pods, err := ns.f.kubeClient.CoreV1().Pods(ns.Name).List(ctx, metav1.ListOptions{
		LabelSelector: "functionName=" + fnName,
	})
	if err != nil {
		return "", fmt.Errorf("list pods (functionName=%s): %w", fnName, err)
	}

	fn, err := ns.f.fissionClient.CoreV1().Functions(ns.Name).Get(ctx, fnName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("get function %q: %w", fnName, err)
	}
	envName := fn.Spec.Environment.Name

	var combined strings.Builder
	for _, p := range pods.Items {
		// In poolmgr pods the function container name equals the env name.
		req := ns.f.kubeClient.CoreV1().Pods(ns.Name).GetLogs(p.Name, &corev1.PodLogOptions{Container: envName})
		stream, err := req.Stream(ctx)
		if err != nil {
			t.Logf("FunctionLogs: stream %s/%s: %v", p.Name, envName, err)
			continue
		}
		b, readErr := io.ReadAll(stream)
		_ = stream.Close()
		if readErr != nil {
			t.Logf("FunctionLogs: read %s/%s: %v", p.Name, envName, readErr)
		}
		combined.Write(b)
	}
	return combined.String(), nil
}

// GetFunction returns the live Function CR by name. Use it to assert on
// fields the controller has populated (e.g. Spec.InvokeStrategy.MinScale,
// Spec.Resources).
func (ns *TestNamespace) GetFunction(t *testing.T, ctx context.Context, fnName string) *fv1.Function {
	t.Helper()
	fn, err := ns.f.fissionClient.CoreV1().Functions(ns.Name).Get(ctx, fnName, metav1.GetOptions{})
	require.NoErrorf(t, err, "GetFunction: get function %q", fnName)
	return fn
}

// FunctionPackageName returns the auto-generated Package name backing a
// Function (Spec.Package.PackageRef.Name). Mirrors the bash one-liner:
// `kubectl get functions <fn> -o jsonpath='{.spec.package.packageref.name}'`.
//
// `fission fn update --src` patches the existing Package in place, so this
// name is *stable* across rebuilds — use Package.Status.LastUpdateTimestamp
// (see WaitForPackageRebuiltSince) to detect a rebuild instead.
func (ns *TestNamespace) FunctionPackageName(t *testing.T, ctx context.Context, fnName string) string {
	t.Helper()
	fn, err := ns.f.fissionClient.CoreV1().Functions(ns.Name).Get(ctx, fnName, metav1.GetOptions{})
	require.NoErrorf(t, err, "FunctionPackageName: get function %q", fnName)
	require.NotEmptyf(t, fn.Spec.Package.PackageRef.Name,
		"FunctionPackageName: function %q has no package reference yet", fnName)
	return fn.Spec.Package.PackageRef.Name
}
