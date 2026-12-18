package rules

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	ppstorage "github.com/prometheus/prometheus/pp-pkg/storage"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/promql/promqltest"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/util/stats"
)

const (
	// benchRuleCount is the number of recording rules evaluated per tick.
	benchRuleCount = 8
	// benchEmptySelectors fills the phase entry budget if one-off empty reads are admitted.
	benchEmptySelectors = 128
	// benchInput is the metric selected by both the rules and the text query load.
	benchInput = "rule_bench_up"
	// benchStageLSS counts matching operations in the active head.
	benchStageLSS = "lss_query"
	// benchStageDataStorage counts instant reads in the active head.
	benchStageDataStorage = "data_storage_query"
)

// ruleQueryVariant selects a preparation path and whether it reuses instant selections.
type ruleQueryVariant struct {
	name  string
	text  bool
	cache bool
}

// ruleQueryVariants compare equivalent group workloads on one checkout.
var ruleQueryVariants = [...]ruleQueryVariant{
	{name: "text", text: true},
	{name: "ast"},
	{name: "cache", cache: true},
}

func BenchmarkRuleGroupQuery(b *testing.B) {
	for _, shape := range []struct {
		name                       string
		jobs, rows, emptySelectors int
	}{
		{name: "repeated", jobs: 1, rows: 64},
		{name: "unique", jobs: benchRuleCount, rows: 64},
		{name: "wide", jobs: 1, rows: 2048},
		{name: "mixed", jobs: 1, rows: 64, emptySelectors: benchEmptySelectors},
	} {
		for _, variant := range ruleQueryVariants {
			b.Run(shape.name+"/mode="+variant.name, func(b *testing.B) {
				enableRuleBenchQueryStages(b)
				registry := prometheus.NewRegistry()
				loader, adapter := loadRuleBenchHead(b, registry, shape.jobs, shape.rows)
				tracker, err := promql.NewActiveQueryTracker(b.TempDir(), 4, log.NewNopLogger())
				require.NoError(b, err)
				engine := newRuleBenchEngine(b, tracker)
				opts := ruleBenchOptions(engine, adapter, loader.LocalStorage(), variant)
				group := newRuleBenchGroup(b, opts, "tick", time.Second, shape.jobs, shape.emptySelectors)
				ts := time.Now().Truncate(time.Millisecond)
				b.ReportAllocs()

				for b.Loop() {
					group.Eval(loader.Context(), ts)
					ts = ts.Add(time.Millisecond)
				}

				for _, rule := range group.Rules() {
					require.NoError(b, rule.LastError())
				}
				require.EqualValues(b, benchRuleCount, testutil.ToFloat64(group.metrics.GroupSamples))
				for stage, count := range ruleBenchStageCounts(b, registry) {
					b.ReportMetric(count/float64(b.N), stage+"/tick")
				}
			})
		}
	}
}

func BenchmarkRuleGroupAPIContention(b *testing.B) {
	for _, parallel := range []bool{false, true} {
		for _, variant := range ruleQueryVariants {
			b.Run(fmt.Sprintf("concurrent=%t/mode=%s", parallel, variant.name), func(b *testing.B) {
				loader, adapter := loadRuleBenchHead(b, prometheus.NewRegistry(), 1, 256)
				tracker, err := promql.NewActiveQueryTracker(b.TempDir(), 4, log.NewNopLogger())
				require.NoError(b, err)
				engine := newRuleBenchEngine(b, tracker)
				opts := ruleBenchOptions(engine, adapter, loader.LocalStorage(), variant)
				opts.Metrics = NewGroupMetrics(nil)
				var api textQueryLoad
				var duration time.Duration
				var ticks, missed float64

				for b.Loop() {
					wave := runRuleQueryLoad(b, opts, parallel)
					api.add(wave.api)
					duration += wave.duration
					ticks += wave.ticks
					missed += wave.missed
				}

				require.NotEmpty(b, api.queue)
				require.Equal(b, api.started, len(api.queue)+api.canceled)
				require.Positive(b, ticks)
				slices.Sort(api.queue)
				b.ReportMetric(api.queue[(len(api.queue)-1)*95/100], "api-p95-ns")
				b.ReportMetric(api.queue[(len(api.queue)-1)*99/100], "api-p99-ns")
				b.ReportMetric(float64(api.started)/float64(b.N), "api-started/wave")
				b.ReportMetric(float64(len(api.queue))/float64(b.N), "api-completed/wave")
				b.ReportMetric(float64(api.canceled)/float64(b.N), "api-canceled/wave")
				b.ReportMetric(float64(duration)/ticks, "ns/tick")
				b.ReportMetric(ticks/float64(b.N), "ticks/wave")
				b.ReportMetric(missed/float64(b.N), "missed/wave")
			})
		}
	}
}

