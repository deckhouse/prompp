//go:build linux

package storage

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	pp_model "github.com/prometheus/prometheus/pp/go/model"
	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/services/mock"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

const (
	// observerBenchMetric identifies the stable series used by the Adapter workload.
	observerBenchMetric = "adapter_observer_bench"
	// observerBenchWarmup primes each writer's labels and relabeling cache before timing.
	observerBenchWarmup = 16
)

// adapterObservationBench owns a real file-backed Adapter and independent per-writer inputs and states.
type adapterObservationBench struct {
	ctx      context.Context
	adapter  *Adapter
	registry *prometheus.Registry
	inputs   [][]pp_model.TimeSeries
	states   []*cppbridge.StateV2
	samples  int
	exporter *adapterObservationExport
	profiler *adapterObservationProfiler
	queries  *autoShardingBenchQueries
}

// newAdapterObservationBench creates a real two-shard head with isolated writer states and stable series.
func newAdapterObservationBench(b *testing.B, samples, writers int) *adapterObservationBench {
	b.Helper()
	profiler := newAdapterObservationProfiler(b)
	registry := prometheus.NewRegistry()
	clock := clockwork.NewRealClock()
	dir := b.TempDir()
	log, err := catalog.NewFileLogV2(filepath.Join(dir, "catalog.log"))
	require.NoError(b, err)
	b.Cleanup(func() { require.NoError(b, log.Close()) })
	ctlg, err := catalog.New(clock, log, catalog.DefaultIDGenerator{}, catalog.DefaultMaxLogFileSize, registry)
	require.NoError(b, err)
	builder := pp_storage.NewBuilder(ctlg, dir, 64<<20, registry, 0)
	head, err := builder.Build(0, 2)
	require.NoError(b, err)
	proxy := pp_storage.NewProxy(
		container.NewWeighted(head, container.DefaultBackPressure),
		keeper.NewKeeper[pp_storage.Head](4, &mock.RemovedHeadNotifierMock{NotifyFunc: func() {}}),
		services.CFSViaRange[*shard.Shard, *pp_storage.Head],
	)
	b.Cleanup(func() { require.NoError(b, proxy.Close()) })
	f := &adapterObservationBench{
		ctx:      b.Context(),
		adapter:  NewAdapter(clock, proxy, builder, func() {}, registry),
		registry: registry,
		inputs:   make([][]pp_model.TimeSeries, writers),
		states:   make([]*cppbridge.StateV2, writers),
		samples:  samples,
		profiler: profiler,
	}
	b.Cleanup(func() { require.NoError(b, f.adapter.Close()) })
	relabeler, err := cppbridge.NewStatelessRelabeler(nil)
	require.NoError(b, err)

	for writer := range writers {
		f.states[writer] = cppbridge.NewStateV2()
		f.states[writer].SetStatelessRelabeler(relabeler)
		f.states[writer].SetRelabelerOptions(&cppbridge.RelabelerOptions{HonorTimestamps: true})
		f.inputs[writer] = make([]pp_model.TimeSeries, samples)

		for series := range samples {
			f.inputs[writer][series] = pp_model.TimeSeries{
				LabelSet: pp_model.NewLabelSetBuilder().
					Set(labels.MetricName, observerBenchMetric).
					Set(model.JobLabel, "bench").
					Set("worker", strconv.Itoa(writer)).
					Set("series", strconv.Itoa(series)).Build(),
				Value: float64(series + 1),
			}
		}
	}

	require.True(b, f.adapter.appendRecorders.Stages.Stripe(0).Enabled())
	require.True(b, f.adapter.appendRecorders.Shards.Stripe(0).Enabled())

	return f
}

// warmup primes each writer's append and relabeling caches outside the measured interval.
func (f *adapterObservationBench) warmup(b *testing.B) {
	b.Helper()
	for writer := range f.states {
		for round := range observerBenchWarmup {
			_, err := f.append(writer, round)
			require.NoError(b, err)
		}
	}
}

// BenchmarkAdapterObservations measures real Adapter calls, including admission, shards and buffered WAL encoding.
// ADAPTER_APPEND_OBSERVATIONS=0 disables workload observations without disabling ordinary append metrics.
func BenchmarkAdapterObservations(b *testing.B) {
	for _, samples := range []int{1, 1000} {
		for _, writers := range []int{1, 4} {
			b.Run(fmt.Sprintf("samples=%d/writers=%d", samples, writers), func(b *testing.B) {
				f := newAdapterObservationBench(b, samples, writers)
				if os.Getenv("ADAPTER_APPEND_OBSERVATIONS") != "0" {
					f.adapter.enableObservations(f.registry)
				}
				f.warmup(b)
				f.measure(b)
			})
		}
	}
}

