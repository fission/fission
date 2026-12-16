// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"
	"unicode"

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

type (
	PackageBuildRequest struct {
		SrcPkgFilename string `json:"srcPkgFilename"`
		// BuildCommand selects a supported build entry point.
		BuildCommand string `json:"command"`
	}

	PackageBuildResponse struct {
		ArtifactFilename string `json:"artifactFilename"`
		BuildLogs        string `json:"buildLogs"`
	}

	Builder struct {
		logger           logr.Logger
		sharedVolumePath string
		imageCommand     string
	}
)

func MakeBuilder(logger logr.Logger, sharedVolumePath string) *Builder {
	return &Builder{
		logger:           logger.WithName("builder"),
		sharedVolumePath: sharedVolumePath,
		imageCommand:     os.Getenv("FISSION_BUILDER_COMMAND"),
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

// ResolveBuildCommand returns only fixed commands or an absolute wrapper
// approved by the Environment owner (manager) or image owner (builder).
// Never parse an RPC or Package value into an executable or argument list.
func ResolveBuildCommand(request, approved string) (string, []string, error) {
	switch request {
	case "", "/build":
		return defaultBuildCommand, nil, nil
	case "build", "/usr/local/bin/build":
		return "/usr/local/bin/build", nil, nil
	case "./build.sh":
		return "./build.sh", nil, nil
	case "sh build.sh":
		return "/bin/sh", []string{"./build.sh"}, nil
	}
	if request == approved && path.IsAbs(approved) && path.Clean(approved) == approved &&
		strings.IndexFunc(approved, unicode.IsSpace) < 0 && !strings.ContainsAny(approved, "\x00;|&`$()<>") {
		return approved, nil, nil
	}
	return "", nil, errors.New("unsupported build command: use build, /build, ./build.sh, sh build.sh or an approved absolute wrapper")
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

	if !validSourceName(req.SrcPkgFilename) {
		builder.reply(r.Context(), w, "", "error: invalid source filename", http.StatusBadRequest)
		return
	}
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

	buildCmd, buildArgs, err := ResolveBuildCommand(req.BuildCommand, builder.imageCommand)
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

	query, parseErr := url.ParseQuery(r.URL.RawQuery)
	srcPkgFilename := query.Get("name")
	if parseErr != nil || len(query["name"]) != 1 || !validVolumeName(srcPkgFilename, len(".tmp")) {
		builder.reply(r.Context(), w, "", "error: expected one source filename", http.StatusBadRequest)
		return
	}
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
		BuildLogs:        LimitBuildLog(buildLogs),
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
		// A script must belong to the source directory. Never run a
		// build.sh from the shared parent of a single-file package.
		if command == "./build.sh" || len(args) > 0 && args[0] == "./build.sh" {
			return "", errors.New("build.sh requires a source directory")
		}
		cmd.Dir = path.Dir(srcPkgPath)
	}

	// set env variables for build command
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "FISSION_BUILDER_KEY", "FISSION_BUILDER_KEY_OLD", "FISSION_INTERNAL_AUTH_SECRET", "FISSION_INTERNAL_AUTH_SECRET_OLD":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env,
		fmt.Sprintf("%s=%s", envSrcPkg, srcPkgPath),
		fmt.Sprintf("%s=%s", envDeployPkg, deployPkgPath),
	)

	// Giving both streams the same comparable writer makes os/exec use
	// one pipe and one copying goroutine. Reading the streams sequentially
	// can deadlock if stderr fills while stdout is still open.
	output := buildOutput{pod: os.Stdout}
	cmd.Stdout, cmd.Stderr = &output, &output
	logger.Info("building source package", "command", command)
	fmt.Println("========= START =========")
	defer fmt.Println("========= END ===========")
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("error starting cmd: %w", err)
	}
	err = cmd.Wait()
	if output.line.Len() > 0 {
		output.emit(true)
	}
	if err != nil {
		if ctx.Err() != nil {
			return output.tail(), ctx.Err()
		}
		return output.tail(), fmt.Errorf("error waiting for cmd %q: %w", command, err)
	}
	return output.tail(), nil
}

// The manager sends a single Package name plus a random suffix. The local
// CLI sends "src". Leave room for the deployment suffix on the same volume.
func validSourceName(name string) bool {
	return validVolumeName(name, len("-abcdef"))
}

// Older managers can stage a name that fits with .tmp but exceeds the
// artifact limit. Cleanup must still be able to remove that source.
func validVolumeName(name string, suffixBytes int) bool {
	if name == "" || len(name) > 255-suffixBytes || name[0] == '.' || name[0] == '-' {
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.' {
			continue
		}
		return false
	}
	return true
}