// ruleQueryLoad records API outcomes and rule scheduling metrics for one wave.
type ruleQueryLoad struct {
	api           textQueryLoad
	duration      time.Duration
	ticks, missed float64
}

// textQueryLoad records requests started before preparation and canceled before success.
// Queue samples include only successful requests, one sample per completion.
type textQueryLoad struct {
	queue    []float64
	started  int
	canceled int
}

func (l *textQueryLoad) add(other textQueryLoad) {
	l.queue = append(l.queue, other.queue...)
	l.started += other.started
	l.canceled += other.canceled
}

func enableRuleBenchQueryStages(tb testing.TB) {
	tb.Helper()
	old := querier.QueryStageMetricsEnabled
	querier.QueryStageMetricsEnabled = true
	tb.Cleanup(func() { querier.QueryStageMetricsEnabled = old })
}

// enableInstantQueryFeature turns on the instant select path, which the cache needs and which is opt-in on this branch.
func enableInstantQueryFeature(tb testing.TB) {
	tb.Helper()
	old := querier.InstantQueryFeature
	querier.InstantQueryFeature = true
	tb.Cleanup(func() { querier.InstantQueryFeature = old })
}

// isRuleQueryWaveCancellation recognizes both tracker and evaluator errors at the wave deadline.
func isRuleQueryWaveCancellation(ctx context.Context, err error) bool {
	waveErr := ctx.Err()
	if waveErr == nil {
		return false
	}
	if errors.Is(err, waveErr) {
		return true
	}
	if errors.Is(waveErr, context.DeadlineExceeded) {
		_, timedOut := errors.AsType[promql.ErrQueryTimeout](err)
		return timedOut
	}

	_, canceled := errors.AsType[promql.ErrQueryCanceled](err)

	return canceled
}

func loadRuleBenchHead(
	b testing.TB, registry *prometheus.Registry, jobs, rows int,
) (*promqltest.LazyLoader, *ppstorage.Adapter) {
	b.Helper()
	enableInstantQueryFeature(b)
	loader, err := promqltest.NewLazyLoader("load 1m\nrule_bench_seed 1", promqltest.LazyLoaderOpts{})
	require.NoError(b, err)
	b.Cleanup(func() { require.NoError(b, loader.Close()) })
	hm := loader.HManager()
	adapter := ppstorage.NewAdapter(clockwork.NewRealClock(), hm.Proxy(), hm.Builder(), hm.MergeOutOfOrderChunks, registry)
	b.Cleanup(func() { require.NoError(b, adapter.Close()) })
	app := adapter.Appender(loader.Context())
	ts := time.Now().UnixMilli()
	for job := range jobs {
		jobLabel := strconv.Itoa(job)
		for row := range rows {
			lset := labels.FromStrings(
				labels.MetricName, benchInput,
				"job", jobLabel,
				"instance", strconv.Itoa(row),
			)
			_, err := app.Append(0, lset, ts, 1)
			require.NoError(b, err)
		}
	}
	require.NoError(b, app.Commit())

	return loader, adapter
}

func newRuleBenchEngine(b testing.TB, tracker promql.QueryTracker) *promql.Engine {
	b.Helper()
	engine := promql.NewEngine(promql.EngineOpts{
		MaxSamples:         10_000,
		Timeout:            time.Second,
		ActiveQueryTracker: tracker,
	})
	b.Cleanup(func() { require.NoError(b, engine.Close()) })

	return engine
}

func newRuleBenchGroup(
	b testing.TB, opts *ManagerOptions, name string, interval time.Duration, jobs, emptySelectors int,
) *Group {
	b.Helper()
	rules := newRuleBenchRules(b, name, jobs, emptySelectors)
	group, err := NewGroup(GroupOptions{Name: name, Interval: interval, Rules: rules, Opts: opts})
	require.NoError(b, err)

	return group
}

func newRuleBenchRules(b testing.TB, name string, jobs, emptySelectors int) []Rule {
	b.Helper()
	rules := make([]Rule, emptySelectors+benchRuleCount)
	for i := range rules {
		job := jobs + i
		if i >= emptySelectors {
			job = (i - emptySelectors) % jobs
		}

		expr, err := parser.ParseExpr(fmt.Sprintf(`sum(%s{job=%q}) + %d`, benchInput, strconv.Itoa(job), i))
		require.NoError(b, err)
		rule := NewRecordingRule(fmt.Sprintf("rule_bench_%s_%d", name, i), expr, labels.EmptyLabels())
		rule.SetNoDependencyRules(true)
		rules[i] = rule
	}

	return rules
}

