// Package telemetry initialises OpenTelemetry tracing for the application.
// It supports two export modes controlled by the OTEL_EXPORTER env var:
//- "otlp"   (default) — sends spans to an OTLP/HTTP endpoint (OTEL_EXPORTER_OTLP_ENDPOINT)
//   - "stdout" — pretty-prints spans to stderr (useful for local development)
//   - "noop"   — disables tracing entirely (zero overhead)
package telemetry

import (
	"context"
	"fmt"
	"os"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

const serviceName = "codereview-agent"

// ShutdownFunc must be called on application shutdown to flush and close the exporter.
type ShutdownFunc func(context.Context) error

// Init initialises the global OpenTelemetry TracerProvider.
// It returns a shutdown function that must be deferred by the caller.
func Init(ctx context.Context, component string) (ShutdownFunc, error) {
	exporterType := os.Getenv("OTEL_EXPORTER")
	if exporterType == "" {
		exporterType = "otlp"
	}

	switch exporterType {
	case "noop":
		otel.SetTracerProvider(noop.NewTracerProvider())
		return func(ctx context.Context) error { return nil }, nil

	case "stdout":
		exp, err := stdouttrace.New(stdouttrace.WithPrettyPrint())
		if err != nil {
			return nil, fmt.Errorf("stdout exporter: %w", err)
		}
		return initProvider(ctx, component, exp)

	default: // "otlp"
		exp, err := otlptracehttp.New(ctx)
		if err != nil {
			// Fall back to noop instead of crashing — tracing is non-critical.
			otel.SetTracerProvider(noop.NewTracerProvider())
			return func(ctx context.Context) error { return nil }, nil
		}
		return initProvider(ctx, component, exp)
	}
}

func initProvider(ctx context.Context, component string, exp sdktrace.SpanExporter) (ShutdownFunc, error) {
	res, err := resource.New(ctx,
		resource.WithAttributes(
			semconv.ServiceName(serviceName),
			semconv.ServiceVersion("1.0.0"),
		),
		resource.WithProcess(),
		resource.WithHost(),
	)
	if err != nil {
		res = resource.Default()
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp,
			sdktrace.WithBatchTimeout(5*time.Second),
		),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)

	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	return tp.Shutdown, nil
}

// Tracer returns a named tracer for the given component (e.g. "worker", "api").
func Tracer(component string) trace.Tracer {
	return otel.Tracer(serviceName + "/" + component)
}
