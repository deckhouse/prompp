//go:build !slicelabels && !dedupelabels

package querier_test

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

const (
	rangeCounterName = "d8_virtualization_virtualmachine_cpu_usage_seconds_total"
	rangeExpr        = "sum(sum by (namespace,name)(max by(namespace,name,core)(rate(" + rangeCounterName + "[2m]))))"
)

func rangeFixture(rows int) []storagetest.TimeSeries {
	d := make([]storagetest.TimeSeries, rows)
	for i := range d {
		d[i].Labels = labels.FromStrings("__name__", rangeCounterName, "core", strconv.Itoa(i%2),
			"namespace", fmt.Sprintf("dvp-%02d", (i/2)%25), "name", fmt.Sprintf("vm-%04d", i/2),
			"node", fmt.Sprintf("worker-%04d", (i/2)%500), "instance", "vm-0000", "job", "vm",
			"pod", "virtualization-controller-0")
		for j := 1; j <= 4; j++ {
			v := float64(10*i + j)
			if i%13 == 0 && j == 3 {
				v = 0
			}
			if i%17 == 0 && j == 2 {
				v = math.Float64frombits(value.StaleNaN)
			}
			d[i].Samples = append(d[i].Samples, cppbridge.Sample{Timestamp: int64(j * 30000), Value: v})
		}
	}
	return d
}

func rangeEngine(maxSamples int) *promql.Engine {
	return promql.NewEngine(promql.EngineOpts{
		EnableInstantVectors: true, EnableInstantPlans: true, EnablePerStepStats: true,
		MaxSamples: maxSamples, Timeout: 30 * time.Second,
		LabelReplaceCacheSize: -1, LabelReplaceRegexCacheSize: -1,
	})
}

type rangeProbe struct {
	storage.Querier
	calls    int
	advances int
	useBatch bool
}

type rangeProbeSet struct {
	storage.SeriesSet
	owner *rangeProbe
}

func (p *rangeProbeSet) Next() bool {
	p.owner.advances++
	return p.SeriesSet.Next()
}

func (p *rangeProbeSet) RangeFloatBatches() ([]storage.RangeFloatBatch, bool) {
	b, ok := p.SeriesSet.(storage.RangeFloatBatchSet)
	if !ok || !p.owner.useBatch {
		return nil, false
	}
	sets, ok := b.RangeFloatBatches()
	if ok {
		p.owner.calls++
	}
	return sets, ok
}

func (p *rangeProbe) Select(ctx context.Context, sorted bool, hints *storage.SelectHints, m ...*labels.Matcher) storage.SeriesSet {
	return &rangeProbeSet{p.Querier.Select(ctx, sorted, hints, m...), p}
}

// Exercise a real two-shard head. Query close must free native buffers even
// on layout hits, and a second selection at the SAME timestamp must see an
// intervening write to the counter with an unchanged series ID.
func (s *QuerierSuite) TestRangeFloatBatchFreshness() {
	h := s.head
	s.T().Cleanup(func() { s.Require().NoError(h.Close()) })
	rows := rangeFixture(151)
	s.appendTimeSeries(rows)
	type outcome struct {
		peak     int
		total    int64
		value    string
		warnings int
		err      string
	}
	run := func(e *promql.Engine, useBatch bool, expr string) outcome {
		probe := &rangeProbe{useBatch: useBatch}
		store := storage.QueryableFunc(func(mint, maxt int64) (storage.Querier, error) {
			child := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, mint, maxt, 1, 0, nil)
			probe.Querier = querier.NewMultiQuerier([]storage.Querier{child})
			return probe, nil
		})
		q, err := e.NewInstantQuery(s.context, store, promql.NewPrometheusQueryOpts(true, time.Second), expr, time.UnixMilli(131000))
		s.Require().NoError(err)
		defer q.Close()
		r := q.Exec(s.context)
		if useBatch {
			s.Require().Equal(1, probe.calls)
		}
		out := outcome{peak: q.Stats().Samples.PeakSamples, total: q.Stats().Samples.TotalSamples, warnings: len(r.Warnings)}
		if r.Err != nil {
			out.err = fmt.Sprintf("%T: %v", r.Err, r.Err)
		} else {
			out.value = r.Value.String()
		}
		return out
	}
	for _, limit := range []int{2, 141, 1 << 20} {
		e := rangeEngine(limit)
		for _, expr := range []string{rangeExpr, "sum(increase(" + rangeCounterName + "[2m]))"} {
			want := run(e, false, expr)
			s.Require().Equal(want, run(e, true, expr))
			s.Require().Equal(want, run(e, true, expr))
			if limit == 1<<20 {
				s.Require().Empty(want.err)
			} else {
				s.Require().NotEmpty(want.err)
			}
		}
		s.Require().NoError(e.Close())
	}
	e := rangeEngine(1 << 20)
	defer e.Close()
	old := run(e, true, rangeExpr)
	s.appendTimeSeries([]storagetest.TimeSeries{{Labels: rows[1].Labels, Samples: []cppbridge.Sample{{Timestamp: 129000, Value: 200000}}}})
	actual := run(e, true, rangeExpr)
	s.Require().Equal(run(e, false, rangeExpr), actual)
	s.Require().NotEqual(old.value, actual.value)
	s.Require().Equal(old.total+1, actual.total)
}

