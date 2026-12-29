// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync/atomic"

	"go.opentelemetry.io/otel"
	"golang.org/x/sync/errgroup"

	"github.com/go-logr/logr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	hmacauth "github.com/fission/fission/pkg/auth/hmac"
	"github.com/fission/fission/pkg/crd"
	"github.com/fission/fission/pkg/fetcher"
	"github.com/fission/fission/pkg/utils/httpsecurity"
	"github.com/fission/fission/pkg/utils/httpserver"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

// Options are local to one fetcher. A caller that already owns a socket
// can provide Listener instead of allocating a port before startup.
type Options struct {
	Port              string
	Listener          net.Listener
	PodInfoMountDir   string
	SharedDir         string
	SecretDir         string
	ConfigDir         string
	SpecializeOnStart bool
	SpecializePayload string
}

func Run(ctx context.Context, clientGen crd.ClientGeneratorInterface, logger logr.Logger, mgr *errgroup.Group, port string, podInfoMountDir string) error {
	opts := Options{Port: port, PodInfoMountDir: podInfoMountDir}
	flags := flag.NewFlagSet("fetcher", flag.ExitOnError)
	flags.Usage = fetcherUsage
	flags.BoolVar(&opts.SpecializeOnStart, "specialize-on-startup", false, "Flag to activate specialize process at pod startup")
	flags.StringVar(&opts.SpecializePayload, "specialize-request", "", "JSON payload for specialize request")
	flags.StringVar(&opts.SecretDir, "secret-dir", "", "Path to shared secrets directory")
	flags.StringVar(&opts.ConfigDir, "cfgmap-dir", "", "Path to shared configmap directory")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return err
	}
	opts.SharedDir = flags.Arg(0)
	if opts.SharedDir == "" {
		flags.Usage()
		return errors.New("missing arguments")
	}
	return Start(ctx, clientGen, logger, mgr, opts)
}

// Start runs a fetcher without parsing process arguments.
func Start(ctx context.Context, clientGen crd.ClientGeneratorInterface, logger logr.Logger, mgr *errgroup.Group, opts Options) error {
	var readyToServe atomic.Bool
	// Fail closed on a present-but-empty internal-auth key before the
	// specialize/fetch verifier is constructed from it.
	if err := fv1.ValidateInternalAuthEnv(); err != nil {
		return err
	}

	dir := opts.SharedDir
	if _, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) {
			err = os.MkdirAll(dir, os.ModeDir|0700)
			if err != nil {
				return fmt.Errorf("error creating directory %s: %w", dir, err)
			}
		}
	}

	shutdown, err := otelUtils.InitProvider(ctx, logger, "Fission-Fetcher")
	if err != nil {
		return fmt.Errorf("error initializing OTLP provider: %w", err)
	}
	if shutdown != nil {
		defer shutdown(ctx)
	}

	tracer := otel.Tracer("fetcher")
	ctx, span := tracer.Start(ctx, "fetcher/Run")
	defer span.End()

	f, err := fetcher.MakeFetcher(logger, clientGen, dir, opts.SecretDir, opts.ConfigDir, opts.PodInfoMountDir)
	if err != nil {
		return fmt.Errorf("error making fetcher: %w", err)
	}

	// do specialization in other goroutine to prevent blocking in newdeploy
	mgr.Go(func() error {
		if opts.SpecializeOnStart {
			var specializeReq fetcher.FunctionSpecializeRequest

			err := json.Unmarshal([]byte(opts.SpecializePayload), &specializeReq)
			if err != nil {
				logger.Error(err, "error decoding specialize request")
				return nil
			}

			code, err := f.SpecializePod(ctx, specializeReq.FetchReq, specializeReq.LoadReq)
			if err != nil {
				logger.Error(err, "error specializing function pod", "statusCode", code)
				return nil
			}
		}
		readyToServe.Store(true)
		return nil
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/fetch", f.FetchHandler)
	mux.HandleFunc("/specialize", f.SpecializeHandler)
	if len(hmacauth.DecodeKeyFromEnv(os.Getenv("FISSION_FETCHER_KEY"))) > 0 || os.Getenv("FISSION_INTERNAL_AUTH_SECRET") != "" {
		mux.HandleFunc("/specialize-env", f.SpecializeHandler)
	}
	mux.HandleFunc("/upload", f.UploadHandler)
	mux.HandleFunc("/version", f.VersionHandler)
	mux.HandleFunc("/wsevent/start", f.WsStartHandler)
	mux.HandleFunc("/wsevent/end", f.WsEndHandler)

	readinessHandler := func(w http.ResponseWriter, r *http.Request) {
		if readyToServe.Load() {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}

	mux.HandleFunc("/readiness-healthz", readinessHandler)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	logger.Info("fetcher ready to receive requests")

	// Wrap the mux with the HMAC verifier middleware. The master
	// secret (when set via FISSION_INTERNAL_AUTH_SECRET on the function
	// pod's fetcher container) is derived per-service for
	// ServiceFetcher so a leak of this fetcher's runtime memory cannot
	// forge requests on other Fission internal channels (storagesvc,
	// builder, executor, router-internal). An empty master means the
	// underlying Verifier short-circuits to pass-through, preserving
	// backwards compatibility for installs with internalAuth disabled.
	// /healthz and /readiness-healthz are bypassed so kubelet probes
	// continue to pass without signing. See
	// docs/internal-auth/00-design.md.
	vopts := hmacauth.VerifierOpts{
		SkewSec:      60,
		Bypass:       []string{"/healthz", "/readiness-healthz"},
		MaxBodyBytes: hmacauth.DefaultMaxBodyBytes,
		Logger:       logger.WithName("hmac"),
	}
	// Per-namespace tenancy: when the tenant controller has mounted a derived
	// fetcher key (FISSION_FETCHER_KEY), verify /specialize with it directly —
	// this pod then never holds the master, so a leak of its memory cannot forge
	// requests as another tenant's fetcher. Otherwise fall back to deriving the
	// ServiceFetcher key from the master (existing behaviour; empty master =
	// pass-through).
	verifier := hmacauth.VerifierFromKeyOrMaster(
		hmacauth.DecodeKeyFromEnv(os.Getenv("FISSION_FETCHER_KEY")),
		hmacauth.DecodeKeyFromEnv(os.Getenv("FISSION_FETCHER_KEY_OLD")),
		[]byte(os.Getenv("FISSION_INTERNAL_AUTH_SECRET")),
		[]byte(os.Getenv("FISSION_INTERNAL_AUTH_SECRET_OLD")),
		hmacauth.ServiceFetcher, vopts)
	// Fetcher is a pod-local sidecar with no Service; no legitimate
	// browser caller. SecurityHeaders + DenyAllCORS as defense-in-depth
	// against a hostile package running in the same pod-network namespace.
	handler := httpsecurity.SecurityHeaders(
		httpsecurity.DenyAllCORS(
			otelUtils.GetHandlerWithOTEL(verifier(mux), "fission-fetcher", otelUtils.UrlsToIgnore("/healthz", "/readiness-healthz")),
		),
	)
	httpserver.Serve(ctx, logger, mgr, httpserver.ServerOptions{Name: "fetcher", Addr: opts.Port, Listener: opts.Listener, Handler: handler})
	return nil
}

func fetcherUsage() {
	fmt.Println("Usage: fetcher [-specialize-on-startup] [-specialize-request <json>] [-secret-dir <string>] [-cfgmap-dir <string>] <shared volume path>")
}
