package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// New exports over OTLP/HTTP as the standard OTEL_* variables of the process
// say. It returns nil when they switch everything off. It registers nothing
// globally: an embedded gateway must not replace the host's OpenTelemetry
// setup, and libraries must not find this one.
func New(ctx context.Context, service, version string, logger *slog.Logger) (*Telemetry, error) {
	if strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true") {
		return nil, nil
	}
	traces, err := exports("OTEL_TRACES_EXPORTER", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL")
	if err != nil {
		return nil, err
	}
	metrics, err := exports("OTEL_METRICS_EXPORTER", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL")
	if err != nil {
		return nil, err
	}
	s, err := newSampler(os.Getenv("OTEL_TRACES_SAMPLER"), os.Getenv("OTEL_TRACES_SAMPLER_ARG"))
	if err != nil {
		return nil, err
	}
	if !traces && !metrics {
		return nil, nil
	}
	// Later options win: OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES.
	res, err := resource.New(ctx, resource.WithTelemetrySDK(),
		resource.WithAttributes(attributeString("service.name", service), attributeString("service.version", version)), resource.WithFromEnv())
	if err != nil {
		return nil, errors.New("OTEL_RESOURCE_ATTRIBUTES: not a list of key=value")
	}

	var tp trace.TracerProvider = tracenoop.NewTracerProvider()
	var mp metric.MeterProvider = metricnoop.NewMeterProvider()
	var closers []func(context.Context) error
	if traces {
		exp, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("telemetry: traces: %w", exportError(err))
		}
		p := sdktrace.NewTracerProvider(sdktrace.WithBatcher(spanExporter{exp, logger}), sdktrace.WithResource(res), sdktrace.WithSampler(s))
		tp, closers = p, append(closers, p.Shutdown)
	}
	if metrics {
		exp, err := otlpmetrichttp.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("telemetry: metrics: %w", exportError(err))
		}
		p := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter{exp, logger})), sdkmetric.WithResource(res))
		mp, closers = p, append(closers, p.Shutdown)
	}
	t, err := NewWith(tp, mp)
	if err != nil {
		return nil, err
	}
	t.close = func(ctx context.Context) error {
		var errs []error
		for _, c := range closers {
			errs = append(errs, c(ctx))
		}
		return errors.Join(errs...)
	}
	return t, nil
}

// exports reports whether a signal is exported. Settings that would silently
// do something else than they say are errors.
func exports(exporter, protocol string) (bool, error) {
	switch os.Getenv(exporter) {
	case "", "otlp":
	case "none":
		return false, nil
	default:
		return false, errors.New(exporter + ": must be otlp or none")
	}
	for _, key := range []string{protocol, "OTEL_EXPORTER_OTLP_PROTOCOL"} {
		switch os.Getenv(key) {
		case "":
			continue
		case "http/protobuf":
			return true, nil
		}
		return false, errors.New(key + ": only http/protobuf is supported")
	}
	return true, nil
}

// The SDK reports failed exports to a global handler. These log them instead.
type spanExporter struct {
	sdktrace.SpanExporter
	logger *slog.Logger
}

func (e spanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if err := e.SpanExporter.ExportSpans(ctx, spans); err != nil {
		e.logger.Warn("telemetry export failed", "signal", "traces", "error", exportError(err).Error())
	}
	return nil
}

type metricExporter struct {
	sdkmetric.Exporter
	logger *slog.Logger
}

func (e metricExporter) Export(ctx context.Context, m *metricdata.ResourceMetrics) error {
	if err := e.Exporter.Export(ctx, m); err != nil {
		e.logger.Warn("telemetry export failed", "signal", "metrics", "error", exportError(err).Error())
	}
	return nil
}

// exportError drops the collector's URL, which may contain a token.
func exportError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
