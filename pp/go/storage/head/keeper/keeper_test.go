package keeper

import (
	"testing"

	"github.com/stretchr/testify/suite"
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
	s.ErrorIs(err, ErrorNoSlots)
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
