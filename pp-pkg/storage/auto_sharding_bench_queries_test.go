//go:build linux

package storage

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/promql"
)

// autoShardingBenchQueryInterval fixes identical offered query cadence in both comparison arms.
const autoShardingBenchQueryInterval = 10 * time.Millisecond

// autoShardingBenchQueries owns one actual PromQL worker, including cancellation and latency receipts.
type autoShardingBenchQueries struct {
	engine    *promql.Engine
	adapter   *Adapter
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	latencies []time.Duration
	err       error
}

// newAutoShardingBenchQueries binds query accounting to the same Adapter used by append writers.
func newAutoShardingBenchQueries(b *testing.B, f *adapterObservationBench) *autoShardingBenchQueries {
	b.Helper()
	ctx, cancel := context.WithCancel(b.Context())
	q := &autoShardingBenchQueries{
		engine: promql.NewEngine(promql.EngineOpts{
			MaxSamples: 1_000_000, Timeout: time.Second, LookbackDelta: 30 * 24 * time.Hour,
			QueryObserver: f.adapter.QueryObserver(),
		}),
		adapter: f.adapter, ctx: ctx, cancel: cancel, done: make(chan struct{}),
	}
	b.Cleanup(func() { require.NoError(b, q.engine.Close()) })

	return q
}

// Report exports real query counts and end-to-end query p95, rather than a manufactured query profile.
func (q *autoShardingBenchQueries) Report(b *testing.B) {
	b.Helper()
	require.NoError(b, q.err)
	b.ReportMetric(float64(len(q.latencies)), "query-calls")
	if b.Elapsed() >= time.Second {
		require.NotEmpty(b, q.latencies)
	}

	if len(q.latencies) == 0 {
		return
	}

	slices.Sort(q.latencies)
	b.ReportMetric(float64(q.latencies[(95*len(q.latencies)+99)/100-1]), "query-p95-ns")
}

// Start begins queries at the same workload release barrier as the append writers and HTTP exporter.
func (q *autoShardingBenchQueries) Start(start <-chan struct{}) {
	go func() {
		defer close(q.done)
		<-start
		ticker := time.NewTicker(autoShardingBenchQueryInterval)
		defer ticker.Stop()

		for {
			if q.err = q.query(); q.err != nil {
				return
			}

			select {
			case <-q.ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// Stop joins the current query and prevents further scheduled executions.
func (q *autoShardingBenchQueries) Stop() {
	q.cancel()
	<-q.done
}

// query executes an instant aggregation over the actual data appended to the two-shard head.
func (q *autoShardingBenchQueries) query() error {
	start := time.Now()
	query, err := q.engine.NewInstantQuery(
		q.ctx, q.adapter, nil, "sum("+observerBenchMetric+")", time.UnixMilli(1<<31-1),
	)
	if err != nil {
		return fmt.Errorf("create mixed benchmark query: %w", err)
	}

	result := query.Exec(q.ctx)
	vector, vectorErr := result.Vector()
	series := len(vector)
	query.Close()
	if result.Err != nil {
		if q.ctx.Err() != nil {
			return nil
		}

		return fmt.Errorf("execute mixed benchmark query: %w", result.Err)
	}

	if vectorErr != nil {
		return fmt.Errorf("read mixed benchmark query result: %w", vectorErr)
	}

	if series != 1 {
		return fmt.Errorf("mixed benchmark query returned %d aggregation rows, expected one", series)
	}

	q.latencies = append(q.latencies, time.Since(start))

	return nil
}
