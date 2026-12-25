package querier_test

import (
	"errors"
	"math"
	"math/bits"
	"runtime/metrics"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
)

const (
	// labelQueryLatencySubdivisions splits each power-of-two interval into eight buckets.
	labelQueryLatencySubdivisions = 8
	// labelQueryLatencyBuckets covers the range of a [time.Duration] in nanoseconds.
	labelQueryLatencyBuckets = labelQueryLatencySubdivisions * 64
)

// BenchmarkConcurrentLabelQueries measures wide instant reads and GC stop latency under contention.
func BenchmarkConcurrentLabelQueries(b *testing.B) {
	h := newLabelBenchmarkHead(b, labelBenchSeries, numberOfShards)
	matcher := labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, labelBenchMetric)
	ctx := b.Context()
	// A querier owns the native buffers of its selections until Close, so each read uses its own querier.
	read := func() (int, error) {
		q := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, 10, 10, 1, 0, nil)
		count := 0
		set := q.Select(ctx, false, nil, matcher)
		for set.Next() {
			if set.At().Labels().Has(labelBenchValue) {
				count++
			}
		}

		return count, errors.Join(set.Err(), q.Close())
	}
	count, err := read()
	require.NoError(b, err)
	require.Equal(b, labelBenchSeries, count)

	var latency [labelQueryLatencyBuckets]uint64
	var mutex sync.Mutex
	const stoppingMetric = "/sched/pauses/stopping/gc:seconds"
	before := []metrics.Sample{{Name: stoppingMetric}}
	after := []metrics.Sample{{Name: stoppingMetric}}

	b.ReportAllocs()
	b.SetParallelism(2)
	metrics.Read(before)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var local [labelQueryLatencyBuckets]uint64
		for pb.Next() {
			start := time.Now()
			count, err := read()
			if err != nil || count != labelBenchSeries {
				b.Errorf("read %d rows: %v", count, err)
				return
			}
			bucket := labelQueryLatencyBucket(uint64(time.Since(start)))
			local[bucket]++
		}
		mutex.Lock()
		for i, count := range local {
			latency[i] += count
		}
		mutex.Unlock()
	})
	b.StopTimer()
	metrics.Read(after)
	b.ReportMetric(labelQueryQuantile(latency[:], 0.50), "p50-request-ns")
	b.ReportMetric(labelQueryQuantile(latency[:], 0.95), "p95-request-ns")
	b.ReportMetric(labelQueryQuantile(latency[:], 0.99), "p99-request-ns")

	baseline := before[0].Value.Float64Histogram()
	end := after[0].Value.Float64Histogram()
	var events uint64
	for i, count := range end.Counts {
		events += count - baseline.Counts[i]
	}
	b.ReportMetric(float64(events), "gc-stops")
	if events != 0 {
		rank := uint64(math.Ceil(float64(events) * 0.99))
		for i, count := range end.Counts {
			count -= baseline.Counts[i]
			if rank <= count {
				b.ReportMetric(end.Buckets[i+1]*float64(time.Second), "p99-gc-stop-ns")
				break
			}
			rank -= count
		}
	}
}

// labelQueryLatencyBucket maps a nanosecond duration to a linear bucket within its power-of-two interval.
func labelQueryLatencyBucket(ns uint64) int {
	shift := max(0, bits.Len64(ns)-bits.Len64(labelQueryLatencySubdivisions))

	return labelQueryLatencySubdivisions*shift + int(ns>>shift)
}

// labelQueryQuantile returns the upper bound of a request duration bucket.
func labelQueryQuantile(histogram []uint64, fraction float64) float64 {
	var total uint64
	for _, count := range histogram {
		total += count
	}
	rank := uint64(math.Ceil(float64(total) * fraction))
	for i, count := range histogram {
		if rank <= count {
			if i < labelQueryLatencySubdivisions {
				return float64(i + 1)
			}

			shift, lo := i/labelQueryLatencySubdivisions-1, i%labelQueryLatencySubdivisions

			return math.Ldexp(float64(labelQueryLatencySubdivisions+lo+1), shift)
		}
		rank -= count
	}

	return 0
}
