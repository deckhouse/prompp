package storage

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
)

// AdapterResourcesSuite exercises actual head attribution, persisted age and cache refill.
type AdapterResourcesSuite struct {
	AdapterAppendSuite
}

func TestAdapterResourcesSuite(t *testing.T) {
	suite.Run(t, new(AdapterResourcesSuite))
}

func (s *AdapterResourcesSuite) TestCacheRefillIsDistinctFromUniqueSeriesGrowth() {
	// Arrange
	relabeler, err := cppbridge.NewStatelessRelabeler(nil)
	s.Require().NoError(err)
	s.state = cppbridge.NewStateV2()
	s.state.SetStatelessRelabeler(relabeler)
	s.state.SetDefTimestamp(1000)
	s.state.SetRelabelerOptions(&cppbridge.RelabelerOptions{HonorTimestamps: true})
	_, err = s.adapter.AppendTimeSeries(s.ctx, s.batch(3), s.state, false)
	s.Require().NoError(err)
	before, err := s.adapter.resourceSnapshot(s.ctx)
	s.Require().NoError(err)
	state := cppbridge.NewStateV2()
	state.SetStatelessRelabeler(relabeler)
	state.SetDefTimestamp(1000)
	state.SetRelabelerOptions(&cppbridge.RelabelerOptions{HonorTimestamps: true})
	s.clock.Advance(10 * time.Second)

	// Act
	_, err = s.adapter.AppendTimeSeries(s.ctx, s.batch(3), state, false)
	s.Require().NoError(err)
	current, err := s.adapter.resourceSnapshot(s.ctx)

	// Assert
	s.Require().NoError(err)
	s.Equal(uint64(1), before.Series)
	s.Equal(uint64(1), current.Series)
	s.Equal(uint64(1), before.Append.Load().CacheMissSeries)
	s.Equal(uint64(2), current.Append.Load().CacheMissSeries)
	s.Equal(s.proxy.Get().ID(), current.ID)
	s.Equal(time.UnixMilli(0), current.CreatedAt)
}

func (s *AdapterResourcesSuite) TestCancelledProbeReturnsUnavailableTelemetry() {
	// Arrange
	ctx, cancel := context.WithCancel(s.ctx)
	cancel()

	// Act
	snapshot := s.adapter.resourceObservations.Snapshot(ctx)

	// Assert
	s.ErrorIs(snapshot.Err(), context.Canceled)
}

func (s *AdapterResourcesSuite) TestPublicationBeforeAppendDoesNotQualifyOldEpoch() {
	// Arrange
	_, err := s.adapter.AppendTimeSeries(s.ctx, s.batch(1), s.state, false)
	s.Require().NoError(err)
	old := s.proxy.Get()
	next, err := s.builder.Build(0, 3)
	s.Require().NoError(err)
	s.Require().NoError(s.proxy.AddWithReplace(old, 0))
	s.Require().NoError(s.proxy.Replace(s.ctx, next))

	// Act
	snapshot, err := s.adapter.resourceSnapshot(s.ctx)

	// Assert
	s.Require().NoError(err)
	s.Equal(next.ID(), snapshot.ID)
	s.Equal(uint16(3), snapshot.Shards)
	s.Equal(uint64(0), snapshot.Generation)
	s.Equal(old.ID(), snapshot.Append.Load().HeadID)
	s.Equal(1, snapshot.RetainedHeads)
	s.NotEqual(snapshot.ID, snapshot.Append.Load().HeadID)
	s.Equal(uint64(0), snapshot.Series)
}

func (s *AdapterResourcesSuite) TestSnapshotAgeUsesCatalogTimeBeforeFirstAdmission() {
	// Arrange
	s.clock.Advance(17 * time.Second)

	// Act
	snapshot := s.adapter.resourceObservations.Snapshot(s.ctx)

	// Assert
	s.Equal(17*time.Second, snapshot.Age())
	s.Equal(s.proxy.Get().ID(), snapshot.Head().ID)
	s.Equal(time.UnixMilli(0), snapshot.Head().CreatedAt)
	s.Equal(int64(17*time.Second), snapshot.ObservedAt())
	head := snapshot.Head()
	s.Equal(uint64(0), head.Append.Load().HeadEpoch)
}
