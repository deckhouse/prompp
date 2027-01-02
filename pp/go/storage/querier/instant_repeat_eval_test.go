package querier_test

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/storage"
)

// Count completed forks in the real query path. In the reference run
// hide just the optional capability, keeping the same active head, query
// engine, and batch layout optimizations.
type instantRepeatProbe struct {
	*querier.MultiQuerier
	hits         int
	beforeRepeat func()
}

func (p *instantRepeatProbe) RepeatInstantRead(ctx context.Context, original storage.SeriesSet) (storage.SeriesSet, bool) {
	if p.beforeRepeat != nil {
		p.beforeRepeat()
	}
	copySet, ok := p.MultiQuerier.RepeatInstantRead(ctx, original)
	if ok {
		p.hits++
	}
	return copySet, ok
}

func (s *QuerierSuite) TestInstantRepeatEvalLimits() {
	if labels.LabelsStructSize != cppbridge.GoLabelsSize {
		s.T().Skip("native batch cursor requires matching Go label representation")
	}
	h := s.head
	s.T().Cleanup(func() { s.Require().NoError(h.Close()) })
	const rows = 150
	series := make([]storagetest.TimeSeries, rows)
	for i := range series {
		series[i] = storagetest.TimeSeries{
			Labels:  labels.FromStrings("__name__", "repeat_eval", "instance", strconv.Itoa(i)),
			Samples: []cppbridge.Sample{{Timestamp: 1000, Value: float64(i + 1)}},
		}
	}
	s.appendTimeSeries(series)
	type result struct {
		peak  int
		total int64
		value float64
		err   string
	}
	var beforeRepeat func()
	run := func(limit int, reuse bool) result {
		probe := &instantRepeatProbe{beforeRepeat: beforeRepeat}
		store := storage.QueryableFunc(func(mint, maxt int64) (storage.Querier, error) {
			child := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, mint, maxt, 1, 0, nil)
			child.EnableInstantSelectCache()
			probe.MultiQuerier = querier.NewMultiQuerier([]storage.Querier{child})
			if reuse {
				return probe, nil
			}
			return struct{ storage.Querier }{probe}, nil
		})
		eng := promql.NewEngine(promql.EngineOpts{
			EnableInstantVectors: true, EnableInstantPlans: true,
			EnablePerStepStats: true, MaxSamples: limit, Timeout: 10 * time.Second,
			LabelReplaceCacheSize: -1, LabelReplaceRegexCacheSize: -1,
		})
		defer func() { s.Require().NoError(eng.Close()) }()
		const expr = "sum(max by (instance)(repeat_eval) + max by (instance)(repeat_eval))"
		q, err := eng.NewInstantQuery(s.context, store, promql.NewPrometheusQueryOpts(true, time.Second), expr, time.UnixMilli(1500))
		s.Require().NoError(err)
		defer q.Close()
		r := q.Exec(s.context)
		if reuse {
			s.Require().Equal(1, probe.hits)
		} else {
			s.Require().Zero(probe.hits)
		}
		out := result{peak: q.Stats().Samples.PeakSamples, total: q.Stats().Samples.TotalSamples}
		s.Require().Empty(r.Warnings)
		if r.Err != nil {
			out.err = fmt.Sprintf("%T: %v", r.Err, r.Err)
			return out
		}
		v, err := r.Vector()
		s.Require().NoError(err)
		s.Require().Len(v, 1)
		out.value = v[0].F
		return out
	}
	for _, limit := range []int{rows - 1, 2*rows - 1, 5*rows - 1, 5 * rows, 10 * rows} {
		want := run(limit, false)
		got := run(limit, true)
		s.Require().Equal(want, got, "limit %d", limit)
		if limit < 2*rows {
			s.Require().NotEmpty(got.err)
		}
		if limit >= 5*rows {
			s.Require().Empty(got.err)
			s.Require().Equal(int64(2*rows), got.total)
			s.Require().Equal(float64(rows*(rows+1)), got.value)
		}
	}

	// Publish a scrape after the first Select but before Repeat. The two
	// arms must agree even though the later scrape precedes the evaluation
	// timestamp. A fresh read at that SAME timestamp must see the change:
	// one stale row and one added row, so the live count alone cannot tell.
	beforeRepeat = func() {
		s.appendTimeSeries([]storagetest.TimeSeries{
			{Labels: series[0].Labels, Samples: []cppbridge.Sample{{Timestamp: 1250, Value: math.Float64frombits(value.StaleNaN)}}},
			{Labels: labels.FromStrings("__name__", "repeat_eval", "instance", "added"), Samples: []cppbridge.Sample{{Timestamp: 1250, Value: 1000}}},
		})
	}
	const total = float64(rows * (rows + 1))
	before := run(10*rows, true)
	s.Require().Empty(before.err)
	s.Require().Equal(total, before.value)
	s.Require().Equal(int64(2*rows), before.total)
	beforeRepeat = nil
	after := run(10*rows, true)
	s.Require().Equal(run(10*rows, false), after)
	s.Require().Empty(after.err)
	s.Require().Equal(total-2+2000, after.value)
	s.Require().Equal(int64(2*rows), after.total)
}
