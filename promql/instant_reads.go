package promql

import (
	"context"
	"slices"

	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
)

// instantReadQuerier can fork a completed, warning-free instant selection
// before either consumer starts iteration. Other storage implementations,
// including merged streams, retain their original Select behavior.
type instantReadQuerier interface {
	storage.Querier
	RepeatInstantRead(context.Context, storage.SeriesSet) (storage.SeriesSet, bool)
}

// rawInstantReadQuerier opts into sharing a read across different aggregate
// hints. A remote store may push down MAX, GROUP or the grouping itself,
// so supporting RepeatInstantRead alone does not grant this permission.
// Passing the actual querier lets embedded wrappers decline the capability.
type rawInstantReadQuerier interface {
	RawInstantReads(storage.Querier) bool
}

// A ratio can repeat the same large selector in both arms. Reading it
// twice redoes the postings search and can observe a scrape between arms.
// Keep only a small fixed number of references to the AST's own results.
// The list dies on return. Only AST-owned results survive for evaluation.
type instantReadList struct {
	entries [16]struct {
		selector *parser.VectorSelector
		hints    *storage.SelectHints
	}
	n int
}

func simpleInstantRead(n *parser.VectorSelector, h *storage.SelectHints) bool {
	// Exclude selectors evaluated on another clock, histogram projections,
	// and partial reads. The caller already checked the entire parent path.
	return n.Series == nil && !n.SkipHistogramBuckets && !n.BypassEmptyMatcherCheck &&
		n.Timestamp == nil && n.OriginalOffset == 0 && n.Offset == 0 && n.StartOrEnd == 0 &&
		h.Start > 0 && h.End >= h.Start && h.Range == 0 && h.Step == 0 && h.Limit == 0 &&
		h.ShardCount == 0 && h.ShardIndex == 0 && !h.DisableTrimming
}

func sameInstantRead(q instantReadQuerier, a, b *parser.VectorSelector, x, y *storage.SelectHints) bool {
	if a.Name != b.Name || x.Start != y.Start || x.End != y.End || len(a.LabelMatchers) != len(b.LabelMatchers) {
		return false
	}
	// Preserve order and duplicate matchers. No concatenated key, regexp
	// simplification, or hash collision can alias two different selectors.
	for i, m := range a.LabelMatchers {
		other := b.LabelMatchers[i]
		if m == nil || other == nil || m.Type != other.Type || m.Name != other.Name || m.Value != other.Value {
			return false
		}
	}
	if x.Func == y.Func && x.By == y.By && slices.Equal(x.Grouping, y.Grouping) {
		return true
	}
	// MAX(metric) and GROUP(metric) may occur on opposite sides of a
	// ratio. Both selectors passed simpleInstantRead and canBatchPath.
	// Repeat only the raw read. Their evaluator work, owned cursors and
	// sample accounting remain independent.
	raw, ok := q.(rawInstantReadQuerier)
	return ok && raw.RawInstantReads(q)
}

func (l *instantReadList) selectOrRepeat(ctx context.Context, q instantReadQuerier, h *storage.SelectHints, n *parser.VectorSelector) storage.SeriesSet {
	for _, old := range l.entries[:l.n] {
		if sameInstantRead(q, n, old.selector, h, old.hints) {
			// Re-run the evaluator for each logical occurrence, including all
			// limits, warnings and duplicate-vector checks. Only storage work
			// can be shared. A declined repeat always makes a normal selection.
			if ctx.Err() == nil {
				if set, ok := q.RepeatInstantRead(ctx, old.selector.UnexpandedSeriesSet); ok {
					return set
				}
			}
			return q.Select(ctx, false, h, n.LabelMatchers...)
		}
	}
	if l.n < len(l.entries) {
		l.entries[l.n].selector = n
		l.entries[l.n].hints = h
		l.n++
	}
	return q.Select(ctx, false, h, n.LabelMatchers...)
}
