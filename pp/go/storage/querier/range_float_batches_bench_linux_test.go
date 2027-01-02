//go:build !slicelabels && !dedupelabels && linux

package querier_test

import (
	"syscall"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/storage"
)

// Use the same unsorted snapshot and native decoder as an unmerged head.
func selectRangeBenchmark(b *testing.B, lss *shard.LSS, ds *shard.DataStorage, m model.LabelMatcher) (*querier.SeriesSet, *cppbridge.DataStorageSerializedData) {
	selector, snapshot, err := lss.QueryUnsortedSelector(0, []model.LabelMatcher{m})
	if err != nil || selector == 0 || snapshot == nil {
		b.Fatalf("selector: %v", err)
	}
	q := snapshot.Query(selector, false)
	defer q.Close()
	r := ds.Query(cppbridge.DataStorageQuery{StartTimestampMs: 1, EndTimestampMs: 120000, LabelSetIDs: q.IDs()}, cppbridge.NoDownsampling, &storage.SelectHints{})
	if r.Status != cppbridge.DataStorageQueryStatusSuccess {
		cppbridge.DiscardDataStorageQueries([]uintptr{r.Querier})
		r.SerializedData.Close()
		b.Fatal(r.Status)
	}
	return querier.NewSeriesSet(1, 120000, snapshot, r.SerializedData), r.SerializedData
}

// Report receiver process CPU separately from scheduler delays and waits.
func rangeCPUNanos(b *testing.B) int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		b.Fatal(err)
	}
	return ru.Utime.Nano() + ru.Stime.Nano()
}

// The same native snapshot, series values, query expression and engine are
// used in all arms. Hiding the batch interface forces iteration. A
// different domain token per query forces a legitimate cold layout miss.
type rangeBenchDomain struct {
	storage.RangeFloatBatch
	token *byte
}

func (r rangeBenchDomain) Domain() *byte { return r.token }

type rangeColdSet struct{ storage.SeriesSet }

func (r rangeColdSet) RangeFloatBatches() ([]storage.RangeFloatBatch, bool) {
	b, ok := r.SeriesSet.(storage.RangeFloatBatchSet).RangeFloatBatches()
	for i := range b {
		b[i] = rangeBenchDomain{b[i], new(byte)}
	}
	return b, ok
}

func BenchmarkRangeFloatBatchRate(b *testing.B) {
	lss, ds := shard.NewLSS(), shard.NewDataStorage(false, false)
	storagetest.MustAppendTimeSeriesToLSSAndDataStorage(lss, ds, rangeFixture(10000)...)
	m := model.LabelMatcher{Name: "__name__", Value: rangeCounterName, MatcherType: model.MatcherTypeExactMatch}
	for _, mode := range []string{"cursor", "cold", "hot"} {
		b.Run(mode, func(b *testing.B) {
			e := rangeEngine(1 << 20)
			defer e.Close()
			b.ReportAllocs()
			begin := rangeCPUNanos(b)
			for b.Loop() {
				ss, owner := selectRangeBenchmark(b, lss, ds, m)
				store := storage.QueryableFunc(func(int64, int64) (storage.Querier, error) {
					return &storage.MockQuerier{SelectMockFunction: func(bool, *storage.SelectHints, ...*labels.Matcher) storage.SeriesSet {
						switch mode {
						case "cursor":
							return struct{ storage.SeriesSet }{ss}
						case "cold":
							return rangeColdSet{ss}
						default:
							return ss
						}
					}}, nil
				})
				q, err := e.NewInstantQuery(b.Context(), store, nil, rangeExpr, time.UnixMilli(120000))
				if err != nil {
					b.Fatal(err)
				}
				res := q.Exec(b.Context())
				if res.Err != nil || len(res.Value.(promql.Vector)) != 1 {
					b.Fatalf("bad rate result: %v", res.Err)
				}
				q.Close()
				owner.Close()
			}
			b.ReportMetric(float64(rangeCPUNanos(b)-begin)/float64(b.N), "cpu-ns/op")
		})
	}
}
