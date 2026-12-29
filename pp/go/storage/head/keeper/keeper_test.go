package keeper

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

const (
	// rotationTestProbeHeadID identifies the head retained during a probe.
	rotationTestProbeHeadID = "probe"

	// rotationTestReturnHeadID identifies the head retained during a return.
	rotationTestReturnHeadID = "return"
)

type headForTest struct {
	id string
}

func newHeadForTest(id string) *headForTest {
	return &headForTest{id: id}
}

func (h *headForTest) ID() string {
	return h.id
}

func (*headForTest) Close() error {
	return nil
}

//
// testRemovedHeadNotifier
//

// testRemovedHeadNotifier implementation [RemovedHeadNotifier].
type testRemovedHeadNotifier struct {
	count int
}

// Notify implementation [RemovedHeadNotifier].
func (n *testRemovedHeadNotifier) Notify() {
	n.count++
}

type sortedSlice = headSortedSlice[*headForTest]

type KeeperSuite struct {
	suite.Suite
	keeper *Keeper[headForTest, *headForTest]
}

func TestKeeperSuite(t *testing.T) {
	suite.Run(t, new(KeeperSuite))
}

func (s *KeeperSuite) TestAdd() {
	// Arrange
	removedHeadNotifier := &testRemovedHeadNotifier{}
	s.keeper = NewKeeper[headForTest](2, removedHeadNotifier)

	// Act
	_ = s.keeper.Add(newHeadForTest("d"), 4)
	_ = s.keeper.Add(newHeadForTest("c"), 3)
	err := s.keeper.Add(newHeadForTest("b"), 2)

	// Assert
	s.Equal(sortedSlice{
		{head: newHeadForTest("c"), createdAt: 3},
		{head: newHeadForTest("d"), createdAt: 4},
	}, s.keeper.heads)
	s.Equal(err, ErrorNoSlots)
}

func (s *KeeperSuite) TestPrepareAdmissionCancelKeepsOldestHead() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	older := newHeadForTest("older")
	newer := newHeadForTest("newer")
	candidate := newHeadForTest("candidate")
	s.Require().NoError(s.keeper.Add(older, 1))
	s.Require().NoError(s.keeper.Add(newer, 2))
	_, cancel, err := s.keeper.PrepareAdmission(candidate, 3)
	s.Require().NoError(err)

	// Act
	cancel()

	// Assert
	s.ElementsMatch([]*headForTest{older, newer}, s.keeper.Heads())
	commit, _, err := s.keeper.PrepareAdmission(candidate, 3)
	s.Require().NoError(err)
	s.Same(older, commit())
}

func (s *KeeperSuite) TestPrepareAdmissionDoesNotEvictSameAge() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	oldest := newHeadForTest("c")
	newest := newHeadForTest("d")
	s.Require().NoError(s.keeper.Add(newest, 4))
	s.Require().NoError(s.keeper.Add(oldest, 3))

	// Act
	commit, cancel, err := s.keeper.PrepareAdmission(newHeadForTest("b"), 3)

	// Assert
	s.Require().ErrorIs(err, ErrorNoSlots)
	s.Nil(commit)
	s.Nil(cancel)
	s.ElementsMatch([]*headForTest{oldest, newest}, s.keeper.Heads())
}

func (s *KeeperSuite) TestPrepareAdmissionEvictsOldestHeadOnCommit() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	oldest := newHeadForTest("c")
	newest := newHeadForTest("d")
	replacement := newHeadForTest("b")
	s.Require().NoError(s.keeper.Add(newest, 4))
	s.Require().NoError(s.keeper.Add(oldest, 3))

	// Act
	commit, _, err := s.keeper.PrepareAdmission(replacement, 4)
	s.Require().NoError(err)
	s.ElementsMatch([]*headForTest{oldest, newest}, s.keeper.Heads())
	evicted := commit()

	// Assert
	s.Same(oldest, evicted)
	s.ElementsMatch([]*headForTest{newest, replacement}, s.keeper.Heads())
}

func (s *KeeperSuite) TestPrepareAdmissionHoldsSlotFreedByRemoval() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	oldest := newHeadForTest("old")
	persisted := newHeadForTest("persisted")
	candidate := newHeadForTest("incoming")
	s.Require().NoError(s.keeper.Add(oldest, 1))
	s.Require().NoError(s.keeper.Add(persisted, 2))
	commit, _, err := s.keeper.PrepareAdmission(candidate, 3)
	s.Require().NoError(err)

	// Act
	s.keeper.Remove([]*headForTest{persisted})
	addErr := s.keeper.Add(newHeadForTest("competing"), 4)
	_, reserveErr := s.keeper.ReserveLateReturn()
	evicted := commit()

	// Assert
	s.ErrorIs(addErr, ErrorNoSlots)
	s.ErrorIs(reserveErr, ErrorNoSlots)
	s.Nil(evicted)
	s.ElementsMatch([]*headForTest{oldest, candidate}, s.keeper.Heads())
}

