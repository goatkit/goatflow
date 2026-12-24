package circuitbreaker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func boolPtr(v bool) *bool { return &v }

func TestBreakerTransitionsAndRecovery(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	b := New(Config{
		Dependency:          "test_transitions",
		Name:                "test_transitions:host",
		Enabled:             boolPtr(true),
		FailureThreshold:    3,
		SuccessThreshold:    2,
		Cooldown:            10 * time.Second,
		HalfOpenMaxRequests: 1,
		Now:                 clock,
	})
	t.Cleanup(b.Reset)

	assert.Equal(t, StateClosed, b.State())
	assert.True(t, b.CanAttempt())
	assert.Equal(t, 0.0, testutil.ToFloat64(circuitBreakerOpen.WithLabelValues("test_transitions")))

	boom := errors.New("connection refused")
	for i := 0; i < 3; i++ {
		err := b.Execute(func() error { return boom })
		require.ErrorIs(t, err, boom)
	}

	assert.Equal(t, StateOpen, b.State())
	assert.False(t, b.CanAttempt())
	assert.Equal(t, 1.0, testutil.ToFloat64(circuitBreakerOpen.WithLabelValues("test_transitions")))

	// Calls while open are short-circuited with OpenError.
	called := false
	err := b.Execute(func() error {
		called = true
		return nil
	})
	require.False(t, called)
	require.ErrorIs(t, err, ErrOpen)
	var openErr *OpenError
	require.ErrorAs(t, err, &openErr)
	assert.Equal(t, 10*time.Second, openErr.RetryAfter)

	// Advancing past cooldown transitions to Half-Open and limits concurrent probes.
	advance(10 * time.Second)
	assert.Equal(t, StateHalfOpen, b.State())
	assert.True(t, b.CanAttempt())

	done1, err := b.Allow()
	require.NoError(t, err)
	assert.False(t, b.CanAttempt())

	_, err = b.Allow()
	require.ErrorIs(t, err, ErrOpen)

	// Half-open failure immediately re-opens without double-counting open gauge.
	done1(boom)
	assert.Equal(t, StateOpen, b.State())
	assert.Equal(t, 1.0, testutil.ToFloat64(circuitBreakerOpen.WithLabelValues("test_transitions")))

	// Two consecutive half-open successes close the breaker.
	advance(10 * time.Second)
	require.NoError(t, b.Execute(func() error { return nil }))
	assert.Equal(t, StateHalfOpen, b.State())
	require.NoError(t, b.Execute(func() error { return nil }))
	assert.Equal(t, StateClosed, b.State())
	assert.Equal(t, 0.0, testutil.ToFloat64(circuitBreakerOpen.WithLabelValues("test_transitions")))
}

func TestBreakerIgnoresCanceledAndNonTrippingErrors(t *testing.T) {
	ignoredErr := errors.New("not found")
	b := New(Config{
		Dependency:       "test_ignore",
		Enabled:          boolPtr(true),
		FailureThreshold: 2,
		ShouldTrip: func(err error) bool {
			return DefaultShouldTrip(err) && !errors.Is(err, ignoredErr)
		},
	})

	for i := 0; i < 5; i++ {
		_ = b.Execute(func() error { return context.Canceled })
		_ = b.Execute(func() error { return ignoredErr })
	}
	assert.Equal(t, StateClosed, b.State())
}

func TestBreakerEnvDisabled(t *testing.T) {
	t.Setenv("CIRCUIT_BREAKER_ENABLED", "false")
	t.Setenv("CIRCUIT_BREAKER_FAILURE_THRESHOLD", "2")

	b := New(Config{Dependency: "test_env_off"})
	for i := 0; i < 5; i++ {
		err := b.Execute(func() error { return errors.New("fail") })
		require.Error(t, err)
	}
	assert.Equal(t, StateClosed, b.State())
}

