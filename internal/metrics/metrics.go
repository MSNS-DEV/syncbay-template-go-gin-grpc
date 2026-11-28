// Package metrics defines the Prometheus metrics: HTTP and gRPC request counters and latency
// histograms, movement counters, and inventory gauges read from the database at scrape time.
package metrics

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/store"
)

// Metrics groups every collector the service updates.
type Metrics struct {
	Registry *prometheus.Registry

	HTTPRequests  *prometheus.CounterVec
	HTTPDuration  *prometheus.HistogramVec
	GRPCRequests  *prometheus.CounterVec
	GRPCDuration  *prometheus.HistogramVec
	Movements     *prometheus.CounterVec
	MovementUnits *prometheus.CounterVec
	Rejected      *prometheus.CounterVec
	AuthFailures  *prometheus.CounterVec
}

var latencyBuckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}

// New registers every metric on a fresh registry. statsFn and subscribers feed the gauges.
func New(statsFn func(context.Context) (store.Stats, error), subscribers func() int, log *slog.Logger) *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		Registry: reg,
		HTTPRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total", Help: "HTTP requests by method, route template and status code.",
		}, []string{"method", "route", "code"}),
		HTTPDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "http_request_duration_seconds", Help: "HTTP request latency by method and route template.", Buckets: latencyBuckets,
		}, []string{"method", "route"}),
		GRPCRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "grpc_server_handled_total", Help: "gRPC calls completed, by full method and status code.",
		}, []string{"grpc_method", "grpc_code"}),
		GRPCDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "grpc_server_handling_seconds", Help: "gRPC call latency (streams: lifetime) by full method.", Buckets: latencyBuckets,
		}, []string{"grpc_method"}),
		Movements: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "inventory_movements_total", Help: "Stock movements applied, by kind and API (rest or grpc).",
		}, []string{"kind", "api"}),
		MovementUnits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "inventory_movement_units_total", Help: "Absolute units moved by applied movements, by kind.",
		}, []string{"kind"}),
		Rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "inventory_movements_rejected_total", Help: "Movements refused, by reason (insufficient_stock, invalid, not_found).",
		}, []string{"reason"}),
		AuthFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "inventory_write_auth_failures_total", Help: "Writes refused before reaching the domain, by reason (missing_key, invalid_key, rate_limited).",
		}, []string{"reason"}),
	}
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.HTTPRequests, m.HTTPDuration, m.GRPCRequests, m.GRPCDuration,
		m.Movements, m.MovementUnits, m.Rejected, m.AuthFailures,
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "inventory_low_stock_subscribers", Help: "Open LowStock gRPC streams and SSE connections.",
		}, func() float64 { return float64(subscribers()) }),
		&statsCollector{stats: statsFn, log: log},
	)
	return m
}

var (
	descProducts   = prometheus.NewDesc("inventory_products", "Products in the catalogue.", nil, nil)
	descWarehouses = prometheus.NewDesc("inventory_warehouses", "Warehouses.", nil, nil)
	descUnits      = prometheus.NewDesc("inventory_units_on_hand", "Units on hand across all warehouses.", nil, nil)
	descLow        = prometheus.NewDesc("inventory_low_stock_products", "Products at or below their low-stock threshold.", nil, nil)
	descUp         = prometheus.NewDesc("inventory_stats_up", "1 when the inventory gauges could be read from the database.", nil, nil)
)

// statsCollector reads the inventory gauges with one query per scrape, so they are always exact.
type statsCollector struct {
	stats func(context.Context) (store.Stats, error)
	log   *slog.Logger
}

func (c *statsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- descProducts
	ch <- descWarehouses
	ch <- descUnits
	ch <- descLow
	ch <- descUp
}

func (c *statsCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st, err := c.stats(ctx)
	if err != nil {
		c.log.Warn("metrics: inventory stats unavailable", "error", err.Error())
		ch <- prometheus.MustNewConstMetric(descUp, prometheus.GaugeValue, 0)
		return
	}
	ch <- prometheus.MustNewConstMetric(descUp, prometheus.GaugeValue, 1)
	ch <- prometheus.MustNewConstMetric(descProducts, prometheus.GaugeValue, float64(st.Products))
	ch <- prometheus.MustNewConstMetric(descWarehouses, prometheus.GaugeValue, float64(st.Warehouses))
	ch <- prometheus.MustNewConstMetric(descUnits, prometheus.GaugeValue, float64(st.UnitsOnHand))
	ch <- prometheus.MustNewConstMetric(descLow, prometheus.GaugeValue, float64(st.LowStockProducts))
}