// append advances the input timestamp and measures only the synchronous Adapter call.
func (f *adapterObservationBench) append(writer, sequence int) (time.Duration, error) {
	f.states[writer].SetDefTimestamp(int64(sequence + 1))

	for index := range f.inputs[writer] {
		f.inputs[writer][index].Timestamp = uint64(sequence + 1)
	}

	batch := timeSeriesBatch{timeSeries: f.inputs[writer]}
	start := time.Now()
	stats, err := f.adapter.AppendTimeSeries(f.ctx, &batch, f.states[writer], false)
	elapsed := time.Since(start)

	if err == nil && stats.SamplesAdded != uint32(f.samples) {
		err = fmt.Errorf("added %d samples, expected %d", stats.SamplesAdded, f.samples)
	}

	return elapsed, err
}

// check verifies observation totals and queries all samples after the measured interval.
func (f *adapterObservationBench) check(b *testing.B) {
	b.Helper()
	calls := uint64(b.N + len(f.states)*observerBenchWarmup)
	if observations := f.adapter.appendObservations; observations != nil {
		profile := observations.Snapshot()
		snapshot := profile.Load()
		require.Equal(b, calls, snapshot.Offered.Calls)
		require.Equal(b, calls, snapshot.Completed.Calls)
		require.Equal(b, calls*uint64(f.samples), snapshot.Completed.Samples)
		require.Zero(b, snapshot.Waiting)
		require.Zero(b, snapshot.Inflight)
		b.ReportMetric(1, "observer-on")
	} else {
		b.ReportMetric(0, "observer-on")
	}

	q, err := f.adapter.Querier(0, math.MaxInt64)
	require.NoError(b, err)
	b.Cleanup(func() { require.NoError(b, q.Close()) })
	series := q.Select(
		b.Context(), false, nil, labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, observerBenchMetric),
	)
	var count, seriesCount uint64
	var sum float64

	for series.Next() {
		seriesCount++
		it := series.At().Iterator(nil)

		for typ := it.Next(); typ != chunkenc.ValNone; typ = it.Next() {
			if typ != chunkenc.ValFloat {
				b.Fatalf("unexpected sample type: %v", typ)
			}
			_, value := it.At()
			count++
			sum += value
		}

		require.NoError(b, it.Err())
	}

	require.NoError(b, series.Err())
	require.Equal(b, uint64(len(f.states)*f.samples), seriesCount)
	require.Equal(b, calls*uint64(f.samples), count)
	require.Equal(b, float64(calls)*float64(f.samples*(f.samples+1))/2, sum)
	f.checkStages(b)
}

// checkStages verifies that both builds executed the existing caller stage recorder for every append.
func (f *adapterObservationBench) checkStages(b *testing.B) {
	families, err := f.registry.Gather()
	require.NoError(b, err)
	var recorded float64

	for _, family := range families {
		if family.GetName() != "prompp_head_append_stage_executions_total" {
			continue
		}

		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetValue() == "semaphore_wait" {
					recorded = metric.GetCounter().GetValue()
				}
			}
		}
	}

	require.Equal(b, float64(b.N+len(f.states)*observerBenchWarmup), recorded)
}

// measure releases ready writers together and excludes setup, validation and cleanup from timing.
func (f *adapterObservationBench) measure(b *testing.B) {
	latencies := make([]time.Duration, b.N)
	errs := make([]error, len(f.states))
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(len(f.states))
	done.Add(len(f.states))

	for writer := range f.states {
		go func() {
			ready.Done()
			<-start

			for index := b.N * writer / len(f.states); index < b.N*(writer+1)/len(f.states); index++ {
				latencies[index], errs[writer] = f.append(writer, observerBenchWarmup+index)

				if errs[writer] != nil {
					break
				}
			}

			done.Done()
		}()
	}

	ready.Wait()
	f.profiler.Start(b)

	if f.exporter != nil {
		f.exporter.Start(start)
	}
	if f.queries != nil {
		f.queries.Start(start)
	}

	b.ReportAllocs()
	b.ResetTimer()
	cpuStart := observationBenchCPU(b)
	close(start)
	done.Wait()

	if f.exporter != nil {
		f.exporter.Stop()
	}
	if f.queries != nil {
		f.queries.Stop()
	}

	cpuEnd := observationBenchCPU(b)
	b.StopTimer()
	f.profiler.Stop(b)

	for _, err := range errs {
		require.NoError(b, err)
	}

	slices.Sort(latencies)
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "appends/s")
	b.ReportMetric(float64(b.N*f.samples)/b.Elapsed().Seconds(), "samples/s")
	b.ReportMetric(float64(cpuEnd-cpuStart)/float64(b.N), "cpu-ns/op")
	b.ReportMetric(float64(latencies[(b.N-1)/2]), "p50-ns/op")
	b.ReportMetric(float64(latencies[(95*b.N+99)/100-1]), "p95-ns/op")
	b.ReportMetric(float64(latencies[(99*b.N+99)/100-1]), "p99-ns/op")
	f.check(b)

	if f.exporter != nil {
		f.exporter.Report(b)
	}
	if f.queries != nil {
		f.queries.Report(b)
	}
}

// observationBenchCPU returns process CPU time across all Go and native threads.
func observationBenchCPU(b *testing.B) int64 {
	b.Helper()
	var usage syscall.Rusage
	require.NoError(b, syscall.Getrusage(syscall.RUSAGE_SELF, &usage))

	return usage.Utime.Nano() + usage.Stime.Nano()
}
