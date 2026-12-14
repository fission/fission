// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/dchest/uniuri"
	"github.com/go-logr/logr"

	"github.com/fission/fission/pkg/info"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/httpx"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

const (
	// supported environment variables
	envSrcPkg    string = "SRC_PKG"
	envDeployPkg string = "DEPLOY_PKG"

	// defaultBuildCommand is invoked when the request omits a buildCommand.
	defaultBuildCommand = "/build"
)

// shellMetacharacters are characters that can change the meaning of a command
// when interpreted by a shell. The builder uses os/exec which does not invoke a
// shell, so these characters can never serve a legitimate purpose in a build
// command — rejecting them up front closes off the command-injection attack
// surface even if a downstream caller ever wraps the command in `sh -c`.
const shellMetacharacters = ";|&`$()<>\n\r"

type (
	PackageBuildRequest struct {
		SrcPkgFilename string `json:"srcPkgFilename"`
		// Command for builder to run with.
		// A build command consists of commands, parameters and environment variables.
		// For now, two environment variables are supported:
		// 1. SRC_PKG: path to source package directory
		// 2. DEPLOY_PKG: path to deployment package directory
		BuildCommand string `json:"command"`
	}

	PackageBuildResponse struct {
		ArtifactFilename string `json:"artifactFilename"`
		BuildLogs        string `json:"buildLogs"`
	}

	Builder struct {
		logger           logr.Logger
		sharedVolumePath string
	}
)

func MakeBuilder(logger logr.Logger, sharedVolumePath string) *Builder {
	return &Builder{
		logger:           logger.WithName("builder"),
		sharedVolumePath: sharedVolumePath,
	}
}

// Escape embedded control characters before echoing a build line to the pod.
var buildLogReplacer = strings.NewReplacer("\r", "\\r", "\n", "\\n")

func sanitizeBuildLogLine(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	return buildLogReplacer.Replace(s)
}

// resolveBuildCommand parses a build-command string supplied by the caller.
// An empty string falls back to defaultBuildCommand with no arguments.
// A non-empty string is split on whitespace; the first token is the executable
// and the remainder are arguments. Shell metacharacters anywhere in the input
// are rejected — os/exec does not invoke a shell, so they can only ever be a
// confused-deputy attempt.
func resolveBuildCommand(cmd string) (string, []string, error) {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return defaultBuildCommand, nil, nil
	}
	if i := strings.IndexAny(cmd, shellMetacharacters); i >= 0 {
		return "", nil, fmt.Errorf("contains shell metacharacter %q", cmd[i:i+1])
	}
	parts := strings.Fields(cmd)
	return parts[0], parts[1:], nil
}

func (builder *Builder) VersionHandler(w http.ResponseWriter, r *http.Request) {
	logger := otelUtils.LoggerWithTraceID(r.Context(), builder.logger)

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, err := w.Write([]byte(info.BuildInfo().String()))
	if err != nil {
		logger.Error(err,
			"error writing response")
	}
}

func (builder *Builder) Handler(w http.ResponseWriter, r *http.Request) {
	logger := otelUtils.LoggerWithTraceID(r.Context(), builder.logger)

	if r.Method != "POST" {
		e := "method not allowed"
		logger.Info(e, "http_method", r.Method)
		builder.reply(r.Context(), w, "", fmt.Sprintf("%s: %s", e, r.Method), http.StatusMethodNotAllowed)
		return
	}

	startTime := time.Now()
	defer func() {
		elapsed := time.Since(startTime)
		logger.Info("build request complete", "elapsed_time", elapsed)
	}()

	// parse request
	body, err := io.ReadAll(r.Body)
	if err != nil {
		e := "error reading request body"
		logger.Error(err, e)
		builder.reply(r.Context(), w, "", fmt.Sprintf("%s: %s", e, err.Error()), http.StatusInternalServerError)
		return
	}
	var req PackageBuildRequest
	// Decode of JSON produced by our own client marshaler (pkg/builder/client);
	// plain v2 Unmarshal is safe (strict decoding, no RawMessage fields here).
	err = json.Unmarshal(body, &req)
	if err != nil {
		e := "error parsing json body"
		logger.Error(err, e)
		builder.reply(r.Context(), w, "", fmt.Sprintf("%s: %s", e, err.Error()), http.StatusBadRequest)
		return
	}
	// Log only the well-typed fields, not the full request struct, so an
	// attacker-controlled BuildCommand cannot inject CR/LF into a
	// non-structured logging backend before validation runs below.
	logger.Info("builder received request",
		"srcPkgFilename", req.SrcPkgFilename,
		"buildCommandLen", len(req.BuildCommand))

	logger.V(1).Info("starting build")
	srcPkgPath, err := utils.RootJoin(builder.sharedVolumePath, req.SrcPkgFilename)
	if err != nil {
		logger.Error(err, "filename", req.SrcPkgFilename)
		builder.reply(r.Context(), w, "", err.Error(), http.StatusBadRequest)
		return
	}
	deployPkgFilename := fmt.Sprintf("%s-%s", req.SrcPkgFilename, strings.ToLower(uniuri.NewLen(6)))
	deployPkgPath, err := utils.RootJoin(builder.sharedVolumePath, deployPkgFilename)
	if err != nil {
		logger.Error(err, "filename", req.SrcPkgFilename)
		builder.reply(r.Context(), w, "", err.Error(), http.StatusBadRequest)
		return
	}

	buildCmd, buildArgs, err := resolveBuildCommand(req.BuildCommand)
	if err != nil {
		logger.Error(err, "rejecting build request")
		builder.reply(r.Context(), w, "", fmt.Sprintf("error: invalid buildCommand: %s", err.Error()), http.StatusBadRequest)
		return
	}
	buildLogs, err := builder.build(r.Context(), buildCmd, buildArgs, srcPkgPath, deployPkgPath)
	if err != nil {
		e := "error building source package"
		logger.Error(err, e)

		// append error at the end of build logs
		buildLogs += fmt.Sprintf("%s: %s\n", e, err.Error())
		builder.reply(r.Context(), w, deployPkgFilename, buildLogs, http.StatusInternalServerError)
		return
	}

	builder.reply(r.Context(), w, deployPkgFilename, buildLogs, http.StatusOK)
}

