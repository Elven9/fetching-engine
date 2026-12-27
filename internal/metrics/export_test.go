package metrics

import "github.com/prometheus/client_golang/prometheus"

// Registry exposes the Metrics registry to the external tests, to gather from it and to
// register a failing collector.
func (m *Metrics) Registry() *prometheus.Registry { return m.reg }
