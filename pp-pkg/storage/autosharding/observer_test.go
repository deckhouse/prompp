package autosharding

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/suite"
)

const (
	// observerTestBlockedConfig identifies the observer state for invalid configurations.
	observerTestBlockedConfig = "blocked_config"
	// observerTestDisabled identifies the observer state when sampling is disabled.
	observerTestDisabled = "disabled"
	// observerTestTimeout bounds broken scheduling barriers without synchronizing by delay.
	observerTestTimeout = 5 * time.Second
	// estimatedShardsMetric is the gauge name clients use for an estimate.
	estimatedShardsMetric = "prompp_auto_sharding_estimated_shards"
)

// ObserverSuite drives the actual scheduler with real observers and explicit read barriers.
type ObserverSuite struct {
	suite.Suite
	f        *coreFixture
	registry *prometheus.Registry
	started  chan struct{}
	release  chan struct{}
	captured chan struct{}
	observer *Observer
}

func TestObserverSuite(t *testing.T) {
	suite.Run(t, new(ObserverSuite))
}

func (s *ObserverSuite) SetupTest() {
	s.f = newCoreFixture(s.T())
	s.registry = prometheus.NewRegistry()
	s.started, s.release, s.captured = make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
}

func (s *ObserverSuite) TestCloseCancelsInProgressReadAndStopsScheduling() {
	// Arrange
	s.start(&Config{Observe: true, Policy: s.f.policy, Interval: time.Second})
	s.f.clock.Advance(time.Second)
	s.await(s.started)

	// Act
	s.observer.Close()
	s.observer.Close()
	s.f.clock.Advance(time.Hour)

	// Assert
	s.Zero(testutil.ToFloat64(s.observer.metrics.state.WithLabelValues("observe_only")))
	s.Zero(testutil.ToFloat64(s.observer.metrics.decisions.WithLabelValues("hold", "baseline")))
	select {
	case <-s.started:
		s.Fail("sampling continued after Close")
	default:
	}
}

func (s *ObserverSuite) TestDisabledAndBlockedConfigurationsNeverReadSources() {
	cases := []struct {
		name   string
		config Config
		state  string
	}{
		{observerTestDisabled, Config{}, observerTestDisabled},
		{"disabled_flag", ParseConfig(map[string]string{disableObserveKey: ""}), observerTestDisabled},
		{
			name:   observerTestBlockedConfig,
			config: Config{Observe: true, Err: errors.New("invalid configuration")},
			state:  observerTestBlockedConfig,
		},
		{"blocked_cadence", Config{
			Observe: true, Policy: s.f.policy, Interval: s.f.policy.Window.MaxDuration + 1,
		}, observerTestBlockedConfig},
	}

	for i := range cases {
		tc := &cases[i]
		s.Run(tc.name, func() {
			// Arrange
			s.registry = prometheus.NewRegistry()
			s.start(&tc.config)

			// Act
			s.f.clock.Advance(time.Hour)
			s.observer.Close()

			// Assert
			s.Equal(float64(1), testutil.ToFloat64(s.observer.metrics.state.WithLabelValues(tc.state)))
			select {
			case <-s.started:
				s.Fail("inactive configuration read its source")
			default:
			}
		})
	}
}

func (s *ObserverSuite) TestExportsConfirmationDirectionAndLostEvidence() {
	// Arrange
	s.start(&Config{Observe: true, Policy: s.f.policy, Interval: time.Second})
	s.f.clock.Advance(time.Second)
	s.completeRead()
	initialSamples, initialQuerySeries := s.f.inputSamples, s.f.querySeries

	// Act
	s.f.prepare(time.Millisecond, 7*time.Millisecond, 8*time.Millisecond)
	s.completeRead()
	s.f.inputSamples = 256
	s.f.prepare(time.Millisecond, 7*time.Millisecond, 8*time.Millisecond)
	s.completeRead()
	s.f.querySeries = 128
	s.f.prepare(time.Millisecond, 7*time.Millisecond, 8*time.Millisecond)
	s.completeRead()
	s.f.inputSamples, s.f.querySeries = initialSamples, initialQuerySeries
	s.f.prepare(time.Millisecond, 7*time.Millisecond, 8*time.Millisecond)
	s.completeRead()
	s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
	s.completeRead()
	s.f.prepare(time.Millisecond, 23*time.Millisecond, 8*time.Millisecond)
	s.completeRead()
	for range 2 {
		s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
		s.completeRead()
	}
	s.f.clock.Advance(time.Second)
	s.await(s.started)
	s.observer.Close()

	// Assert: each form change discards one streak, even when both shapes changed.
	// Reaching the final proposal consumes confirmations without counting as a reset.
	s.Equal(float64(4), testutil.ToFloat64(s.observer.metrics.decisions.WithLabelValues("hold", coreTestConfirmingDown)))
	s.Equal(float64(2), testutil.ToFloat64(s.observer.metrics.decisions.WithLabelValues("hold", coreTestConfirmingUp)))
	s.Equal(float64(3), testutil.ToFloat64(s.observer.metrics.candidate))
	s.NoError(testutil.GatherAndCompare(s.registry, strings.NewReader(`
# HELP prompp_auto_sharding_confirmation_resets_total Lost confirmation streaks by direction and reason.
# TYPE prompp_auto_sharding_confirmation_resets_total counter
prompp_auto_sharding_confirmation_resets_total{direction="down",reason="append_and_query_shape_changed"} 1
prompp_auto_sharding_confirmation_resets_total{direction="down",reason="append_shape_changed"} 1
prompp_auto_sharding_confirmation_resets_total{direction="down",reason="direction_changed"} 1
prompp_auto_sharding_confirmation_resets_total{direction="down",reason="query_shape_changed"} 1
prompp_auto_sharding_confirmation_resets_total{direction="up",reason="within_hysteresis"} 1
`), "prompp_auto_sharding_confirmation_resets_total"))
}

