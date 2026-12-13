package tracing

import (
	"fmt"
	"net/http"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
)

type tracedTransport struct {
	base http.RoundTripper
}

// WrapTransport wraps base with an OpenTelemetry client RoundTripper that
// propagates W3C trace headers when tracing is active and skips overhead when
// disabled. Never records URL query strings or headers.
func WrapTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &tracedTransport{base: base}
}

func (t *tracedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !Enabled() {
		return t.base.RoundTrip(req)
	}

	attrs := []attribute.KeyValue{
		semconv.HTTPRequestMethodOriginal(req.Method),
		attribute.String("http.request.method", req.Method),
	}
	if req.URL != nil {
		if host := req.URL.Hostname(); host != "" {
			attrs = append(attrs, semconv.ServerAddress(host))
		}
		if req.URL.Path != "" {
			attrs = append(attrs, semconv.URLPath(req.URL.Path))
		}
	}

	ctx, span := Tracer("goatflow/http-client").Start(req.Context(), "HTTP "+req.Method,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
	defer span.End()

	reqCopy := req.Clone(ctx)
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(reqCopy.Header))

	resp, err := t.base.RoundTrip(reqCopy)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return resp, err
	}
	if resp != nil {
		span.SetAttributes(semconv.HTTPResponseStatusCode(resp.StatusCode))
		if resp.StatusCode >= 500 {
			span.SetStatus(codes.Error, fmt.Sprintf("HTTP %d", resp.StatusCode))
		}
	}
	return resp, nil
}
