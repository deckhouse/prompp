// Package observations provides fixed-memory histograms for in-process observation windows.
package observations

import (
	"math"
	"math/bits"

	"github.com/prometheus/client_golang/prometheus"
)

// BucketCount covers zero and every positive uint64 value without a dynamic bucket map.
const BucketCount = 66

// Histogram contains cumulative counts of disjoint power-of-two buckets and their sum.
// Bucket zero contains zero; finite bucket i has inclusive upper bound 2^(i-1).
// The last bucket is exported as +Inf. Bucket resolution is not an exact percentile estimate.
// The owner must serialize Observe, Merge and reads.
type Histogram struct {
	count   uint64
	sum     float64
	buckets [BucketCount]uint64
}

// Merge adds an independent histogram with the same bucket schema.
func (h *Histogram) Merge(other *Histogram) {
	h.count += other.count
	h.sum += other.sum

	for index, count := range &other.buckets {
		h.buckets[index] += count
	}
}

// Metric exports a consistent histogram, converting raw values to the metric's unit with scale.
func (h *Histogram) Metric(desc *prometheus.Desc, scale float64, labels ...string) prometheus.Metric {
	buckets := make(map[float64]uint64, BucketCount-1)
	var cumulative uint64

	for index := range BucketCount - 1 {
		cumulative += h.buckets[index]
		buckets[UpperBound(index)*scale] = cumulative
	}

	return prometheus.MustNewConstHistogram(desc, h.count, h.sum*scale, buckets, labels...)
}

// Observe records one value without allocations, clock reads or integer sum overflow.
func (h *Histogram) Observe(value uint64) {
	h.count++
	h.sum += float64(value)
	index := 0

	if value != 0 {
		index = bits.Len64(value-1) + 1
	}

	h.buckets[index]++
}

// UpperBound returns the inclusive raw upper bound of a bucket; the overflow bucket has no finite bound.
func UpperBound(index int) float64 {
	if index == BucketCount-1 {
		return math.Inf(1)
	}

	if index == 0 {
		return 0
	}

	return math.Exp2(float64(index - 1))
}
