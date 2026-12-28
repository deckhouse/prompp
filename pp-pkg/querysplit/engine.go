package querysplit

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
)

const (
	// DefaultMergeFactor is the default minimum length of a sub-range in look-back windows.
	DefaultMergeFactor = 1

	// DefaultMinBlocks is the default minimum number of blocks that the data of a split query
	// touches.
	DefaultMinBlocks = 4

	// DefaultMinSeries is the default minimum number of head series that the selectors of a split
	// query match.
	DefaultMinSeries = 100

	// defaultLookbackDelta is the default lookback delta of promql.Engine.
	defaultLookbackDelta = 5 * time.Minute
)

// defaultSettings are the split settings of a request with an empty [Header].
var defaultSettings = Settings{
	Parallelism: DefaultParallelism,
	MergeFactor: DefaultMergeFactor,
	MinBlocks:   DefaultMinBlocks,
	MinSeries:   DefaultMinSeries,
}

// Options configures the splitting [Engine].
type Options struct {
	// SeriesCount returns the number of head series that match a selector. Nil disables the
	// check of the minimum number of series.
	SeriesCount SeriesCountFunc
	// LookbackDelta is the default lookback delta of the inner engine. It is used when the
	// query options do not set a lookback delta.
	LookbackDelta time.Duration
	// AllowSplitRange can veto a split for the original selector time range in milliseconds.
	// Nil allows splitting regardless of that range.
	AllowSplitRange func(mint, maxt int64) bool
	// Timeout is the query timeout of the inner engine. A split query obeys it as a whole: all
	// sub-queries and the merge share one deadline. Zero means no timeout of the split query.
	Timeout time.Duration
	// MaxSamples is the maximum number of samples of one query of the inner engine. The results
	// of the sub-queries that a split query keeps until the merge, and the merged result, are
	// limited by it as a whole. Zero means no limit.
	MaxSamples int
	// DelayedNameRemoval is true when the inner engine drops the metric names at the last step
	// of a query.
	DelayedNameRemoval bool
	// Registerer registers the split metrics. Nil disables the metrics.
	Registerer prometheus.Registerer
}

// SeriesCountFunc returns the number of head series that match the label matchers.
type SeriesCountFunc func(ctx context.Context, matchers []*labels.Matcher) (int, error)

// exprQueryEngine is an engine that creates a range query from a parsed expression. The nodes of
// the expression keep their positions in the original query string, so the annotations of the
// sub-queries point into the string of the request. [promql.Engine] implements it.
type exprQueryEngine interface {
	NewRangeQueryFromExpr(
		ctx context.Context,
		q storage.Queryable,
		opts promql.QueryOpts,
		qs string,
		expr parser.Expr,
		start, end time.Time,
		interval time.Duration,
	) (promql.Query, error)
}

// Engine is a [promql.QueryEngine] that splits range queries near the persisted block bounds.
// It splits only the queries of the requests with [Header]. It runs the sub-queries concurrently
// on the inner engine and merges their results. Instant queries go to the inner engine without
// changes.
type Engine struct {
	inner              promql.QueryEngine
	bounds             BoundsFunc
	defaults           Settings
	seriesCount        SeriesCountFunc
	lookbackDelta      time.Duration
	allowSplitRange    func(mint, maxt int64) bool
	timeout            time.Duration
	maxSamples         int
	delayedNameRemoval bool
	metrics            *metrics
}

var _ promql.QueryEngine = (*Engine)(nil)

// New returns a splitting engine over inner. bounds returns the block bounds for each query.
func New(inner promql.QueryEngine, bounds BoundsFunc, opts Options) *Engine {
	lookbackDelta := opts.LookbackDelta
	if lookbackDelta <= 0 {
		lookbackDelta = defaultLookbackDelta
	}

	return &Engine{
		inner:              inner,
		bounds:             bounds,
		defaults:           defaultSettings,
		seriesCount:        opts.SeriesCount,
		lookbackDelta:      lookbackDelta,
		allowSplitRange:    opts.AllowSplitRange,
		timeout:            opts.Timeout,
		maxSamples:         opts.MaxSamples,
		delayedNameRemoval: opts.DelayedNameRemoval,
		metrics:            newMetrics(opts.Registerer),
	}
}

// NewInstantQuery implements [promql.QueryEngine]. It does not split the query.
func (e *Engine) NewInstantQuery(
	ctx context.Context,
	q storage.Queryable,
	opts promql.QueryOpts,
	qs string,
	ts time.Time,
) (promql.Query, error) {
	return e.inner.NewInstantQuery(ctx, q, opts, qs, ts)
}

// NewRangeQuery implements [promql.QueryEngine]. It creates all sub-queries of a split query.
// It sends a query that it does not split, or that does not parse, to the inner engine.
func (e *Engine) NewRangeQuery(
	ctx context.Context,
	q storage.Queryable,
	opts promql.QueryOpts,
	qs string,
	start, end time.Time,
	interval time.Duration,
) (promql.Query, error) {
	s := e.settings(ctx)
	if s.Parallelism < 2 {
		return e.inner.NewRangeQuery(ctx, q, opts, qs, start, end, interval)
	}

	ranges, expr, modifier := e.plan(s, opts, qs, start, end, interval)
	if len(ranges) < 2 || !e.enoughSeries(ctx, expr, s.MinSeries) {
		e.metrics.notSplit()
		return e.inner.NewRangeQuery(ctx, q, opts, qs, start, end, interval)
	}

	sq := &splitQuery{
		qs:         qs,
		stmt:       &parser.EvalStmt{Expr: expr, Start: start, End: end, Interval: interval},
		ranges:     ranges,
		subs:       make([]promql.Query, 0, len(ranges)),
		modifier:   modifier,
		limit:      s.Parallelism,
		timeout:    e.timeout,
		maxSamples: e.maxSamples,
	}
	for _, r := range ranges {
		sub, err := e.newSubQuery(ctx, q, opts, qs, start, end, r, interval)
		if err != nil {
			sq.Close()
			return nil, err
		}

		sq.subs = append(sq.subs, &subQuery{Query: sub})
	}

	e.metrics.split(len(ranges))
	return sq, nil
}

