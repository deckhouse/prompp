package querier_test

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/storage"
)

func (s *QuerierSuite) TestInstantBatchLifetime() {
	if labels.LabelsStructSize != cppbridge.GoLabelsSize {
		s.T().Skip("native batch cursor requires matching Go label representation")
	}
	h := s.head
	s.T().Cleanup(func() { s.Require().NoError(h.Close()) })
	series := make([]storagetest.TimeSeries, 150)
	for i := range series {
		series[i] = storagetest.TimeSeries{
			Labels:  labels.FromStrings("__name__", "batch_test", "instance", strconv.Itoa(i)),
			Samples: []cppbridge.Sample{{Timestamp: 1000, Value: float64(i)}, {Timestamp: 3000, Value: float64(1000 + i)}},
		}
	}
	s.appendTimeSeries(series)
	child := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, 100, 3000, 1, 0, nil)
	child.EnableInstantSelectCache()
	q := querier.NewMultiQuerier([]storage.Querier{child})
	matcher := labels.MustNewMatcher(labels.MatchEqual, "__name__", "batch_test")
	ctx := storage.WithInstantBatches(s.context)
	var kept storage.InstantBatchSet
	domains := map[*byte]map[uint32]string{}
	for _, end := range []int64{2000, 3000} {
		set := q.Select(ctx, false, &storage.SelectHints{Start: 100, End: end}, matcher)
		view, ok := set.(storage.InstantBatchSet)
		s.Require().True(ok)
		bs, ok := view.InstantBatches()
		s.Require().True(ok)
		count := 0
		for _, b := range bs {
			domain := b.Domain()
			s.Require().NotNil(domain)
			if end == 2000 {
				domains[domain] = map[uint32]string{}
			}
			for j := 0; j < b.Rows(); j++ {
				id, t, v := b.Row(j)
				m, err := b.RowLabels(j)
				s.Require().NoError(err)
				if end == 2000 {
					s.Require().Equal(int64(1000), t)
					domains[domain][id] = m.Get("instance")
					s.Require().Equal(strconv.Itoa(int(v)), m.Get("instance"))
				} else {
					s.Require().Equal(int64(3000), t)
					s.Require().Equal(strconv.Itoa(int(v)-1000), domains[domain][id])
					s.Require().Equal(m.Get("instance"), domains[domain][id])
				}
				count++
			}
		}
		s.Require().Equal(len(series), count)
		// Prepared labels survive a fallback and iteration restarts from row zero.
		count = 0
		for set.Next() {
			s.Require().NotEmpty(set.At().Labels().Get("instance"))
			count++
		}
		s.Require().NoError(set.Err())
		s.Require().Equal(len(series), count)
		kept = view
	}
	for _, hint := range []*storage.SelectHints{{Start: 100, End: 3000, Range: 100}, {Start: 100, End: 3000, Step: 100}} {
		set := q.Select(ctx, false, hint, matcher)
		if fast, ok := set.(storage.InstantBatchSet); ok {
			_, ok = fast.InstantBatches()
			s.Require().False(ok)
		}
	}
	s.Require().NoError(q.Close())
	_, ok := kept.InstantBatches()
	s.Require().False(ok)
}

// A sparse label inspection can release the snapshot after materializing
// the last label batch. Iteration must still see every earlier label.
func TestInstantBatchSparseLabelFallback(t *testing.T) {
	if labels.LabelsStructSize != cppbridge.GoLabelsSize {
		t.Skip("native batch cursor requires matching Go label representation")
	}
	const rows = 257
	h := newLabelBenchmarkHead(t, rows, 1)
	q := rawReadChild(h, 6, 15)
	q.EnableInstantSelectCache()
	defer func() { require.NoError(t, q.Close()) }()
	m := labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, labelBenchMetric)
	set := q.Select(storage.WithInstantBatches(t.Context()), false, &storage.SelectHints{Start: 6, End: 15}, m)
	require.NoError(t, set.Err())
	batches, ok := set.(storage.InstantBatchSet).InstantBatches()
	require.True(t, ok)
	require.Len(t, batches, 1)
	require.Equal(t, rows, batches[0].Rows())
	last, err := batches[0].RowLabels(rows - 1)
	require.NoError(t, err)
	require.NotEmpty(t, last.Get(labelBenchValue))
	for i := 0; i < rows; i++ {
		_, _, sample := batches[0].Row(i)
		require.True(t, set.Next())
		require.Equal(t, strconv.Itoa(int(sample)-1), set.At().Labels().Get(labelBenchValue))
	}
	require.False(t, set.Next())
	require.NoError(t, set.Err())
}

// The native selector can inspect a small posting directly when the
// second matcher covers many more rows. Insert environment values in
// reverse order so their numeric IDs differ from trie traversal order.
func (s *QuerierSuite) TestInstantBatchBroadRegexp() {
	s.T().Cleanup(func() { s.Require().NoError(s.head.Close()) })
	var rows []storagetest.TimeSeries
	appendRow := func(job, id, env string) {
		ls := labels.FromStrings(labels.MetricName, "regexp_test", "id", id, "job", job)
		if env != "" {
			ls = labels.FromStrings(labels.MetricName, "regexp_test", "env", env, "id", id, "job", job)
		}
		rows = append(rows, storagetest.TimeSeries{
			Labels:  ls,
			Samples: []cppbridge.Sample{{Timestamp: 10, Value: 1}},
		})
	}
	for i := 0; i < 512; i++ {
		appendRow("other", strconv.Itoa(i), fmt.Sprintf("env-%02d", 15-i%16))
	}
	appendRow("selected", "a", "env-11")
	appendRow("selected", "b", "")
	appendRow("selected", "c", "outside")
	appendRow("selected", "d", "env-02")
	s.appendTimeSeries(rows)
	q := rawReadChild(s.head, 1, 15)
	q.EnableInstantSelectCache()
	defer func() { s.Require().NoError(q.Close()) }()
	ctx := storage.WithInstantBatches(s.context)
	job := labels.MustNewMatcher(labels.MatchEqual, "job", "selected")
	for _, tc := range []struct {
		regexp string
		want   []string
	}{
		{"env-[0-9]+", []string{"a", "d"}},
		{"env-[0-9]+|", []string{"a", "b", "d"}},
	} {
		env := labels.MustNewMatcher(labels.MatchRegexp, "env", tc.regexp)
		for _, sorted := range []bool{false, true} {
			set := q.Select(ctx, sorted, &storage.SelectHints{Start: 1, End: 15}, env, job)
			var got []string
			for set.Next() {
				got = append(got, set.At().Labels().Get("id"))
			}
			s.Require().NoError(set.Err())
			s.Require().ElementsMatch(tc.want, got)
		}
	}
}
