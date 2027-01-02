package promql

import "strings"

// reductionLayout finds the groups for a computed vector, e.g. the input
// of SUM in sum by (pod) (max by (pod, core) (...)). Such a vector has no
// storage IDs. Repeated evaluations may share its label sequence even if
// every value, timestamp and DropName flag changes.
//
// A hit returns an immutable plan. On a miss, the caller either receives
// a private plan to complete during ordinary grouping or nil to skip caching.
// Endpoint hashes only select a candidate. Validate all labels and row
// boundaries before the caller overwrites the first input sample.
func (c *instantLayouts) reductionLayout(input Vector, grouping []string) (*instantLayout, bool) {
	// Avoid cache traffic for small reductions and cap the cost of
	// validating and retaining a vector that may never recur.
	const minRows, maxRows = 1 << 10, 1 << 15
	n := len(input)
	if !packedPlanLabels || c == nil || len(grouping) == 0 || n < minRows || n > maxRows {
		return nil, false
	}
	key := layoutKey{
		first: uint32(input[0].Metric.Hash()), last: uint32(input[n-1].Metric.Hash()),
		grouped: true, n: n, names: layoutNames(grouping),
	}
	if p := c.lookup(key); p != nil && p.matchesInput(input) {
		return p, true
	}

	// Each row needs a uint32 end offset and group ID. Reserve room for
	// projected labels below the LRU's half-budget limit per entry.
	baseCost := 512 + len(key.names) + 8*n
	limit := min(2<<20, c.limit/4, c.limit/2-baseCost)
	if limit <= 0 {
		return nil, false
	}
	// With stringlabels a projection excluding no names is always a
	// single contiguous span. Measure first, then make one owned copy
	// so a short label set cannot pin the entire input batch.
	total := 0
	for i := range input {
		raw, _ := instantProjection(input[i].Metric, nil, nil, false)
		if len(raw) > limit-total {
			return nil, false
		}
		total += len(raw)
	}
	var buf strings.Builder
	buf.Grow(total)
	p := &instantLayout{key: key, ids: make([]uint32, n), groups: make([]uint32, n)}
	for i := range input {
		raw, _ := instantProjection(input[i].Metric, nil, nil, false)
		buf.WriteString(raw)
		p.ids[i] = uint32(buf.Len())
	}
	p.inputBytes = buf.String()
	p.cost = baseCost + buf.Cap()
	return p, false
}

func (p *instantLayout) matchesInput(input Vector) bool {
	if len(input) != len(p.ids) {
		return false
	}
	var start uint32
	for i, end := range p.ids {
		raw, _ := instantProjection(input[i].Metric, nil, nil, false)
		if p.inputBytes[start:end] != raw {
			return false
		}
		start = end
	}
	return true
}
