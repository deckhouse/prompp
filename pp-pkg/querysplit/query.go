package querysplit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/annotations"
	"github.com/prometheus/prometheus/util/stats"
)

// env is the environment of the query errors, as in the errors of [promql.Engine].
const env = "query execution"

// errSubQueryPanic stops the other sub-queries after a panic in a sub-query.
var errSubQueryPanic = errors.New("panic in a sub-query")

// subQueryPanic is the value of a panic in a sub-query goroutine with the stack of that goroutine.
type subQueryPanic struct {
	value any
	stack []byte
}

// Error implements error.
func (p *subQueryPanic) Error() string {
	return fmt.Sprintf("panic in a sub-query: %v\n\n%s", p.value, p.stack)
}

// Unwrap returns the panic value if it is an error.
func (p *subQueryPanic) Unwrap() error {
	err, _ := p.value.(error)
	return err
}

// subStageTimers are the stages of query execution that each sub-query passes. The split query
// reports their sums over the sub-queries.
var subStageTimers = []stats.QueryTiming{
	stats.ExecQueueTime,
	stats.QueryPreparationTime,
	stats.InnerEvalTime,
	stats.ResultSortTime,
}

// splitQuery is a [promql.Query] that runs one sub-query for each sub-range and merges the results.
type splitQuery struct {
	qs         string
	stmt       *parser.EvalStmt
	ranges     []subRange
	subs       []promql.Query
	modifier   func(promql.Matrix) promql.Matrix
	limit      int
	timeout    time.Duration
	maxSamples int

	// execTime, evalTime and mergeTime are the wall times of Exec, of the run of the
	// sub-queries with the merge, and of the merge.
	execTime, evalTime, mergeTime time.Duration

	cancelMtx sync.Mutex
	cancel    context.CancelFunc
}

var _ promql.Query = (*splitQuery)(nil)

// Exec implements [promql.Query]. The sub-queries and the merge share one deadline: the timeout of
// the inner engine for the whole split query. The first error of a sub-query cancels the other
// sub-queries. Exec returns that error without changes, so the API maps it as the error of the
// unsplit query.
func (q *splitQuery) Exec(ctx context.Context) *promql.Result {
	execStart := time.Now()
	defer func() { q.execTime = time.Since(execStart) }()

	var cancel context.CancelFunc
	if q.timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, q.timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	q.setCancel(cancel)
	defer q.setCancel(nil)

	evalStart := time.Now()
	m := newMerger(q.subs, q.maxSamples)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(q.limit)
	var subPanic atomic.Pointer[subQueryPanic]
	for i, sub := range q.subs {
		g.Go(func() (err error) {
			// A panic in this goroutine would stop the process. Stop the other sub-queries and
			// keep the panic for the goroutine of Exec.
			defer func() {
				if p := recover(); p != nil {
					subPanic.CompareAndSwap(nil, &subQueryPanic{value: p, stack: debug.Stack()})
					err = errSubQueryPanic
				}
			}()

			// A sub-query checks the context itself and returns the engine error for it.
			res := sub.Exec(gctx)
			if res.Err != nil {
				m.addWarnings(res.Warnings)
				return res.Err
			}

			return m.add(gctx, i, res)
		})
	}
	err := g.Wait()
	q.evalTime = time.Since(evalStart)
	q.mergeTime = m.time

	// The unsplit query panics in the goroutine of the caller, where the HTTP server handles it.
	// Do the same.
	if p := subPanic.Load(); p != nil {
		// net/http handles this value in a special way, so keep it as it is.
		if p.value == http.ErrAbortHandler { //nolint:errorlint // the panic value is compared, as in net/http
			panic(p.value)
		}
		panic(p)
	}

	if err != nil {
		return &promql.Result{Err: err, Warnings: m.warnings}
	}

	mat := m.matrix()
	if q.modifier != nil {
		mat = q.modifier(mat)
	}

	return &promql.Result{Value: mat, Warnings: m.warnings}
}

func (q *splitQuery) setCancel(cancel context.CancelFunc) {
	q.cancelMtx.Lock()
	q.cancel = cancel
	q.cancelMtx.Unlock()
}

// Cancel implements [promql.Query]. It cancels the context of Exec, and the sub-queries stop on
// it. It does not cancel the sub-queries themselves: the inner engine sets their cancel functions
// while they run, without a lock.
func (q *splitQuery) Cancel() {
	q.cancelMtx.Lock()
	if q.cancel != nil {
		q.cancel()
	}
	q.cancelMtx.Unlock()
}

// Close implements [promql.Query]. The merged matrix does not use the memory of the sub-query
// results, so it stays valid. The merge closes the sub-queries that it has merged.
func (q *splitQuery) Close() {
	for _, sub := range q.subs {
		sub.Close()
	}
}

// Statement implements [promql.Query].
func (q *splitQuery) Statement() parser.Statement {
	return q.stmt
}

// String implements [promql.Query].
func (q *splitQuery) String() string {
	return q.qs
}

