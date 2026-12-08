package metrics

import (
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
)

// builder makes the collectors of one role from the defs of its catalogue
// table. Each collector gets the name, labels, help and buckets of its def,
// so the code cannot drift from the table (Spec 10.4).
type builder struct {
	defs map[string]def
	used map[string]bool
	cs   []prometheus.Collector
}

func newBuilder(defs []def) *builder {
	b := &builder{defs: make(map[string]def, len(defs)), used: map[string]bool{}}
	for _, d := range defs {
		b.defs[d.name] = d
	}
	return b
}

// get returns the def of name. An unknown name, a second use, a wrong type or
// a label count that does not fit the field is a programming error of this
// package, so it panics; the tests construct every role.
func (b *builder) get(name string, k kind, vec bool) def {
	d, ok := b.defs[name]
	switch {
	case !ok:
		panic("metrics: no catalogue row " + name)
	case b.used[name]:
		panic("metrics: catalogue row used twice: " + name)
	case d.kind != k:
		panic("metrics: wrong type for " + name)
	case vec != (len(d.labels) > 0):
		panic("metrics: label mismatch for " + name)
	}
	b.used[name] = true
	return d
}

func (b *builder) add(c prometheus.Collector) { b.cs = append(b.cs, c) }

func (b *builder) counterVec(name string) *prometheus.CounterVec {
	d := b.get(name, kindCounter, true)
	v := prometheus.NewCounterVec(prometheus.CounterOpts{Name: d.name, Help: d.help}, d.labels)
	b.add(v)
	return v
}

func (b *builder) counter(name string) prometheus.Counter {
	d := b.get(name, kindCounter, false)
	c := prometheus.NewCounter(prometheus.CounterOpts{Name: d.name, Help: d.help})
	b.add(c)
	return c
}

func (b *builder) gaugeVec(name string) *prometheus.GaugeVec {
	d := b.get(name, kindGauge, true)
	v := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: d.name, Help: d.help}, d.labels)
	b.add(v)
	return v
}

func (b *builder) gauge(name string) prometheus.Gauge {
	d := b.get(name, kindGauge, false)
	g := prometheus.NewGauge(prometheus.GaugeOpts{Name: d.name, Help: d.help})
	b.add(g)
	return g
}

// unsetGauge is a gauge without labels that has no series until its first
// WithLabelValues().Set: a vector with no labels. It is for a value that
// may never be read, for example plumbline_depot_kv_up without depot-kv:
// a gauge that always exports would read 0 and fire an alert (Spec 10.5.1).
func (b *builder) unsetGauge(name string) *prometheus.GaugeVec {
	d := b.get(name, kindGauge, false)
	v := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: d.name, Help: d.help}, nil)
	b.add(v)
	return v
}

// constDesc is the descriptor of a metric without labels whose value a
// custom collector sends with prometheus.MustNewConstMetric (the raw Valkey
// counters of Spec 10.4.5, M2 Q-7).
func (b *builder) constDesc(name string, k kind) *prometheus.Desc {
	d := b.get(name, k, false)
	return prometheus.NewDesc(d.name, d.help, nil, nil)
}

func (b *builder) histogramVec(name string) *prometheus.HistogramVec {
	d := b.get(name, kindHistogram, true)
	v := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: d.name, Help: d.help, Buckets: d.buckets}, d.labels)
	b.add(v)
	return v
}

func (b *builder) histogram(name string) prometheus.Histogram {
	d := b.get(name, kindHistogram, false)
	h := prometheus.NewHistogram(prometheus.HistogramOpts{Name: d.name, Help: d.help, Buckets: d.buckets})
	b.add(h)
	return h
}

func (b *builder) summary(name string, objectives map[float64]float64) prometheus.Summary {
	d := b.get(name, kindSummary, false)
	s := prometheus.NewSummary(prometheus.SummaryOpts{Name: d.name, Help: d.help, Objectives: objectives})
	b.add(s)
	return s
}

// checkAllUsed panics if a catalogue row of the role has no collector.
func (b *builder) checkAllUsed() {
	for name := range b.defs {
		if !b.used[name] {
			panic("metrics: catalogue row without collector: " + name)
		}
	}
}

// register registers each collector of the role on reg.
func (b *builder) register(reg prometheus.Registerer) error {
	b.checkAllUsed()
	var errs []error
	for _, c := range b.cs {
		if err := reg.Register(c); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("metrics: register: %w", err)
	}
	return nil
}

// gate is one collector for a set of collectors that it exposes only while
// on. The controller uses it for its leader metrics: a standby exports only
// the metrics of all roles, plumbline_leader and
// plumbline_token_operations_total, which NewController registers outside
// the gate (Spec 10.4.5, D-13).
//
// Design choice: the values stay in the process while the gate is off, so
// a counter never goes back after a lease loss and a new take on the same
// replica. Describe always sends all descriptors, so the registry checks
// the names at registration.
type gate struct {
	on atomic.Bool
	cs []prometheus.Collector
}

func (g *gate) Describe(ch chan<- *prometheus.Desc) {
	for _, c := range g.cs {
		c.Describe(ch)
	}
}

func (g *gate) Collect(ch chan<- prometheus.Metric) {
	if !g.on.Load() {
		return
	}
	for _, c := range g.cs {
		c.Collect(ch)
	}
}

// ZeroInit creates the series of vec with the value 0 for each combination
// of the value sets, one set for each label of vec in the label order (for
// a curried vec, the labels that are not curried). This is the rule of Spec
// 10.4.1 and Spec 10.5.2: each counter whose label values are a fixed set
// exists with 0, so increase() sees the first event. An existing series
// keeps its value. An empty set creates nothing.
func ZeroInit(vec *prometheus.CounterVec, sets ...[]string) {
	values := make([]string, 0, len(sets))
	var walk func(i int)
	walk = func(i int) {
		if i == len(sets) {
			vec.WithLabelValues(values...).Add(0)
			return
		}
		for _, v := range sets[i] {
			values = append(values, v)
			walk(i + 1)
			values = values[:len(values)-1]
		}
	}
	walk(0)
}

// strs returns the values of a closed set of the package model as strings.
func strs[T ~string](vs []T) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = string(v)
	}
	return out
}
