package storage

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kit/log"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/pp-pkg/storage/autosharding"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
)

const (
	// autoShardingDecisions identifies the bounded decision counter at the public metrics boundary.
	autoShardingDecisions = "prompp_auto_sharding_decisions_total"
	// autoShardingCandidate identifies the numeric proposal, which does not change actual S.
	autoShardingCandidate = "prompp_auto_sharding_candidate_shards"
	// autoShardingPinned identifies the manually configured shard count, independent of the actual and candidate counts.
	autoShardingPinned = "prompp_auto_sharding_pinned_shards"
	// autoShardingLastCandidate identifies the most recent non-hold target on the metrics endpoint.
	autoShardingLastCandidate = "prompp_auto_sharding_last_candidate_shards"
	// autoShardingLastProposalTime identifies the wall-clock time of the most recent proposal.
	autoShardingLastProposalTime = "prompp_auto_sharding_last_proposal_timestamp_seconds"
	// autoShardingRotationPending is the decision reason exposed when rotation is pending.
	autoShardingRotationPending = "rotation_pending"
	// autoShardingTestDownscaleTicks covers the 25-second window at the fixture's one-second cadence.
	autoShardingTestDownscaleTicks = 25
)

// AdapterAutoShardingSuite exercises the real Adapter sampler inside deterministic scheduling bubbles.
type AdapterAutoShardingSuite struct {
	suite.Suite
}

func TestAdapterAutoShardingSuite(t *testing.T) {
	suite.Run(t, new(AdapterAutoShardingSuite))
}

func (s *AdapterAutoShardingSuite) TestCloseStopsReadsBeforeHeadResourcesAreReleased() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := new(AdapterAppendSuite)
		f.SetT(t)
		var reads atomic.Uint64
		t.Cleanup(func() {
			f.clock.Advance(time.Hour)
			synctest.Wait()
			require.Equal(t, uint64(2), reads.Load(), "Adapter.Close left the sampler running")
		})
		f.setup()
		cfg := autosharding.ParseConfig(nil)
		require.NoError(t, cfg.Err)
		f.adapter.StartAutoSharding(t.Context(), &cfg, func() pp_storage.ShardingState {
			reads.Add(1)

			return pp_storage.ShardingState{DesiredShards: 2}
		}, log.NewNopLogger(), f.registry)

		// Act
		f.clock.Advance(4 * time.Second)
		synctest.Wait()
		require.Zero(t, reads.Load())

		f.clock.Advance(time.Second)
		synctest.Wait()

		// Assert
		require.Equal(t, uint64(2), reads.Load())
		// Fixture cleanup closes Adapter before proxy; the earlier cleanup checks for subsequent reads.
	})
}

func (s *AdapterAutoShardingSuite) TestControlChangesAndPendingPreventProposals() {
	cases := []struct {
		name        string
		state       pp_storage.ShardingState
		duringProbe func(*AdapterAppendSuite)
	}{
		{name: "target_mismatch", state: pp_storage.ShardingState{DesiredShards: 3}},
		{"reload_during_probe", pp_storage.ShardingState{DesiredShards: 2}, func(f *AdapterAppendSuite) {
			f.Require().NoError(f.adapter.ApplyConfig(&config.DefaultConfig))
		}},
		{
			"publication_during_probe",
			pp_storage.ShardingState{DesiredShards: 2, PinnedShards: 2},
			func(f *AdapterAppendSuite) {
				old := f.proxy.Get()
				_, publish := prepareTestRotation(f.T(), f.builder, f.proxy, old.Generation()+1, old.NumberOfShards())
				f.Require().NoError(publish(f.ctx))
			},
		},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			s.inBubble(func(t *testing.T, f *AdapterAppendSuite) {
				// Arrange
				reads := 0
				f.adapter.StartAutoSharding(t.Context(), autoShardingTestConfig(), func() pp_storage.ShardingState {
					reads++
					if tc.duringProbe != nil && reads == 2 {
						tc.duringProbe(f)
					}

					return tc.state
				}, log.NewNopLogger(), f.registry)

				// Act
				f.clock.Advance(time.Second)
				synctest.Wait()

				// Assert
				require.Equal(t, float64(1), autoShardingMetric(t, f, autoShardingDecisions, autoShardingRotationPending))
				require.Zero(t, autoShardingMetric(t, f, autoShardingCandidate, ""))
				require.Equal(t, uint16(2), f.proxy.Get().NumberOfShards())
			})
		})
	}
}

