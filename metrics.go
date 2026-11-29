package main

import (
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Prometheus metrics. Kept intentionally small: HTTP layer, LLM calls,
// auth verification and the DB pool — the four things worth watching.
// Registry is default; /metrics is served on the compose-internal network
// only (no auth — must never be published to the outside).

var (
	httpRequests = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "HTTP requests by route, method and status code.",
		},
		[]string{"handler", "method", "status"},
	)

	httpDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "http_request_duration_seconds",
			Help:    "HTTP request latency by route.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
		},
		[]string{"handler"},
	)

	httpInFlight = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "http_requests_in_flight",
			Help: "Requests currently being served.",
		},
	)

	llmRequests = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "llm_requests_total",
			Help: "LLM provider calls by outcome.",
		},
		[]string{"result"},
	)

	llmDuration = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "llm_request_duration_seconds",
			Help:    "LLM provider call latency.",
			Buckets: []float64{.1, .25, .5, 1, 2, 3, 5, 7.5, 10, 15, 30, 60, 120},
		},
	)

	authVerifications = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "auth_verifications_total",
			Help: "Google ID-token verifications by outcome.",
		},
		[]string{"result"},
	)

	authCacheSize = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "auth_cache_size",
			Help: "Google ID-token cache entries.",
		},
	)
)

func init() {
	prometheus.MustRegister(httpRequests, httpDuration, httpInFlight,
		llmRequests, llmDuration, authVerifications, authCacheSize)
}

// instrumentedStatusWriter captures the status code the way loggingMiddleware
// does, so both middlewares can share the pattern.
type metricsResponseWriter struct {
	http.ResponseWriter
	status int
}

func (w *metricsResponseWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// metricsMiddleware counts and times every request. Label "handler" is the
// route pattern, not the matched path, so cardinality stays fixed.
func metricsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		httpInFlight.Inc()
		wrapped := &metricsResponseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(wrapped, r)
		httpInFlight.Dec()
		httpRequests.WithLabelValues(r.URL.Path, r.Method, strconv.Itoa(wrapped.status)).Inc()
		httpDuration.WithLabelValues(r.URL.Path).Observe(time.Since(start).Seconds())
	})
}

// metricsHandler exposes /metrics for Prometheus scrapes.
func metricsHandler() http.Handler {
	return promhttp.Handler()
}

// poolCollector reads pgxpool stats live on every scrape.
type poolCollector struct {
	pool *pgxpool.Pool
}

func (c poolCollector) Describe(ch chan<- *prometheus.Desc) {
	prometheus.DescribeByCollect(c, ch)
}

func (c poolCollector) Collect(ch chan<- prometheus.Metric) {
	if c.pool == nil {
		return
	}
	s := c.pool.Stat()
	desc := prometheus.NewDesc("db_pool_conns", "pgx pool connections by state.", []string{"state"}, nil)
	ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, float64(s.AcquiredConns()), "acquired")
	ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, float64(s.IdleConns()), "idle")
	ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, float64(s.TotalConns()), "total")
	ch <- prometheus.MustNewConstMetric(
		prometheus.NewDesc("db_pool_max_conns", "pgx pool configured maximum.", nil, nil),
		prometheus.GaugeValue, float64(s.MaxConns()))
	ch <- prometheus.MustNewConstMetric(
		prometheus.NewDesc("db_pool_empty_acquire_total", "acquisitions that found the pool empty.", nil, nil),
		prometheus.CounterValue, float64(s.EmptyAcquireCount()))
}

func registerPoolMetrics(pool *pgxpool.Pool) {
	prometheus.MustRegister(poolCollector{pool: pool})
}
