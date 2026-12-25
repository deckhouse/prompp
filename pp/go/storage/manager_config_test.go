package storage

import (
	"path/filepath"
	"testing"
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
	active, err := builder.Build(0, rotationTestTarget)
	s.Require().NoError(err)
	proxy := NewProxy(
		container.NewWeighted(active, container.DefaultBackPressure),
		keeper.NewKeeper[Head](2, &mock.RemovedHeadNotifierMock{NotifyFunc: func() {}}),
		services.CFSViaRange[*shard.Shard, *Head],
	)
	s.T().Cleanup(func() { s.NoError(proxy.Close()) })
	cfg := NewConfig(active.NumberOfShards())
	s.manager = &Manager{
		cfg: cfg, proxy: proxy, rotationRequests: services.NewRotationRequests[*keeper.SlotReservation](cfg, nil),
		rotationEpoch: func() uint64 { return 0 },
	}
}

func (s *ManagerConfigSuite) TestApplyConfigPinAndUnpin() {
	// Arrange
	cases := []struct {
		name      string
		raw       string
		effective uint16
		pinned    uint16
	}{
		{name: "pin existing count", raw: "number_of_shards: 3\n", effective: 3, pinned: 3},
		{name: "unpin omitted with receiver", raw: "remote_write_receivers:\n- name: receiver\n", effective: 3},
		{name: "repin", raw: "number_of_shards: 3\n", effective: 3, pinned: 3},
		{name: "unpin zero", raw: "number_of_shards: 0\n", effective: 3},
		{name: "pin odd count", raw: "number_of_shards: 5\n", effective: 5, pinned: 5},
		{name: "unpin omitted", raw: "{}\n", effective: 3},
	}

	for _, tc := range cases {
		cfg, err := config.Load(tc.raw, false, log.NewNopLogger())
		s.Require().NoError(err, tc.name)
		copied, err := cfg.GetReceiverConfig()
		s.Require().NoError(err, tc.name)
		cfg.ReceiverConfig = *copied

		// Act
		s.Require().NoError(s.manager.ApplyConfig(cfg), tc.name)

		// Assert
		s.Equal(ShardingState{
			PinnedShards: tc.pinned, DesiredShards: tc.effective,
		}, s.manager.ShardingState(), tc.name)
	}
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
	s.Equal(ShardingState{DesiredShards: rotationTestTarget, RotationEpoch: 7}, state)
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
