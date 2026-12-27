package metrics

import (
	"sort"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/Elven9/fetch-engine/internal/scheduler"
)

// Pools reported by pool_used_units and pool_capacity_units (metrics.md, Label values).
var pools = []string{"http", "reader"}

// gaugeCollector reports the Scheduler's current state from a Gauges snapshot taken at every
// scrape (metrics.md, Changes to v0.1 Components). Without a source it reports nothing.
type gaugeCollector struct {
	src atomic.Pointer[func() scheduler.Gauges]

	queueTasks    *prometheus.Desc
	queueCapacity *prometheus.Desc
	poolUsed      *prometheus.Desc
	poolCapacity  *prometheus.Desc
	inflight      *prometheus.Desc
	pausedKeys    *prometheus.Desc
}

func newGaugeCollector() *gaugeCollector {
	name := func(n string) string { return prometheus.BuildFQName(namespace, "", n) }
	return &gaugeCollector{
		queueTasks:    prometheus.NewDesc(name("queue_tasks"), "Tasks waiting now.", []string{"profile", "state"}, nil),
		queueCapacity: prometheus.NewDesc(name("queue_capacity_tasks"), "engine.queue.max_total.", nil, nil),
		poolUsed:      prometheus.NewDesc(name("pool_used_units"), "Weight units in use.", []string{"pool"}, nil),
		poolCapacity:  prometheus.NewDesc(name("pool_capacity_units"), "Pool capacity in weight units.", []string{"pool"}, nil),
		inflight:      prometheus.NewDesc(name("inflight_attempts"), "Leases held.", []string{"cost"}, nil),
		pausedKeys:    prometheus.NewDesc(name("paused_keys"), "Pacing keys paused by Retry-After now.", nil, nil),
	}
}

func (c *gaugeCollector) setSource(src func() scheduler.Gauges) {
	if src == nil {
		c.src.Store(nil)
		return
	}
	c.src.Store(&src)
}

func (c *gaugeCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.queueTasks
	ch <- c.queueCapacity
	ch <- c.poolUsed
	ch <- c.poolCapacity
	ch <- c.inflight
	ch <- c.pausedKeys
}

// Collect emits queue_tasks for both states of every profile present in the snapshot, both
// pools and every cost class (0 when absent), the queue capacity and the paused keys.
func (c *gaugeCollector) Collect(ch chan<- prometheus.Metric) {
	src := c.src.Load()
	if src == nil {
		return
	}
	g := (*src)()
	gauge := func(d *prometheus.Desc, v int, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, float64(v), labels...)
	}
	profiles := map[string]struct{}{}
	for p := range g.Queued {
		profiles[p] = struct{}{}
	}
	for p := range g.Delayed {
		profiles[p] = struct{}{}
	}
	names := make([]string, 0, len(profiles))
	for p := range profiles {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		gauge(c.queueTasks, g.Queued[p], p, "queued")
		gauge(c.queueTasks, g.Delayed[p], p, "delayed")
	}
	gauge(c.queueCapacity, g.QueueMaxTotal)
	for _, p := range pools {
		use := g.Pools[p]
		gauge(c.poolUsed, use.Used, p)
		gauge(c.poolCapacity, use.Capacity, p)
	}
	for _, cc := range costs {
		gauge(c.inflight, g.Inflight[cc], string(cc))
	}
	gauge(c.pausedKeys, g.PausedKeys)
}
