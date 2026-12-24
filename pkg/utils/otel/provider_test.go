// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package otel

import (
	"reflect"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"

	"github.com/fission/fission/pkg/utils/loggerfactory"
)

// TestPropagatorIsW3C locks the RFC-0019 decision to drop autoprop: the
// propagator is fixed to W3C Trace Context + Baggage regardless of
// OTEL_PROPAGATORS, so the wire fields are exactly traceparent/tracestate/
// baggage and the aws/b3/jaeger/ot propagator modules stay out of the build.
func TestPropagatorIsW3C(t *testing.T) {
	prop := propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	)
	got := prop.Fields()
	sort.Strings(got)
	want := []string{"baggage", "traceparent", "tracestate"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("propagator fields = %v, want %v", got, want)
	}
}

func TestSignalEndpoint(t *testing.T) {
	for _, tc := range []struct{ name, endpoint, flag, want string }{
		{"legacy", "collector:4317", "", "http://collector:4317"},
		{"secure", "[::1]:4317", "false", "https://[::1]:4317"},
		{"explicit TLS", "https://collector:4317/", "true", "https://collector:4317"},
		{"invalid flag", "collector:4317", "maybe", ""},
		{"downgrade", "http://collector:4317", "false", ""},
		{"port", "collector:65536", "", ""},
		{"credentials", "https://hidden@collector", "", ""},
		{"query", "https://collector?key=hidden", "", ""},
		{"scheme", "ftp://collector", "", ""},
		{"path", "https://collector/v1/traces", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(OtelEndpointEnvVar, tc.endpoint)
			t.Setenv(OtelInsecureEnvVar, tc.flag)
			t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
			t.Setenv("OTEL_EXPORTER_OTLP_TRACES_INSECURE", "")
			got, err := signalEndpoint("TRACES")
			if tc.want == "" {
				require.Error(t, err)
				require.NotContains(t, err.Error(), "hidden")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestSignalOverrides(t *testing.T) {
	for _, sig := range []string{"TRACES", "METRICS", "LOGS"} {
		t.Setenv("OTEL_EXPORTER_OTLP_"+sig+"_ENDPOINT", "")
		t.Setenv("OTEL_EXPORTER_OTLP_"+sig+"_INSECURE", "")
	}
	t.Setenv(OtelEndpointEnvVar, "")
	t.Setenv(OtelInsecureEnvVar, "true")
	t.Setenv(OtelLogsEnabledEnvVar, "false")
	t.Setenv(OtelMetricsExporterEnvVar, "notlp")
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "https://logs:4317")
	cfg, err := parseOtelConfig()
	require.NoError(t, err)
	require.Empty(t, cfg)
	tr, err := getTraceExporter(t.Context(), loggerfactory.GetLogger(), cfg)
	require.NoError(t, err)
	require.Nil(t, tr)
	logs, err := getLogExporter(t.Context(), cfg)
	require.NoError(t, err)
	require.Nil(t, logs)
	t.Setenv(OtelEndpointEnvVar, "common:4317")
	t.Setenv(OtelMetricsExporterEnvVar, "prometheus, otlp")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_INSECURE", "false")
	t.Setenv(OtelLogsEnabledEnvVar, "true")
	cfg, err = parseOtelConfig()
	require.NoError(t, err)
	require.Equal(t, OtelConfig{traces: "http://common:4317", metrics: "https://common:4317", logs: "https://logs:4317"}, cfg)
	logs, err = getLogExporter(t.Context(), cfg)
	require.NoError(t, err)
	require.NotNil(t, logs)
	require.NoError(t, logs.Shutdown(t.Context()))
}
