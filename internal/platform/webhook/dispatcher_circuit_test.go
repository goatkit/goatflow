package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/circuitbreaker"
)

func TestDispatcherPerWebhookCircuitBreakerIsolation(t *testing.T) {
	t.Setenv("CIRCUIT_BREAKER_ENABLED", "true")
	t.Setenv("CIRCUIT_BREAKER_FAILURE_THRESHOLD", "2")
	t.Setenv("CIRCUIT_BREAKER_COOLDOWN", "30s")

	var failingHits atomic.Int32
	failingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failingHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failingSrv.Close()

	healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer healthySrv.Close()

	d := &Dispatcher{
		client:   failingSrv.Client(),
		breakers: circuitbreaker.NewRegistry(),
	}

	hook1 := &Webhook{ID: 101, URL: failingSrv.URL, TimeoutSeconds: 5}
	hook2 := &Webhook{ID: 202, URL: healthySrv.URL, TimeoutSeconds: 5}
	del := &Delivery{ID: 1, Event: "ticket.created", Payload: `{"ok":true}`}

	// Two 500s open webhook 101.
	for i := 0; i < 2; i++ {
		res := d.post(context.Background(), hook1, "secret", del, true)
		assert.Equal(t, StatusFailed, res.status)
		assert.False(t, res.circuitOpen)
	}
	require.Equal(t, int32(2), failingHits.Load())

	// Third attempt for webhook 101 is short-circuited without hitting failingSrv.
	res := d.post(context.Background(), hook1, "secret", del, true)
	assert.Equal(t, StatusFailed, res.status)
	assert.True(t, res.circuitOpen)
	assert.Equal(t, int32(2), failingHits.Load())

	// Webhook 202 stays unaffected and delivers normally.
	healthyRes := d.post(context.Background(), hook2, "secret", del, true)
	assert.Equal(t, StatusDelivered, healthyRes.status)
	assert.False(t, healthyRes.circuitOpen)

	// Bypassing breaker (manual admin test/redeliver path) still hits endpoint directly.
	manualRes := d.post(context.Background(), hook1, "secret", del, false)
	assert.False(t, manualRes.circuitOpen)
	assert.Equal(t, int32(3), failingHits.Load())
}
