package querier_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/task"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	prom_storage "github.com/prometheus/prometheus/storage"
)

const (
	numberOfShards uint16 = 2

	maxSegmentSize uint32 = 1024
)

type Querier = querier.Querier[
	*task.Generic[*shard.PerGoroutineShard],
	*shard.DataStorage,
	*shard.LSS,
	*shard.PerGoroutineShard,
	*storage.Head,
]

type QuerierSuite struct {
	suite.Suite
	dataDir string
	context context.Context
	head    *storage.Head

	hints          *prom_storage.SelectHints
	scrapeInterval int64
}

func TestQuerierSuite(t *testing.T) {
	suite.Run(t, new(QuerierSuite))
}

func (s *QuerierSuite) SetupTest() {
	s.dataDir = s.createDataDirectory()
	s.context = context.Background()
	s.head = s.mustCreateHead(1)
	s.hints = &prom_storage.SelectHints{
		Start: 0,
		End:   200,
		Range: 100,
	}
	s.scrapeInterval = 1
}

func (s *QuerierSuite) createDataDirectory() string {
	dataDir := filepath.Join(s.T().TempDir(), "data")
	s.Require().NoError(os.MkdirAll(dataDir, os.ModeDir))
	return dataDir
}

func (s *QuerierSuite) mustCreateCatalog() *catalog.Catalog {
	l, err := catalog.NewFileLogV2(filepath.Join(s.dataDir, "catalog.log"))
	s.Require().NoError(err)

	c, err := catalog.New(
		clockwork.NewFakeClock(),
		l,
		&catalog.DefaultIDGenerator{},
		catalog.DefaultMaxLogFileSize,
		nil,
	)
	s.Require().NoError(err)

	return c
}

func (s *QuerierSuite) mustCreateHead(unloadDataStorageInterval time.Duration) *storage.Head {
	h, err := storage.NewBuilder(
		s.mustCreateCatalog(),
		s.dataDir,
		maxSegmentSize,
		prometheus.DefaultRegisterer,
		unloadDataStorageInterval,
	).Build(0, numberOfShards)
	s.Require().NoError(err)
	return h
}

func (s *QuerierSuite) appendTimeSeries(timeSeries []storagetest.TimeSeries) {
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, timeSeries)
}

func (s *QuerierSuite) TestOptimizationPredicateIsPerQuerier() {
	s.Require().NoError(querier.SetSelectFuncOptimize("all"))
	s.T().Cleanup(querier.SetDefaultOptimizeType)

	timeSeries := []storagetest.TimeSeries{
		{
			Labels:  labels.FromStrings("__name__", "metric", "job", "test"),
			Samples: []cppbridge.Sample{{Timestamp: 0, Value: 1}},
		},
	}
	s.appendTimeSeries(timeSeries)

	metrics := querier.NewMetrics(prometheus.NewRegistry(), querier.QueryableStorageSource)
	newQuerier := func() *Querier {
		q := querier.NewQuerier(
			s.head,
			querier.NewNoOpShardedDeduplicator,
			0,
			2,
			s.scrapeInterval,
			0,
			metrics,
		)
		s.T().Cleanup(func() { s.Require().NoError(q.Close()) })

		return q
	}
	defaultQuerier := newQuerier()
	forcedQuerier := newQuerier()
	forcedQuerier.IsPossibleToOptimize = func(
		[]*cppbridge.LSSQueryResult,
		*prom_storage.SelectHints,
		int64, int64,
	) bool {
		return true
	}
	freshQuerier := newQuerier()

	hints := &prom_storage.SelectHints{Start: 0, End: 2, Step: 1, Func: "sum"}
	matcher := labels.MustNewMatcher(labels.MatchEqual, "__name__", "metric")
	forcedSeries := forcedQuerier.Select(s.context, false, hints, matcher)
	s.NotEmpty(storagetest.TimeSeriesFromSeriesSet(forcedSeries, true))
	s.Require().NoError(forcedSeries.Err())

	defaultSeries := defaultQuerier.Select(s.context, false, hints, matcher)
	s.Equal(timeSeries, storagetest.TimeSeriesFromSeriesSet(defaultSeries, true))
	s.Require().NoError(defaultSeries.Err())

	freshSeries := freshQuerier.Select(s.context, false, hints, matcher)
	s.Equal(timeSeries, storagetest.TimeSeriesFromSeriesSet(freshSeries, true))
	s.Require().NoError(freshSeries.Err())

	s.Equal(float64(1), testutil.ToFloat64(metrics.OptimizationType.WithLabelValues("cross_series")))
	s.Equal(float64(2), testutil.ToFloat64(metrics.OptimizationType.WithLabelValues("none")))
}

