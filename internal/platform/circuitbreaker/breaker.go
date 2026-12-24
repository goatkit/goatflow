// Package circuitbreaker provides thread-safe circuit breakers with Prometheus
// telemetry for external dependency calls.
package circuitbreaker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// State represents the current lifecycle state of a circuit breaker.
type State string

const (
	StateClosed   State = "closed"
	StateOpen     State = "open"
	StateHalfOpen State = "half_open"
)

const (
	defaultFailureThreshold    = 5
	defaultSuccessThreshold    = 2
	defaultCooldown            = 30 * time.Second
	defaultHalfOpenMaxRequests = 1
	defaultRegistryMaxKeys     = 512
)

// ErrOpen is returned (wrapped via *OpenError) when a call is short-circuited.
var ErrOpen = errors.New("circuit breaker is open")

// OpenError describes a call rejected by an open or busy half-open breaker.
type OpenError struct {
	Name       string
	RetryAfter time.Duration
}

func (e *OpenError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("circuit breaker %q is open (retry after %s)", e.Name, e.RetryAfter.Round(time.Millisecond))
	}
	return fmt.Sprintf("circuit breaker %q is open", e.Name)
}

// Unwrap allows errors.Is(err, ErrOpen) checks.
func (e *OpenError) Unwrap() error {
	return ErrOpen
}

// Config configures a Breaker instance.
type Config struct {
	Name                string
	Dependency          string
	Enabled             *bool
	FailureThreshold    int
	SuccessThreshold    int
	Cooldown            time.Duration
	HalfOpenMaxRequests int
	Now                 func() time.Time
	ShouldTrip          func(err error) bool
}

// Breaker guards calls to a single external dependency target using a
// Closed / Open / Half-Open state machine.
type Breaker struct {
	mu                  sync.Mutex
	name                string
	dependency          string
	enabled             bool
	failureThreshold    int
	successThreshold    int
	cooldown            time.Duration
	halfOpenMaxRequests int
	now                 func() time.Time
	shouldTrip          func(err error) bool

	state               State
	consecutiveFailures int
	halfOpenSuccesses   int
	inFlightHalfOpen    int
	halfOpenEpoch       uint64
	openUntil           time.Time
	countedOpen         bool
}

// New constructs a Breaker from cfg combined with CIRCUIT_BREAKER_* env defaults.
func New(cfg Config) *Breaker {
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		name = "default"
	}
	dep := strings.TrimSpace(cfg.Dependency)
	if dep == "" {
		dep = "external"
	}

	enabled := true
	if cfg.Enabled != nil {
		enabled = *cfg.Enabled
	} else {
		enabled = envEnabled("CIRCUIT_BREAKER_ENABLED", true)
	}

	failureThreshold := cfg.FailureThreshold
	if failureThreshold <= 0 {
		failureThreshold = envPositiveInt("CIRCUIT_BREAKER_FAILURE_THRESHOLD", defaultFailureThreshold)
	}

	successThreshold := cfg.SuccessThreshold
	if successThreshold <= 0 {
		successThreshold = defaultSuccessThreshold
	}

	cooldown := cfg.Cooldown
	if cooldown <= 0 {
		cooldown = envPositiveDuration("CIRCUIT_BREAKER_COOLDOWN", defaultCooldown)
	}

	halfOpenMax := cfg.HalfOpenMaxRequests
	if halfOpenMax <= 0 {
		halfOpenMax = defaultHalfOpenMaxRequests
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	shouldTripFn := cfg.ShouldTrip
	if shouldTripFn == nil {
		shouldTripFn = DefaultShouldTrip
	}

	return &Breaker{
		name:                name,
		dependency:          dep,
		enabled:             enabled,
		failureThreshold:    failureThreshold,
		successThreshold:    successThreshold,
		cooldown:            cooldown,
		halfOpenMaxRequests: halfOpenMax,
		now:                 nowFn,
		shouldTrip:          shouldTripFn,
		state:               StateClosed,
	}
}

// DefaultShouldTrip treats any non-nil error except context.Canceled as a
// dependency failure.
func DefaultShouldTrip(err error) bool {
	return err != nil && !errors.Is(err, context.Canceled)
}

// Name returns the configured target name.
func (b *Breaker) Name() string {
	return b.name
}

