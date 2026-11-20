package appender

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/testutil"
)

// snapshotHeadID identifies the head shared by the deterministic stripe fixtures.
const snapshotHeadID = "snapshot-head"

// SnapshotSuite arranges distinct stripes without depending on random stripe selection or GOMAXPROCS.
type SnapshotSuite struct {
	suite.Suite
	clock *snapshotClock
	load  *Observations
}

func TestSnapshotSuite(t *testing.T) {
	suite.Run(t, new(SnapshotSuite))
}

func (s *SnapshotSuite) SetupTest() {
	s.clock = &snapshotClock{FakeClock: clockwork.NewFakeClockAt(time.Unix(0, 0))}
	s.load = NewObservations(s.clock)
	s.load.stripes = make([]observationStripe, 2)
	s.load.stripeMask = 1

	for index := range s.load.stripes {
		s.load.stripes[index].owner = s.load
		s.load.stripes[index].lastTime = s.load.Now()
	}
}

func (s *SnapshotSuite) TestAdmissionEpochIsSharedAcrossStripes() {
	// Arrange
	first := s.waiting(0, 3)
	second := s.waiting(1, 5)

	// Act
	first.Admit(snapshotHeadID, 4)
	second.Admit(snapshotHeadID, 4)

	// Assert
	snapshot := s.load.Snapshot()
	s.Equal(LoadSnapshot{
		Offered: LoadCount{Calls: 2, Samples: 8}, Admitted: LoadCount{Calls: 2, Samples: 8},
		Inflight: 2, InflightSamples: 8,
		HeadID: snapshotHeadID, Generation: 4, HeadEpoch: 1,
	}, snapshot.Load())
}

//revive:disable-next-line:cognitive-complexity // this is test.
func (s *SnapshotSuite) TestConcurrentLifecycleSnapshotsIncludeAllOutcomes() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		wait := make(chan struct{})
		admit := make(chan struct{})
		cancel := make(chan struct{})
		finish := make(chan struct{})
		startWaiting := sync.OnceFunc(func() { close(wait) })
		startAdmission := sync.OnceFunc(func() { close(admit) })
		startCancellation := sync.OnceFunc(func() { close(cancel) })
		startFinish := sync.OnceFunc(func() { close(finish) })
		samples := [...]uint64{2, 3, 5, 7}
		s.load.stripeMask = 0
		var workers sync.WaitGroup

		defer func() {
			startWaiting()
			startAdmission()
			startCancellation()
			startFinish()
			workers.Wait()
		}()

		for index := range 5 {
			workers.Add(1)

			go func() {
				defer workers.Done()
				call := s.load.Begin()

				if index < len(samples) {
					call.SetInput(samples[index], samples[index])
				}

				<-wait

				if index >= 3 {
					call.Reject()

					return
				}

				call.Wait()

				if index == 2 {
					<-cancel
					call.Finish(0, 0, 0, context.Canceled)

					return
				}

				<-admit
				call.Admit(snapshotHeadID, 4)
				<-finish

				if index == 1 {
					call.Finish(99, 99, 0, errors.New("append failed"))

					return
				}

				call.Finish(1, 1, 0, nil)
			}()
		}

		// Act
		synctest.Wait()
		expected := LoadSnapshot{Offered: LoadCount{Calls: 5, Samples: 17}, Preparing: 5, Undecoded: 1}

		// Assert
		snapshot := s.load.Snapshot()
		require.Equal(t, expected, snapshot.Load())
		s.clock.Advance(1250 * time.Millisecond)
		startWaiting()
		synctest.Wait()
		expected.Preparing, expected.Undecoded = 0, 0
		expected.Waiting, expected.WaitingSamples = 3, 10
		expected.Rejected, expected.UnknownSamples = LoadCount{Calls: 2, Samples: 7}, 1
		snapshot = s.load.Snapshot()
		require.Equal(t, expected, snapshot.Load())

		s.clock.Advance(2500 * time.Millisecond)
		expected.WaitingSeconds = 7.5
		snapshot = s.load.Snapshot()
		require.Equal(t, expected, snapshot.Load())

		startAdmission()
		synctest.Wait()
		expected.Waiting, expected.WaitingSamples = 1, 5
		expected.Inflight, expected.InflightSamples = 2, 5
		expected.Admitted = LoadCount{Calls: 2, Samples: 5}
		expected.HeadID, expected.Generation, expected.HeadEpoch = snapshotHeadID, 4, 1
		snapshot = s.load.Snapshot()
		require.Equal(t, expected, snapshot.Load())

		s.clock.Advance(3250 * time.Millisecond)
		expected.WaitingSeconds = 10.75
		expected.InflightSeconds = 6.5
		snapshot = s.load.Snapshot()
		require.Equal(t, expected, snapshot.Load())

		startCancellation()
		synctest.Wait()
		expected.Waiting, expected.WaitingSamples = 0, 0
		expected.Canceled = LoadCount{Calls: 1, Samples: 5}
		snapshot = s.load.Snapshot()
		require.Equal(t, expected, snapshot.Load())

		startFinish()
		workers.Wait()
		s.clock.Advance(time.Second)
		expected.Inflight, expected.InflightSamples = 0, 0
		expected.Completed, expected.AcceptedSamples = LoadCount{Calls: 1, Samples: 2}, 1
		expected.Failed = LoadCount{Calls: 1, Samples: 3}
		snapshot = s.load.Snapshot()
		require.Equal(t, expected, snapshot.Load())
		profile := s.load.Snapshot()
		require.Equal(t, expected, profile.Load())
		distributions := profile.Distributions()
		require.Equal(t, uint64(4), testutil.Histogram(s.T(), &distributions.InputSamples).GetSampleCount())
		require.Equal(t, uint64(5), testutil.Histogram(s.T(), &distributions.Latency).GetSampleCount())
		require.Equal(t, uint64(3), testutil.Histogram(s.T(), &distributions.AdmissionWait).GetSampleCount())
		require.Equal(t, uint64(1), testutil.Histogram(s.T(), &distributions.AcceptedSeries).GetSampleCount())
		require.Equal(t, float64(1), testutil.Histogram(s.T(), &distributions.AcceptedSeries).GetSampleSum())
	})
}

