//go:build stringlabels

package rules

import (
	"context"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/go-kit/log"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/model/labels"
	ppadapter "github.com/prometheus/prometheus/pp-pkg/storage"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	ppstorage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
)

const (
	// ruleBenchMetric selects every source series in the head.
	ruleBenchMetric = "rule_bench_source"
	// ruleBenchNarrow keeps one input series with its original labels after selecting them all.
	ruleBenchNarrow = "topk(1, " + ruleBenchMetric + ")"
	// ruleBenchName replaces the source metric name and identifies active alerts.
	ruleBenchName = "rule_bench_result"
	// ruleBenchSeries is the number of dense source series across both shards.
	ruleBenchSeries = 1024
	// ruleBenchInterval separates the first and second scrapes.
	ruleBenchInterval = 15 * time.Second
	// ruleBenchFirstSecond is the Unix time of the first scrape, in seconds.
	ruleBenchFirstSecond = 3600
	// ruleBenchInstance identifies each series and is the source string probed for retention.
	ruleBenchInstance = "instance"
	// ruleBenchPayload widens the packed labels without changing selector cardinality.
	ruleBenchPayload = "payload"
	// ruleBenchPayloadSize is the source payload label length, in bytes.
	ruleBenchPayloadSize = 192
	// ruleBenchRoute copies the source instance through a label template.
	ruleBenchRoute = "route"
	// ruleBenchSummary is templated from the source instance label.
	ruleBenchSummary = "summary"
)

// ruleBenchCases compares the same dense selector with one or all series in the result.
var ruleBenchCases = [...]struct {
	name string
	expr string
	size int
}{
	{name: "narrow", expr: ruleBenchNarrow, size: 1},
	{name: "wide", expr: ruleBenchMetric, size: ruleBenchSeries},
}

// ruleBenchFixture owns the shared engine and native head, independent of any evaluated rule.
type ruleBenchFixture struct {
	engine    *promql.Engine
	queryable storage.Queryable
	first     time.Time
	second    time.Time
}

func newRuleBenchFixture(b *testing.B) ruleBenchFixture {
	b.Helper()

	first := time.Unix(ruleBenchFirstSecond, 0).UTC()
	second := first.Add(ruleBenchInterval)
	payload := strings.Repeat("x", ruleBenchPayloadSize)
	const shardCount = 2
	shards := make([]*shard.Shard, shardCount)

	for shardID := range shards {
		lss, ds := shard.NewLSS(), shard.NewDataStorage(false, false)
		series := make([]storagetest.TimeSeries, 0, ruleBenchSeries/shardCount)

		for i := shardID; i < ruleBenchSeries; i += shardCount {
			series = append(series, storagetest.TimeSeries{
				Labels: labels.FromStrings(
					labels.MetricName, ruleBenchMetric,
					ruleBenchInstance, strconv.Itoa(i),
					ruleBenchPayload, payload,
				),
				Samples: []cppbridge.Sample{
					{Timestamp: first.UnixMilli(), Value: float64(i)},
					{Timestamp: second.UnixMilli(), Value: float64(i + 1)},
				},
			})
		}

		storagetest.MustAppendTimeSeriesToLSSAndDataStorage(lss, ds, series...)
		shards[shardID] = shard.NewShard(
			lss,
			ds,
			nil,
			nil,
			wal.NewNoopWal(),
			uint16(shardID), // #nosec G115 -- bounded by shardCount.
		)
	}

	h := head.NewHead("rule-label-benchmark", shards, shard.NewPerGoroutineShard[wal.NoopWal], nil, 0, nil)
	proxy := ppstorage.NewProxy(
		container.NewWeighted(h, container.DefaultBackPressure),
		keeper.NewKeeper[ppstorage.Head, *ppstorage.Head](0, nil),
		func(*ppstorage.Head) error { return nil },
	)
	b.Cleanup(func() { require.NoError(b, proxy.Close()) })

	adapter := ppadapter.NewAdapter(
		clockwork.NewRealClock(),
		proxy,
		nil,
		&ppadapter.AdapterOptions{},
		nil,
		prometheus.NewRegistry(),
	)
	b.Cleanup(func() { require.NoError(b, adapter.Close()) })
	require.NoError(b, adapter.ApplyConfig(&config.Config{
		GlobalConfig: config.GlobalConfig{ScrapeInterval: model.Duration(ruleBenchInterval)},
	}))

	engine := promql.NewEngine(promql.EngineOpts{MaxSamples: 10 * ruleBenchSeries, Timeout: 10 * time.Second})
	b.Cleanup(func() { require.NoError(b, engine.Close()) })

	return ruleBenchFixture{engine: engine, queryable: adapter, first: first, second: second}
}

