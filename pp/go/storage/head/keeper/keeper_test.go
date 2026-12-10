package keeper

import (
	"errors"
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

func (s *KeeperSuite) TestAdmitDoesNotEvictSameAge() {
	// Arrange
	removedHeadNotifier := &testRemovedHeadNotifier{}
	s.keeper = NewKeeper[headForTest](2, removedHeadNotifier)

	// Act
	_ = s.keeper.Add(newHeadForTest("d"), 4)
	_ = s.keeper.Add(newHeadForTest("c"), 3)
	evicted, err := s.keeper.Admit(
		newHeadForTest("b"),
		3,
		true,
		nil,
	)

	// Assert
	s.Equal(sortedSlice{
		{head: newHeadForTest("c"), createdAt: 3},
		{head: newHeadForTest("d"), createdAt: 4},
	}, s.keeper.heads)
	s.Require().ErrorIs(err, ErrorNoSlots)
	s.Nil(evicted)
}

func (s *KeeperSuite) TestAdmitEvictsOldestHead() {
	// Arrange
	removedHeadNotifier := &testRemovedHeadNotifier{}
	s.keeper = NewKeeper[headForTest](2, removedHeadNotifier)

	// Act
	_ = s.keeper.Add(newHeadForTest("d"), 4)
	_ = s.keeper.Add(newHeadForTest("c"), 3)
	evicted, err := s.keeper.Admit(
		newHeadForTest("b"),
		4,
		true,
		nil,
	)

	// Assert
	s.Equal(sortedSlice{
		{head: newHeadForTest("b"), createdAt: 4},
		{head: newHeadForTest("d"), createdAt: 4},
	}, s.keeper.heads)
	s.Require().NoError(err)
	s.Equal(newHeadForTest("c"), evicted)
}

func (s *KeeperSuite) TestAdmitReservedFailureKeepsReservation() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	reservation, err := s.keeper.ReserveRotation()
	s.Require().NoError(err)
	probe := newHeadForTest(rotationTestProbeHeadID)
	registerErr := errors.New("register failed")
	var registerCalls int
	register := func() error {
		registerCalls++

		return registerErr
	}

	// Act
	err = s.keeper.AdmitReserved(
		reservation,
		probe,
		1,
		register,
	)

	// Assert
	s.Require().ErrorIs(err, registerErr)
	s.Empty(s.keeper.Heads())
	s.Equal(1, registerCalls)
	s.False(s.keeper.HasSlot())

	// Retrying the failed admission and then admitting the return still uses both slots.
	registerErr = nil
	s.Require().NoError(s.keeper.AdmitReserved(
		reservation,
		probe,
		1,
		register,
	))
	s.Equal(2, registerCalls)

	err = s.keeper.AdmitReserved(
		reservation,
		newHeadForTest(probe.ID()),
		2,
		register,
	)
	s.Require().ErrorIs(err, ErrHeadRetained)
	s.Equal(2, registerCalls)

	restored := newHeadForTest(rotationTestReturnHeadID)
	s.Require().NoError(s.keeper.AdmitReserved(
		reservation,
		restored,
		3,
		nil,
	))
	s.ElementsMatch([]*headForTest{probe, restored}, s.keeper.Heads())

	err = s.keeper.AdmitReserved(
		reservation,
		newHeadForTest("extra"),
		4,
		nil,
	)
	s.ErrorIs(err, ErrInvalidSlotReservation)
}

func (s *KeeperSuite) TestAdmitRespectsRotationReservation() {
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
	addResult := make(chan error)
	go func() {
		addResult <- s.keeper.Add(extra, 2)
	}()

	evicted, err := s.keeper.Admit(
		replacement,
		2,
		true,
		nil,
	)
	addErr := <-addResult

	// Assert
	s.Require().NoError(err)
	s.Same(oldest, evicted)
	s.Require().ErrorIs(addErr, ErrorNoSlots)
	s.False(s.keeper.HasSlot())

	probe := newHeadForTest(rotationTestProbeHeadID)
	restored := newHeadForTest(rotationTestReturnHeadID)
	s.Require().NoError(s.keeper.AdmitReserved(
		reservation,
		probe,
		3,
		nil,
	))
	s.False(s.keeper.HasSlot())
	s.Require().NoError(s.keeper.AdmitReserved(
		reservation,
		restored,
		4,
		nil,
	))
	s.ElementsMatch([]*headForTest{replacement, probe, restored}, s.keeper.Heads())
}

func (s *KeeperSuite) TestReleaseRotationFreesOnlyUnusedSlots() {
	// Arrange
	s.keeper = NewKeeper[headForTest](MinHeadConvertingQueueSize, &testRemovedHeadNotifier{})
	reservation, err := s.keeper.ReserveRotation()
	s.Require().NoError(err)
	probe := newHeadForTest(rotationTestProbeHeadID)
	s.Require().NoError(s.keeper.AdmitReserved(
		reservation,
		probe,
		1,
		nil,
	))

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
			var registered bool

			// Act
			s.keeper.ReleaseRotation(tc.token)
			err := s.keeper.AdmitReserved(
				tc.token,
				head,
				1,
				func() error {
					registered = true

					return nil
				},
			)

			// Assert
			s.Require().ErrorIs(err, ErrInvalidSlotReservation)
			s.False(registered)
		})
	}

	probe := newHeadForTest(rotationTestProbeHeadID)
	restored := newHeadForTest(rotationTestReturnHeadID)
	s.Require().NoError(s.keeper.AdmitReserved(
		active,
		probe,
		1,
		nil,
	))
	s.Require().NoError(s.keeper.AdmitReserved(
		active,
		restored,
		2,
		nil,
	))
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
	evicted, err := s.keeper.Admit(
		newHeadForTest("ordinary"),
		1,
		true,
		nil,
	)

	// Assert
	s.Require().ErrorIs(err, ErrorNoSlots)
	s.Nil(evicted)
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
