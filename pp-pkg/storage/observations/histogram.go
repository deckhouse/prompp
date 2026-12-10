// Package observations provides fixed-memory histograms for in-process observation windows.
package observations

import (
	"math"
	"math/bits"

	"github.com/prometheus/client_golang/prometheus"
)

// BucketCount covers zero and every positive uint64 value without a dynamic bucket map.
const BucketCount = 66

// percentileScale represents percentages in the nearest-rank calculation.
const percentileScale = 100

// Bounds contains the observation count and the bucket containing a nearest-rank percentile.
// The interval is (Lower, Upper], except for the zero bucket [0, 0]; overflow has Upper=+Inf.
// Bounds must not be interpreted as an interpolated or exact percentile.
type Bounds struct {
	Count uint64
	Lower float64
	Upper float64
}

// Histogram contains cumulative counts of disjoint power-of-two buckets and their sum.
// Bucket zero contains zero; finite bucket i has inclusive upper bound 2^(i-1).
// The last bucket is exported as +Inf. Bucket resolution is not an exact percentile estimate.
// The owner must serialize Observe, Merge and reads.
type Histogram struct {
	count   uint64
	sum     float64
	buckets [BucketCount]uint64
}

// Delta subtracts a prior cumulative histogram without modifying either observation.
// A reset in any bucket, count or sum returns false; an empty valid delta remains known.
// The previous histogram must be non-nil and use the same bucket schema.
func (h *Histogram) Delta(previous *Histogram) (Histogram, bool) {
	if h.count < previous.count || h.sum < previous.sum {
		return Histogram{}, false
	}

	result := Histogram{count: h.count - previous.count, sum: h.sum - previous.sum}
	var total uint64

	for index, count := range &h.buckets {
		if count < previous.buckets[index] {
			return Histogram{}, false
		}

		delta := count - previous.buckets[index]
		if delta > result.count-total {
			return Histogram{}, false
		}

		result.buckets[index] = delta
		total += delta
	}

	return result, total == result.count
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

// Quantile returns the bucket bounds of the nearest-rank percentile in [1, 100].
// Empty histograms and invalid percentiles return false; finite and overflow bounds remain distinct.
func (h *Histogram) Quantile(percentile uint8) (Bounds, bool) {
	if h.count == 0 || percentile == 0 || percentile > percentileScale {
		return Bounds{}, false
	}

	// Split the product so the rank remains exact even above float64 integer precision.
	rank := h.count/percentileScale*uint64(percentile) +
		(h.count%percentileScale*uint64(percentile)+percentileScale-1)/percentileScale
	var total uint64

	for index, count := range &h.buckets {
		total += count
		if total >= rank {
			return Bounds{
				Count: h.count,
				Lower: UpperBound(max(index-1, 0)),
				Upper: UpperBound(index),
			}, true
		}
	}

	return Bounds{}, false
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