// ruleBenchSourceProbe records weak references to the original packed label bytes, not to the result vector.
type ruleBenchSourceProbe []weak.Pointer[byte]

// ruleBenchProbedQueryable observes label storage only during the untimed retention runs.
type ruleBenchProbedQueryable struct {
	storage.Queryable
	probe *ruleBenchSourceProbe
}

// ruleBenchProbedQuerier passes the probe through to each selected series set.
type ruleBenchProbedQuerier struct {
	storage.Querier
	probe *ruleBenchSourceProbe
}

// ruleBenchProbedSeriesSet observes each series without replacing it or keeping it alive.
type ruleBenchProbedSeriesSet struct {
	storage.SeriesSet
	probe *ruleBenchSourceProbe
}

// ruleBenchRetention separates noisy whole-heap deltas from exact source label liveness.
type ruleBenchRetention struct {
	bytes          int64
	rootedSeries   int
	unrootedSeries int
}

func (s ruleBenchProbedSeriesSet) At() storage.Series {
	series := s.SeriesSet.At()
	instance := series.Labels().Get(ruleBenchInstance)
	*s.probe = append(*s.probe, weak.Make(unsafe.StringData(instance)))

	return series
}

func (q ruleBenchProbedQueryable) Querier(mint, maxt int64) (storage.Querier, error) {
	querier, err := q.Queryable.Querier(mint, maxt)
	if err != nil {
		return nil, err
	}

	return ruleBenchProbedQuerier{Querier: querier, probe: q.probe}, nil
}

func (q ruleBenchProbedQuerier) Select(
	ctx context.Context,
	sortSeries bool,
	hints *storage.SelectHints,
	matchers ...*labels.Matcher,
) storage.SeriesSet {
	return ruleBenchProbedSeriesSet{
		SeriesSet: q.Querier.Select(ctx, sortSeries, hints, matchers...),
		probe:     q.probe,
	}
}

func (p ruleBenchSourceProbe) live() int {
	var live int

	for _, source := range p {
		if source.Value() != nil {
			live++
		}
	}

	return live
}

func (f ruleBenchFixture) query(queryable storage.Queryable) QueryFunc {
	return func(ctx context.Context, expr string, ts time.Time) (promql.Vector, error) {
		query, err := f.engine.NewInstantQuery(ctx, queryable, nil, expr, ts)
		if err != nil {
			return nil, err
		}
		// These fixtures use float instant vectors. Exec copies their samples out of the
		// matrix; Close only returns the matrix's point slices to the pool.
		defer query.Close()

		return query.Exec(ctx).Vector()
	}
}

// ruleBenchQueries sends main expressions through the text path, so each benchmark keeps one query path.
func ruleBenchQueries(query QueryFunc) RuleQueries {
	return RuleQueries{
		Expr: func(ctx context.Context, _ parser.Expr, text string, ts time.Time) (promql.Vector, error) {
			return query(ctx, text, ts)
		},
		Text: query,
	}
}

func (r ruleBenchRetention) report(b *testing.B) {
	b.ReportMetric(float64(r.bytes), "retained-B")
	b.ReportMetric(float64(r.rootedSeries), "rooted-source-series")
	b.ReportMetric(float64(r.unrootedSeries), "unrooted-source-series")
}

// BenchmarkRecordingRuleLabelMaterialization times Eval and measures retention by its returned vector.
func BenchmarkRecordingRuleLabelMaterialization(b *testing.B) {
	f := newRuleBenchFixture(b)

	for _, tc := range ruleBenchCases {
		b.Run(tc.name, func(b *testing.B) {
			ctx := b.Context()
			parsed, err := parser.ParseExpr(tc.expr)
			require.NoError(b, err)
			rule := NewRecordingRule(ruleBenchName, parsed, labels.EmptyLabels())
			retention := recordRuleBenchRetention(b, f, rule, tc.size)
			query := f.query(f.queryable)

			b.ReportAllocs()

			for b.Loop() {
				if _, err := rule.Eval(ctx, 0, f.second, ruleBenchQueries(query), nil, 0); err != nil {
					b.Fatal(err)
				}
			}

			retention.report(b)
		})
	}
}

