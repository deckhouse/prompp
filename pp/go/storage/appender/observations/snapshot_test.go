package observations

import (
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/suite"
)

// snapshotHeadID identifies the head shared by the deterministic stripe fixtures.
const snapshotHeadID = "snapshot-head"

// snapshotClock allows a snapshot's observation time to advance on each clock read.
type snapshotClock struct {
	clockwork.Clock
	now func() time.Time
}

// Now returns either the underlying time or the snapshot-specific observation time.
func (c *snapshotClock) Now() time.Time {
	if c.now != nil {
		return c.now()
	}

	return c.Clock.Now()
}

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
	s.clock = &snapshotClock{Clock: clockwork.NewFakeClockAt(time.Unix(0, 0))}
	s.load = NewObservations(s.clock)
	s.load.stripes = make([]observationStripe, 2)
	s.load.stripeMask = 1

	for index := range s.load.stripes {
		s.load.stripes[index].owner = s.load
		s.load.stripes[index].lastTime = s.clock.Now()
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
	s.Equal(LoadSnapshot{
		Offered: LoadCount{Calls: 2, Samples: 8}, Admitted: LoadCount{Calls: 2, Samples: 8},
		Inflight: 2, InflightSamples: 8,
		HeadID: snapshotHeadID, Generation: 4, HeadEpoch: 1,
	}, s.load.Snapshot())
}

func (s *SnapshotSuite) TestHeadIdentityChangeIncrementsEpochWithoutGenerationChange() {
	// Arrange
	first := s.waiting(0, 3)
	second := s.waiting(1, 5)
	first.Admit(snapshotHeadID, 4)

	// Act
	second.Admit("next-head", 4)

	// Assert
	s.Equal(LoadSnapshot{
		Offered: LoadCount{Calls: 2, Samples: 8}, Admitted: LoadCount{Calls: 2, Samples: 8},
		Inflight: 2, InflightSamples: 8,
		HeadID: "next-head", Generation: 4, HeadEpoch: 2,
	}, s.load.Snapshot())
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
	got := s.load.Snapshot()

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
