package autosharding

import (
	"context"
	"errors"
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
	// observerTestTimeout bounds broken scheduling barriers without synchronizing by delay.
	observerTestTimeout = 5 * time.Second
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
		{"disabled", Config{}, "disabled"},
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