// newSubQuery creates the sub-query of a split query for the sub-range r. Each sub-query gets its
// own copy of the expression, because the inner engine changes it.
func (e *Engine) newSubQuery(
	ctx context.Context,
	q storage.Queryable,
	opts promql.QueryOpts,
	qs string,
	start, end time.Time,
	r subRange,
	interval time.Duration,
) (promql.Query, error) {
	subStart, subEnd := time.UnixMilli(r.start), time.UnixMilli(r.end)
	expr, _, err := parseForSplit(qs, start.UnixMilli(), end.UnixMilli(), interval.Milliseconds())
	if err != nil {
		return nil, err
	}

	if inner, ok := e.inner.(exprQueryEngine); ok {
		return inner.NewRangeQueryFromExpr(ctx, q, opts, qs, expr, subStart, subEnd, interval)
	}

	// The annotations of the sub-queries point into the printed expression here.
	return e.inner.NewRangeQuery(ctx, q, opts, expr.String(), subStart, subEnd, interval)
}

// parseForSplit parses qs and rewrites it for the sub-queries of the range [start, end]. It takes
// off a top-level op_top and returns it as the result modifier: op_top selects series by all
// points of the range, so the merged result gets it. It replaces @ start() and @ end() with the
// timestamps of the range.
func parseForSplit(qs string, start, end, step int64) (parser.Expr, func(promql.Matrix) promql.Matrix, error) {
	expr, err := parser.ParseExpr(qs)
	if err != nil {
		return nil, nil, err
	}

	expr, modifier, err := promql.ExtractOptTop(expr, start, end, step)
	if err != nil {
		return nil, nil, err
	}

	resolveStartEnd(expr, start, end)
	return expr, modifier, nil
}

// settings returns the split settings of the request: the default settings with the settings from
// [Header] over them. Without the header, the parallelism is zero, and the split is off.
func (e *Engine) settings(ctx context.Context) Settings {
	h, ok := settingsFrom(ctx)
	if !ok {
		return Settings{}
	}

	s := e.defaults.overlay(h)
	s.Parallelism = min(s.Parallelism, MaxParallelism)
	return s
}

// enoughSeries reports whether the selectors of expr match at least minSeries head series. A query
// over a few series gets little from the parallel run, but it pays for the extra index lookups of
// each sub-query. It returns false if the count fails.
func (e *Engine) enoughSeries(ctx context.Context, expr parser.Expr, minSeries int) bool {
	if e.seriesCount == nil {
		return true
	}

	total := 0
	for _, matchers := range parser.ExtractSelectors(expr) {
		n, err := e.seriesCount(ctx, matchers)
		if err != nil {
			return false
		}

		total += n
		if total >= minSeries {
			return true
		}
	}

	return false
}

// plan parses qs and returns the sub-ranges, the expression for the sub-queries and the
// op_top result modifier. It returns no sub-ranges if the query must not be split.
func (e *Engine) plan(
	s Settings,
	opts promql.QueryOpts,
	qs string,
	start, end time.Time,
	interval time.Duration,
) ([]subRange, parser.Expr, func(promql.Matrix) promql.Matrix) {
	if e.bounds == nil || interval <= 0 {
		return nil, nil, nil
	}

	startMs, endMs, stepMs := start.UnixMilli(), end.UnixMilli(), interval.Milliseconds()
	expr, modifier, err := parseForSplit(qs, startMs, endMs, stepMs)
	if err != nil {
		return nil, nil, nil
	}

	if t := expr.Type(); t != parser.ValueTypeVector && t != parser.ValueTypeScalar {
		return nil, nil, nil
	}

	if hasVaryingAggregationParam(expr) || mayJoinSeries(expr, e.delayedNameRemoval) {
		return nil, nil, nil
	}

	lookbackDelta := e.lookbackDelta
	if opts != nil && opts.LookbackDelta() > 0 {
		lookbackDelta = opts.LookbackDelta()
	}

	w, moving := lookbackWindow(expr, lookbackDelta)
	// All selectors read data around fixed times: each sub-query would read the same data.
	if !moving {
		return nil, nil, nil
	}

	if e.allowSplitRange != nil {
		stmt := parser.EvalStmt{
			Expr:          expr,
			Start:         start,
			End:           end,
			Interval:      interval,
			LookbackDelta: lookbackDelta,
		}
		mint, maxt := promql.FindMinMaxTime(&stmt)
		if !e.allowSplitRange(mint, maxt) {
			return nil, nil, nil
		}
	}

	window := w.Milliseconds()
	bounds := e.bounds()
	// A query over a few blocks gets little from the parallel run, but it pays for the
	// extra index lookups of each sub-query.
	if countBlocks(bounds, startMs-window, endMs) < s.MinBlocks {
		return nil, nil, nil
	}

	ranges := planSubRanges(startMs, endMs, stepMs, bounds, window, s.MergeFactor)
	if len(ranges) < 2 {
		return nil, nil, nil
	}

	return ranges, expr, modifier
}
