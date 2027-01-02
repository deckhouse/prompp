package promql

import (
	"strings"

	"github.com/prometheus/prometheus/model/labels"
)

// Group and join keys use the exact encoded bytes, including label names.
// Only disjoint projections need scratch space. A key borrowed from a label
// batch is valid through the current evaluation.
type instantIndex struct {
	ids     map[string]int
	scratch []byte
	packed  strings.Builder
}

// To retain a missed key, insert before the next lookup. For a split
// projection the returned string is empty and the key still lives in
// d.scratch. This lets repeated groups probe the map without allocating
// a permanent copy. An empty projection is itself a valid grouping key.
func (d *instantIndex) lookup(metric labels.Labels, names []string, on bool) (string, int, bool) {
	var key string
	key, d.scratch = instantProjection(metric, d.scratch, names, on)
	if len(d.scratch) > 0 {
		i, ok := d.ids[string(d.scratch)]
		return "", i, ok
	}
	i, ok := d.ids[key]
	return key, i, ok
}

// Copy grouping labels to an append-only buffer: a small result must not
// keep an entire source label batch alive. Join-only views need no copy.
func (d *instantIndex) insert(key string, retain bool) string {
	if retain || len(d.scratch) > 0 {
		n := len(d.scratch) + len(key)
		if n > d.packed.Cap()-d.packed.Len() {
			// Old keys retain the old buffer. Start a fresh chunk rather
			// than making Builder copy the old data on every growth.
			size := max(n, min(max(2*d.packed.Len(), 128), 16<<10))
			d.packed.Reset()
			d.packed.Grow(size)
		}
		start := d.packed.Len()
		if len(d.scratch) > 0 {
			d.packed.Write(d.scratch)
		} else {
			d.packed.WriteString(key)
		}
		key = d.packed.String()[start:]
	}
	d.ids[key] = len(d.ids)
	return key
}

// addGroup owns the projected key before the next lookup can reuse scratch.
// An optional plan retains only the resulting labels. Charge each full
// builder chunk when insert switches buffers, then charge the final chunk
// when publishing the plan. WithoutEmpty can also copy the projected key.
func (d *instantIndex) addGroup(p *instantLayout, enh *EvalNodeHelper, metric labels.Labels, grouping []string, key string) labels.Labels {
	if p != nil && len(key)+len(d.scratch) > d.packed.Cap()-d.packed.Len() {
		p.cost += d.packed.Cap()
	}
	key = d.insert(key, true)
	projected := instantGroupingLabels(enh, metric, grouping, key)
	if p != nil {
		p.metrics = append(p.metrics, projected)
		p.cost += len(key)
	}
	return projected
}
