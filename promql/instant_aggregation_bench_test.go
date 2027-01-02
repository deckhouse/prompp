package promql_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/promqltest"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunks"
)

// The querier owns immutable series. Each Select gets its own cursor so the
// timed work includes selection, rate, both reductions and query cleanup,
// without a database or background compaction changing the workload.
type aggregationSeriesSet struct {
	storage.SeriesSet
	rows  []storage.Series
	index int
}

func (s *aggregationSeriesSet) Next() bool {
	s.index++
	return s.index < len(s.rows)
}

func (s *aggregationSeriesSet) At() storage.Series { return s.rows[s.index] }

// BenchmarkInstantAggregation also runs unchanged on the parent revision.
func BenchmarkInstantAggregation(b *testing.B) {
	for _, tc := range []struct {
		name       string
		rows       int
		expression string
		groups     int
		alternate  bool
	}{
		{"small", 16, "max by (pod) (rate(cpu_seconds_total[1s]))", 4, false},
		{"few_groups", 8192, "sum by (namespace) (cpu_seconds_total)", 8, false},
		{"unique", 8192, "max by (pod, core) (rate(cpu_seconds_total[1s]))", 8192, false},
		{"nested", 8192, "sum by (namespace) (max by (pod, core, namespace) (rate(cpu_seconds_total[1s])))", 8, false},
		{"reordered", 8192, "sum by (namespace) (max by (pod, core, namespace) (rate(cpu_seconds_total[1s])))", 8, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			samples := chunks.GenerateSamples(1, 10)
			rows := make([]storage.Series, tc.rows)
			for i := range rows {
				rows[i] = storage.NewListSeries(labels.FromStrings("__name__", "cpu_seconds_total",
					"core", strconv.Itoa(i%4), "pod", strconv.Itoa(i/4), "namespace", strconv.Itoa(i/4%8), "job", "node"), samples)
			}
			other := slices.Clone(rows)
			// Change the interior only. A cache indexed by just the endpoints
			// must still validate group membership before using the stored plan.
			slices.Reverse(other[1 : len(other)-1])
			db := &storage.MockQueryable{MockQuerier: &storage.MockQuerier{
				SelectMockFunction: func(bool, *storage.SelectHints, ...*labels.Matcher) storage.SeriesSet {
					if tc.alternate {
						rows, other = other, rows
					}
					return &aggregationSeriesSet{SeriesSet: storage.EmptySeriesSet(), rows: rows, index: -1}
				},
			}}
			engine := promqltest.NewTestEngine(b, false, time.Minute, 1_000_000)
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				q, err := engine.NewInstantQuery(ctx, db, nil, tc.expression, time.UnixMilli(10))
				if err != nil {
					b.Fatal(err)
				}
				result := q.Exec(ctx)
				v, err := result.Vector()
				if err != nil || len(v) != tc.groups || len(result.Warnings) != 0 {
					b.Fatalf("got %d groups, err %v, warnings %v", len(v), err, result.Warnings)
				}
				q.Close()
			}
		})
	}
}