func (s *SnapshotSuite) TestHeadIdentityChangeIncrementsEpochWithoutGenerationChange() {
	// Arrange
	first := s.waiting(0, 3)
	second := s.waiting(1, 5)
	first.Admit(snapshotHeadID, 4)

	// Act
	second.Admit("next-head", 4)

	// Assert
	snapshot := s.load.Snapshot()
	s.Equal(LoadSnapshot{
		Offered: LoadCount{Calls: 2, Samples: 8}, Admitted: LoadCount{Calls: 2, Samples: 8},
		Inflight: 2, InflightSamples: 8,
		HeadID: "next-head", Generation: 4, HeadEpoch: 2,
	}, snapshot.Load())
}

func (s *SnapshotSuite) TestSnapshotAggregatesLifecycleAtOneObservationTime() {
	// Arrange
	s.load.stripes[0].load = LoadSnapshot{
		Offered: LoadCount{Calls: 7, Samples: 15}, Admitted: LoadCount{Calls: 2, Samples: 6},
		Completed: LoadCount{Calls: 1, Samples: 3}, Canceled: LoadCount{Calls: 1, Samples: 3},
		Rejected: LoadCount{Calls: 2, Samples: 3}, AcceptedSamples: 2, UnknownSamples: 1,
		Preparing: 1, Waiting: 1, Inflight: 1, WaitingSamples: 3, InflightSamples: 3,
		WaitingSeconds: 1.25, InflightSeconds: 2.5,
	}
	s.load.stripes[1].load = LoadSnapshot{
		Offered: LoadCount{Calls: 4, Samples: 20}, Admitted: LoadCount{Calls: 3, Samples: 15},
		Completed: LoadCount{Calls: 1, Samples: 5}, Failed: LoadCount{Calls: 1, Samples: 5},
		AcceptedSamples: 4, Waiting: 1, Inflight: 1, WaitingSamples: 5, InflightSamples: 5,
		WaitingSeconds: 3.75, InflightSeconds: 5,
	}
	s.load.head.Store(&observationHead{id: snapshotHeadID, generation: 4, epoch: 3})
	now := s.clock.Now()
	s.clock.now = func() time.Time {
		now = now.Add(250 * time.Millisecond)

		return now
	}

	// Act
	snapshot := s.load.Snapshot()
	got := snapshot.Load()

	// Assert
	s.Equal(LoadSnapshot{
		Offered: LoadCount{Calls: 11, Samples: 35}, Admitted: LoadCount{Calls: 5, Samples: 21},
		Completed: LoadCount{Calls: 2, Samples: 8}, Canceled: LoadCount{Calls: 1, Samples: 3},
		Rejected: LoadCount{Calls: 2, Samples: 3}, Failed: LoadCount{Calls: 1, Samples: 5},
		AcceptedSamples: 6, UnknownSamples: 1, Preparing: 1, Waiting: 2, Inflight: 2,
		WaitingSamples: 8, InflightSamples: 8, WaitingSeconds: 5.5, InflightSeconds: 8,
		HeadID: snapshotHeadID, Generation: 4, HeadEpoch: 3,
	}, got)
}

// waiting arranges a decoded request already queued on a specified stripe.
func (s *SnapshotSuite) waiting(index int, samples uint64) Observation {
	stripe := &s.load.stripes[index]
	stripe.load.Offered.Calls++
	stripe.load.Offered.Samples += samples
	stripe.load.Waiting++
	stripe.load.WaitingSamples += samples

	return Observation{stripe: stripe, samples: samples, known: true, stage: observationWaiting}
}

//
// snapshotClock
//

// snapshotClock allows a snapshot's observation time to advance on each clock read.
type snapshotClock struct {
	*clockwork.FakeClock
	now func() time.Time
}

// Now returns either the underlying time or the snapshot-specific observation time.
func (c *snapshotClock) Now() time.Time {
	if c.now != nil {
		return c.now()
	}

	return c.FakeClock.Now()
}
