package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/goatkit/goatflow/internal/platform/tracing"
)

func setupMiddlewareTestTracer(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	restore := tracing.UseProviderForTest(tp)
	t.Cleanup(func() {
		restore()
		_ = tp.Shutdown(context.Background())
	})
	return exporter
}

func TestTracingMiddleware_DisabledFastPath(t *testing.T) {
	gin.SetMode(gin.TestMode)
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	r := gin.New()
	r.Use(Tracing())
	r.GET("/api/v1/tickets/:id", func(c *gin.Context) {
		assert.False(t, trace.SpanFromContext(c.Request.Context()).SpanContext().IsValid())
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tickets/42", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, exporter.GetSpans())
}

func TestTracingMiddleware_RoutesExtractionAndNestedEngine(t *testing.T) {
	gin.SetMode(gin.TestMode)
	exporter := setupMiddlewareTestTracer(t)

	nested := gin.New()
	nested.GET("/dynamic/items/:item", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	r := gin.New()
	r.Use(Tracing())
	r.GET("/health", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/metrics", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/api/v1/tickets/:id", func(c *gin.Context) {
		assert.True(t, trace.SpanFromContext(c.Request.Context()).SpanContext().IsValid())
		c.Status(http.StatusOK)
	})
	r.GET("/boom", func(c *gin.Context) {
		_ = c.Error(errors.New("backend failure"))
		c.Status(http.StatusInternalServerError)
	})
	r.NoRoute(func(c *gin.Context) {
		nested.HandleContext(c)
	})

	// 1. Probes are skipped
	for _, probe := range []string{"/health", "/metrics"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, probe, nil))
		assert.Equal(t, http.StatusOK, rec.Code)
	}
	assert.Empty(t, exporter.GetSpans())

	// 2. Incoming W3C traceparent is extracted
	parentTraceID := "4bf92f3577b34da6a3ce929d0e0e4736"
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tickets/42?token=secret123", nil)
	req.Header.Set("Traceparent", "00-"+parentTraceID+"-00f067aa0ba902b7-01")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// 3. Nested dynamic engine route sets matched FullPath span name
	dynRec := httptest.NewRecorder()
	r.ServeHTTP(dynRec, httptest.NewRequest(http.MethodGet, "/dynamic/items/abc", nil))
	require.Equal(t, http.StatusOK, dynRec.Code)

	// 4. 500 error marks span error
	boomRec := httptest.NewRecorder()
	r.ServeHTTP(boomRec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	require.Equal(t, http.StatusInternalServerError, boomRec.Code)

	spans := exporter.GetSpans()
	require.Len(t, spans, 3)

	assert.Equal(t, "GET /api/v1/tickets/:id", spans[0].Name)
	assert.Equal(t, parentTraceID, spans[0].SpanContext.TraceID().String())
	for _, attr := range spans[0].Attributes {
		assert.NotContains(t, attr.Value.AsString(), "secret123")
	}

	assert.Equal(t, "GET /dynamic/items/:item", spans[1].Name)

	assert.Equal(t, "GET /boom", spans[2].Name)
	assert.Equal(t, codes.Error, spans[2].Status.Code)
}