func (s *QuerierSuite) TestOptimizationPredicateSkippedForIneligibleQueries() {
	s.T().Cleanup(querier.SetDefaultOptimizeType)
	s.appendTimeSeries([]storagetest.TimeSeries{{
		Labels:  labels.FromStrings("__name__", "metric", "job", "test"),
		Samples: []cppbridge.Sample{{Timestamp: 0, Value: 1}},
	}})

	cases := []struct {
		name         string
		optimization string
		hints        *prom_storage.SelectHints
	}{
		{
			name:         "disabled",
			optimization: "none",
			hints:        &prom_storage.SelectHints{Step: 1, Func: "sum"},
		},
		{name: "nil_hints", optimization: "all"},
		{
			name:         "unsupported_function",
			optimization: "all",
			hints:        &prom_storage.SelectHints{Step: 1, Func: "avg_over_time", Range: 1},
		},
		{
			name:         "subquery",
			optimization: "all",
			hints:        &prom_storage.SelectHints{Step: 1, Func: "max_over_time", Range: 1, IsSubquery: true},
		},
		{
			name:         "without_grouping",
			optimization: "all",
			hints:        &prom_storage.SelectHints{Step: 1, Func: "sum", Grouping: []string{"job"}},
		},
		{
			name:         "reserved_grouping_label",
			optimization: "all",
			hints: &prom_storage.SelectHints{
				Step: 1, Func: "sum", By: true, Grouping: []string{"__head__shard_id"},
			},
		},
	}

	for _, c := range cases {
		s.Run(c.name, func() {
			s.Require().NoError(querier.SetSelectFuncOptimize(c.optimization))
			q := querier.NewQuerier(s.head, querier.NewNoOpShardedDeduplicator, 0, 2, 1, 0, nil)
			defer func() { s.Require().NoError(q.Close()) }()

			calls := 0
			q.IsPossibleToOptimize = func(
				[]*cppbridge.LSSQueryResult,
				*prom_storage.SelectHints,
				int64, int64,
			) bool {
				calls++

				return true
			}

			seriesSet := q.Select(s.context, false, c.hints, labels.MustNewMatcher(labels.MatchEqual, "__name__", "metric"))
			s.NotEmpty(storagetest.TimeSeriesFromSeriesSet(seriesSet, true))
			s.Require().NoError(seriesSet.Err())
			s.Zero(calls)
		})
	}
}

func (s *QuerierSuite) TestRangeQuery() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric", "job", "test"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "metric", "job", "test2"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	q := querier.NewQuerier[*task.Generic[*shard.PerGoroutineShard],
		*shard.DataStorage,
		*shard.LSS,
		*shard.PerGoroutineShard,
		*storage.Head,
	](s.head, querier.NewNoOpShardedDeduplicator, 0, 2, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, _ := labels.NewMatcher(labels.MatchEqual, "__name__", "metric")

	// Act
	seriesSet := q.Select(s.context, false, &prom_storage.SelectHints{Start: 0, End: 2, Step: 1}, matcher)

	// Assert
	s.Equal(timeSeries, storagetest.TimeSeriesFromSeriesSet(seriesSet, true))
}