func (builder *Builder) Clean(w http.ResponseWriter, r *http.Request) {
	logger := otelUtils.LoggerWithTraceID(r.Context(), builder.logger)

	if r.Method != "DELETE" {
		e := "method not allowed"
		logger.Info(e, "http_method", r.Method)
		builder.reply(r.Context(), w, "", fmt.Sprintf("%s: %s", e, r.Method), http.StatusMethodNotAllowed)
		return
	}

	startTime := time.Now()
	defer func() {
		elapsed := time.Since(startTime)
		logger.Info("clean request complete", "elapsed_time", elapsed)
	}()

	srcPkgFilename := r.URL.Query().Get("name")
	srcPkgPath, err := utils.RootJoin(builder.sharedVolumePath, srcPkgFilename)
	if err != nil {
		logger.Error(err, "rejecting clean request", "source_package", srcPkgFilename)
		builder.reply(r.Context(), w, srcPkgFilename, fmt.Sprintf("error: invalid name: %s", err.Error()), http.StatusBadRequest)
		return
	}

	logger.Info("builder received clean request", "source_package", srcPkgFilename)

	err = utils.DeleteOldPackages(srcPkgPath, envSrcPkg)
	if err != nil {
		e := "error deleting src package after build"
		logger.Error(err, e)
		builder.reply(r.Context(), w, srcPkgFilename, fmt.Sprintf("%s: %s", e, err.Error()), http.StatusInternalServerError)
		return
	}

	builder.reply(r.Context(), w, srcPkgFilename, "", http.StatusOK)
}

func (builder *Builder) reply(ctx context.Context, w http.ResponseWriter, pkgFilename string, buildLogs string, statusCode int) {
	logger := otelUtils.LoggerWithTraceID(ctx, builder.logger)
	resp := PackageBuildResponse{
		ArtifactFilename: pkgFilename,
		BuildLogs:        buildLogs,
	}

	// WriteJSON marshals before it commits the status line, so an ErrEncode
	// leaves the response untouched and the 500 fallback below still lands —
	// the client must not receive HTTP 200 with a failed body.
	err := httpx.WriteJSON(w, statusCode, resp)
	if errors.Is(err, httpx.ErrEncode) {
		e := fmt.Errorf("error encoding response body: %w", err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, err = w.Write(fmt.Appendf(nil, `{"buildLogs": "%s"}`, e.Error()))
	}
	if err != nil {
		logger.Error(err,
			"error writing response")
	}
}

func (builder *Builder) build(ctx context.Context, command string, args []string, srcPkgPath string, deployPkgPath string) (string, error) {
	logger := otelUtils.LoggerWithTraceID(ctx, builder.logger)

	cmd := exec.CommandContext(ctx, command, args...)
	configureBuildProcess(cmd)
	// A detached descendant can inherit the output pipe after the command
	// exits. Bound the time Wait spends waiting for that pipe to close.
	cmd.WaitDelay = 2 * time.Second

	fi, err := utils.RootStat(builder.sharedVolumePath, srcPkgPath)
	if err != nil {
		return "", fmt.Errorf("could not find srcPkgPath '%s': %w", srcPkgPath, err)
	}
	if fi.IsDir() {
		cmd.Dir = srcPkgPath
	} else {
		cmd.Dir = path.Dir(srcPkgPath)
	}

	// set env variables for build command
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("%s=%s", envSrcPkg, srcPkgPath),
		fmt.Sprintf("%s=%s", envDeployPkg, deployPkgPath),
	)

	// Giving both streams the same comparable writer makes os/exec use
	// one pipe and one copying goroutine. Reading the streams sequentially
	// can deadlock if stderr fills while stdout is still open.
	var output buildOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	logger.Info("building source package", "command", command)
	fmt.Println("========= START =========")
	defer fmt.Println("========= END ===========")
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("error starting cmd: %w", err)
	}
	err = cmd.Wait()
	if output.line.Len() > 0 {
		output.emit()
	}
	if err != nil {
		if ctx.Err() != nil {
			return output.logs.String(), ctx.Err()
		}
		return output.logs.String(), fmt.Errorf("error waiting for cmd %q: %w", command, err)
	}
	return output.logs.String(), nil
}

// buildOutput streams complete lines to the pod and retains the same text
// for the Package. A compiler diagnostic may span many pipe reads.
type buildOutput struct {
	line bytes.Buffer
	logs strings.Builder
}

func (o *buildOutput) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		o.line.Write(line)
		if complete {
			o.emit()
		}
		p = rest
	}
	return n, nil
}

func (o *buildOutput) emit() {
	text := sanitizeBuildLogLine(strings.TrimSuffix(o.line.String(), "\r"))
	fmt.Println(text)
	o.logs.WriteString(text)
	o.logs.WriteByte('\n')
	o.line.Reset()
}
