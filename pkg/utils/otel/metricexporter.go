// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package otel

import (
	"context"

	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// getMetricReader builds the OTLP periodic reader that pushes metrics natively
// over OTLP (RFC-0019 phase 4). It is opt-in: returns nil unless an OTLP
// endpoint is configured AND OTEL_METRICS_EXPORTER selects otlp, so the default
// install keeps Prometheus-scrape-only behavior. The Prometheus bridge reader
// is always present regardless (see metrics.NewMeterProvider), so enabling OTLP
// push adds a parallel pipeline rather than replacing the scrape.
func getMetricReader(ctx context.Context, cfg OtelConfig) (sdkmetric.Reader, error) {
	if cfg.metrics == "" {
		return nil, nil
	}
	exporter, err := otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithEndpointURL(cfg.metrics))
	if err != nil {
		return nil, err
	}
	return sdkmetric.NewPeriodicReader(exporter), nil
}