func (s *QuerierSuite) TestSeriesCount() {
	// Arrange
	s.appendTimeSeries([]storagetest.TimeSeries{
		{
			Labels:  labels.FromStrings("__name__", "metric", "job", "test"),
			Samples: []cppbridge.Sample{{Timestamp: 0, Value: 1}},
		},
		{
			Labels:  labels.FromStrings("__name__", "metric", "job", "test2"),
			Samples: []cppbridge.Sample{{Timestamp: 0, Value: 10}},
		},
		{
			Labels:  labels.FromStrings("__name__", "other", "job", "test"),
			Samples: []cppbridge.Sample{{Timestamp: 0, Value: 100}},
		},
	})

	q := querier.NewQuerier[*task.Generic[*shard.PerGoroutineShard],
		*shard.DataStorage,
		*shard.LSS,
		*shard.PerGoroutineShard,
		*storage.Head,
	](s.head, querier.NewNoOpShardedDeduplicator, 0, 0, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	metric := labels.MustNewMatcher(labels.MatchEqual, "__name__", "metric")
	job := labels.MustNewMatcher(labels.MatchEqual, "job", "test")
	missing := labels.MustNewMatcher(labels.MatchEqual, "__name__", "missing")

	// Act
	metricCount, metricErr := q.SeriesCount(s.context, metric)
	jobCount, jobErr := q.SeriesCount(s.context, metric, job)
	missingCount, missingErr := q.SeriesCount(s.context, missing)

	// Assert
	s.Require().NoError(metricErr)
	s.Require().NoError(jobErr)
	s.Require().NoError(missingErr)
	s.Equal(2, metricCount)
	s.Equal(1, jobCount)
	s.Equal(0, missingCount)
}

func (s *QuerierSuite) TestRangeQueryWithoutMatching() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric", "job", "test"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	q := querier.NewQuerier[*task.Generic[*shard.PerGoroutineShard],
		*shard.DataStorage,
		*shard.LSS,
		*shard.PerGoroutineShard,
		*storage.Head,
	](s.head, querier.NewNoOpShardedDeduplicator, 0, 2, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, _ := labels.NewMatcher(labels.MatchEqual, "__name__", "unknown_metric")

	// Act
	seriesSet := q.Select(s.context, false, &prom_storage.SelectHints{Start: 0, End: 2, Step: 1}, matcher)

	// Assert
	s.Equal([]storagetest.TimeSeries{}, storagetest.TimeSeriesFromSeriesSet(seriesSet, true))
}

func (s *QuerierSuite) TestRangeQueryWithDataStorageLoading() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric", "job", "test"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 0},
				{Timestamp: 1, Value: 1},
				{Timestamp: 2, Value: 2},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "metric", "job", "test2"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
				{Timestamp: 1, Value: 11},
				{Timestamp: 2, Value: 12},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	timeSeriesAfterUnload := []storagetest.TimeSeries{
		{
			Labels: timeSeries[0].Labels,
			Samples: []cppbridge.Sample{
				{Timestamp: 3, Value: 3},
			},
		},
		{
			Labels: timeSeries[1].Labels,
			Samples: []cppbridge.Sample{
				{Timestamp: 3, Value: 13},
			},
		},
	}

	q := querier.NewQuerier[*task.Generic[*shard.PerGoroutineShard],
		*shard.DataStorage,
		*shard.LSS,
		*shard.PerGoroutineShard,
		*storage.Head,
	](s.head, querier.NewNoOpShardedDeduplicator, 0, 3, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, _ := labels.NewMatcher(labels.MatchEqual, "__name__", "metric")

	// Act
	s.Require().NoError(services.UnloadUnusedSeriesDataWithHead(s.head))
	s.appendTimeSeries(timeSeriesAfterUnload)
	seriesSet := q.Select(s.context, false, &prom_storage.SelectHints{Start: 0, End: 3, Step: 1}, matcher)

	// Assert
	timeSeries[0].AppendSamples(timeSeriesAfterUnload[0].Samples...)
	timeSeries[1].AppendSamples(timeSeriesAfterUnload[1].Samples...)
	s.Equal(timeSeries, storagetest.TimeSeriesFromSeriesSet(seriesSet, true))
}

func (s *QuerierSuite) TestInstantQuery() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric", "job", "test"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "metric", "job", "test2"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	q := querier.NewQuerier[*task.Generic[*shard.PerGoroutineShard],
		*shard.DataStorage,
		*shard.LSS,
		*shard.PerGoroutineShard,
		*storage.Head,
	](s.head, querier.NewNoOpShardedDeduplicator, 0, 0, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, _ := labels.NewMatcher(labels.MatchEqual, "__name__", "metric")

	// Act
	seriesSet := q.Select(s.context, false, &prom_storage.SelectHints{}, matcher)

	// Assert
	s.Equal(timeSeries, storagetest.TimeSeriesFromSeriesSet(seriesSet, true))
}

