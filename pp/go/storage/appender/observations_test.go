package appender_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp/go/storage/appender"
)

// observationsTestHeadID identifies the head shared by lifecycle observation tests.
const observationsTestHeadID = "head"

// ObservationsSuite checks bounded lifecycle snapshots with exact, deterministic time integrals.
type ObservationsSuite struct {
	suite.Suite
	clock *clockwork.FakeClock
	load  *appender.Observations
}

func TestObservationsSuite(t *testing.T) {
	suite.Run(t, new(ObservationsSuite))
}

func (s *ObservationsSuite) SetupTest() {
	s.clock = clockwork.NewFakeClockAt(time.Unix(0, 0))
	s.load = appender.NewObservations(s.clock)
}

func (s *ObservationsSuite) TestCompletionTracksInputAndAcceptedOutput() {
	call := s.load.Begin()
	call.SetSamples(7)
	s.Equal(uint64(1), s.load.Snapshot().Preparing)
	s.clock.Advance(2 * time.Second)
	call.Wait()
	s.clock.Advance(3 * time.Second)
	waiting := s.load.Snapshot()
	s.Equal(uint64(1), waiting.Waiting)
	s.Equal(uint64(7), waiting.WaitingSamples)
	s.Equal(float64(3), waiting.WaitingSeconds)
	call.Admit(observationsTestHeadID, 4)
	s.clock.Advance(5 * time.Second)
	inflight := s.load.Snapshot()
	s.Equal(uint64(1), inflight.Inflight)
	s.Equal(uint64(7), inflight.InflightSamples)
	s.Equal(float64(5), inflight.InflightSeconds)

	call.Finish(5, nil)
	s.clock.Advance(9 * time.Second)

	s.Equal(appender.LoadSnapshot{
		Offered: appender.LoadCount{Calls: 1, Samples: 7}, Admitted: appender.LoadCount{Calls: 1, Samples: 7},
		Completed: appender.LoadCount{Calls: 1, Samples: 7}, AcceptedSamples: 5,
		WaitingSeconds: 3, InflightSeconds: 5,
		HeadID: observationsTestHeadID, Generation: 4, HeadEpoch: 1,
	}, s.load.Snapshot())
}

func (s *ObservationsSuite) TestConcurrencyIntegralDoesNotOverflowDuringSustainedBacklog() {
	for range 1000 {
		call := s.load.Begin()
		call.SetSamples(1)
		call.Wait()
	}

	s.clock.Advance(120 * 24 * time.Hour)

	load := s.load.Snapshot()
	s.Equal(float64(1000*120*24*60*60), load.WaitingSeconds)
	s.Equal(uint64(1000), load.Waiting)
	s.Zero(load.InflightSeconds)
}

func (s *ObservationsSuite) TestInflightDeadlineIsCancellation() {
	call := s.load.Begin()
	call.SetSamples(3)
	call.Wait()
	call.Admit(observationsTestHeadID, 4)

	call.Finish(0, fmt.Errorf("append stopped: %w", context.DeadlineExceeded))

	s.Equal(appender.LoadSnapshot{
		Offered: appender.LoadCount{Calls: 1, Samples: 3}, Admitted: appender.LoadCount{Calls: 1, Samples: 3},
		Canceled: appender.LoadCount{Calls: 1, Samples: 3},
		HeadID:   observationsTestHeadID, Generation: 4, HeadEpoch: 1,
	}, s.load.Snapshot())
}

func (s *ObservationsSuite) TestInflightFailureIsNotCompletion() {
	call := s.load.Begin()
	call.SetSamples(3)
	call.Wait()
	call.Admit(observationsTestHeadID, 4)

	call.Finish(2, errors.New("append failed"))

	s.Equal(appender.LoadSnapshot{
		Offered: appender.LoadCount{Calls: 1, Samples: 3}, Admitted: appender.LoadCount{Calls: 1, Samples: 3},
		Failed: appender.LoadCount{Calls: 1, Samples: 3},
		HeadID: observationsTestHeadID, Generation: 4, HeadEpoch: 1,
	}, s.load.Snapshot())
}

func (s *ObservationsSuite) TestRejectedUnknownInputDoesNotLookLikeCompletedEmptyInput() {
	call := s.load.Begin()

	call.Reject()

	s.Equal(appender.LoadSnapshot{
		Offered: appender.LoadCount{Calls: 1}, Rejected: appender.LoadCount{Calls: 1}, UnknownSamples: 1,
	}, s.load.Snapshot())
}

func (s *ObservationsSuite) TestWaitingCancellationPreservesOfferedLoad() {
	call := s.load.Begin()
	call.SetSamples(3)
	call.Wait()
	s.clock.Advance(2 * time.Second)

	call.Finish(0, context.Canceled)

	s.Equal(appender.LoadSnapshot{
		Offered: appender.LoadCount{Calls: 1, Samples: 3}, Canceled: appender.LoadCount{Calls: 1, Samples: 3},
		WaitingSeconds: 2,
	}, s.load.Snapshot())
}