func (s *AdapterAutoShardingSuite) TestPinnedHeadStillGetsDownscaleProposals() {
	s.inBubble(func(t *testing.T, f *AdapterAppendSuite) {
		// Arrange
		actual := f.proxy.Get()
		pin := actual.NumberOfShards()
		_, err := f.adapter.AppendTimeSeries(f.ctx, f.batch(1), f.state, false)
		require.NoError(t, err)
		f.adapter.StartAutoSharding(t.Context(), autoShardingTestConfig(), func() pp_storage.ShardingState {
			return pp_storage.ShardingState{DesiredShards: actual.NumberOfShards(), PinnedShards: pin}
		}, log.NewNopLogger(), f.registry)
		f.clock.Advance(time.Second)
		synctest.Wait()
		count, err := testutil.GatherAndCount(f.registry, autoShardingLastCandidate, autoShardingLastProposalTime)
		require.NoError(t, err)
		require.Zero(t, count)

		// Act
		autoShardingWriteTicks(t, f, autoShardingTestDownscaleTicks-1)
		require.Zero(t, autoShardingMetric(t, f, autoShardingCandidate, ""))
		autoShardingWriteTicks(t, f, 1)
		firstProposalAt := float64(f.clock.Now().Unix())

		// Assert
		require.Equal(t, float64(1), autoShardingMetric(t, f, autoShardingDecisions, "downscale_headroom"))
		require.Equal(t, float64(1), autoShardingMetric(t, f, autoShardingCandidate, ""))
		require.Equal(t, float64(2), autoShardingMetric(t, f, autoShardingPinned, ""))
		require.Equal(t, float64(1), autoShardingMetric(t, f, autoShardingLastCandidate, ""))
		require.Equal(t, firstProposalAt, autoShardingMetric(t, f, autoShardingLastProposalTime, ""))
		require.Same(t, actual, f.proxy.Get())
		require.Equal(t, uint16(2), actual.NumberOfShards())

		// Scrape after a hold instead of on the proposal tick.
		f.clock.Advance(time.Second)
		synctest.Wait()
		require.Zero(t, autoShardingMetric(t, f, autoShardingCandidate, ""))
		require.Equal(t, float64(1), autoShardingMetric(t, f, autoShardingLastCandidate, ""))
		require.Equal(t, firstProposalAt, autoShardingMetric(t, f, autoShardingLastProposalTime, ""))

		// Repeating the same proposal refreshes its timestamp.
		autoShardingWriteTicks(t, f, autoShardingTestDownscaleTicks-1)
		require.Equal(t, float64(2), autoShardingMetric(t, f, autoShardingDecisions, "downscale_headroom"))
		require.Equal(t, float64(f.clock.Now().Unix()), autoShardingMetric(t, f, autoShardingLastProposalTime, ""))

		// Unpinning clears the gauge, not the last proposal or the active head.
		pin = 0
		f.clock.Advance(time.Second)
		synctest.Wait()
		count, err = testutil.GatherAndCount(f.registry, autoShardingPinned)
		require.NoError(t, err)
		require.Equal(t, 1, count)
		require.Zero(t, autoShardingMetric(t, f, autoShardingPinned, ""))
		require.Equal(t, float64(1), autoShardingMetric(t, f, autoShardingLastCandidate, ""))
		require.Same(t, actual, f.proxy.Get())
	})
}

func (s *AdapterAutoShardingSuite) TestHeadProbeFailureRemainsUnknownAndClearsTheProposal() {
	s.inBubble(func(t *testing.T, f *AdapterAppendSuite) {
		// Arrange
		initial := f.adapter.resourceObservations.Snapshot(t.Context())
		process := initial.Process()
		failed := false
		f.adapter.resourceObservations = resource.NewObservations(
			f.clock, f.adapter.appendObservations,
			func(ctx context.Context) (resource.Head, error) {
				if failed {
					return resource.Head{}, errors.New("head unavailable")
				}

				return f.adapter.resourceSnapshot(ctx)
			}, func(context.Context) (resource.Process, error) { return process, nil },
		)
		_, err := f.adapter.AppendTimeSeries(f.ctx, f.batch(1), f.state, false)
		require.NoError(t, err)
		f.adapter.StartAutoSharding(t.Context(), autoShardingTestConfig(), func() pp_storage.ShardingState {
			return pp_storage.ShardingState{DesiredShards: 2}
		}, log.NewNopLogger(), f.registry)
		f.clock.Advance(time.Second)
		synctest.Wait()
		autoShardingWriteTicks(t, f, autoShardingTestDownscaleTicks)
		require.Equal(t, float64(1), autoShardingMetric(t, f, autoShardingCandidate, ""))

		// Act
		failed = true
		f.clock.Advance(time.Second)
		synctest.Wait()

		// Assert
		require.Equal(t, float64(1), autoShardingMetric(t, f, autoShardingDecisions, "telemetry_unavailable"))
		require.Zero(t, autoShardingMetric(t, f, autoShardingDecisions, autoShardingRotationPending))
		require.Zero(t, autoShardingMetric(t, f, autoShardingCandidate, ""))
		families, err := f.registry.Gather()
		require.NoError(t, err)
		for _, family := range families {
			require.NotEqual(t, "prompp_auto_sharding_actual_shards", family.GetName())
		}
	})
}

