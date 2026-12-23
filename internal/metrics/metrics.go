// Package metrics owns the Prometheus registry and the service's collectors.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Metrics holds the registry and the collectors shared by the whole service.
type Metrics struct {
	Registry *prometheus.Registry

	HTTPRequests *prometheus.CounterVec
	HTTPDuration *prometheus.HistogramVec

	// ItemsCreated is incremented by the item handlers once per
	// created item, labelled with the item type (assembly or part).
	ItemsCreated *prometheus.CounterVec
}

// New creates a registry with the Go and process collectors and the service
// metrics registered.
func New() *Metrics {
	m := &Metrics{
		Registry: prometheus.NewRegistry(),
		HTTPRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "part_numbers_http_requests_total",
			Help: "HTTP requests handled by the API server.",
		}, []string{"route", "method", "status"}),
		HTTPDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "part_numbers_http_request_duration_seconds",
			Help:    "HTTP request latency of the API server.",
			Buckets: prometheus.DefBuckets,
		}, []string{"route", "method"}),
		ItemsCreated: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "part_numbers_items_created_total",
			Help: "Items (part numbers) created, by type.",
		}, []string{"type"}),
	}
	m.Registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.HTTPRequests, m.HTTPDuration, m.ItemsCreated,
	)
	// Make every type series visible from the start.
	m.ItemsCreated.WithLabelValues("assembly")
	m.ItemsCreated.WithLabelValues("part")
	m.ItemsCreated.WithLabelValues("multibody")
	return m
}
