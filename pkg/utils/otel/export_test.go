// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package otel

import (
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

type traceSink struct {
	collector.UnimplementedTraceServiceServer
	requests chan *collector.ExportTraceServiceRequest
}

func (s *traceSink) Export(_ context.Context, req *collector.ExportTraceServiceRequest) (*collector.ExportTraceServiceResponse, error) {
	s.requests <- req
	return &collector.ExportTraceServiceResponse{}, nil
}

func TestTraceTLSAndShutdown(t *testing.T) {
	certServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer certServer.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certServer.Certificate().Raw}), 0600))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(certServer.TLS.Clone())))
	defer srv.Stop()
	sink := &traceSink{requests: make(chan *collector.ExportTraceServiceRequest, 2)}
	collector.RegisterTraceServiceServer(srv, sink)
	go func() { _ = srv.Serve(listener) }()
	t.Setenv(OtelEndpointEnvVar, "https://"+listener.Addr().String())
	t.Setenv(OtelInsecureEnvVar, "true")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_INSECURE", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", "")
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", "")
	cfg, err := parseOtelConfig()
	require.NoError(t, err)
	untrusted, err := getTraceExporter(t.Context(), logr.Discard(), cfg)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	require.Error(t, untrusted.ExportSpans(ctx, []sdktrace.ReadOnlySpan{tracetest.SpanStub{Name: "untrusted"}.Snapshot()}))
	require.NoError(t, untrusted.Shutdown(t.Context()))
	require.Empty(t, sink.requests)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", ca)
	trusted, err := getTraceExporter(t.Context(), logr.Discard(), cfg)
	require.NoError(t, err)
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(querySafeExporter{trusted}, sdktrace.WithBatchTimeout(time.Hour)))
	_, span := tp.Tracer("test").Start(t.Context(), "pending")
	span.SetAttributes(attribute.String("url.query", "key=hidden"), attribute.String("url.full", "https://example.org/index?key=hidden"), attribute.String("http.route", "/index"))
	span.End()
	flush, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	require.NoError(t, tp.Shutdown(flush))
	require.Len(t, sink.requests, 1)
	req := <-sink.requests
	require.NotContains(t, req.String(), "hidden")
	require.Contains(t, req.String(), "https://example.org/index")
	require.Contains(t, req.String(), "http.route")
}

func TestStripQuery(t *testing.T) {
	t.Parallel()
	original := []attribute.KeyValue{attribute.String("http.target", "/x?a=b"), attribute.String("url.query", "a=b"), attribute.String("http.url", "http://host/x?a=b")}
	cleaned := stripQuery(original)
	require.Equal(t, []attribute.KeyValue{attribute.String("http.target", "/x"), attribute.String("http.url", "http://host/x")}, cleaned)
	require.Equal(t, "/x?a=b", original[0].Value.AsString())
	require.Nil(t, stripQuery(cleaned))
}
