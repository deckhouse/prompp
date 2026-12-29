package storage

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	pp_model "github.com/prometheus/prometheus/pp/go/model"
	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/storage"
)

const (
	maxSegmentSize            uint32 = 100e3
	unloadDataStorageInterval        = 5 * time.Minute
)

type testTimeSeriesBatch struct {
	timeSeries []pp_model.TimeSeries
}

func (b *testTimeSeriesBatch) TimeSeries() []pp_model.TimeSeries {
	return b.timeSeries
}

func (b *testTimeSeriesBatch) Destroy() {
	b.timeSeries = nil
}

type BatchStorageSuite struct {
	suite.Suite
	registry *prometheus.Registry
	ctx      context.Context
	dataDir  string
	catalog  *catalog.Catalog
	builder  *pp_storage.Builder
	clock    clockwork.Clock
	state    *cppbridge.StateV2
	adapter  *Adapter
	manager  *pp_storage.Manager
}

func TestBatchStorageSuite(t *testing.T) {
	suite.Run(t, new(BatchStorageSuite))
}

func (s *BatchStorageSuite) SetupTest() {
	s.registry = prometheus.NewRegistry()
	s.ctx = context.Background()
	s.clock = clockwork.NewFakeClock()
	s.dataDir = s.createDataDir()
	s.builder = pp_storage.NewBuilder(
		s.catalog,
		s.dataDir,
		maxSegmentSize,
		s.registry,
		unloadDataStorageInterval,
	)
	s.state = cppbridge.NewTransitionStateV2()
	s.createManagerAndAdapter()
}

func (s *BatchStorageSuite) createDataDir() string {
	dir := filepath.Join(s.T().TempDir(), "data")
	s.Require().NoError(os.MkdirAll(dir, 0o755))
	return dir
}

func (s *BatchStorageSuite) createManagerAndAdapter() {
	fileLog, err := catalog.NewFileLogV2(filepath.Join(s.dataDir, "head.log"))
	s.Require().NoError(err)

	headCatalog, err := catalog.New(
		s.clock,
		fileLog,
		catalog.DefaultIDGenerator{},
		1024,
		nil,
	)
	s.Require().NoError(err)

	s.catalog = headCatalog

	var errManager error
	s.manager, errManager = pp_storage.NewManager(
		&pp_storage.Options{
			Seed:                0,
			BlockDuration:       2 * time.Hour,
			CommitInterval:      5 * time.Second,
			MaxRetentionPeriod:  24 * time.Hour,
			HeadRetentionPeriod: 4 * time.Hour,
			KeeperCapacity:      2,
			DataDir:             s.dataDir,
			MaxSegmentSize:      maxSegmentSize,
			NumberOfShards:      2,
		},
		s.clock,
		headCatalog,
		pp_storage.NewTriggerNotifier(),
		pp_storage.NewTriggerNotifier(),
		nil,
		s.registry,
	)
	s.Require().NoError(errManager)

	s.adapter = NewAdapter(
		s.clock,
		s.manager.Proxy(),
		s.manager.Builder(),
		s.manager.MergeOutOfOrderChunks,
		s.registry,
	)
}

func (s *BatchStorageSuite) TestAppendTimeSeries() {
	// Arrange
	batch := &testTimeSeriesBatch{
		timeSeries: []pp_model.TimeSeries{
			{
				LabelSet:  pp_model.NewLabelSetBuilder().Set("__name__", "metric").Set("job", "test").Build(),
				Timestamp: 1000,
				Value:     42.0,
			},
			{
				LabelSet:  pp_model.NewLabelSetBuilder().Set("__name__", "metric").Set("job", "test").Build(),
				Timestamp: 2000,
				Value:     43.0,
			},
		},
	}

	// Act
	stats, err := s.adapter.BatchStorage().(*BatchStorage).AppendTimeSeries(s.ctx, batch, s.state, false)

	// Assert
	s.Require().NoError(err)
	s.Require().NotNil(stats)
	s.Require().Equal(uint32(2), stats.SamplesAdded)
}

func (s *BatchStorageSuite) TestAppendTimeSeriesEmptyBatch() {
	// Arrange
	batch := &testTimeSeriesBatch{
		timeSeries: []pp_model.TimeSeries{},
	}

	// Act
	stats, err := s.adapter.BatchStorage().(*BatchStorage).AppendTimeSeries(s.ctx, batch, s.state, false)

	// Assert
	s.Require().NoError(err)
	s.Require().Equal(uint32(0), stats.SamplesAdded)
}

