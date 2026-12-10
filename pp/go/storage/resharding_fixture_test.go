package storage_test

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/appender"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/services/mock"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	promstorage "github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// reshardingSample preserves NaN payloads when comparing query results.
type reshardingSample struct {
	timestamp int64
	valueBits uint64
}

// ReshardingSuite exercises file-backed heads through the production rotation path.
type ReshardingSuite struct {
	suite.Suite
	ctx        context.Context
	proxy      *storage.Proxy
	registry   *prometheus.Registry
	baseline   *storage.Head
	trigger    chan struct{}
	rotated    chan struct{}
	nextShards uint16
}

func TestReshardingSuite(t *testing.T) {
	suite.Run(t, new(ReshardingSuite))
}

func (s *ReshardingSuite) SetupTest() {
	ctx, cancel := context.WithTimeout(s.T().Context(), 30*time.Second)
	s.ctx = ctx
	s.T().Cleanup(cancel)

	dataDir, err := storagetest.CreateDataDirectory(s.T().TempDir())
	s.Require().NoError(err)
	log, err := catalog.NewFileLogV2(filepath.Join(dataDir, "catalog.log"))
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(log.Close()) })
	s.registry = prometheus.NewRegistry()
	ctlg, err := catalog.New(
		clockwork.NewFakeClockAt(time.Unix(0, 0)), log, catalog.DefaultIDGenerator{},
		catalog.DefaultMaxLogFileSize, s.registry,
	)
	s.Require().NoError(err)
	builder := storage.NewBuilder(ctlg, dataDir, storagetest.MaxSegmentSize, s.registry, 0)
	active, err := builder.Build(0, 3)
	s.Require().NoError(err)
	_, err = ctlg.SetStatus(active.ID(), catalog.StatusActive)
	s.Require().NoError(err)
	s.baseline, err = builder.Build(0, 3)
	s.Require().NoError(err)
	baseline := s.baseline
	s.T().Cleanup(func() { s.NoError(baseline.Close()) })
	s.proxy = storage.NewProxy(
		container.NewWeighted(active, container.DefaultBackPressure),
		keeper.NewKeeper[storage.Head](16, &mock.RemovedHeadNotifierMock{NotifyFunc: func() {}}),
		services.CFSViaRange[*shard.Shard, *storage.Head],
	)
	proxy := s.proxy
	s.T().Cleanup(func() { s.NoError(proxy.Close()) })

	trigger := make(chan struct{})
	rotated := make(chan struct{}, 1)
	s.trigger = trigger
	s.rotated = rotated
	rotator := services.NewRotator(
		s.proxy, builder.PrepareRotation,
		&mock.MediatorMock{CFunc: func() <-chan struct{} { return trigger }},
		&mock.RotatorConfigMock{NumberOfShardsFunc: func() uint16 { return s.nextShards }},
		&mock.HeadInformerMock{
			CreatedAtFunc: func(string) time.Duration { return 0 },
			SetActiveStatusFunc: func(id string) error {
				_, setErr := ctlg.SetStatus(id, catalog.StatusActive)

				return setErr
			},
			SetRotatedStatusFunc: func(id string, interval cppbridge.TimeInterval) error {
				_, setErr := ctlg.SetStatusWithTimeBounds(
					id, catalog.StatusRotated, interval.MinT, interval.MaxT,
				)

				return setErr
			},
		},
		head.CopyAddedSeries[*shard.Shard, *shard.PerGoroutineShard](shard.CopyLSSWithShrink),
		func() { rotated <- struct{}{} }, s.registry, nil,
	)
	done := make(chan error, 1)
	go func() { done <- rotator.Execute(ctx) }()
	s.T().Cleanup(func() {
		close(trigger)

		select {
		case err := <-done:
			s.NoError(err)
		case <-ctx.Done():
			s.Error(ctx.Err())
		}
	})
}

func (s *ReshardingSuite) appendData(h *storage.Head, state *cppbridge.StateV2, data []model.TimeSeries) {
	_, err := appender.New(h, services.CFViaRangeByMask, appender.Stats{}).Append(
		s.ctx, storagetest.NewIncomingData(s.Require().NoError, data), state, true,
	)
	s.Require().NoError(err)
}

func (s *ReshardingSuite) newState() *cppbridge.StateV2 {
	relabeler, err := cppbridge.NewStatelessRelabeler(nil)
	s.Require().NoError(err)
	state := cppbridge.NewStateV2WithoutLock()
	state.SetStatelessRelabeler(relabeler)
	state.SetRelabelerOptions(&cppbridge.RelabelerOptions{
		HonorTimestamps: true, TrackTimestampsStaleness: true,
	})
	state.EnableTrackStaleness()

	return state
}

func (s *ReshardingSuite) query(heads ...*storage.Head) map[string][]reshardingSample {
	qs := make([]promstorage.Querier, 0, len(heads))

	for _, h := range heads {
		qs = append(qs, querier.NewQuerier(
			h, querier.NewNoOpShardedDeduplicator, 1, 10000, 1, 0,
			querier.NewMetrics(prometheus.NewRegistry(), querier.QueryableStorageSource),
		))
	}

	q := querier.NewMultiQuerier(qs, nil)
	defer func() { s.NoError(q.Close()) }()

	result := make(map[string][]reshardingSample)
	set := q.Select(s.ctx, true, &promstorage.SelectHints{Start: 1, End: 10000, Step: 1},
		labels.MustNewMatcher(labels.MatchRegexp, "__name__", "e0_.*"))

	for set.Next() {
		series := set.At()
		key := series.Labels().String()
		it := series.Iterator(nil)

		for it.Next() != chunkenc.ValNone {
			ts, v := it.At()
			result[key] = append(result[key], reshardingSample{timestamp: ts, valueBits: math.Float64bits(v)})
		}

		s.Require().NoError(it.Err())
	}

	s.Require().NoError(set.Err())

	return result
}

func (s *ReshardingSuite) rotate(shards uint16) {
	s.nextShards = shards

	select {
	case s.trigger <- struct{}{}:
	case <-s.ctx.Done():
		s.Require().NoError(s.ctx.Err())
	}

	select {
	case <-s.rotated:
		s.Require().Equal(shards, s.proxy.Get().NumberOfShards())
	case <-s.ctx.Done():
		s.Require().NoError(s.ctx.Err())
	}
}
