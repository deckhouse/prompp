package storage

import (
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kit/log"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/services/mock"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/mediator"
)

// ManagerConfigSuite checks manual pin metadata at the YAML-to-manager boundary.
type ManagerConfigSuite struct {
	suite.Suite
	manager *Manager
}

func TestManagerConfigSuite(t *testing.T) {
	suite.Run(t, new(ManagerConfigSuite))
}

func (s *ManagerConfigSuite) SetupTest() {
	dir := s.T().TempDir()
	clock := clockwork.NewFakeClockAt(time.Unix(0, 0))
	fileLog, err := catalog.NewFileLogV2(filepath.Join(dir, "catalog.log"))
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(fileLog.Close()) })
	registry := prometheus.NewRegistry()
	ctlg, err := catalog.New(
		clock, fileLog, catalog.DefaultIDGenerator{}, catalog.DefaultMaxLogFileSize, registry,
	)
	s.Require().NoError(err)
	builder := NewBuilder(ctlg, dir, 1024, registry, 0)
	active, err := builder.Build(0, 2)
	s.Require().NoError(err)
	proxy := NewProxy(
		container.NewWeighted(active, container.DefaultBackPressure),
		keeper.NewKeeper[Head](2, &mock.RemovedHeadNotifierMock{NotifyFunc: func() {}}),
		services.CFSViaRange[*shard.Shard, *Head],
	)
	s.T().Cleanup(func() { s.NoError(proxy.Close()) })
	s.manager = &Manager{cfg: NewConfig(2), proxy: proxy, rotationEpoch: func() uint64 { return 0 }}
}

func (s *ManagerConfigSuite) TestApplyConfigPinAndUnpin() {
	synctest.Test(s.T(), func(t *testing.T) {
		check := require.New(t)
		m := s.manager
		clock := clockwork.NewFakeClockAt(time.Unix(0, 0))
		m.rotatorMediator = mediator.NewMediator(
			mediator.NewConstantIntervalTimer(clock, time.Hour, time.Hour),
		)
		defer m.rotatorMediator.Close()
		events := make(chan struct{}, 1)
		go func() {
			for range m.rotatorMediator.C() {
				events <- struct{}{}
			}
		}()

		for _, tc := range []struct {
			name      string
			raw       string
			effective uint16
			pinned    uint16
			rotate    bool
		}{
			{name: "pin existing count", raw: "number_of_shards: 2\n", effective: 2, pinned: 2},
			{name: "unpin omitted with receiver", raw: "remote_write_receivers:\n- name: receiver\n", effective: 2},
			{name: "repin", raw: "number_of_shards: 2\n", effective: 2, pinned: 2},
			{name: "unpin zero", raw: "number_of_shards: 0\n", effective: 2},
			{name: "pin odd count", raw: "number_of_shards: 5\n", effective: 5, pinned: 5, rotate: true},
			{name: "unpin omitted", raw: "{}\n", effective: DefaultNumberOfShards, rotate: true},
			{name: "unchanged default", raw: "{}\n", effective: DefaultNumberOfShards},
		} {
			cfg, err := config.Load(tc.raw, false, log.NewNopLogger())
			check.NoError(err, tc.name)
			copied, err := cfg.GetReceiverConfig()
			check.NoError(err, tc.name)
			cfg.ReceiverConfig = *copied
			synctest.Wait()

			check.NoError(m.ApplyConfig(cfg), tc.name)
			synctest.Wait()

			check.Equal(tc.effective, m.cfg.NumberOfShards(), tc.name)
			check.Equal(tc.pinned, m.cfg.PinnedNumberOfShards(), tc.name)
			check.Equal(ShardingState{
				PinnedShards: tc.pinned, DesiredShards: tc.effective,
			}, m.ShardingState(), tc.name)
			select {
			case <-events:
				check.True(tc.rotate, tc.name)
			default:
				check.False(tc.rotate, tc.name)
			}
		}
	})
}

func (s *ManagerConfigSuite) TestStartupSeedIsNotPinned() {
	cfg := NewConfig(5)

	s.Equal(uint16(5), cfg.NumberOfShards())
	s.Zero(cfg.PinnedNumberOfShards())
}

func (s *ManagerConfigSuite) TestShardingStateRotationEpoch() {
	// Arrange
	s.manager.rotationEpoch = func() uint64 { return 7 }

	// Act
	state := s.manager.ShardingState()

	// Assert
	s.Equal(ShardingState{DesiredShards: 2, RotationEpoch: 7}, state)
}

func TestManagerShardingStateCoherentConfig(t *testing.T) {
	// Arrange
	cfg := NewConfig(2)
	manager := &Manager{cfg: cfg, rotationEpoch: func() uint64 { return 0 }}
	done := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("config writer did not stop during cleanup")
		}
	})

	// Act
	go func() {
		defer close(done)
		for range 10000 {
			cfg.SetNumberOfShards(5, true)
			cfg.SetNumberOfShards(2, false)
		}
	}()

	// Assert
	for range 10000 {
		state := manager.ShardingState()
		require.True(t,
			state == (ShardingState{DesiredShards: 2}) ||
				state == (ShardingState{PinnedShards: 5, DesiredShards: 5}),
			"incoherent sharding state: %+v", state,
		)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for config writer")
	}
}
