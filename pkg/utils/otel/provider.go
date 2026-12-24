// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package otel

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"

	apiv1 "k8s.io/api/core/v1"

	"github.com/fission/fission/pkg/utils/metrics"
)

const (
	OtelEnvPrefix             = "OTEL_"
	OtelEndpointEnvVar        = "OTEL_EXPORTER_OTLP_ENDPOINT"
	OtelInsecureEnvVar        = "OTEL_EXPORTER_OTLP_INSECURE"
	OtelLogsEnabledEnvVar     = "OTEL_LOGS_ENABLED"
	OtelMetricsExporterEnvVar = "OTEL_METRICS_EXPORTER"
)

// OtelConfig contains validated gRPC URLs. An empty URL disables that exporter.
type OtelConfig struct {
	traces, logs, metrics string
}

func parseOtelConfig() (OtelConfig, error) {
	var cfg OtelConfig
	var err error
	if cfg.traces, err = signalEndpoint("TRACES"); err != nil {
		return cfg, err
	}
	if enabled, _ := strconv.ParseBool(os.Getenv(OtelLogsEnabledEnvVar)); enabled {
		if cfg.logs, err = signalEndpoint("LOGS"); err != nil {
			return cfg, err
		}
	}
	for exporter := range strings.SplitSeq(os.Getenv(OtelMetricsExporterEnvVar), ",") {
		if strings.TrimSpace(exporter) == "otlp" {
			cfg.metrics, err = signalEndpoint("METRICS")
			break
		}
	}
	return cfg, err
}

// A signal overrides the shared endpoint. A URL explicitly selects transport.
// Bare authorities retain Fission's plaintext default unless TLS is requested.
func signalEndpoint(signal string) (string, error) {
	prefix := "OTEL_EXPORTER_OTLP_" + signal
	key := prefix + "_ENDPOINT"
	raw := os.Getenv(key)
	if raw == "" {
		key = OtelEndpointEnvVar
		raw = os.Getenv(key)
	}
	if raw == "" {
		return "", nil
	}
	flag := prefix + "_INSECURE"
	if os.Getenv(flag) == "" {
		flag = OtelInsecureEnvVar
	}
	insecure := true
	if v := os.Getenv(flag); v != "" {
		var err error
		insecure, err = strconv.ParseBool(v)
		if err != nil {
			return "", fmt.Errorf("%s must be a boolean", flag)
		}
	}
	if !strings.Contains(raw, "://") {
		scheme := "https"
		if insecure {
			scheme = "http"
		}
		raw = scheme + "://" + raw
	}
	// Do not include the supplied URL or parser error in diagnostics.
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") ||
		(u.Path != "" && u.Path != "/") || strings.ContainsAny(raw, "?#") || strings.HasSuffix(u.Host, ":") {
		return "", fmt.Errorf("invalid gRPC collector address in %s", key)
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return "", fmt.Errorf("invalid port in %s", key)
		}
	}
	if u.Scheme == "http" && !insecure {
		return "", fmt.Errorf("%s requests plaintext but %s requires TLS", key, flag)
	}
	return u.Scheme + "://" + u.Host, nil
}

func getTraceExporter(ctx context.Context, logger logr.Logger, cfg OtelConfig) (*otlptrace.Exporter, error) {
	if cfg.traces == "" {
		logger.Info("No OTLP trace endpoint configured, skipping tracing")
		return nil, nil
	}
	return otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(cfg.traces))
}

func getLogExporter(ctx context.Context, cfg OtelConfig) (*otlploggrpc.Exporter, error) {
	if cfg.logs == "" {
		return nil, nil
	}
	return otlploggrpc.New(ctx, otlploggrpc.WithEndpointURL(cfg.logs))
}

