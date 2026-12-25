package appender_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/suite"
	"golang.org/x/sync/errgroup"

	appendobservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/testutil"
)

// observationsTestHeadID identifies the head shared by lifecycle observation tests.
const observationsTestHeadID = "head"

// ObservationsSuite checks bounded lifecycle snapshots with exact, deterministic time integrals.
type ObservationsSuite struct {
	suite.Suite
	clock *clockwork.FakeClock
	load  *appendobservations.Observations
}

func TestObservationsSuite(t *testing.T) {
	suite.Run(t, new(ObservationsSuite))
}

func (s *ObservationsSuite) SetupTest() {
	s.clock = clockwork.NewFakeClockAt(time.Unix(123456789, 987654321))
	s.load = appendobservations.NewObservations(s.clock)
}

func (s *ObservationsSuite) TestCompletionTracksInputAndAcceptedOutput() {
	call := s.load.Begin()
	call.SetInput(7, 7)
	snapshot := s.load.Snapshot()
	s.Equal(uint64(1), snapshot.Load().Preparing)
	s.clock.Advance(2 * time.Second)
	started := call.Wait()
	s.clock.Advance(3 * time.Second)
	snapshot = s.load.Snapshot()
	waiting := snapshot.Load()
	s.Equal(uint64(1), waiting.Waiting)
	s.Equal(uint64(7), waiting.WaitingSamples)
	s.Equal(float64(3), waiting.WaitingSeconds)
	admitted := call.Admit(observationsTestHeadID, 4)
	s.clock.Advance(5 * time.Second)
	snapshot = s.load.Snapshot()
	inflight := snapshot.Load()
	s.Equal(uint64(1), inflight.Inflight)
	s.Equal(uint64(7), inflight.InflightSamples)
	s.Equal(float64(5), inflight.InflightSeconds)

	finished := call.Finish(5, 5, 2, nil)
	s.clock.Advance(9 * time.Second)

	s.Equal(int64(2*time.Second), started)
	s.Equal(int64(3*time.Second), admitted-started)
	s.Equal(int64(5*time.Second), finished-admitted)
	snapshot = s.load.Snapshot()
	s.Equal(appendobservations.LoadSnapshot{
		Offered: appendobservations.LoadCount{Calls: 1, Samples: 7}, Admitted: appendobservations.LoadCount{Calls: 1, Samples: 7},
		Completed: appendobservations.LoadCount{Calls: 1, Samples: 7}, AcceptedSamples: 5, CacheMissSeries: 2,
		WaitingSeconds: 3, InflightSeconds: 5,
		HeadID: observationsTestHeadID, Generation: 4, HeadEpoch: 1,
	}, snapshot.Load())
}

func (s *ObservationsSuite) TestConcurrencyIntegralDoesNotOverflowDuringSustainedBacklog() {
	for range 1000 {
		call := s.load.Begin()
		call.SetInput(1, 1)
		call.Wait()
	}

	s.clock.Advance(120 * 24 * time.Hour)

	snapshot := s.load.Snapshot()
	load := snapshot.Load()
	s.Equal(float64(1000*120*24*60*60), load.WaitingSeconds)
	s.Equal(uint64(1000), load.Waiting)
	s.Zero(load.InflightSeconds)
}