func (s *QuerierSuite) TestSparseLabelsAfterSelect() {
	// Arrange
	const (
		metric         = "sparse_storage_labels"
		seriesLabel    = "entry"
		firstTimestamp = 12
		lastTimestamp  = 13
	)
	s.Require().NoError(querier.SetSelectFuncOptimize("all"))
	s.T().Cleanup(querier.SetDefaultOptimizeType)
	h := s.head
	s.T().Cleanup(func() { s.Require().NoError(h.Close()) })

	// Each shard's native ID order is c, d, a, b; a and c have no samples.
	want := make(map[string]cppbridge.Sample)
	for _, sh := range s.head.Shards() {
		s.Require().NoError(sh.LSSWithLock(func(target, _ *cppbridge.LabelSetStorage) error {
			for i, entry := range []string{"c", "d", "a", "b"} {
				name := fmt.Sprintf("%s-%d", entry, sh.ShardID())
				id := target.FindOrEmplace(model.NewLabelSetBuilder().
					Set(labels.MetricName, metric).
					Set(seriesLabel, name).
					Build()).LabelSetID

				if i%2 == 0 {
					continue
				}

				maxValue := float64(int(sh.ShardID())*10 + i)
				sh.DataStorage().Encode(id, firstTimestamp, maxValue)
				sh.DataStorage().Encode(id, lastTimestamp, -maxValue)
				want[name] = cppbridge.Sample{Timestamp: firstTimestamp, Value: maxValue}
			}

			return nil
		}))
	}

	q := querier.NewQuerier(s.head, querier.NewNoOpShardedDeduplicator, 10, 15, s.scrapeInterval, 0, nil)
	defer q.Close()

	q.IsPossibleToOptimize = func([]*cppbridge.LSSQueryResult, *prom_storage.SelectHints, int64, int64) bool {
		return true
	}
	matcher := labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, metric)

	for _, path := range []struct {
		name       string
		function   string
		seriesType prom_storage.Series
	}{
		{name: "instant", seriesType: (*querier.InstantSeries)(nil)},
		{name: "range", seriesType: (*querier.Series)(nil)},
		{name: "aggregate", function: "max_over_time", seriesType: (*querier.AggrSeries)(nil)},
		{name: "stale", function: "sum", seriesType: (*querier.StaleNaNSeries)(nil)},
	} {
		for _, order := range []struct {
			name   string
			sorted bool
			labels []string
		}{
			{name: "id order", labels: []string{"d-0", "b-0", "d-1", "b-1"}},
			{name: "label order", sorted: true, labels: []string{"b-0", "b-1", "d-0", "d-1"}},
		} {
			s.Run(path.name+"/"+order.name, func() {
				// Act
				hints := &prom_storage.SelectHints{Start: 10, End: 15, Step: 5, Range: 5, Func: path.function}
				if path.name == "instant" {
					hints = &prom_storage.SelectHints{Start: 10, End: firstTimestamp}
				}

				set := q.Select(s.context, order.sorted, hints, matcher)
				runtime.GC()

				var retained labels.Labels
				var retainedValue string
				results := make([]storagetest.TimeSeries, 0, len(want))

				for set.Next() {
					series := set.At()
					lset := series.Labels()
					if !lset.Has(seriesLabel) {
						continue // The cross-series aggregate itself has no original series label.
					}

					s.Require().IsType(path.seriesType, series)

					if len(results) == 0 {
						retained = lset
						retainedValue = lset.Get(seriesLabel)
					}

					results = append(results, storagetest.TimeSeriesFromSeries(series, nil, true)...)
				}

				s.Require().NoError(set.Err())
				runtime.GC()

				// Assert
				s.Require().Len(results, len(order.labels))
				s.Equal(order.labels[0], retained.Get(seriesLabel))
				s.Equal(order.labels[0], retainedValue)

				for i, name := range order.labels {
					s.Equal(metric, results[i].Labels.Get(labels.MetricName))
					s.Equal(name, results[i].Labels.Get(seriesLabel))
					first := want[name]

					switch path.name {
					case "range":
						s.Equal([]cppbridge.Sample{first, {Timestamp: lastTimestamp, Value: -first.Value}}, results[i].Samples)
					case "instant", "aggregate":
						s.Equal([]cppbridge.Sample{first}, results[i].Samples)
					case "stale":
						s.Require().Len(results[i].Samples, 1)
						s.Equal(first.Timestamp, results[i].Samples[0].Timestamp)
						s.True(value.IsStaleNaN(results[i].Samples[0].Value))
					}
				}
			})
		}
	}
}