func (s *KeeperSuite) TestPrepareAdmissionRejectsDuplicateWhileHoldingSlot() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	candidate := newHeadForTest("first")
	other := newHeadForTest("second")
	commit, _, err := s.keeper.PrepareAdmission(candidate, 1)
	s.Require().NoError(err)

	// Act
	duplicateErr := s.keeper.Add(newHeadForTest(candidate.ID()), 2)
	_, _, prepareErr := s.keeper.PrepareAdmission(other, 2)
	addErr := s.keeper.Add(other, 2)
	evicted := commit()

	// Assert
	s.ErrorIs(duplicateErr, ErrHeadRetained)
	s.ErrorIs(prepareErr, ErrorNoSlots)
	s.Require().NoError(addErr)
	s.Nil(evicted)
	s.ElementsMatch([]*headForTest{candidate, other}, s.keeper.Heads())
}

func (s *KeeperSuite) TestPrepareAdmissionRespectsRotationReservation() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize+1, &testRemovedHeadNotifier{})
	reservation, err := s.keeper.ReserveRotation()
	s.Require().NoError(err)
	s.True(s.keeper.HasSlot())

	oldest := newHeadForTest("oldest")
	replacement := newHeadForTest("replacement")
	extra := newHeadForTest("extra")
	s.Require().NoError(s.keeper.Add(oldest, 1))

	// Act
	commit, _, err := s.keeper.PrepareAdmission(replacement, 2)
	s.Require().NoError(err)
	addErr := s.keeper.Add(extra, 2)
	evicted := commit()

	// Assert
	s.Same(oldest, evicted)
	s.Require().ErrorIs(addErr, ErrorNoSlots)
	s.False(s.keeper.HasSlot())

	probe := newHeadForTest(rotationTestProbeHeadID)
	restored := newHeadForTest(rotationTestReturnHeadID)
	commit, _, err = s.keeper.PrepareReservedAdmission(reservation, probe, 3)
	s.Require().NoError(err)
	s.Nil(commit())
	s.False(s.keeper.HasSlot())
	commit, _, err = s.keeper.PrepareReservedAdmission(reservation, restored, 4)
	s.Require().NoError(err)
	s.Nil(commit())
	s.ElementsMatch([]*headForTest{replacement, probe, restored}, s.keeper.Heads())
}

func (s *KeeperSuite) TestPrepareReservedAdmissionCancelKeepsReservation() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	reservation, err := s.keeper.ReserveRotation()
	s.Require().NoError(err)
	probe := newHeadForTest(rotationTestProbeHeadID)
	_, cancel, err := s.keeper.PrepareReservedAdmission(reservation, probe, 1)
	s.Require().NoError(err)

	// Act
	cancel()

	// Assert
	s.Empty(s.keeper.Heads())
	s.False(s.keeper.HasSlot())

	// Both slots are still usable.
	commit, _, err := s.keeper.PrepareReservedAdmission(reservation, probe, 1)
	s.Require().NoError(err)
	s.Nil(commit())

	_, _, err = s.keeper.PrepareReservedAdmission(reservation, newHeadForTest(probe.ID()), 2)
	s.Require().ErrorIs(err, ErrHeadRetained)

	restored := newHeadForTest(rotationTestReturnHeadID)
	commit, _, err = s.keeper.PrepareReservedAdmission(reservation, restored, 3)
	s.Require().NoError(err)
	s.Nil(commit())
	s.ElementsMatch([]*headForTest{probe, restored}, s.keeper.Heads())

	_, _, err = s.keeper.PrepareReservedAdmission(reservation, newHeadForTest("extra"), 4)
	s.ErrorIs(err, ErrInvalidSlotReservation)
}

func (s *KeeperSuite) TestReleaseRotationDoesNotRevokePreparedAdmission() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	reservation, err := s.keeper.ReserveRotation()
	s.Require().NoError(err)
	probe := newHeadForTest(rotationTestProbeHeadID)
	commit, _, err := s.keeper.PrepareReservedAdmission(reservation, probe, 1)
	s.Require().NoError(err)

	// Act
	s.keeper.ReleaseRotation(reservation)
	lateReturn, err := s.keeper.ReserveLateReturn()
	s.Require().NoError(err)
	addErr := s.keeper.Add(newHeadForTest("competing"), 2)
	evicted := commit()

	// Assert
	s.ErrorIs(addErr, ErrorNoSlots)
	s.Nil(evicted)
	s.ElementsMatch([]*headForTest{probe}, s.keeper.Heads())

	restored := newHeadForTest(rotationTestReturnHeadID)
	commit, _, err = s.keeper.PrepareReservedAdmission(lateReturn, restored, 3)
	s.Require().NoError(err)
	s.Nil(commit())
	s.ElementsMatch([]*headForTest{probe, restored}, s.keeper.Heads())
}