func (s *AdapterAutoShardingSuite) TestReloadAndCompletedRotationResetConfirmation() {
	cases := []struct {
		name   string
		change func(*AdapterAppendSuite)
		reason string
	}{
		{"reload", func(f *AdapterAppendSuite) {
			f.Require().NoError(f.adapter.ApplyConfig(&config.DefaultConfig))
		}, "profile_changed"},
		{"completed_rotation", func(f *AdapterAppendSuite) {
			old := f.proxy.Get()
			_, publish := prepareTestRotation(f.T(), f.builder, f.proxy, old.Generation()+1, old.NumberOfShards())
			f.Require().NoError(publish(f.ctx))
		}, "head_changed"},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			s.inBubble(func(t *testing.T, f *AdapterAppendSuite) {
				// Arrange
				state := pp_storage.ShardingState{DesiredShards: 2}
				cfg := autoShardingTestConfig()
				cfg.Policy.DownWindows = 2
				_, err := f.adapter.AppendTimeSeries(f.ctx, f.batch(1), f.state, false)
				require.NoError(t, err)
				f.adapter.StartAutoSharding(t.Context(), cfg, func() pp_storage.ShardingState {
					return state
				}, log.NewNopLogger(), f.registry)
				f.clock.Advance(time.Second)
				synctest.Wait()
				autoShardingWriteTicks(t, f, autoShardingTestDownscaleTicks)
				require.Equal(t, float64(1), autoShardingMetric(t, f, autoShardingDecisions, "confirming_down"))

				// Act
				tc.change(f)
				_, err = f.adapter.AppendTimeSeries(f.ctx, f.batch(1), f.state, false)
				require.NoError(t, err)
				f.clock.Advance(time.Second)
				synctest.Wait()

				// Assert
				require.Equal(t, float64(1), autoShardingMetric(t, f, autoShardingDecisions, tc.reason))
				require.Zero(t, autoShardingMetric(t, f, autoShardingCandidate, ""))
			})
		})
	}
}

// autoShardingWriteTicks keeps the sampler exposed to fresh appends as the fixture clock advances.
func autoShardingWriteTicks(t *testing.T, f *AdapterAppendSuite, ticks int) {
	t.Helper()
	for range ticks {
		_, err := f.adapter.AppendTimeSeries(f.ctx, f.batch(1), f.state, false)
		require.NoError(t, err)
		f.clock.Advance(time.Second)
		synctest.Wait()
	}
}

// inBubble creates all native/head and scheduler resources inside the deterministic test clock.
func (s *AdapterAutoShardingSuite) inBubble(fn func(*testing.T, *AdapterAppendSuite)) {
	synctest.Test(s.T(), func(t *testing.T) {
		f := new(AdapterAppendSuite)
		f.SetT(t)
		f.SetupTest()
		f.adapter.resourceObservations = resource.NewObservations(
			f.clock, f.adapter.appendObservations, f.adapter.resourceSnapshot,
			func(context.Context) (resource.Process, error) {
				return resource.Process{
					MemoryAvailableBytes: 1 << 30, MaxFDs: 1024,
					Budget: resource.CPUBudget{GOMAXPROCS: 2, AllowedCPUs: "0-1", EffectiveCPUs: 2},
				}, nil
			},
		)
		fn(t, f)
	})
}

// autoShardingMetric reads public metric values; zero matches remain distinguishable by decision assertions.
func autoShardingMetric(t *testing.T, f *AdapterAppendSuite, name, reason string) float64 {
	t.Helper()
	families, err := f.registry.Gather()
	require.NoError(t, err)

	for _, family := range families {
		if family.GetName() != name {
			continue
		}

		for _, metric := range family.Metric {
			if reason == "" {
				return metric.GetGauge().GetValue()
			}

			for _, label := range metric.Label {
				if label.GetName() == "reason" && label.GetValue() == reason {
					return metric.GetCounter().GetValue()
				}
			}
		}
	}

	return 0
}

// autoShardingTestConfig is an explicit synthetic policy, never an approved production default.
func autoShardingTestConfig() *autosharding.Config {
	cfg := autosharding.NewConfig(&autosharding.Policy{
		MinShards: 1, MaxShards: 64,
		Window: resource.Requirements{
			MinDuration: time.Second, MaxDuration: time.Minute, MaxStaleness: time.Second,
			MinCalls: 1, MinSamples: 1,
		},
		MinQueryCalls: 1, MaxQuerySkew: time.Second, QueryP95: time.Second, AllowQueryIdle: true,
		AppendP95: time.Second, AppendSafetyP95: time.Minute, DownAppendP95: time.Millisecond,
		WaitP95: time.Second, DownWaitP95: time.Millisecond, PendingSamples: 1,
		UpWindows: 1, DownWindows: 1, MinReshardInterval: time.Nanosecond,
		MinAvailableBytes: 1, MaxRSSBytes: math.MaxUint64, MinFreeFDs: 1, MaxRetainedHeads: 4,
	}, time.Second)

	return &cfg
}