// BenchmarkAlertingRuleLabelMaterialization times Eval with existing alerts and measures their retained state.
func BenchmarkAlertingRuleLabelMaterialization(b *testing.B) {
	f := newRuleBenchFixture(b)

	for _, tc := range ruleBenchCases {
		b.Run(tc.name, func(b *testing.B) {
			ctx := b.Context()
			parsed, err := parser.ParseExpr(tc.expr)
			require.NoError(b, err)
			retention := alertRuleBenchRetention(b, f, parsed, tc.size)
			rule := newRuleBenchAlert(parsed)
			query := f.query(f.queryable)
			_, err = rule.Eval(ctx, 0, f.first, ruleBenchQueries(query), nil, 0)
			require.NoError(b, err)

			b.ReportAllocs()

			for b.Loop() {
				if _, err := rule.Eval(ctx, 0, f.second, ruleBenchQueries(query), nil, 0); err != nil {
					b.Fatal(err)
				}
			}

			retention.report(b)
		})
	}
}

// BenchmarkRawPromQLLabelRetention keeps just one unmodified source label as a positive control.
func BenchmarkRawPromQLLabelRetention(b *testing.B) {
	f := newRuleBenchFixture(b)
	ctx := b.Context()
	probe := make(ruleBenchSourceProbe, 0, ruleBenchSeries)
	label := retainRawRuleBenchLabel(b, f, &probe)
	require.Len(b, probe, ruleBenchSeries)
	retention := measureRuleBenchRetention(label, probe)
	require.Positive(b, retention.rootedSeries, "control label must keep its source live through GC")
	query := f.query(f.queryable)

	b.ReportAllocs()

	for b.Loop() {
		if _, err := query(ctx, ruleBenchNarrow, f.second); err != nil {
			b.Fatal(err)
		}
	}

	retention.report(b)
}

func alertRuleBenchRetention(b *testing.B, f ruleBenchFixture, expr parser.Expr, size int) ruleBenchRetention {
	b.Helper()

	probe := make(ruleBenchSourceProbe, 0, 2*ruleBenchSeries)
	query := f.query(ruleBenchProbedQueryable{Queryable: f.queryable, probe: &probe})
	rule := newRuleBenchAlert(expr)
	ctx := b.Context()
	_, err := rule.Eval(ctx, 0, f.first, ruleBenchQueries(query), nil, 0)
	require.NoError(b, err)
	result, err := rule.Eval(ctx, 0, f.second, ruleBenchQueries(query), nil, 0)
	require.NoError(b, err)
	checkRuleBenchAlerts(b, rule, result, size, f)
	require.Len(b, probe, 2*ruleBenchSeries)

	// Do not retain the rule, the query, or the emitted ALERTS samples.
	return measureRuleBenchRetention(rule.active, probe)
}

func checkRuleBenchAlerts(b *testing.B, rule *AlertingRule, result promql.Vector, size int, f ruleBenchFixture) {
	b.Helper()

	require.Len(b, result, 2*size)
	require.Equal(b, size, rule.ActiveAlertsCount())
	rule.ForEachActiveAlert(func(alert *Alert) {
		instance := alert.Labels.Get(ruleBenchInstance)
		id := ruleBenchCheckInstance(b, instance, size)
		require.Equal(b, ruleBenchName, alert.Labels.Get(labels.AlertName))
		require.Empty(b, alert.Labels.Get(labels.MetricName))
		require.Equal(b, instance, alert.Labels.Get(ruleBenchRoute))
		require.Len(b, alert.Labels.Get(ruleBenchPayload), ruleBenchPayloadSize)
		require.Equal(b, instance+":"+strconv.Itoa(id+1), alert.Annotations.Get(ruleBenchSummary))
		require.Equal(b, f.first, alert.ActiveAt)
		require.Equal(b, StateFiring, alert.State)
		require.Equal(b, float64(id+1), alert.Value)
	})

	var firing, state int

	for _, sample := range result {
		require.Equal(b, f.second.UnixMilli(), sample.T)

		switch sample.Metric.Get(labels.MetricName) {
		case alertMetricName:
			firing++
			require.Equal(b, StateFiring.String(), sample.Metric.Get(alertStateLabel))
			require.Equal(b, float64(1), sample.F)
		case alertForStateMetricName:
			state++
			require.Equal(b, float64(f.first.Unix()), sample.F)
		}
	}

	require.Equal(b, size, firing)
	require.Equal(b, size, state)
}