func TestRangeFloatBatchOwnership(t *testing.T) {
	lss, ds := shard.NewLSS(), shard.NewDataStorage(false, false)
	rows := rangeFixture(155)
	storagetest.MustAppendTimeSeriesToLSSAndDataStorage(lss, ds, rows...)
	m := model.LabelMatcher{Name: "__name__", Value: rangeCounterName, MatcherType: model.MatcherTypeExactMatch}
	ss, owner := newTestSeriesSet(t, lss, ds, 1, 120000, cppbridge.NoDownsampling, m)
	defer owner.Close()
	bs, ok := ss.RangeFloatBatches()
	require.True(t, ok)
	require.Len(t, bs, 1)
	b := bs[0]
	require.Equal(t, len(rows), b.Rows())
	// A failed fast path can still use the original iterator from index zero.
	for i := range rows {
		m, err := b.RowLabels(i)
		require.NoError(t, err)
		require.True(t, ss.Next())
		require.Equal(t, ss.At().Labels(), m)
	}
	require.False(t, ss.Next())
	_, ok = ss.RangeFloatBatches()
	require.False(t, ok)
	ss2, owner2 := newTestSeriesSet(t, lss, ds, 1, 120000, cppbridge.NoDownsampling, m)
	owner2.Close()
	_, ok = ss2.RangeFloatBatches()
	require.False(t, ok)
}

// Compare the native cursor to the ordinary iterator at every step,
// with resets, stale markers, limits and an intervening append.
func (s *QuerierSuite) TestMultiStepBatchFreshness() {
	h := s.head
	s.T().Cleanup(func() { s.Require().NoError(h.Close()) })
	rows := rangeFixture(151)
	s.appendTimeSeries(rows)
	type outcome struct {
		peak     int
		total    int64
		value    string
		warnings int
		err      string
	}
	run := func(e *promql.Engine, useBatch bool, expr string) outcome {
		probe := &rangeProbe{useBatch: useBatch}
		store := storage.QueryableFunc(func(mint, maxt int64) (storage.Querier, error) {
			child := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, mint, maxt, 1, 0, nil)
			probe.Querier = querier.NewMultiQuerier([]storage.Querier{child})
			return probe, nil
		})
		q, err := e.NewRangeQuery(s.context, store, promql.NewPrometheusQueryOpts(true, 15*time.Second), expr, time.UnixMilli(71000), time.UnixMilli(131000), 30*time.Second)
		s.Require().NoError(err)
		defer q.Close()
		r := q.Exec(s.context)
		if useBatch {
			s.Require().Equal(1, probe.calls)
			s.Require().Zero(probe.advances)
		}
		out := outcome{peak: q.Stats().Samples.PeakSamples, total: q.Stats().Samples.TotalSamples, warnings: len(r.Warnings)}
		if r.Err != nil {
			out.err = fmt.Sprintf("%T: %v", r.Err, r.Err)
		} else {
			out.value = r.Value.String()
		}
		return out
	}
	for _, limit := range []int{2, 141, 1 << 20} {
		e := rangeEngine(limit)
		for _, expr := range []string{rangeCounterName, "sum by(namespace)(" + rangeCounterName + ")", rangeExpr, "sum(increase(" + rangeCounterName + "[2m]))"} {
			want := run(e, false, expr)
			s.Require().Equal(want, run(e, true, expr))
			s.Require().Equal(want, run(e, true, expr))
			if limit == 1<<20 {
				s.Require().Empty(want.err)
				s.Require().Positive(want.total)
				// Of 151*3 results, nine stale samples disappear at 71s.
				if expr == rangeCounterName {
					s.Require().Equal(int64(444), want.total)
				}
			} else {
				s.Require().NotEmpty(want.err)
			}
		}
		s.Require().NoError(e.Close())
	}
	e := rangeEngine(1 << 20)
	defer e.Close()
	old := run(e, true, rangeExpr)
	s.appendTimeSeries([]storagetest.TimeSeries{{Labels: rows[1].Labels, Samples: []cppbridge.Sample{{Timestamp: 129000, Value: 200000}}}})
	actual := run(e, true, rangeExpr)
	s.Require().Equal(run(e, false, rangeExpr), actual)
	s.Require().NotEqual(old.value, actual.value)
	s.Require().Equal(old.total+1, actual.total)
}

