// Package tracing provides opt-in OpenTelemetry distributed tracing for GoatFlow.
//
// Tracing is dormant by default (zero-overhead fast paths in HTTP middleware,
// SQL driver, Valkey hook, and outbound HTTP transport) and activates when
// OTEL_EXPORTER_OTLP_ENDPOINT or OTEL_EXPORTER_OTLP_TRACES_ENDPOINT is set
// unless OTEL_SDK_DISABLED=true or OTEL_TRACES_EXPORTER=none.
package tracing

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/goatkit/goatflow/internal/platform/version"
)

var enabled atomic.Bool

// Options configures OpenTelemetry tracer initialization.
type Options struct {
	DefaultServiceName string
	Environment        string
}

// Enabled reports whether distributed tracing is active in this process.
func Enabled() bool {
	return enabled.Load()
}

// Tracer returns a named OpenTelemetry tracer from the active global provider.
func Tracer(name string) trace.Tracer {
	return otel.Tracer(name)
}

// Init configures the global OpenTelemetry TracerProvider and W3C propagator
// from standard OTEL_* environment variables. When tracing is disabled or no
// OTLP endpoint is configured, Init installs a noop provider and keeps
// Enabled() false.
func Init(ctx context.Context, opts Options) (func(context.Context) error, error) {
	noopShutdown := func(context.Context) error { return nil }

	if strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_SDK_DISABLED")), "true") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_TRACES_EXPORTER")), "none") {
		enabled.Store(false)
		otel.SetTracerProvider(noop.NewTracerProvider())
		return noopShutdown, nil
	}

	endpoint := firstNonEmptyEnv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_ENDPOINT")
	if endpoint == "" {
		enabled.Store(false)
		otel.SetTracerProvider(noop.NewTracerProvider())
		return noopShutdown, nil
	}

	protocol := firstNonEmptyEnv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "OTEL_EXPORTER_OTLP_PROTOCOL")
	if protocol == "" {
		protocol = "http/protobuf"
	}

	exporter, resolvedProtocol, err := newExporter(ctx, protocol, endpoint)
	if err != nil {
		enabled.Store(false)
		otel.SetTracerProvider(noop.NewTracerProvider())
		return noopShutdown, err
	}

	serviceName := strings.TrimSpace(os.Getenv("OTEL_SERVICE_NAME"))
	if serviceName == "" {
		serviceName = strings.TrimSpace(opts.DefaultServiceName)
	}
	if serviceName == "" {
		serviceName = "goatflow"
	}

	attrs := []attribute.KeyValue{
		semconv.ServiceName(serviceName),
		semconv.ServiceVersion(version.Short()),
	}
	if env := strings.TrimSpace(opts.Environment); env != "" {
		attrs = append(attrs, semconv.DeploymentEnvironmentName(env))
	}

	res, err := resource.New(
		ctx,
		resource.WithFromEnv(),
		resource.WithHost(),
		resource.WithAttributes(attrs...),
	)
	if err != nil {
		slog.Warn("OpenTelemetry resource detection incomplete; using service attributes only", "error", err)
		res = resource.NewSchemaless(attrs...)
	}

	samplerName := strings.TrimSpace(os.Getenv("OTEL_TRACES_SAMPLER"))
	samplerArg := strings.TrimSpace(os.Getenv("OTEL_TRACES_SAMPLER_ARG"))
	sampler, resolvedSampler := parseSampler(samplerName, samplerArg)

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
	)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	enabled.Store(true)

	slog.Info("OpenTelemetry tracing enabled",
		"service", serviceName,
		"protocol", resolvedProtocol,
		"endpoint", redactEndpoint(endpoint),
		"sampler", resolvedSampler,
	)

	return func(shutdownCtx context.Context) error {
		enabled.Store(false)
		otel.SetTracerProvider(noop.NewTracerProvider())
		return tp.Shutdown(shutdownCtx)
	}, nil
}

// UseProviderForTest installs tp as the global TracerProvider and enables
// tracing for the duration of a test, returning a cleanup function that restores
// the noop state.
func UseProviderForTest(tp trace.TracerProvider) func() {
	prevEnabled := enabled.Load()
	prevProvider := otel.GetTracerProvider()
	prevPropagator := otel.GetTextMapPropagator()

	if tp == nil {
		tp = noop.NewTracerProvider()
	}
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	enabled.Store(true)

	return func() {
		enabled.Store(prevEnabled)
		otel.SetTracerProvider(prevProvider)
		otel.SetTextMapPropagator(prevPropagator)
	}
}