func (s *BatchStorageSuite) TestCommit_WhenNoSamplesAdded_ReturnsNil() {
	// Arrange

	// Act
	err := s.adapter.BatchStorage().(*BatchStorage).Commit(s.ctx)

	// Assert
	s.Require().NoError(err)
}

func (s *BatchStorageSuite) TestCommit_WithSamplesAdded() {
	// Arrange
	bs := s.adapter.BatchStorage().(*BatchStorage)

	batch := &testTimeSeriesBatch{
		timeSeries: []pp_model.TimeSeries{
			{
				LabelSet:  pp_model.NewLabelSetBuilder().Set("__name__", "test_metric").Set("job", "batch_test").Build(),
				Timestamp: 5000,
				Value:     100.0,
			},
		},
	}

	_, err := bs.AppendTimeSeries(s.ctx, batch, s.state, false)
	s.Require().NoError(err)

	// Act
	err = bs.Commit(s.ctx)

	// Assert
	s.Require().NoError(err)

	shard := s.manager.Proxy().Get().Shards()[0]
	s.Equal(
		[]cppbridge.Labels{{{Name: "__name__", Value: "test_metric"}, {Name: "job", Value: "batch_test"}}},
		shard.LSS().Target().GetLabelSets([]uint32{0}).LabelsSets())

	queryResult := shard.DataStorage().Query(cppbridge.DataStorageQuery{
		StartTimestampMs: 0,
		EndTimestampMs:   5000,
		LabelSetIDs:      []uint32{0},
	}, cppbridge.NoDownsampling, &storage.SelectHints{})
	defer queryResult.SerializedData.Close()

	s.Require().Equal(cppbridge.DataStorageQueryStatusSuccess, queryResult.Status)
	s.Equal(storagetest.SamplesMap{
		0: []cppbridge.Sample{
			{Timestamp: 5000, Value: 100.0},
		},
	}, storagetest.GetSamplesFromSerializedData(queryResult.SerializedData))
}

// TestEphemeralHead_IsSterileBetweenEvaluations validates the hypothesis that
// each call to adapter.BatchStorage() produces a fresh, empty ephemeral head.
//
// Background: rule evaluation creates a BatchStorage per Group.Eval() iteration
// and uses it as a primary in the FanoutQueryable used by the rule QueryFunc.
// If the ephemeral head leaked data between evaluations, a recording rule (or
// the ALERTS series written by alerting rules) from a previous iteration could
// influence subsequent rules' query results — which would be a serious data
// flow bug between rules in the same group.
//
// This test writes a series into one BatchStorage and confirms that a freshly
// obtained BatchStorage from the same adapter does NOT see that series.
func (s *BatchStorageSuite) TestEphemeralHead_IsSterileBetweenEvaluations() {
	// Arrange: write a series into the first ephemeral head.
	bs1 := s.adapter.BatchStorage().(*BatchStorage)
	batch := &testTimeSeriesBatch{
		timeSeries: []pp_model.TimeSeries{
			{
				LabelSet:  pp_model.NewLabelSetBuilder().Set("__name__", "leak_check").Set("job", "ephemeral").Build(),
				Timestamp: 1_000,
				Value:     1.0,
			},
		},
	}
	_, err := bs1.AppendTimeSeries(s.ctx, batch, s.state, false)
	s.Require().NoError(err)

	// Sanity: bs1's own querier MUST see the series we just wrote.
	q1, err := bs1.Querier(0, 10_000)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(q1.Close()) }()

	matcher := labels.MustNewMatcher(labels.MatchEqual, "__name__", "leak_check")
	got1 := collectLabelSets(q1.Select(s.ctx, false, nil, matcher))
	s.Require().Len(got1, 1, "bs1 must see its own series")

	// Act: obtain a brand-new BatchStorage from the SAME adapter.
	bs2 := s.adapter.BatchStorage().(*BatchStorage)

	// Assert 1: bs2's transactionHead MUST be a different instance.
	s.Require().NotSame(bs1.transactionHead, bs2.transactionHead,
		"each BatchStorage() call must build a brand-new TransactionHead")

	// Assert 2: bs2 MUST NOT see the series written into bs1.
	q2, err := bs2.Querier(0, 10_000)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(q2.Close()) }()

	got2 := collectLabelSets(q2.Select(s.ctx, false, nil, matcher))
	s.Require().Empty(got2,
		"bs2 must be sterile and not leak series from bs1 — got %v", got2)

	// Assert 3: nothing reached the main (active) head either, since bs1.Commit() was not called.
	mainQ, err := s.adapter.Querier(0, 10_000)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(mainQ.Close()) }()

	gotMain := collectLabelSets(mainQ.Select(s.ctx, false, nil, matcher))
	s.Require().Empty(gotMain,
		"main head must NOT see uncommitted ephemeral data — got %v", gotMain)
}

