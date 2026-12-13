package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/goatkit/goatflow/internal/platform/tracing"
)

// Tracing instruments HTTP requests with OpenTelemetry server spans, extracting
// incoming W3C TraceContext headers and naming spans by matched route template.
// When tracing is disabled, or for /health, /healthz, and /metrics probes, it
// returns immediately with no span overhead.
func Tracing() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !tracing.Enabled() {
			c.Next()
			return
		}

		reqPath := c.Request.URL.Path
		if reqPath == "/health" || reqPath == "/healthz" || reqPath == "/metrics" {
			c.Next()
			return
		}

		ctx := otel.GetTextMapPropagator().Extract(
			c.Request.Context(),
			propagation.HeaderCarrier(c.Request.Header),
		)

		ctx, span := tracing.Tracer("goatflow/http").Start(
			ctx,
			c.Request.Method,
			trace.WithSpanKind(trace.SpanKindServer),
		)
		defer span.End()

		c.Request = c.Request.WithContext(ctx)
		c.Next()

		route := c.FullPath()
		if route != "" {
			span.SetName(c.Request.Method + " " + route)
			span.SetAttributes(semconv.HTTPRoute(route))
		}

		status := c.Writer.Status()
		span.SetAttributes(
			attribute.String("http.request.method", c.Request.Method),
			semconv.URLPath(reqPath),
			semconv.HTTPResponseStatusCode(status),
		)

		for _, ginErr := range c.Errors {
			if ginErr != nil && ginErr.Err != nil {
				span.RecordError(ginErr.Err)
			}
		}
		if status >= http.StatusInternalServerError {
			msg := http.StatusText(status)
			if len(c.Errors) > 0 && c.Errors.Last() != nil && c.Errors.Last().Err != nil {
				msg = c.Errors.Last().Err.Error()
			}
			span.SetStatus(codes.Error, msg)
		}
	}
}