// State returns the effective breaker state at the current time.
func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.enabled {
		return StateClosed
	}
	if b.state == StateOpen && !b.now().Before(b.openUntil) {
		return StateHalfOpen
	}
	return b.state
}

// CanAttempt reports whether a call would currently be permitted without
// reserving a half-open probe slot.
func (b *Breaker) CanAttempt() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.enabled {
		return true
	}
	switch b.state {
	case StateClosed:
		return true
	case StateOpen:
		return !b.now().Before(b.openUntil)
	case StateHalfOpen:
		return b.inFlightHalfOpen < b.halfOpenMaxRequests
	default:
		return true
	}
}

// Allow checks whether a request can proceed and returns an idempotent completion
// callback that must be called once the protected call finishes.
func (b *Breaker) Allow() (func(err error), error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.enabled {
		return func(error) {}, nil
	}

	now := b.now()
	switch b.state {
	case StateClosed:
		return b.newCompletion(false, 0), nil

	case StateOpen:
		if now.Before(b.openUntil) {
			circuitBreakerRejectionsTotal.WithLabelValues(b.dependency).Inc()
			return nil, &OpenError{
				Name:       b.name,
				RetryAfter: b.openUntil.Sub(now),
			}
		}
		b.state = StateHalfOpen
		b.halfOpenSuccesses = 0
		b.inFlightHalfOpen = 1
		b.halfOpenEpoch++
		return b.newCompletion(true, b.halfOpenEpoch), nil

	case StateHalfOpen:
		if b.inFlightHalfOpen >= b.halfOpenMaxRequests {
			circuitBreakerRejectionsTotal.WithLabelValues(b.dependency).Inc()
			return nil, &OpenError{Name: b.name}
		}
		b.inFlightHalfOpen++
		return b.newCompletion(true, b.halfOpenEpoch), nil

	default:
		return b.newCompletion(false, 0), nil
	}
}

// Execute runs fn if permitted by the circuit breaker and records its outcome.
func (b *Breaker) Execute(fn func() error) error {
	done, err := b.Allow()
	if err != nil {
		return err
	}
	err = fn()
	done(err)
	return err
}

// Reset restores the breaker to StateClosed and clears accumulated counters.
func (b *Breaker) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.halfOpenEpoch++
	b.state = StateClosed
	b.consecutiveFailures = 0
	b.halfOpenSuccesses = 0
	b.inFlightHalfOpen = 0
	b.openUntil = time.Time{}
	if b.countedOpen {
		circuitBreakerOpen.WithLabelValues(b.dependency).Dec()
		b.countedOpen = false
	}
}

func (b *Breaker) newCompletion(halfOpenProbe bool, epoch uint64) func(error) {
	var once sync.Once
	return func(err error) {
		once.Do(func() {
			b.recordResult(err, halfOpenProbe, epoch)
		})
	}
}

func (b *Breaker) recordResult(err error, halfOpenProbe bool, epoch uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if halfOpenProbe {
		if epoch != b.halfOpenEpoch {
			// Stale probe from a previous half-open generation: the
			// breaker has since closed or re-tripped, so its outcome
			// must not affect the current generation.
			return
		}
		if b.inFlightHalfOpen > 0 {
			b.inFlightHalfOpen--
		}
	}

	if err == nil || !b.shouldTrip(err) {
		b.consecutiveFailures = 0
		if b.state == StateHalfOpen {
			b.halfOpenSuccesses++
			if b.halfOpenSuccesses >= b.successThreshold {
				b.state = StateClosed
				b.halfOpenSuccesses = 0
				b.inFlightHalfOpen = 0
				b.halfOpenEpoch++
				b.openUntil = time.Time{}
				if b.countedOpen {
					circuitBreakerOpen.WithLabelValues(b.dependency).Dec()
					b.countedOpen = false
				}
				slog.Info("circuit breaker closed",
					"dependency", b.dependency,
					"breaker", b.name,
				)
			}
		}
		return
	}

	b.consecutiveFailures++
	if b.state == StateHalfOpen || b.consecutiveFailures >= b.failureThreshold {
		b.tripOpenLocked(b.now())
	}
}