func (s *KeeperSuite) TestReleaseRotationFreesOnlyUnusedSlots() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	reservation, err := s.keeper.ReserveRotation()
	s.Require().NoError(err)
	probe := newHeadForTest(rotationTestProbeHeadID)
	commit, _, err := s.keeper.PrepareReservedAdmission(reservation, probe, 1)
	s.Require().NoError(err)
	s.Nil(commit())

	// Act
	s.keeper.ReleaseRotation(reservation)
	s.keeper.ReleaseRotation(reservation)

	// Assert
	s.True(s.keeper.HasSlot())
	next := newHeadForTest("next")
	s.Require().NoError(s.keeper.Add(next, 2))
	s.False(s.keeper.HasSlot())
	s.ElementsMatch([]*headForTest{probe, next}, s.keeper.Heads())
}

func (s *KeeperSuite) TestReleaseRotationIgnoresInvalidTokens() {
	// Arrange
	const slotsForTwoPairs = 4

	s.keeper = NewKeeper[headForTest](slotsForTwoPairs, &testRemovedHeadNotifier{})
	stale, err := s.keeper.ReserveRotation()
	s.Require().NoError(err)
	s.keeper.ReleaseRotation(stale)
	active, err := s.keeper.ReserveRotation()
	s.Require().NoError(err)
	copyOfActive := *active
	other := NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	foreign, err := other.ReserveRotation()
	s.Require().NoError(err)

	// Act
	second, err := s.keeper.ReserveRotation()

	// Assert
	s.Require().ErrorIs(err, ErrorNoSlots)
	s.Nil(second)

	cases := []struct {
		name  string
		token *SlotReservation
	}{
		{name: "missing", token: nil},
		{name: "forged", token: &SlotReservation{}},
		{name: "copied", token: &copyOfActive},
		{name: "foreign", token: foreign},
		{name: "released", token: stale},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			head := newHeadForTest(tc.name)

			// Act
			s.keeper.ReleaseRotation(tc.token)
			commit, cancel, err := s.keeper.PrepareReservedAdmission(tc.token, head, 1)

			// Assert
			s.Require().ErrorIs(err, ErrInvalidSlotReservation)
			s.Nil(commit)
			s.Nil(cancel)
		})
	}

	probe := newHeadForTest(rotationTestProbeHeadID)
	restored := newHeadForTest(rotationTestReturnHeadID)
	commit, _, err := s.keeper.PrepareReservedAdmission(active, probe, 1)
	s.Require().NoError(err)
	s.Nil(commit())
	commit, _, err = s.keeper.PrepareReservedAdmission(active, restored, 2)
	s.Require().NoError(err)
	s.Nil(commit())
	s.ElementsMatch([]*headForTest{probe, restored}, s.keeper.Heads())
}

func (s *KeeperSuite) TestRemove() {
	// Arrange
	const Slots = 5

	removedHeadNotifier := &testRemovedHeadNotifier{}
	s.keeper = NewKeeper[headForTest](Slots, removedHeadNotifier)
	_ = s.keeper.Add(newHeadForTest("a"), 1)
	_ = s.keeper.Add(newHeadForTest("b"), 2)
	_ = s.keeper.Add(newHeadForTest("c"), 3)
	_ = s.keeper.Add(newHeadForTest("d"), 4)
	_ = s.keeper.Add(newHeadForTest("e"), 5)

	// Act
	s.keeper.Remove([]*headForTest{newHeadForTest("a"), newHeadForTest("c"), newHeadForTest("e")})

	// Assert
	s.Equal(sortedSlice{
		{head: newHeadForTest("b"), createdAt: 2},
		{head: newHeadForTest("d"), createdAt: 4},
	}, s.keeper.heads)
	s.Equal(Slots, cap(s.keeper.heads))
	s.Equal(1, removedHeadNotifier.count)
}

func (s *KeeperSuite) TestReserveRotationBlocksEvictionWithoutRetainedHead() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	s.True(s.keeper.HasSlot())
	_, err := s.keeper.ReserveRotation()
	s.Require().NoError(err)

	// Act
	commit, cancel, err := s.keeper.PrepareAdmission(newHeadForTest("ordinary"), 1)

	// Assert
	s.Require().ErrorIs(err, ErrorNoSlots)
	s.Nil(commit)
	s.Nil(cancel)
	s.Empty(s.keeper.Heads())
	s.False(s.keeper.HasSlot())
}

func (s *KeeperSuite) TestReserveRotationRejectsOneFreeSlot() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	retained := newHeadForTest("retained")
	s.Require().NoError(s.keeper.Add(retained, 1))

	// Act
	reservation, err := s.keeper.ReserveRotation()

	// Assert
	s.Require().ErrorIs(err, ErrorNoSlots)
	s.Nil(reservation)
	s.Equal([]*headForTest{retained}, s.keeper.Heads())
	s.True(s.keeper.HasSlot())
	s.NoError(s.keeper.Add(newHeadForTest("ordinary"), 2))
}