// Stats implements [promql.Query].
//
// ExecTotalTime and EvalTotalTime are the wall times of the split query. The times of the stages
// of a query (ExecQueueTime, QueryPreparationTime, InnerEvalTime and ResultSortTime) are the sums
// over the sub-queries: the work of the stage. The sub-queries run at the same time, so a sum can
// be longer than the wall time. ResultSortTime also has the time of the merge.
//
// The sample counts are the sums over the sub-queries. PeakSamples is the sum of the peaks,
// because the sub-queries can run at the same time.
func (q *splitQuery) Stats() *stats.Statistics {
	timers := stats.NewQueryTimers()
	timers.GetTimer(stats.ExecTotalTime).Add(q.execTime)
	timers.GetTimer(stats.EvalTotalTime).Add(q.evalTime)
	timers.GetTimer(stats.ResultSortTime).Add(q.mergeTime)

	var samples *stats.QuerySamples
	for i, sub := range q.subs {
		s := sub.Stats()
		if s == nil {
			continue
		}

		if s.Timers != nil {
			for _, t := range subStageTimers {
				timers.GetTimer(t).Add(seconds(s.Timers.GetTimer(t).Duration()))
			}
		}

		if s.Samples == nil {
			continue
		}

		if samples == nil {
			samples = stats.NewQuerySamples(s.Samples.EnablePerStepStats)
			samples.InitStepTracking(q.ranges[0].start, q.ranges[len(q.ranges)-1].end, q.stmt.Interval.Milliseconds())
		}

		samples.TotalSamples += s.Samples.TotalSamples
		samples.PeakSamples += s.Samples.PeakSamples
		if samples.TotalSamplesPerStep != nil && s.Samples.TotalSamplesPerStep != nil {
			offset := int((q.ranges[i].start - q.ranges[0].start) / q.stmt.Interval.Milliseconds())
			copy(samples.TotalSamplesPerStep[offset:], s.Samples.TotalSamplesPerStep)
		}
	}

	return &stats.Statistics{Timers: timers, Samples: samples}
}

// seconds converts the seconds of [stats.Timer.Duration] to a duration.
func seconds(s float64) time.Duration {
	return time.Duration(s * float64(time.Second))
}

// merger merges the results of the sub-queries in time order as they come. A result that comes
// before the results of the earlier sub-ranges waits for them. The merger copies a merged result
// and closes its sub-query at once, so the inner engine reuses its memory.
//
// The results that wait and the merged matrix together hold at most maxSamples samples: the
// unsplit query holds all of them in its result, so it fails with the same error. The running
// sub-queries obey the limit each, as all queries of the inner engine.
type merger struct {
	mtx        sync.Mutex
	subs       []promql.Query
	pending    []*promql.Result
	next       int
	samples    int
	maxSamples int
	warnings   annotations.Annotations
	time       time.Duration

	out   promql.Matrix
	index map[uint64][]int
}

func newMerger(subs []promql.Query, maxSamples int) *merger {
	return &merger{
		subs:       subs,
		pending:    make([]*promql.Result, len(subs)),
		maxSamples: maxSamples,
		index:      make(map[uint64][]int),
	}
}

// addWarnings adds the warnings of a failed sub-query.
func (m *merger) addWarnings(warnings annotations.Annotations) {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.warnings.Merge(warnings)
}

// add adds the result of the sub-query i and merges the results that are ready. It returns an
// error if the results hold too many samples or the context is done.
func (m *merger) add(ctx context.Context, i int, res *promql.Result) error {
	m.mtx.Lock()
	defer m.mtx.Unlock()

	m.warnings.Merge(res.Warnings)
	mat, _ := res.Value.(promql.Matrix)
	m.samples += mat.TotalSamples()
	if m.maxSamples > 0 && m.samples > m.maxSamples {
		return promql.ErrTooManySamples(env)
	}

	m.pending[i] = res
	start := time.Now()
	defer func() { m.time += time.Since(start) }()
	for m.next < len(m.pending) && m.pending[m.next] != nil {
		if err := contextErr(ctx); err != nil {
			return err
		}

		m.merge(m.pending[m.next])
		m.pending[m.next] = nil
		m.subs[m.next].Close()
		m.next++
	}

	return nil
}

// merge appends the series of res to the merged matrix. The engine returns the point slices of a
// result to a pool on Close and can reuse the histograms in them, so the merged matrix gets copies.
func (m *merger) merge(res *promql.Result) {
	mat, _ := res.Value.(promql.Matrix)
	for _, s := range mat {
		h := s.Metric.Hash()
		i := findSeries(m.out, m.index[h], s.Metric)
		if i < 0 {
			i = len(m.out)
			m.index[h] = append(m.index[h], i)
			m.out = append(m.out, promql.Series{Metric: s.Metric, DropName: s.DropName})
		}

		m.out[i].Floats = append(m.out[i].Floats, s.Floats...)
		for _, p := range s.Histograms {
			m.out[i].Histograms = append(m.out[i].Histograms, promql.HPoint{T: p.T, H: p.H.Copy()})
		}
	}
}

// matrix returns the merged matrix sorted by labels. Call it after all results are added.
func (m *merger) matrix() promql.Matrix {
	start := time.Now()
	sort.Sort(m.out)
	m.time += time.Since(start)
	return m.out
}

// subQuery is a sub-query that can be closed more than once. The merge closes a sub-query when
// it has copied its result, and [splitQuery.Close] closes all of them. The engine returns the
// memory of a result to a pool on Close, so the second Close must do nothing.
type subQuery struct {
	promql.Query
	closeOnce sync.Once
}

// Close implements [promql.Query].
func (q *subQuery) Close() {
	q.closeOnce.Do(q.Query.Close)
}

// contextErr returns the engine error for a done context, as [promql.Engine] does.
func contextErr(ctx context.Context) error {
	switch err := ctx.Err(); {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded):
		return promql.ErrQueryTimeout(env)
	case errors.Is(err, context.Canceled):
		return promql.ErrQueryCanceled(env)
	default:
		return err
	}
}

// findSeries returns the index of the series with labels ls in out, or -1.
// candidates are the indexes of the series with the same labels hash.
func findSeries(out promql.Matrix, candidates []int, ls labels.Labels) int {
	for _, i := range candidates {
		if labels.Equal(out[i].Metric, ls) {
			return i
		}
	}

	return -1
}
