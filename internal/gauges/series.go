package gauges

import (
	"strings"

	"github.com/prometheus/client_golang/prometheus"
)

// labeled is one series: its label values in the order of the vector, and
// its value.
type labeled struct {
	values []string
	v      float64
}

// series keeps the label sets that a gauge vector got at the last apply.
type series struct {
	vec  *prometheus.GaugeVec
	prev map[string]labeled
}

// apply sets each series of values and deletes the series of the last apply
// that values does not have.
func (s *series) apply(values map[string]labeled) {
	for k, l := range values {
		s.vec.WithLabelValues(l.values...).Set(l.v)
		delete(s.prev, k)
	}
	for _, l := range s.prev {
		s.vec.DeleteLabelValues(l.values...)
	}
	s.prev = make(map[string]labeled, len(values))
	for k, l := range values {
		s.prev[k] = l
	}
}

func labels1(m map[string]float64) map[string]labeled {
	out := make(map[string]labeled, len(m))
	for k, v := range m {
		out[k] = labeled{values: []string{k}, v: v}
	}
	return out
}

func labelsN[K [2]string | [3]string](m map[K]float64) map[string]labeled {
	out := make(map[string]labeled, len(m))
	for k, v := range m {
		vs := make([]string, len(k))
		for i := range len(k) {
			vs[i] = k[i]
		}
		out[strings.Join(vs, "\x00")] = labeled{values: vs, v: v}
	}
	return out
}

// setOne sets the series of values and keeps the other series of the last
// apply: the update of one organization (Controller.SetRateSnapshot).
func (s *series) setOne(values map[string]labeled) {
	if s.prev == nil {
		s.prev = map[string]labeled{}
	}
	for k, l := range values {
		s.vec.WithLabelValues(l.values...).Set(l.v)
		s.prev[k] = l
	}
}