func ruleBenchStageCounts(b testing.TB, registry *prometheus.Registry) map[string]float64 {
	b.Helper()
	families, err := registry.Gather()
	require.NoError(b, err)
	counts := make(map[string]float64)
	for _, family := range families {
		if family.GetName() != "prompp_querier_query_stage_executions_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labelValues := make(map[string]string, len(metric.GetLabel()))
			for _, label := range metric.GetLabel() {
				labelValues[label.GetName()] = label.GetValue()
			}
			if labelValues["source"] != querier.QueryableAppenderSource || labelValues["operation"] != "select_instant" {
				continue
			}
			stage := labelValues["stage"]
			if stage == benchStageLSS || stage == benchStageDataStorage {
				counts[stage] = metric.GetCounter().GetValue()
			}
		}
	}

	return counts
}

func ruleBenchOptions(
	engine *promql.Engine, adapter *ppstorage.Adapter, local storage.Storage, variant ruleQueryVariant,
) *ManagerOptions {
	opts := &ManagerOptions{
		Engine:                 engine,
		FanoutQueryable:        storage.NewFanout(log.NewNopLogger(), adapter, local),
		Batcher:                adapter,
		RuleInstantSelectCache: variant.cache,
		Logger:                 log.NewNopLogger(),
	}
	if variant.text {
		opts.EngineQueryCtor = func(engine RuleQueryEngine, q storage.Queryable) RuleQueries {
			text := EngineQueryFunc(engine, q)

			return RuleQueries{
				Expr: func(ctx context.Context, expr parser.Expr, _ string, ts time.Time) (promql.Vector, error) {
					return text(ctx, expr.String(), ts)
				},
				Text: text,
			}
		}
	}

	return opts
}

func runRuleQueryLoad(b *testing.B, opts *ManagerOptions, parallel bool) ruleQueryLoad {
	b.Helper()
	const interval = 10 * time.Millisecond
	waveOpts := *opts
	if parallel {
		waveOpts.ConcurrencyExecuter = NewConcurrentRuleEvalExecuter(4)
		waveOpts.ConcurrencyExecuter.Run()
		defer waveOpts.ConcurrencyExecuter.Stop()
	}
	ctx, cancel := context.WithTimeout(b.Context(), 200*time.Millisecond)
	defer cancel()

	var total atomic.Int64
	groups := make([]*Group, 3)
	for i := range groups {
		groups[i] = newRuleBenchGroup(b, &waveOpts, fmt.Sprintf("load%d", i), interval, 1, 0)
		groups[i].evalIterationFunc = func(ctx context.Context, g *Group, ts time.Time) {
			start := time.Now()
			DefaultEvalIterationFunc(ctx, g, ts)
			total.Add(int64(time.Since(start)))
		}
		go groups[i].run(ctx)
	}

	const apiWorkers = 6
	var clients [apiWorkers]textQueryLoad
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() { clients[i] = runTextQueryLoad(ctx, b, opts) })
	}
	wg.Wait()

	var load ruleQueryLoad
	for _, group := range groups {
		group.stop()
		key := GroupKey(group.File(), group.Name())
		metrics := group.metrics
		missed := testutil.ToFloat64(metrics.IterationsMissed.WithLabelValues(key))
		scheduled := testutil.ToFloat64(metrics.IterationsScheduled.WithLabelValues(key))
		load.missed += missed
		load.ticks += scheduled - missed
		metrics.IterationsMissed.DeleteLabelValues(key)
		metrics.IterationsScheduled.DeleteLabelValues(key)
	}
	load.duration = time.Duration(total.Load())
	for _, client := range clients {
		load.api.add(client)
	}

	return load
}

func runTextQueryLoad(ctx context.Context, b *testing.B, opts *ManagerOptions) textQueryLoad {
	const expr = "sum(" + benchInput + ")"
	var load textQueryLoad
	for ctx.Err() == nil {
		load.started++
		q, err := opts.Engine.NewInstantQuery(ctx, opts.FanoutQueryable, nil, expr, time.Now())
		if err == nil {
			timer := q.Stats().Timers.GetTimer(stats.ExecQueueTime)
			err = q.Exec(ctx).Err
			q.Close()
			if err == nil {
				load.queue = append(load.queue, timer.Duration()*float64(time.Second))
				continue
			}
		}

		if isRuleQueryWaveCancellation(ctx, err) {
			load.canceled++
		} else {
			b.Error(err)
		}
		break
	}

	return load
}