func (s *QuerierSuite) TestInstantQueryWithDataStorageLoading() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric", "job", "test"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 0},
				{Timestamp: 1, Value: 1},
				{Timestamp: 2, Value: 2},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "metric", "job", "test2"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
				{Timestamp: 1, Value: 11},
				{Timestamp: 2, Value: 12},
			},
		},
	}
	// Scope both emitted series and both skipped slots to one shard.
	// Give both query orders a skipped slot before each emitted series.
	sh := s.head.Shards()[0]
	s.Require().NoError(sh.LSSWithLock(func(target, _ *cppbridge.LabelSetStorage) error {
		for _, job := range []string{"test-absent", "test2", "skip-before", "test"} {
			target.FindOrEmplace(model.NewLabelSetBuilder().
				Set(labels.MetricName, "metric").
				Set("job", job).
				Build())
		}

		return nil
	}))
	storagetest.MustAppendTimeSeriesToLSSAndDataStorage(sh.LSS(), sh.DataStorage(), timeSeries...)

	timeSeriesAfterUnload := []storagetest.TimeSeries{
		{
			Labels: timeSeries[0].Labels,
			Samples: []cppbridge.Sample{
				{Timestamp: 3, Value: 3},
			},
		},
		{
			Labels: timeSeries[1].Labels,
			Samples: []cppbridge.Sample{
				{Timestamp: 3, Value: 13},
			},
		},
	}

	q := querier.NewQuerier[*task.Generic[*shard.PerGoroutineShard],
		*shard.DataStorage,
		*shard.LSS,
		*shard.PerGoroutineShard,
		*storage.Head,
	](s.head, querier.NewNoOpShardedDeduplicator, 0, 0, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, _ := labels.NewMatcher(labels.MatchEqual, "__name__", "metric")

	// Act
	s.Require().NoError(services.UnloadUnusedSeriesDataWithHead(s.head))
	storagetest.MustAppendTimeSeriesToLSSAndDataStorage(sh.LSS(), sh.DataStorage(), timeSeriesAfterUnload...)
	limitHints := &prom_storage.SelectHints{Func: "series", Limit: 1}
	limitedSorted := q.Select(s.context, true, limitHints, matcher)
	sorted := q.Select(s.context, true, &prom_storage.SelectHints{Func: limitHints.Func}, matcher)
	byID := q.Select(s.context, false, &prom_storage.SelectHints{Limit: limitHints.Limit}, matcher)
	limitedByID := q.Select(s.context, false, limitHints, matcher)
	runtime.GC()

	// Assert
	s.Require().NoError(sorted.Err())
	s.Require().NoError(byID.Err())
	s.Require().True(sorted.Next())
	first := sorted.At()
	s.Require().IsType((*querier.InstantSeries)(nil), first)

	actual := storagetest.TimeSeriesFromSeries(first, nil, true)
	actual = append(actual, storagetest.TimeSeriesFromSeriesSet(sorted, true)...)
	expected := []storagetest.TimeSeries{
		{
			Labels: timeSeries[0].Labels,
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 0},
			},
		},
		{
			Labels: timeSeries[1].Labels,
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
			},
		},
	}
	s.Equal(expected, actual)
	s.Equal([]storagetest.TimeSeries{expected[1], expected[0]}, storagetest.TimeSeriesFromSeriesSet(byID, true))
	s.Equal(expected[:1], storagetest.TimeSeriesFromSeriesSet(limitedSorted, true))
	s.Equal(expected[1:], storagetest.TimeSeriesFromSeriesSet(limitedByID, true))
	s.Require().NoError(limitedSorted.Err())
	s.Require().NoError(limitedByID.Err())
}

func (s *QuerierSuite) TestLabelNames() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric0", "job0", "test0"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "metric1", "job1", "test1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	q := querier.NewQuerier(s.head, querier.NewNoOpShardedDeduplicator, 0, 2, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, err := labels.NewMatcher(labels.MatchEqual, "__name__", "metric0")
	s.Require().NoError(err)
	hints := &prom_storage.LabelHints{Limit: 10}

	// Act
	names, anns, err := q.LabelNames(s.context, hints, matcher)
	s.Require().NoError(err)

	// Assert
	s.Equal([]string{"__name__", "job0"}, names)
	s.Len(anns.AsErrors(), 1)
}