//revive:disable-next-line:cyclomatic // this is test.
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
				call.SetInput(3, 3)
				call.Wait()
				call.Admit(observationsTestHeadID, 4)
				call.Finish(2, 2, 1, nil)
				snapshot := s.load.Snapshot()
				load := snapshot.Load()
				accounted := load.Preparing + load.Waiting + load.Inflight +
					load.Completed.Calls + load.Rejected.Calls + load.Canceled.Calls + load.Failed.Calls
				accountedSamples := load.WaitingSamples + load.InflightSamples + load.Completed.Samples

				if load.Offered.Calls != accounted || load.Admitted.Calls != load.Inflight+load.Completed.Calls ||
					load.Admitted.Samples != load.InflightSamples+load.Completed.Samples ||
					load.WaitingSamples != 3*load.Waiting || load.InflightSamples != 3*load.Inflight ||
					load.Completed.Samples != 3*load.Completed.Calls || load.Offered.Samples < accountedSamples ||
					load.Offered.Samples > accountedSamples+3*load.Preparing || load.UnknownSamples != 0 ||
					load.AcceptedSamples != 2*load.Completed.Calls || load.CacheMissSeries != load.Completed.Calls ||
					load.HeadEpoch != 1 ||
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

	snapshot := s.load.Snapshot()
	s.Equal(appendobservations.LoadSnapshot{
		Offered:         appendobservations.LoadCount{Calls: writers * calls, Samples: 3 * writers * calls},
		Admitted:        appendobservations.LoadCount{Calls: writers * calls, Samples: 3 * writers * calls},
		Completed:       appendobservations.LoadCount{Calls: writers * calls, Samples: 3 * writers * calls},
		AcceptedSamples: 2 * writers * calls,
		CacheMissSeries: writers * calls,
		HeadID:          observationsTestHeadID, Generation: 4, HeadEpoch: 1,
	}, snapshot.Load())
}

func (s *ObservationsSuite) TestHeadEpochTracksAdmissionInsteadOfCompletion() {
	// Arrange
	old := s.load.Begin()
	old.SetInput(3, 3)
	old.Wait()
	old.Admit(observationsTestHeadID, 4)
	current := s.load.Begin()
	current.SetInput(5, 5)
	current.Wait()
	current.Admit(observationsTestHeadID, 5)
	s.clock.Advance(2 * time.Second)

	// Act
	old.Finish(3, 3, 0, nil)

	// Assert
	snapshot := s.load.Snapshot()
	s.Equal(appendobservations.LoadSnapshot{
		Offered: appendobservations.LoadCount{Calls: 2, Samples: 8}, Admitted: appendobservations.LoadCount{Calls: 2, Samples: 8},
		Completed: appendobservations.LoadCount{Calls: 1, Samples: 3}, AcceptedSamples: 3,
		Inflight: 1, InflightSamples: 5, InflightSeconds: 4,
		HeadID: observationsTestHeadID, Generation: 5, HeadEpoch: 2,
	}, snapshot.Load())
}

func (s *ObservationsSuite) TestInflightDeadlineIsCancellation() {
	call := s.load.Begin()
	call.SetInput(3, 3)
	call.Wait()
	call.Admit(observationsTestHeadID, 4)

	call.Finish(0, 0, 0, fmt.Errorf("append stopped: %w", context.DeadlineExceeded))

	snapshot := s.load.Snapshot()
	s.Equal(appendobservations.LoadSnapshot{
		Offered: appendobservations.LoadCount{Calls: 1, Samples: 3}, Admitted: appendobservations.LoadCount{Calls: 1, Samples: 3},
		Canceled: appendobservations.LoadCount{Calls: 1, Samples: 3},
		HeadID:   observationsTestHeadID, Generation: 4, HeadEpoch: 1,
	}, snapshot.Load())
}

func (s *ObservationsSuite) TestInflightFailureIsNotCompletion() {
	call := s.load.Begin()
	call.SetInput(3, 3)
	call.Wait()
	call.Admit(observationsTestHeadID, 4)

	call.Finish(2, 2, 99, errors.New("append failed"))

	snapshot := s.load.Snapshot()
	s.Equal(appendobservations.LoadSnapshot{
		Offered: appendobservations.LoadCount{Calls: 1, Samples: 3}, Admitted: appendobservations.LoadCount{Calls: 1, Samples: 3},
		Failed: appendobservations.LoadCount{Calls: 1, Samples: 3},
		HeadID: observationsTestHeadID, Generation: 4, HeadEpoch: 1,
	}, snapshot.Load())
}

