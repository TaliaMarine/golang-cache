// Package metrics implements a minimal Prometheus-exposition-format
// /metrics endpoint for golang-cache's proxy mode. It's deliberately
// hand-rolled rather than pulling in the full prometheus/client_golang
// dependency: a handful of counters don't need a metrics framework.
package metrics

import (
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
)

// Counters holds the small set of counters golang-cache's proxy mode
// exposes. All fields are safe for concurrent use.
type Counters struct {
	Hits                atomic.Int64
	Misses              atomic.Int64
	Puts                atomic.Int64
	Errors              atomic.Int64
	CircuitBreakerTrips atomic.Int64
}

// New returns a zero-valued Counters.
func New() *Counters {
	return &Counters{}
}

// The Inc* methods implement the storage.Metrics interface so a *Counters
// can be handed directly to storage.NewS3Backend.
func (c *Counters) IncHits()                { c.Hits.Add(1) }
func (c *Counters) IncMisses()              { c.Misses.Add(1) }
func (c *Counters) IncPuts()                { c.Puts.Add(1) }
func (c *Counters) IncErrors()              { c.Errors.Add(1) }
func (c *Counters) IncCircuitBreakerTrips() { c.CircuitBreakerTrips.Add(1) }

// Handler returns an http.Handler serving c in Prometheus exposition
// format on GET /metrics.
func (c *Counters) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		writeMetric(w, "golang_cache_hits_total", "Cache get requests that were a hit.", c.Hits.Load())
		writeMetric(w, "golang_cache_misses_total", "Cache get requests that were a miss.", c.Misses.Load())
		writeMetric(w, "golang_cache_puts_total", "Cache put requests handled.", c.Puts.Load())
		writeMetric(w, "golang_cache_errors_total", "Backend errors encountered (get, put or refresh).", c.Errors.Load())
		writeMetric(w, "golang_cache_circuit_breaker_trips_total", "Times the backend circuit breaker has tripped open.", c.CircuitBreakerTrips.Load())
	})
}

func writeMetric(w io.Writer, name, help string, value int64) {
	fmt.Fprintf(w, "# HELP %s %s\n", name, help)
	fmt.Fprintf(w, "# TYPE %s counter\n", name)
	fmt.Fprintf(w, "%s %d\n", name, value)
}