func (s *QuerierSuite) TestSelectSortSeriesFlag() {
	// Arrange
	const numSeries = 64
	timeSeries := make([]storagetest.TimeSeries, 0, numSeries)
	for i := range numSeries {
		timeSeries = append(timeSeries, storagetest.TimeSeries{
			Labels:  labels.FromStrings("__name__", "metric", "instance", fmt.Sprintf("host%02d", numSeries-i)),
			Samples: []cppbridge.Sample{{Timestamp: 1, Value: float64(i)}},
		})
	}
	s.appendTimeSeries(timeSeries)
	matcher := labels.MustNewMatcher(labels.MatchEqual, "__name__", "metric")
	isSorted := func(series []storagetest.TimeSeries) bool {
		return slices.IsSortedFunc(series, func(a, b storagetest.TimeSeries) int { return labels.Compare(a.Labels, b.Labels) })
	}
	selectSeries := func(sortSeries bool, hints *prom_storage.SelectHints) []storagetest.TimeSeries {
		q := querier.NewQuerier(s.head, querier.NewNoOpShardedDeduplicator, 0, 2, s.scrapeInterval, 0, nil)
		defer func() { _ = q.Close() }()
		return storagetest.TimeSeriesFromSeriesSet(q.Select(s.context, sortSeries, hints, matcher), true)
	}
	rangeHints := &prom_storage.SelectHints{Start: 0, End: 2, Step: 1}
	instantHints := &prom_storage.SelectHints{Start: 2, End: 2}

	// Act
	sortedRange := selectSeries(true, rangeHints)
	unsortedRange := selectSeries(false, rangeHints)
	sortedInstant := selectSeries(true, instantHints)
	unsortedInstant := selectSeries(false, instantHints)

	// Assert
	s.Require().Len(sortedRange, numSeries)
	s.Require().True(isSorted(sortedRange))
	// the series are appended in descending label order, so the unsorted path must not look sorted
	s.Require().False(isSorted(unsortedRange))
	s.Require().ElementsMatch(sortedRange, unsortedRange)
	s.Require().Len(sortedInstant, numSeries)
	s.Require().True(isSorted(sortedInstant))
	s.Require().False(isSorted(unsortedInstant))
	s.Require().ElementsMatch(sortedInstant, unsortedInstant)
}

func (s *QuerierSuite) TestLabelNamesWithLimit() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric0", "job0", "test0"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "metric1", "job1", "test1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	q := querier.NewQuerier(s.head, querier.NewNoOpShardedDeduplicator, 0, 2, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, err := labels.NewMatcher(labels.MatchEqual, "__name__", "metric0")
	s.Require().NoError(err)
	hints := &prom_storage.LabelHints{Limit: 1}

	// Act
	names, anns, err := q.LabelNames(s.context, hints, matcher)
	s.Require().NoError(err)

	// Assert
	s.Equal([]string{"__name__"}, names)
	s.Len(anns.AsErrors(), 1)
}

func (s *QuerierSuite) TestLabelNamesNoMatches() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric0", "job0", "test0"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "metric1", "job1", "test1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	q := querier.NewQuerier(s.head, querier.NewNoOpShardedDeduplicator, 0, 2, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, err := labels.NewMatcher(labels.MatchEqual, "__name__", "metric3")
	s.Require().NoError(err)
	hints := &prom_storage.LabelHints{Limit: 1}

	// Act
	names, anns, err := q.LabelNames(s.context, hints, matcher)
	s.Require().NoError(err)

	// Assert
	s.Equal([]string{}, names)
	s.Len(anns.AsErrors(), 1)
}

func (s *QuerierSuite) TestLabelValues() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric0", "job0", "test0"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "metric1", "job1", "test1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	q := querier.NewQuerier(s.head, querier.NewNoOpShardedDeduplicator, 0, 2, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, err := labels.NewMatcher(labels.MatchRegexp, "__name__", "metric.*")
	s.Require().NoError(err)
	hints := &prom_storage.LabelHints{Limit: 10}

	// Act
	names, anns, err := q.LabelValues(s.context, "__name__", hints, matcher)
	s.Require().NoError(err)

	// Assert
	s.Equal([]string{"metric0", "metric1"}, names)
	s.Len(anns.AsErrors(), 1)
}

func (s *QuerierSuite) TestLabelValuesNoMatches() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric0", "job0", "test0"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "metric1", "job1", "test1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	q := querier.NewQuerier(s.head, querier.NewNoOpShardedDeduplicator, 0, 2, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, err := labels.NewMatcher(labels.MatchEqual, "__name__", "metric2")
	s.Require().NoError(err)
	hints := &prom_storage.LabelHints{Limit: 10}

	// Act
	names, anns, err := q.LabelValues(s.context, "__name__", hints, matcher)
	s.Require().NoError(err)

	// Assert
	s.Equal([]string{}, names)
	s.Len(anns.AsErrors(), 1)
}

