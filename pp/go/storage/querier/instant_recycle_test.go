package querier

import (
	"math"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/storage"
)

func TestInstantRecycleOwner(t *testing.T) {
	mk := func() *InstantSeriesSet {
		s := &InstantSeriesSet{instantSeries: initializeInstantSlots(instantSlots.Take(2300), -1), ownsSlots: true, preparedUntil: 2300}
		s.instantSeries[0] = InstantSeries{Timestamp: 11, SeriesID: 5, Value: math.Float64frombits(value.StaleNaN), LabelSet: labels.FromStrings("vm", "retained")}
		return s
	}
	type registry = queryResults[storage.Series, []*cppbridge.DataStorageSerializedData]
	a, b, c := mk(), mk(), mk()
	d := mk()
	d.ownsSlots = false // backing slice supplied by the caller
	var q registry
	q.register(a, nil)
	borrowed, err := a.RowLabels(0)
	if err != nil {
		t.Fatal(err)
	}
	q.register(NewConcatShardSeriesSet([]storage.SeriesSet{b, c}), nil)
	q.register(d, nil)
	if !b.Next() {
		t.Fatal("cannot expose row")
	}
	escaped := b.At().(*InstantSeries)
	q.releaseAll(nil)
	q.releaseAll(nil)
	if a.instantSeries != nil || c.instantSeries != nil || d.instantSeries == nil || b.instantSeries == nil {
		t.Fatal("incorrect release")
	}
	e := initializeInstantSlots(instantSlots.Take(2300), -2)
	for _, r := range e {
		if r.Timestamp != -2 || r.Value != 0 || r.SeriesID != 0 || r.LabelSet.Has("vm") {
			t.Fatal("dirty slot")
		}
	}
	if borrowed.Get("vm") != "retained" || escaped.Labels().Get("vm") != "retained" || escaped.Timestamp != 11 || math.Float64bits(escaped.Value) != value.StaleNaN {
		t.Fatal("escaped value changed")
	}
}

func BenchmarkInstantRecycleSlots(b *testing.B) {
	for _, name := range []string{"fresh", "borrowed"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			var sum int64
			for b.Loop() {
				var slots []InstantSeries
				if name == "fresh" {
					slots = NewInstantSeriesSlice(2500, -1)
				} else {
					slots = initializeInstantSlots(instantSlots.Take(2500), -1)
				}
				owner := InstantSeriesSet{instantSeries: slots, ownsSlots: name != "fresh"}
				for i := range slots {
					slots[i].Value = float64(i)
				}
				sum += slots[0].Timestamp + int64(slots[2499].Value)
				owner.releaseSlots()
			}
			if sum != 2498*int64(b.N) {
				b.Fatal(sum)
			}
		})
	}
}
