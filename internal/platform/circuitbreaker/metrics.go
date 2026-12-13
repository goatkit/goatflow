package circuitbreaker

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	circuitBreakerOpen = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "goatflow_circuit_breaker_open",
		Help: "Number of external dependency circuit breakers currently in open or half-open state",
	}, []string{"dependency"})

	circuitBreakerTripsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "goatflow_circuit_breaker_trips_total",
		Help: "Total number of times external dependency circuit breakers tripped open",
	}, []string{"dependency"})

	circuitBreakerRejectionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "goatflow_circuit_breaker_rejections_total",
		Help: "Total calls short-circuited by an open or busy half-open circuit breaker",
	}, []string{"dependency"})
)
