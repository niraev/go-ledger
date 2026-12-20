// Package metrics exposes Prometheus metrics.
package metrics

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/niraev/go-ledger/internal/postgres"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Metrics struct {
	registry *prometheus.Registry
	requests *prometheus.HistogramVec
	books    *prometheus.GaugeVec
	checked  prometheus.Gauge
}

func New() *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		// A histogram also counts, so one metric answers "how many", "how
		// many failed" and "how slow".
		requests: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "http_request_duration_seconds",
			Help:    "Time to answer HTTP requests.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5},
		}, []string{"route", "method", "status"}),
		books: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ledger_problems",
			Help: "Result of the last trial balance. Anything but 0 is wrong.",
		}, []string{"kind"}),
		checked: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "ledger_last_check_timestamp_seconds",
			Help: "When the trial balance last ran without an error.",
		}),
	}
	m.registry.MustRegister(m.requests, m.books, m.checked,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// Handler serves GET /metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// Requests measures every request that passes through next.
func (m *Metrics) Requests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		// Use the route pattern, not the path: one pattern is one time
		// series, while real ids would create millions.
		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		m.requests.WithLabelValues(route, r.Method, strconv.Itoa(rec.status)).Observe(time.Since(start).Seconds())
	})
}

// WatchBooks recomputes the trial balance now and then every interval, until
// ctx ends. It doesn't run when Prometheus asks, because it reads every entry.
func (m *Metrics) WatchBooks(ctx context.Context, every time.Duration, log *slog.Logger,
	balance func(context.Context) (postgres.TrialBalance, error)) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		b, err := balance(ctx)
		if err != nil {
			// Keep the old values. An alert watches the age of the last check.
			log.Error("trial balance", "err", err)
		} else {
			m.books.WithLabelValues("drifted_accounts").Set(float64(b.DriftedAccounts))
			m.books.WithLabelValues("unbalanced_cents").Set(float64(b.DebitCents - b.CreditCents))
			m.checked.SetToCurrentTime()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}