func (s *QuerierSuite) TestLongFloatGrid() {
	h := s.head
	s.T().Cleanup(func() { s.Require().NoError(h.Close()) })
	rows := rangeFixture(96)
	// Cross both 64-point batches and physical chunks. Probe before,
	// at and after stale markers and exact lookback boundaries.
	for i := range rows {
		for j := 5; j < 277; j++ {
			if (j+i)%29 == 0 {
				continue
			}
			v := float64(i*j) / 3
			if j%63 == 0 {
				v = math.Float64frombits(value.StaleNaN)
			}
			rows[i].Samples = append(rows[i].Samples, cppbridge.Sample{Timestamp: int64(j * 30000), Value: v})
		}
	}
	s.appendTimeSeries(rows)
	type outcome struct {
		peak     int
		total    int64
		value    string
		warnings int
		err      string
	}
	run := func(e *promql.Engine, useBatch bool, expr string) outcome {
		probe := &rangeProbe{useBatch: useBatch}
		store := storage.QueryableFunc(func(mint, maxt int64) (storage.Querier, error) {
			child := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, mint, maxt, 1, 0, nil)
			probe.Querier = querier.NewMultiQuerier([]storage.Querier{child})
			return probe, nil
		})
		q, err := e.NewRangeQuery(s.context, store, promql.NewPrometheusQueryOpts(true, 45*time.Second), expr, time.UnixMilli(30000), time.UnixMilli(8300000), 15*time.Second)
		s.Require().NoError(err)
		defer q.Close()
		r := q.Exec(s.context)
		if useBatch {
			s.Require().Equal(1, probe.calls)
			s.Require().Zero(probe.advances)
		}
		out := outcome{peak: q.Stats().Samples.PeakSamples, total: q.Stats().Samples.TotalSamples, warnings: len(r.Warnings)}
		if r.Err != nil {
			out.err = fmt.Sprintf("%T: %v", r.Err, r.Err)
		} else {
			out.value = r.Value.String()
		}
		return out
	}
	for _, limit := range []int{2, 141, 1 << 20} {
		e := rangeEngine(limit)
		for _, expr := range []string{rangeCounterName, "sum by(namespace)(" + rangeCounterName + ")", rangeExpr, "sum(increase(" + rangeCounterName + "[2m]))"} {
			want := run(e, false, expr)
			s.Require().Equal(want, run(e, true, expr))
			s.Require().Equal(want, run(e, true, expr))
			if limit == 1<<20 {
				s.Require().Empty(want.err)
				s.Require().Positive(want.total)

				if expr == rangeCounterName {
					s.Require().Greater(want.total, int64(10000))
				}
			} else {
				s.Require().NotEmpty(want.err)
			}
		}
		s.Require().NoError(e.Close())
	}
}

// Compare every timestamp and float bit to the ordinary iterator. A batch
// ending exactly at its capacity must leave the following sample unread.
func TestRangeFloatBatchBoundaries(t *testing.T) {
	lss, ds := shard.NewLSS(), shard.NewDataStorage(false, false)
	row := storagetest.TimeSeries{Labels: labels.FromStrings(labels.MetricName, rangeCounterName)}
	for i := 1; i <= 275; i++ {
		v := float64(i)
		if i == 67 || i == 132 {
			v = math.Float64frombits(value.StaleNaN)
		}
		row.Samples = append(row.Samples, cppbridge.Sample{Timestamp: int64(i), Value: v})
	}
	storagetest.MustAppendTimeSeriesToLSSAndDataStorage(lss, ds, row)
	m := model.LabelMatcher{Name: labels.MetricName, Value: rangeCounterName, MatcherType: model.MatcherTypeExactMatch}
	set, data := newTestSeriesSet(t, lss, ds, 4, 259, cppbridge.NoDownsampling, m)
	defer data.Close()
	require.True(t, set.Next())
	type point = struct {
		T int64
		F float64
	}
	for _, size := range []int{1, 63, 64, 65, 128, 257} {
		cursor := set.At().Iterator(nil)
		bulk := set.At().Iterator(nil).(*querier.ChunkIterator)
		buf := make([]point, size)
		require.Zero(t, bulk.PromPPReadFloats(nil))
		count := 0
		for {
			n := bulk.PromPPReadFloats(buf)
			for _, got := range buf[:n] {
				require.Equal(t, chunkenc.ValFloat, cursor.Next())
				ts, f := cursor.At()
				require.Equal(t, ts, got.T)
				require.Equal(t, math.Float64bits(f), math.Float64bits(got.F))
				count++
			}
			if n < size {
				break
			}
		}
		require.Equal(t, 256, count)
		require.Equal(t, chunkenc.ValNone, cursor.Next())
		require.Zero(t, bulk.PromPPReadFloats(buf))
	}
}