func (s *ObservationsSuite) TestProfileDistinguishesSizesAndLifecycleBoundaries() {
	// Arrange
	completed := s.load.Begin()
	completed.SetInput(9, 3)
	s.clock.Advance(2 * time.Second)
	completed.Wait()
	s.clock.Advance(3 * time.Second)
	completed.Admit(observationsTestHeadID, 4)
	s.clock.Advance(5 * time.Second)
	completed.Finish(6, 2, 0, nil)
	canceled := s.load.Begin()
	canceled.SetInput(5, 1)
	canceled.Wait()
	s.clock.Advance(4 * time.Second)
	canceled.Finish(99, 99, 0, context.Canceled)
	failed := s.load.Begin()
	failed.SetInput(1, 1)
	failed.Wait()
	failed.Admit(observationsTestHeadID, 4)
	s.clock.Advance(2 * time.Second)
	failed.Finish(88, 88, 0, errors.New("append failed"))
	empty := s.load.Begin()
	empty.SetInput(0, 0)
	empty.Wait()
	empty.Admit(observationsTestHeadID, 4)
	empty.Finish(0, 0, 0, nil)
	unknown := s.load.Begin()
	s.clock.Advance(time.Second)
	unknown.Reject()

	// Act
	profile := s.load.Snapshot()

	// Assert
	s.Equal(int64(17*time.Second), profile.ObservedAt())
	snapshot := s.load.Snapshot()
	s.Equal(snapshot.Load(), profile.Load())
	s.Equal(uint64(5), profile.Load().Offered.Calls)
	d := profile.Distributions()
	s.Equal(uint64(4), testutil.Histogram(s.T(), &d.InputSamples).GetSampleCount())
	s.Equal(float64(15), testutil.Histogram(s.T(), &d.InputSamples).GetSampleSum())
	s.Equal(float64(5), testutil.Histogram(s.T(), &d.InputSeries).GetSampleSum())
	s.Equal(uint64(1), testutil.Histogram(s.T(), &d.InputSamples).Bucket[0].GetCumulativeCount())
	s.Equal(uint64(2), testutil.Histogram(s.T(), &d.AcceptedSamples).GetSampleCount())
	s.Equal(float64(6), testutil.Histogram(s.T(), &d.AcceptedSamples).GetSampleSum())
	s.Equal(float64(2), testutil.Histogram(s.T(), &d.AcceptedSeries).GetSampleSum())
	s.Equal(uint64(1), testutil.Histogram(s.T(), &d.AcceptedSamples).Bucket[0].GetCumulativeCount())
	s.Equal(uint64(4), testutil.Histogram(s.T(), &d.AdmissionWait).GetSampleCount())
	s.Equal(float64(7*time.Second), testutil.Histogram(s.T(), &d.AdmissionWait).GetSampleSum())
	s.Equal(uint64(5), testutil.Histogram(s.T(), &d.Latency).GetSampleCount())
	s.Equal(float64(17*time.Second), testutil.Histogram(s.T(), &d.Latency).GetSampleSum())
}

func (s *ObservationsSuite) TestRejectedUnknownInputDoesNotLookLikeCompletedEmptyInput() {
	call := s.load.Begin()

	call.Reject()

	snapshot := s.load.Snapshot()
	s.Equal(appendobservations.LoadSnapshot{
		Offered: appendobservations.LoadCount{Calls: 1}, Rejected: appendobservations.LoadCount{Calls: 1}, UnknownSamples: 1,
	}, snapshot.Load())
}

func (s *ObservationsSuite) TestWaitingCancellationPreservesOfferedLoad() {
	call := s.load.Begin()
	call.SetInput(3, 3)
	call.Wait()
	s.clock.Advance(2 * time.Second)

	call.Finish(0, 0, 0, context.Canceled)

	snapshot := s.load.Snapshot()
	s.Equal(appendobservations.LoadSnapshot{
		Offered: appendobservations.LoadCount{Calls: 1, Samples: 3}, Canceled: appendobservations.LoadCount{Calls: 1, Samples: 3},
		WaitingSeconds: 2,
	}, snapshot.Load())
}
