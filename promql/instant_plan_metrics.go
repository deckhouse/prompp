package promql

import "github.com/prometheus/client_golang/prometheus"

func (c *instantLayouts) register(reg prometheus.Registerer) {
	if reg == nil {
		return
	}
	reg.MustRegister(
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "prompp_instant_plan_hits_total", Help: "Instant and multi-step selections using a validated, resident label plan."}, func() float64 { return float64(c.hits.Load()) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "prompp_instant_plan_misses_total", Help: "Instant and multi-step selections requiring a label plan build."}, func() float64 { return float64(c.misses.Load()) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "prompp_instant_plan_bytes", Help: "Accounted bytes of published label plans, excluding in-flight work."}, func() float64 { c.mu.Lock(); defer c.mu.Unlock(); return float64(c.used) }),
	)
}