func (s *ObserverSuite) TestEstimateReportsCalibratedMinimumAndClearsOutsideProfile() {
	cfg := NewConfig(&s.f.policy, time.Second)
	profile := observerTestEstimateProfile(s.f)
	cfg.estimate = &profile
	s.f.input.PinnedShards = s.f.head.Shards
	s.start(&cfg)

	s.f.clock.Advance(time.Second)
	s.completeRead()
	s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
	s.completeRead()
	s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
	s.completeRead()
	s.f.clock.Advance(time.Second)
	s.await(s.started)

	families, err := s.registry.Gather()
	s.Require().NoError(err)
	var estimate float64
	for _, family := range families {
		if family.GetName() == estimatedShardsMetric {
			estimate = family.GetMetric()[0].GetGauge().GetValue()
		}
	}
	s.Equal(float64(4), estimate)
	s.Equal(float64(3), testutil.ToFloat64(s.observer.metrics.candidate))
	s.Equal(float64(2), testutil.ToFloat64(s.observer.metrics.actual))

	s.f.inputSamples = 256
	s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
	s.release <- struct{}{}
	s.await(s.captured)
	s.f.clock.Advance(time.Second)
	s.await(s.started)

	count, err := testutil.GatherAndCount(s.registry, estimatedShardsMetric)
	s.Require().NoError(err)
	s.Zero(count)
}

func (s *ObserverSuite) TestScheduledFreshWindowsExportProposalWithoutChangingActual() {
	// Arrange
	s.start(&Config{Observe: true, Policy: s.f.policy, Interval: time.Second})
	s.f.clock.Advance(time.Second)
	s.completeRead()
	s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
	s.completeRead()

	// Act
	s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
	s.completeRead()
	s.f.clock.Advance(time.Second)
	s.await(s.started)
	s.observer.Close()

	// Assert
	s.Equal(float64(1), testutil.ToFloat64(
		s.observer.metrics.decisions.WithLabelValues("increase", coreTestPressure),
	))
	s.Equal(float64(3), testutil.ToFloat64(s.observer.metrics.candidate))
	s.Equal(float64(3), testutil.ToFloat64(s.observer.metrics.lastCandidate))
	s.Equal(float64(2), testutil.ToFloat64(s.observer.metrics.actual))
	actual := s.f.capture()
	s.Equal(uint16(2), actual.Observation.Resource.Head().Shards)
}

// await bounds barrier failures without using wall-clock delays for synchronization.
func (s *ObserverSuite) await(ch <-chan struct{}) {
	s.T().Helper()
	ctx, cancel := context.WithTimeout(s.T().Context(), observerTestTimeout)
	defer cancel()
	select {
	case <-ch:
	case <-ctx.Done():
		s.FailNow("observation barrier was not reached")
	}
}

// completeRead releases collection after the fake-clock and workload changes are complete.
func (s *ObserverSuite) completeRead() {
	s.T().Helper()
	s.await(s.started)
	s.release <- struct{}{}
	s.await(s.captured)
}

// start installs a source whose barriers surround actual immutable snapshot collection.
func (s *ObserverSuite) start(cfg *Config) {
	s.T().Helper()
	s.observer = NewObserver(s.T().Context(), cfg, Source{
		Clock: s.f.clock, Now: s.f.append.Now, Logger: log.NewNopLogger(),
		Read: func(ctx context.Context) Input {
			s.started <- struct{}{}
			select {
			case <-ctx.Done():
				return Input{}
			case <-s.release:
				input := s.f.capture()
				select {
				case s.captured <- struct{}{}:
				case <-ctx.Done():
				}

				return input
			}
		},
	}, s.registry)
	s.T().Cleanup(s.observer.Close)
}

// observerTestEstimateProfile is a synthetic calibration for the fixture's qualified windows.
func observerTestEstimateProfile(f *coreFixture) estimateProfile {
	row := estimateRow{
		Shards: 4, AppendCallsPerSecond: estimateRange{Min: 1, Max: 3},
		AppendSamplesPerSecond: estimateRange{Min: 10, Max: 48},
		CacheMissesPerSecond:   estimateRange{Max: 3},
		InputSamplesP95:        estimateRange{Max: 32}, InputSeriesP95: estimateRange{Max: 8},
		HeadAgeSeconds: estimateRange{Max: 60}, HeadSeries: estimateRange{Max: 8},
		Instant: &estimateQueryProfile{
			CallsPerSecond:  estimateRange{Min: 1, Max: 3},
			ResultSeriesP95: estimateRange{Max: 8}, EvaluatedSamplesP95: estimateRange{Max: 8},
		},
	}
	larger, outOfScope := row, row
	larger.Shards = 6
	outOfScope.Shards, outOfScope.AppendCallsPerSecond = 2, estimateRange{Min: 4, Max: 5}

	return estimateProfile{
		CPU: f.process.Budget, ValidUntil: f.clock.Now().Add(time.Hour),
		AppendP95: f.policy.AppendP95, WaitP95: f.policy.WaitP95, QueryP95: f.policy.QueryP95,
		Rows: []estimateRow{larger, outOfScope, row},
	}
}