func checkRuleBenchRecording(b *testing.B, result promql.Vector, size int, ts time.Time) {
	b.Helper()

	require.Len(b, result, size)

	for _, sample := range result {
		id := ruleBenchCheckInstance(b, sample.Metric.Get(ruleBenchInstance), size)
		require.Equal(b, ts.UnixMilli(), sample.T)
		require.Equal(b, float64(id+1), sample.F)
		require.Equal(b, ruleBenchName, sample.Metric.Get(labels.MetricName))
		require.Len(b, sample.Metric.Get(ruleBenchPayload), ruleBenchPayloadSize)
	}
}

func measureRuleBenchRetention(root any, probe ruleBenchSourceProbe) ruleBenchRetention {
	withRoot := ruleBenchLiveHeap()
	sourcesWithRoot := probe.live()
	runtime.KeepAlive(root)

	// Both readings include the same fixture and probe. Only the result root is dropped.
	withoutRoot := ruleBenchLiveHeap()

	return ruleBenchRetention{
		bytes:          int64(withRoot) - int64(withoutRoot),
		rootedSeries:   sourcesWithRoot,
		unrootedSeries: probe.live(),
	}
}

func newRuleBenchAlert(expr parser.Expr) *AlertingRule {
	return NewAlertingRule(
		ruleBenchName,
		expr,
		ruleBenchInterval,
		0,
		labels.FromStrings(ruleBenchRoute, "{{ $labels."+ruleBenchInstance+" }}"),
		labels.FromStrings(ruleBenchSummary, "{{ $labels."+ruleBenchInstance+" }}:{{ $value }}"),
		labels.EmptyLabels(),
		"",
		true,
		log.NewNopLogger(),
	)
}

func recordRuleBenchRetention(
	b *testing.B,
	f ruleBenchFixture,
	rule *RecordingRule,
	size int,
) ruleBenchRetention {
	b.Helper()

	probe := make(ruleBenchSourceProbe, 0, ruleBenchSeries)
	query := f.query(ruleBenchProbedQueryable{Queryable: f.queryable, probe: &probe})
	result, err := rule.Eval(b.Context(), 0, f.second, ruleBenchQueries(query), nil, 0)
	require.NoError(b, err)
	checkRuleBenchRecording(b, result, size, f.second)
	require.Len(b, probe, ruleBenchSeries)

	return measureRuleBenchRetention(result, probe)
}

func retainRawRuleBenchLabel(b *testing.B, f ruleBenchFixture, probe *ruleBenchSourceProbe) string {
	b.Helper()

	query := f.query(ruleBenchProbedQueryable{Queryable: f.queryable, probe: probe})
	result, err := query(b.Context(), ruleBenchNarrow, f.second)
	require.NoError(b, err)
	require.Len(b, result, 1)
	require.Equal(b, float64(ruleBenchSeries), result[0].F)
	instance := result[0].Metric.Get(ruleBenchInstance)
	ruleBenchCheckInstance(b, instance, 1)
	require.True(b, slices.Contains(*probe, weak.Make(unsafe.StringData(instance))), "control label must alias source")

	return instance
}

func ruleBenchCheckInstance(b *testing.B, instance string, size int) int {
	b.Helper()

	id, err := strconv.Atoi(instance)
	require.NoError(b, err)
	require.True(b, id >= 0 && id < ruleBenchSeries, "unexpected instance %d", id)

	if size == 1 {
		require.Equal(b, ruleBenchSeries-1, id)
	}

	return id
}

func ruleBenchLiveHeap() uint64 {
	// Two cycles remove objects reachable only through sync.Pool's victim cache.
	runtime.GC()
	runtime.GC()

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	return mem.HeapAlloc
}