// collectLabelSets exhausts a SeriesSet and returns its series labels.
func collectLabelSets(ss storage.SeriesSet) []labels.Labels {
	var out []labels.Labels
	for ss.Next() {
		out = append(out, ss.At().Labels())
	}
	return out
}

func (s *BatchStorageSuite) TestStats_AppendTimeSeriesNotAccounted() {
	// Arrange
	bs := s.adapter.BatchStorage().(*BatchStorage)
	before := s.appendStageExecutions()

	// Act
	_, err := bs.AppendTimeSeries(s.ctx, s.statsBatch(), s.state, false)

	// Assert
	s.Require().NoError(err)
	s.Equal(before, s.appendStageExecutions())
}

func (s *BatchStorageSuite) TestStats_CommitAccountedAsAppend() {
	// Arrange
	bs := s.adapter.BatchStorage().(*BatchStorage)
	_, err := bs.AppendTimeSeries(s.ctx, s.statsBatch(), s.state, false)
	s.Require().NoError(err)
	before := s.appendStageExecutions()

	// Act
	err = bs.Commit(s.ctx)

	// Assert
	s.Require().NoError(err)
	after := s.appendStageExecutions()
	s.InDelta(before["semaphore_wait"]+1, after["semaphore_wait"], 0)
	s.InDelta(before["append_data_wal"]+1, after["append_data_wal"], 0)
}

func (s *BatchStorageSuite) TestStats_CommitCountsRetainedSamples() {
	// Arrange
	s.adapter.enableObservations(s.registry)
	bs := s.adapter.BatchStorage().(*BatchStorage)
	labelSet := pp_model.NewLabelSetBuilder().Set(labels.MetricName, "batch_retained").Build()
	stale := math.Float64frombits(value.StaleNaN)
	const inOrder = 500 // Covers more than one finalized chunk.
	series := make([]pp_model.TimeSeries, 0, inOrder+5)
	for i := uint64(1); i <= inOrder; i++ {
		series = append(series, pp_model.TimeSeries{LabelSet: labelSet, Timestamp: i * 2, Value: 1})
	}

	// Include a new older timestamp, an older duplicate, a latest duplicate, and repeated stale markers.
	series = append(series,
		pp_model.TimeSeries{LabelSet: labelSet, Timestamp: 1, Value: 2},
		pp_model.TimeSeries{LabelSet: labelSet, Timestamp: 20, Value: 3},
		pp_model.TimeSeries{LabelSet: labelSet, Timestamp: inOrder * 2, Value: 4},
		pp_model.TimeSeries{LabelSet: labelSet, Timestamp: inOrder*2 + 1, Value: stale},
		pp_model.TimeSeries{LabelSet: labelSet, Timestamp: inOrder*2 + 2, Value: stale},
	)
	_, err := bs.AppendTimeSeries(s.ctx, &testTimeSeriesBatch{timeSeries: series}, s.state, false)
	s.Require().NoError(err)

	// Act
	err = bs.Commit(s.ctx)

	// Assert
	s.Require().NoError(err)
	snapshot := s.adapter.appendObservations.Snapshot()
	load := snapshot.Load()
	s.Equal(uint64(1), load.Offered.Calls)
	s.Equal(uint64(inOrder+2), load.Offered.Samples)
}

// statsBatch returns a batch of one sample.
func (*BatchStorageSuite) statsBatch() *testTimeSeriesBatch {
	return &testTimeSeriesBatch{
		timeSeries: []pp_model.TimeSeries{
			{
				LabelSet:  pp_model.NewLabelSetBuilder().Set("__name__", "stats_metric").Set("job", "stats").Build(),
				Timestamp: 1000,
				Value:     1.0,
			},
		},
	}
}

// appendStageExecutions returns the number of executions by stage of the appends into the active head.
func (s *BatchStorageSuite) appendStageExecutions() map[string]float64 {
	registry := prometheus.NewRegistry()
	s.Require().NoError(registry.Register(s.adapter.appendRecorders.Stages))
	families, err := registry.Gather()
	s.Require().NoError(err)

	result := map[string]float64{}
	for _, family := range families {
		if family.GetName() != "prompp_head_append_stage_executions_total" {
			continue
		}

		for _, metric := range family.GetMetric() {
			result[metric.GetLabel()[0].GetValue()] = metric.GetCounter().GetValue()
		}
	}

	return result
}
