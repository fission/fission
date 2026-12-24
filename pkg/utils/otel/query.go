// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package otel

import (
	"context"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// otelhttp records arbitrary query parameters. Both normal and error-only
// exports must omit them, without changing requests or SDK-owned spans.
type querySafeExporter struct{ sdktrace.SpanExporter }

type sanitizedSpan struct {
	sdktrace.ReadOnlySpan
	attrs []attribute.KeyValue
}

func (s sanitizedSpan) Attributes() []attribute.KeyValue { return s.attrs }

func (e querySafeExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	out := spans
	copied := false
	for i, span := range spans {
		if attrs := stripQuery(span.Attributes()); attrs != nil {
			if !copied {
				out = slices.Clone(spans)
				copied = true
			}
			out[i] = sanitizedSpan{span, attrs}
		}
	}
	return e.SpanExporter.ExportSpans(ctx, out)
}

// Return nil when the span can pass through unchanged.
func stripQuery(attrs []attribute.KeyValue) []attribute.KeyValue {
	var out []attribute.KeyValue
	for i, a := range attrs {
		drop := a.Key == "url.query"
		rewrite := false
		switch a.Key {
		case "url.full", "http.url", "http.target":
			if before, _, ok := strings.Cut(a.Value.AsString(), "?"); ok {
				a = a.Key.String(before)
				rewrite = true
			}
		}
		if out == nil && (drop || rewrite) {
			out = make([]attribute.KeyValue, i, len(attrs))
			copy(out, attrs[:i])
		}
		if out != nil && !drop {
			out = append(out, a)
		}
	}
	return out
}