func TestRegistryKeyIsolationAndMaxKeys(t *testing.T) {
	reg := NewRegistry(
		WithMaxKeys(2),
		WithConfig(Config{Enabled: boolPtr(true), FailureThreshold: 2}),
	)
	t.Cleanup(reg.Reset)

	b1 := reg.Get("webhook", "1")
	b2 := reg.Get("webhook", "2")
	_ = b1.Execute(func() error { return errors.New("down") })
	_ = b1.Execute(func() error { return errors.New("down") })

	assert.Equal(t, StateOpen, b1.State())
	assert.Equal(t, StateClosed, b2.State())

	// Adding a third key evicts an idle closed breaker or stays bounded.
	b3 := reg.Get("webhook", "3")
	require.NotNil(t, b3)
	assert.LessOrEqual(t, len(reg.breakers), 2)

	assert.Equal(t, "example.com:8443", HostKey("https://Example.COM:8443/path?token=secret"))
}

func TestBreakerConcurrentRaceAndGaugeAccounting(t *testing.T) {
	b := New(Config{
		Dependency:       "test_race",
		Name:             "test_race:pool",
		Enabled:          boolPtr(true),
		FailureThreshold: 3,
		SuccessThreshold: 1,
		Cooldown:         time.Millisecond,
	})
	defer b.Reset()

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				_ = b.Execute(func() error {
					if (id+i)%3 == 0 {
						return fmt.Errorf("err-%d", i)
					}
					return nil
				})
				if i%10 == 0 {
					time.Sleep(time.Millisecond)
				}
			}
		}(g)
	}
	wg.Wait()

	b.Reset()
	assert.Equal(t, StateClosed, b.State())
	assert.Equal(t, 0.0, testutil.ToFloat64(circuitBreakerOpen.WithLabelValues("test_race")))
}

func TestBreakerStaleHalfOpenProbeCannotRetripClosedBreaker(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	b := New(Config{
		Dependency:          "test_stale_probe",
		Name:                "test_stale_probe:host",
		Enabled:             boolPtr(true),
		FailureThreshold:    1,
		SuccessThreshold:    1,
		Cooldown:            10 * time.Second,
		HalfOpenMaxRequests: 2,
		Now:                 clock,
	})
	t.Cleanup(b.Reset)

	boom := errors.New("connection refused")
	require.ErrorIs(t, b.Execute(func() error { return boom }), boom)
	require.Equal(t, StateOpen, b.State())

	advance(10 * time.Second)
	probe1, err := b.Allow()
	require.NoError(t, err)
	probe2, err := b.Allow()
	require.NoError(t, err)

	// First probe closes the breaker; second probe was issued in the
	// previous half-open generation and must be ignored on completion.
	probe1(nil)
	require.Equal(t, StateClosed, b.State())
	probe2(boom)
	assert.Equal(t, StateClosed, b.State(), "stale probe failure must not re-trip a closed breaker")
	assert.True(t, b.CanAttempt())
}

func TestBreakerStaleHalfOpenProbeCannotCloseRetrippedBreaker(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	b := New(Config{
		Dependency:          "test_stale_probe_close",
		Name:                "test_stale_probe_close:host",
		Enabled:             boolPtr(true),
		FailureThreshold:    1,
		SuccessThreshold:    2,
		Cooldown:            10 * time.Second,
		HalfOpenMaxRequests: 2,
		Now:                 clock,
	})
	t.Cleanup(b.Reset)

	boom := errors.New("connection refused")
	require.ErrorIs(t, b.Execute(func() error { return boom }), boom)

	advance(10 * time.Second)
	probe1, err := b.Allow()
	require.NoError(t, err)
	probe2, err := b.Allow()
	require.NoError(t, err)

	// First probe re-trips; a second half-open cycle starts afterwards.
	probe1(boom)
	require.Equal(t, StateOpen, b.State())
	advance(10 * time.Second)
	newProbe, err := b.Allow()
	require.NoError(t, err)

	// The stale success from the previous generation must not count
	// toward the new generation's success threshold.
	probe2(nil)
	newProbe(nil)
	assert.Equal(t, StateHalfOpen, b.State(), "stale probe success must not count toward the new half-open generation")

	// Two genuine successes in the new generation close the breaker.
	require.NoError(t, b.Execute(func() error { return nil }))
	assert.Equal(t, StateClosed, b.State())
}