func (s *QuerierSuite) TestLabelValuesNoMatchesOnName() {
	// Arrange
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "metric0", "job0", "test0"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "metric1", "job1", "test1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	q := querier.NewQuerier(s.head, querier.NewNoOpShardedDeduplicator, 0, 2, s.scrapeInterval, 0, nil)
	defer func() { _ = q.Close() }()
	matcher, err := labels.NewMatcher(labels.MatchRegexp, "__name__", "metric.*")
	s.Require().NoError(err)
	hints := &prom_storage.LabelHints{Limit: 10}

	// Act
	names, anns, err := q.LabelValues(s.context, "instance", hints, matcher)
	s.Require().NoError(err)

	// Assert
	s.Equal([]string{}, names)
	s.Len(anns.AsErrors(), 1)
}

func (s *QuerierSuite) TestWouldDownsampleFalseWhenRangeLessThanRetention() {
	// Arrange: range (maxt-mint) less than retention, so no downsampling should apply
	q := querier.NewQuerier(
		s.head,
		querier.NewNoOpShardedDeduplicator,
		0,    // mint
		5000, // maxt (range = 5000, less than 10000 retention)
		1,    // scrapeInterval
		0,    // headMinTSMS
		nil,
	)
	q.SetDownsampling(10000, 60000)
	defer func() { _ = q.Close() }()

	// Act
	wouldDownsample := q.WouldDownsample()

	// Assert
	s.False(wouldDownsample)
}

func (s *QuerierSuite) TestWouldDownsampleTrueWhenRangeGreaterThanRetention() {
	// Arrange: range (maxt-mint) greater than retention, so downsampling should apply
	q := querier.NewQuerier(
		s.head,
		querier.NewNoOpShardedDeduplicator,
		0,     // mint
		15000, // maxt (range = 15000, greater than 10000 retention)
		1,     // scrapeInterval
		0,     // headMinTSMS
		nil,
	)
	q.SetDownsampling(10000, 60000)
	defer func() { _ = q.Close() }()

	// Act
	wouldDownsample := q.WouldDownsample()

	// Assert
	s.True(wouldDownsample)
}

func (s *QuerierSuite) TestWouldDownsampleFalseWhenDownsamplingDisabled() {
	// Arrange: downsampling disabled (NoDownsampling)
	q := querier.NewQuerier(
		s.head,
		querier.NewNoOpShardedDeduplicator,
		0,     // mint
		15000, // maxt (range = 15000, greater than 10000 retention)
		1,     // scrapeInterval
		0,     // headMinTSMS
		nil,
	)
	q.SetDownsampling(10000, cppbridge.NoDownsampling)
	defer func() { _ = q.Close() }()

	// Act
	wouldDownsample := q.WouldDownsample()

	// Assert
	s.False(wouldDownsample)
}

func (s *QuerierSuite) TestSelectRangeBypassesDownsamplingForRateFunction() {
	// Arrange: setup with downsampling enabled, query range > retention
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "http_requests_total", "job", "api"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 100},
				{Timestamp: 1000, Value: 200},
				{Timestamp: 2000, Value: 300},
				{Timestamp: 10000, Value: 400}, // Gap: 8s
				{Timestamp: 11000, Value: 500},
				{Timestamp: 12000, Value: 600},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	// Retention: 5s, Downsampling: 2s, Query range: 12s (> retention)
	downsamplingMS := int64(2000)
	q := querier.NewQuerier(
		s.head,
		querier.NewNoOpShardedDeduplicator,
		0,     // mint
		12000, // maxt (range = 12s > 5s retention)
		1000,  // scrapeInterval (1s)
		0,     // headMinTSMS
		nil,
	)
	q.SetDownsampling(5000, downsamplingMS)
	defer func() { _ = q.Close() }()

	matcher := labels.MustNewMatcher(labels.MatchEqual, "__name__", "http_requests_total")

	// Act: Select with rate() function (in allow-list)
	hints := &prom_storage.SelectHints{
		Func:  "rate",
		Range: 1000,
		Start: 0,
		End:   12000,
	}
	ss := q.Select(s.context, false, hints, matcher)

	// Assert: Should get series with raw data (not downsampled)
	result := storagetest.TimeSeriesFromSeriesSet(ss, true)
	s.Len(result, 1)
	s.Equal(timeSeries[0].Labels, result[0].Labels)
	// Should have all 6 raw samples (downsampling was bypassed for rate())
	s.Len(result[0].Samples, len(timeSeries[0].Samples))
}