func (b *Breaker) tripOpenLocked(now time.Time) {
	b.state = StateOpen
	b.halfOpenSuccesses = 0
	b.inFlightHalfOpen = 0
	b.halfOpenEpoch++
	b.openUntil = now.Add(b.cooldown)
	circuitBreakerTripsTotal.WithLabelValues(b.dependency).Inc()
	if !b.countedOpen {
		circuitBreakerOpen.WithLabelValues(b.dependency).Inc()
		b.countedOpen = true
	}
	slog.Warn("circuit breaker opened",
		"dependency", b.dependency,
		"breaker", b.name,
		"failures", b.consecutiveFailures,
		"cooldown", b.cooldown.String(),
	)
}

// RegistryOption customizes a Registry.
type RegistryOption func(*Registry)

// WithMaxKeys caps the number of cached keys in a Registry.
func WithMaxKeys(maxKeys int) RegistryOption {
	return func(r *Registry) {
		if maxKeys > 0 {
			r.maxKeys = maxKeys
		}
	}
}

// WithConfig provides base defaults applied when creating breakers in a Registry.
func WithConfig(cfg Config) RegistryOption {
	return func(r *Registry) {
		r.baseCfg = cfg
	}
}

// Registry maintains keyed Breakers bounded by maxKeys.
type Registry struct {
	mu       sync.Mutex
	maxKeys  int
	baseCfg  Config
	breakers map[string]*Breaker
}

// NewRegistry allocates an empty Registry.
func NewRegistry(opts ...RegistryOption) *Registry {
	r := &Registry{
		maxKeys:  defaultRegistryMaxKeys,
		breakers: make(map[string]*Breaker),
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Get returns the Breaker for (dependency, key), creating one if absent.
func (r *Registry) Get(dependency, key string) *Breaker {
	dep := strings.TrimSpace(dependency)
	if dep == "" {
		dep = r.baseCfg.Dependency
	}
	if dep == "" {
		dep = "external"
	}
	k := strings.TrimSpace(key)
	if k == "" {
		k = "default"
	}
	fullKey := dep + ":" + k

	r.mu.Lock()
	defer r.mu.Unlock()

	if existing, ok := r.breakers[fullKey]; ok {
		return existing
	}

	if len(r.breakers) >= r.maxKeys {
		r.evictIdleClosedLocked()
	}

	cfg := r.baseCfg
	cfg.Dependency = dep
	cfg.Name = fullKey
	b := New(cfg)
	if len(r.breakers) < r.maxKeys {
		r.breakers[fullKey] = b
	}
	return b
}

func (r *Registry) evictIdleClosedLocked() {
	for k, b := range r.breakers {
		if b.State() == StateClosed {
			delete(r.breakers, k)
			return
		}
	}
}

// Reset resets and removes all cached breakers in r.
func (r *Registry) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.breakers {
		b.Reset()
	}
	r.breakers = make(map[string]*Breaker)
}

var defaultRegistry = NewRegistry()

// DefaultRegistry returns the process-wide shared circuit breaker registry.
func DefaultRegistry() *Registry {
	return defaultRegistry
}

// ResetDefault clears and resets all breakers in DefaultRegistry (primarily for tests).
func ResetDefault() {
	defaultRegistry.Reset()
}

// HostKey extracts a normalized lowercase host[:port] key from rawURL so
// breakers are scoped per host rather than fragmented by paths or query strings.
func HostKey(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "default"
	}
	u, err := url.Parse(trimmed)
	if err == nil && u.Host != "" {
		return strings.ToLower(u.Host)
	}
	return strings.ToLower(trimmed)
}

func envEnabled(key string, fallback bool) bool {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		slog.Warn("invalid boolean env var for circuit breaker; using default",
			"env", key, "value", raw, "default", fallback)
		return fallback
	}
}

func envPositiveInt(key string, fallback int) int {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v <= 0 {
		slog.Warn("invalid integer env var for circuit breaker; using default",
			"env", key, "value", raw, "default", fallback)
		return fallback
	}
	return v
}

func envPositiveDuration(key string, fallback time.Duration) time.Duration {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d <= 0 {
		slog.Warn("invalid duration env var for circuit breaker; using default",
			"env", key, "value", raw, "default", fallback.String())
		return fallback
	}
	return d
}