func newExporter(ctx context.Context, protocol, endpoint string) (sdktrace.SpanExporter, string, error) {
	normProto := strings.ToLower(strings.TrimSpace(protocol))
	insecure := isTruthyEnv("OTEL_EXPORTER_OTLP_TRACES_INSECURE") || isTruthyEnv("OTEL_EXPORTER_OTLP_INSECURE")

	switch normProto {
	case "http/protobuf", "":
		var opts []otlptracehttp.Option
		if insecure {
			opts = append(opts, otlptracehttp.WithInsecure())
		}
		exp, err := otlptracehttp.New(ctx, opts...)
		if err != nil {
			return nil, "http/protobuf", fmt.Errorf("create OTLP HTTP exporter: %w", err)
		}
		return exp, "http/protobuf", nil
	case "grpc":
		var opts []otlptracegrpc.Option
		if insecure || strings.HasPrefix(strings.ToLower(endpoint), "http://") {
			opts = append(opts, otlptracegrpc.WithInsecure())
		}
		exp, err := otlptracegrpc.New(ctx, opts...)
		if err != nil {
			return nil, "grpc", fmt.Errorf("create OTLP gRPC exporter: %w", err)
		}
		return exp, "grpc", nil
	default:
		slog.Warn("unknown OTEL_EXPORTER_OTLP_PROTOCOL; falling back to http/protobuf", "protocol", protocol)
		var opts []otlptracehttp.Option
		if insecure {
			opts = append(opts, otlptracehttp.WithInsecure())
		}
		exp, err := otlptracehttp.New(ctx, opts...)
		if err != nil {
			return nil, "http/protobuf", fmt.Errorf("create OTLP HTTP exporter: %w", err)
		}
		return exp, "http/protobuf", nil
	}
}

func parseSampler(name, arg string) (sdktrace.Sampler, string) {
	norm := strings.ToLower(strings.TrimSpace(name))
	if norm == "" {
		return sdktrace.ParentBased(sdktrace.AlwaysSample()), "parentbased_always_on"
	}

	parseRatio := func(raw string) (float64, bool) {
		if raw == "" {
			return 0, false
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || v < 0 || v > 1 {
			return 0, false
		}
		return v, true
	}

	switch norm {
	case "always_on":
		return sdktrace.AlwaysSample(), "always_on"
	case "always_off":
		return sdktrace.NeverSample(), "always_off"
	case "parentbased_always_on":
		return sdktrace.ParentBased(sdktrace.AlwaysSample()), "parentbased_always_on"
	case "parentbased_always_off":
		return sdktrace.ParentBased(sdktrace.NeverSample()), "parentbased_always_off"
	case "traceidratio":
		ratio, ok := parseRatio(arg)
		if !ok {
			slog.Warn("invalid OTEL_TRACES_SAMPLER_ARG for traceidratio; falling back to parentbased_always_on", "arg", arg)
			return sdktrace.ParentBased(sdktrace.AlwaysSample()), "parentbased_always_on"
		}
		return sdktrace.TraceIDRatioBased(ratio), fmt.Sprintf("traceidratio(%g)", ratio)
	case "parentbased_traceidratio":
		ratio, ok := parseRatio(arg)
		if !ok {
			slog.Warn("invalid OTEL_TRACES_SAMPLER_ARG for parentbased_traceidratio; falling back to parentbased_always_on", "arg", arg)
			return sdktrace.ParentBased(sdktrace.AlwaysSample()), "parentbased_always_on"
		}
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio)), fmt.Sprintf("parentbased_traceidratio(%g)", ratio)
	default:
		slog.Warn("unknown OTEL_TRACES_SAMPLER; falling back to parentbased_always_on", "sampler", name)
		return sdktrace.ParentBased(sdktrace.AlwaysSample()), "parentbased_always_on"
	}
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func isTruthyEnv(key string) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	return v == "true" || v == "1" || v == "yes" || v == "on"
}

func redactEndpoint(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid>"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	if u.Host == "" && u.Scheme == "" {
		return u.Path
	}
	return u.String()
}