func (s *QuerierSuite) TestSelectRangeDoesNotBypassDownsamplingForNonRateFunction() {
	// Arrange: setup with downsampling enabled, query range > retention
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "http_requests_total", "job", "api"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 100},
				{Timestamp: 1000, Value: 200},
				{Timestamp: 2000, Value: 300},
				{Timestamp: 10000, Value: 400},
				{Timestamp: 11000, Value: 500},
				{Timestamp: 12000, Value: 600},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	// Retention: 5s, Downsampling: 2s, Query range: 12s (> retention)
	downsamplingMS := int64(2000)
	q := querier.NewQuerier(
		s.head,
		querier.NewNoOpShardedDeduplicator,
		0,     // mint
		12000, // maxt
		1000,  // scrapeInterval
		0,     // headMinTSMS
		nil,
	)
	q.SetDownsampling(5000, downsamplingMS)
	defer func() { _ = q.Close() }()

	matcher := labels.MustNewMatcher(labels.MatchEqual, "__name__", "http_requests_total")

	// Act: Select with sum() function (NOT in allow-list)
	hints := &prom_storage.SelectHints{
		Func:  "sum",
		Range: 1000,
		Start: 0,
		End:   12000,
	}
	ss := q.Select(s.context, false, hints, matcher)

	// Assert: Downsampling was NOT bypassed for sum()
	result := storagetest.TimeSeriesFromSeriesSet(ss, true)
	s.Len(result, 1)
	s.Equal(timeSeries[0].Labels, result[0].Labels)
	// For cross-series/aggregation functions, downsampling applies normally
	// The result should be processed but not error out
	s.NoError(ss.Err())
}

func (s *QuerierSuite) TestSelectRangeNoBypassWhenDownsamplingDisabled() {
	// Arrange: downsampling disabled
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "http_requests_total", "job", "api"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 100},
				{Timestamp: 1000, Value: 200},
				{Timestamp: 2000, Value: 300},
				{Timestamp: 10000, Value: 400},
				{Timestamp: 11000, Value: 500},
				{Timestamp: 12000, Value: 600},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	// Downsampling: NoDownsampling (disabled)
	q := querier.NewQuerier(
		s.head,
		querier.NewNoOpShardedDeduplicator,
		0,     // mint
		12000, // maxt
		1000,  // scrapeInterval
		0,     // headMinTSMS
		nil,
	)
	q.SetDownsampling(5000, cppbridge.NoDownsampling)
	defer func() { _ = q.Close() }()

	matcher := labels.MustNewMatcher(labels.MatchEqual, "__name__", "http_requests_total")

	// Act: Select with rate() function (would trigger bypass if enabled)
	hints := &prom_storage.SelectHints{
		Func:  "rate",
		Range: 1000,
		Start: 0,
		End:   12000,
	}
	ss := q.Select(s.context, false, hints, matcher)

	// Assert: Should get raw data (no downsampling to bypass)
	result := storagetest.TimeSeriesFromSeriesSet(ss, true)
	s.Len(result, 1)
	s.Equal(timeSeries[0].Labels, result[0].Labels)
	s.Len(result[0].Samples, len(timeSeries[0].Samples))
}

func (s *QuerierSuite) TestSelectRangeBypassDownsamplingForIncreaseFunction() {
	// Arrange: test with increase() function (also in allow-list)
	timeSeries := []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "errors_total", "service", "auth"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 10},
				{Timestamp: 1000, Value: 20},
				{Timestamp: 8000, Value: 30}, // Gap: 7s
				{Timestamp: 9000, Value: 40},
			},
		},
	}
	s.appendTimeSeries(timeSeries)

	downsamplingMS := int64(3000)
	q := querier.NewQuerier(
		s.head,
		querier.NewNoOpShardedDeduplicator,
		0,     // mint
		10000, // maxt (range = 10s > 5s retention)
		1000,  // scrapeInterval
		0,     // headMinTSMS
		nil,
	)
	q.SetDownsampling(5000, downsamplingMS)
	defer func() { _ = q.Close() }()

	matcher := labels.MustNewMatcher(labels.MatchEqual, "__name__", "errors_total")

	// Act: Select with increase() function
	hints := &prom_storage.SelectHints{
		Func:  "increase",
		Range: 1000,
		Start: 0,
		End:   10000,
	}
	ss := q.Select(s.context, false, hints, matcher)

	// Assert: Should bypass downsampling and get raw data
	result := storagetest.TimeSeriesFromSeriesSet(ss, true)
	s.Len(result, 1)
	s.Equal(timeSeries[0].Labels, result[0].Labels)
	// Should have all 4 raw samples (downsampling was bypassed for increase())
	s.Len(result[0].Samples, len(timeSeries[0].Samples))
}
