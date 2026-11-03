package observations_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/suite"
	"golang.org/x/sync/errgroup"

	"github.com/prometheus/prometheus/pp/go/storage/appender/observations"
)

// observationsTestHeadID identifies the head shared by lifecycle observation tests.
const observationsTestHeadID = "head"

// ObservationsSuite checks bounded lifecycle snapshots with exact, deterministic time integrals.
type ObservationsSuite struct {
	suite.Suite
	clock *clockwork.FakeClock
	load  *observations.Observations
}

func TestObservationsSuite(t *testing.T) {
	suite.Run(t, new(ObservationsSuite))
}

func (s *ObservationsSuite) SetupTest() {
	s.clock = clockwork.NewFakeClockAt(time.Unix(123456789, 987654321))
	s.load = observations.NewObservations(s.clock)
}

func (s *ObservationsSuite) TestCompletionTracksInputAndAcceptedOutput() {
	call := s.load.Begin()
	call.SetSamples(7)
	s.Equal(uint64(1), s.load.Snapshot().Preparing)
	s.clock.Advance(2 * time.Second)
	started := call.Wait()
	s.clock.Advance(3 * time.Second)
	waiting := s.load.Snapshot()
	s.Equal(uint64(1), waiting.Waiting)
	s.Equal(uint64(7), waiting.WaitingSamples)
	s.Equal(float64(3), waiting.WaitingSeconds)
	admitted := call.Admit(observationsTestHeadID, 4)
	s.clock.Advance(5 * time.Second)
	inflight := s.load.Snapshot()
	s.Equal(uint64(1), inflight.Inflight)
	s.Equal(uint64(7), inflight.InflightSamples)
	s.Equal(float64(5), inflight.InflightSeconds)

	finished := call.Finish(5, nil)
	s.clock.Advance(9 * time.Second)

	s.Equal(int64(2*time.Second), started)
	s.Equal(int64(3*time.Second), admitted-started)
	s.Equal(int64(5*time.Second), finished-admitted)
	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 1, Samples: 7}, Admitted: observations.LoadCount{Calls: 1, Samples: 7},
		Completed: observations.LoadCount{Calls: 1, Samples: 7}, AcceptedSamples: 5,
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

func (s *ObservationsSuite) TestConcurrentSnapshotsPreserveLifecycleTotals() {
	// Arrange
	const writers, calls = 16, 128
	start := make(chan struct{})
	done := make(chan error, 1)
	var workers errgroup.Group

	for range writers {
		workers.Go(func() error {
			<-start

			for range calls {
				call := s.load.Begin()
				call.SetSamples(3)
				call.Wait()
				call.Admit(observationsTestHeadID, 4)
				call.Finish(2, nil)
				load := s.load.Snapshot()
				accounted := load.Preparing + load.Waiting + load.Inflight +
					load.Completed.Calls + load.Rejected.Calls + load.Canceled.Calls + load.Failed.Calls
				accountedSamples := load.WaitingSamples + load.InflightSamples + load.Completed.Samples

				if load.Offered.Calls != accounted || load.Admitted.Calls != load.Inflight+load.Completed.Calls ||
					load.Admitted.Samples != load.InflightSamples+load.Completed.Samples ||
					load.WaitingSamples != 3*load.Waiting || load.InflightSamples != 3*load.Inflight ||
					load.Completed.Samples != 3*load.Completed.Calls || load.Offered.Samples < accountedSamples ||
					load.Offered.Samples > accountedSamples+3*load.Preparing || load.UnknownSamples != 0 ||
					load.AcceptedSamples != 2*load.Completed.Calls || load.HeadEpoch != 1 ||
					load.HeadID != observationsTestHeadID || load.Generation != 4 {
					return fmt.Errorf("incoherent lifecycle snapshot: %+v", load)
				}
			}

			return nil
		})
	}

	go func() { done <- workers.Wait() }()

	// Act
	close(start)

	// Assert
	select {
	case err := <-done:
		s.Require().NoError(err)
	case <-time.After(10 * time.Second):
		s.FailNow("concurrent lifecycle snapshots did not finish")
	}

	s.Equal(observations.LoadSnapshot{
		Offered:         observations.LoadCount{Calls: writers * calls, Samples: 3 * writers * calls},
		Admitted:        observations.LoadCount{Calls: writers * calls, Samples: 3 * writers * calls},
		Completed:       observations.LoadCount{Calls: writers * calls, Samples: 3 * writers * calls},
		AcceptedSamples: 2 * writers * calls,
		HeadID:          observationsTestHeadID, Generation: 4, HeadEpoch: 1,
	}, s.load.Snapshot())
}

func (s *ObservationsSuite) TestHeadEpochTracksAdmissionInsteadOfCompletion() {
	// Arrange
	old := s.load.Begin()
	old.SetSamples(3)
	old.Wait()
	old.Admit(observationsTestHeadID, 4)
	current := s.load.Begin()
	current.SetSamples(5)
	current.Wait()
	current.Admit(observationsTestHeadID, 5)
	s.clock.Advance(2 * time.Second)

	// Act
	old.Finish(3, nil)

	// Assert
	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 2, Samples: 8}, Admitted: observations.LoadCount{Calls: 2, Samples: 8},
		Completed: observations.LoadCount{Calls: 1, Samples: 3}, AcceptedSamples: 3,
		Inflight: 1, InflightSamples: 5, InflightSeconds: 4,
		HeadID: observationsTestHeadID, Generation: 5, HeadEpoch: 2,
	}, s.load.Snapshot())
}

func (s *ObservationsSuite) TestInflightDeadlineIsCancellation() {
	call := s.load.Begin()
	call.SetSamples(3)
	call.Wait()
	call.Admit(observationsTestHeadID, 4)

	call.Finish(0, fmt.Errorf("append stopped: %w", context.DeadlineExceeded))

	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 1, Samples: 3}, Admitted: observations.LoadCount{Calls: 1, Samples: 3},
		Canceled: observations.LoadCount{Calls: 1, Samples: 3},
		HeadID:   observationsTestHeadID, Generation: 4, HeadEpoch: 1,
	}, s.load.Snapshot())
}

func (s *ObservationsSuite) TestInflightFailureIsNotCompletion() {
	call := s.load.Begin()
	call.SetSamples(3)
	call.Wait()
	call.Admit(observationsTestHeadID, 4)

	call.Finish(2, errors.New("append failed"))

	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 1, Samples: 3}, Admitted: observations.LoadCount{Calls: 1, Samples: 3},
		Failed: observations.LoadCount{Calls: 1, Samples: 3},
		HeadID: observationsTestHeadID, Generation: 4, HeadEpoch: 1,
	}, s.load.Snapshot())
}

func (s *ObservationsSuite) TestRejectedUnknownInputDoesNotLookLikeCompletedEmptyInput() {
	call := s.load.Begin()

	call.Reject()

	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 1}, Rejected: observations.LoadCount{Calls: 1}, UnknownSamples: 1,
	}, s.load.Snapshot())
}

func (s *ObservationsSuite) TestWaitingCancellationPreservesOfferedLoad() {
	call := s.load.Begin()
	call.SetSamples(3)
	call.Wait()
	s.clock.Advance(2 * time.Second)

	call.Finish(0, context.Canceled)

	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 1, Samples: 3}, Canceled: observations.LoadCount{Calls: 1, Samples: 3},
		WaitingSeconds: 2,
	}, s.load.Snapshot())
}