// Initializes an OTLP exporter, and configures the corresponding trace and metric providers.
func InitProvider(ctx context.Context, logger logr.Logger, serviceName string) (func(context.Context), error) {
	res, err := resource.New(ctx,
		resource.WithAttributes(
			semconv.ServiceNameKey.String(serviceName),
		),
	)
	if err != nil {
		return nil, err
	}
	cfg, err := parseOtelConfig()
	if err != nil {
		return nil, err
	}
	traceExporter, err := getTraceExporter(ctx, logger, cfg)
	if err != nil {
		return nil, err
	}

	tpOpts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res)}
	if traceExporter != nil {
		// Pin the head sampler explicitly from OTEL_TRACES_SAMPLER (previously
		// ignored) and wrap it so failed invocations are always recorded
		// (RFC-0015): the base decides export volume for successful traces, and
		// errorExportProcessor force-exports error spans the base dropped.
		tpOpts = append(tpOpts, sdktrace.WithSampler(errorBiasedSampler{base: baseSamplerFromEnv()}))
	} else {
		// No exporter: force NeverSample so spans are non-recording. Without an
		// explicit sampler the SDK defaults to ParentBased(AlwaysSample), which
		// records a server+client span (with attributes and message events) on
		// every request that can never be exported — pure overhead on the
		// data-plane hot path. NeverSample still extracts and propagates the
		// incoming W3C trace ID (only local recording is suppressed), and
		// otelhttp metrics are sampling-independent, so the /metrics scrape is
		// unchanged.
		tpOpts = append(tpOpts, sdktrace.WithSampler(sdktrace.NeverSample()))
	}
	tracerProvider := sdktrace.NewTracerProvider(tpOpts...)

	if traceExporter != nil {
		exporter := querySafeExporter{traceExporter}
		tracerProvider.RegisterSpanProcessor(sdktrace.NewBatchSpanProcessor(exporter))
		tracerProvider.RegisterSpanProcessor(newErrorExportProcessor(exporter, logger))
	}

	otel.SetTracerProvider(tracerProvider)
	// W3C Trace Context + Baggage, set explicitly rather than via autoprop: this
	// is the chart default and the interop standard, and dropping autoprop keeps
	// the aws/b3/jaeger/ot propagator modules out of the build (RFC-0019). The
	// env-driven OTEL_PROPAGATORS selection of non-W3C propagators is the
	// documented trade-off.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	// Metrics: always register the OTel->Prometheus bridge reader against the
	// shared registry, so the /metrics scrape is byte-for-byte unchanged whether
	// or not OTLP push is configured. When OTEL_METRICS_EXPORTER selects otlp,
	// also attach an OTLP periodic reader so metrics push natively alongside the
	// scrape (RFC-0019 ph4). SetMeterProvider wires every metric instrument
	// created at package-init time via the global provider's delegation (the
	// same mechanism as SetTracerProvider above).
	metricReader, err := getMetricReader(ctx, cfg)
	if err != nil {
		return nil, err
	}
	// Enable exemplar storage only when a trace exporter is configured —
	// exemplars are unreachable without exported traces, and the SDK otherwise
	// allocates a per-series reservoir that costs router heap at cardinality.
	meterProvider, err := metrics.NewMeterProvider(res, metrics.Registry, traceExporter != nil, metricReader)
	if err != nil {
		return nil, err
	}
	otel.SetMeterProvider(meterProvider)

	// Control-plane OTLP log push (RFC-0016 phase 4): when an OTLP endpoint is
	// configured, stand up a LoggerProvider and register it globally so the zap
	// bridge in loggerfactory pushes control-plane logs (carrying trace_id) as
	// OTLP records. Inert when the endpoint is unset (the global stays no-op).
	var loggerProvider *sdklog.LoggerProvider
	logExporter, err := getLogExporter(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if logExporter != nil {
		loggerProvider = sdklog.NewLoggerProvider(
			sdklog.WithResource(res),
			sdklog.WithProcessor(sdklog.NewBatchProcessor(logExporter)),
		)
		otel.SetLoggerProvider(loggerProvider)
	}

	// Shutdown will flush any remaining spans/logs and shut down the exporters.
	return func(ctx context.Context) {
		if ctx.Err() != nil {
			// if the context is already cancelled, create a new one with a timeout of 30 seconds
			ctxwithTimeout, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			ctx = ctxwithTimeout
		}
		err := tracerProvider.Shutdown(ctx)
		if err != nil {
			logger.Error(err, "error shutting down trace provider")
		}
		if err = meterProvider.Shutdown(ctx); err != nil {
			logger.Error(err, "error shutting down meter provider")
		}
		if loggerProvider != nil {
			if err = loggerProvider.Shutdown(ctx); err != nil {
				logger.Error(err, "error shutting down logger provider")
			}
		}
	}, nil
}

// OtelEnvForContainer returns a list of environment variables
// for the container, which start with prefix OTEL_
func OtelEnvForContainer() []apiv1.EnvVar {
	otelEnvs := []apiv1.EnvVar{}
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, OtelEnvPrefix) {
			pair := strings.SplitN(e, "=", 2)
			otelEnvs = append(otelEnvs, apiv1.EnvVar{
				Name:  pair[0],
				Value: pair[1],
			})

		}
	}
	return otelEnvs
}
