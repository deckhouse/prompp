#include <gmock/gmock.h>

#include "series_index/reverse_index.h"

namespace {

using series_index::LabelReverseIndex;
using series_index::SeriesIdSequence;
using series_index::SeriesIdSequenceSnapshot;
using series_index::SeriesReverseIndex;

class SeriesIdSequenceSnapshotFixture : public ::testing::Test {
 protected:
  SeriesIdSequence sequence_{};

  void append_alternating_deltas(uint32_t count) {
    for (uint32_t i = 0; i < count; ++i) {
      sequence_.push_back(3 * (i / 2) + i % 2);
    }
  }
};

TEST_F(SeriesIdSequenceSnapshotFixture, UseSnapsotAfterModifySource) {
  // Arrange
  sequence_.push_back(0);
  sequence_.push_back(1);
  sequence_.push_back(2);

  // Act
  const SeriesIdSequenceSnapshot snapshot(sequence_);
  sequence_.push_back(5);

  // Assert
  EXPECT_THAT(snapshot, testing::ElementsAre(0U, 1U, 2U));
}

TEST_F(SeriesIdSequenceSnapshotFixture, SkipToPreservesRunValuesAndSnapshotBoundary) {
  // Arrange
  sequence_.push_back(1);
  sequence_.push_back(3);
  sequence_.push_back(5);
  sequence_.push_back(7);
  sequence_.push_back(12);
  sequence_.push_back(17);
  sequence_.push_back(22);
  const SeriesIdSequenceSnapshot snapshot(sequence_);
  sequence_.push_back(27);
  auto cursor = snapshot.begin();

  // Act
  cursor.skip_to(6);
  const auto in_first_run = *cursor;
  cursor.skip_to(18);
  const auto in_second_run = *cursor;
  cursor.skip_to(23);

  // Assert
  EXPECT_EQ(7U, in_first_run);
  EXPECT_EQ(22U, in_second_run);
  EXPECT_TRUE(cursor == snapshot.end());
}

TEST_F(SeriesIdSequenceSnapshotFixture, SkipToCrossesSeveralGroupsAndKeepsAnEqualTarget) {
  // Arrange
  append_alternating_deltas(128);
  const SeriesIdSequenceSnapshot snapshot(sequence_);
  auto cursor = snapshot.begin();

  // Act
  cursor.skip_to(149);
  const auto first = *cursor;
  cursor.skip_to(150);
  const auto equal = *cursor;
  cursor.skip_to(190);
  const auto last = *cursor;
  cursor.skip_to(191);

  // Assert
  EXPECT_EQ(150U, first);
  EXPECT_EQ(150U, equal);
  EXPECT_EQ(190U, last);
  EXPECT_EQ(snapshot.end(), cursor);
}

TEST_F(SeriesIdSequenceSnapshotFixture, SkipToDoesNotReadAppendedGroups) {
  // Arrange
  append_alternating_deltas(70);
  const SeriesIdSequenceSnapshot snapshot(sequence_);
  sequence_.push_back(300);
  sequence_.push_back(303);
  auto cursor = snapshot.begin();

  // Act
  cursor.skip_to(102);
  const auto before_end = *cursor;
  cursor.skip_to(104);

  // Assert
  EXPECT_EQ(102U, before_end);
  EXPECT_EQ(snapshot.end(), cursor);
}

class LabelReverseIndexFixture : public testing::Test {
 protected:
  LabelReverseIndex index_;
};

TEST_F(LabelReverseIndexFixture, GetNonExistingLabelValue) {
  // Arrange

  // Act
  const auto item = index_.get(0);

  // Assert
  ASSERT_EQ(nullptr, item);
}

TEST_F(LabelReverseIndexFixture, AddIntoNewLabelValue) {
  // Arrange

  // Act
  index_.add(0, 0);
  const auto item = index_.get(0);

  // Assert
  ASSERT_NE(nullptr, item);
  EXPECT_THAT(*item, testing::ElementsAre(0U));
  EXPECT_THAT(*index_.get_all(), testing::ElementsAre(0U));
}

TEST_F(LabelReverseIndexFixture, AddIntoExistingLabelValue) {
  // Arrange

  // Act
  index_.add(0, 0);
  index_.add(0, 1);
  const auto item = index_.get(0);

  // Assert
  ASSERT_NE(nullptr, item);
  EXPECT_THAT(*item, testing::ElementsAre(0U, 1U));
  EXPECT_THAT(*index_.get_all(), testing::ElementsAre(0U, 1U));
}

TEST_F(LabelReverseIndexFixture, AddMultipleLabelValues) {
  // Arrange

  // Act
  index_.add(0, 0);
  index_.add(1, 1);
  const auto item0 = index_.get(0);
  const auto item1 = index_.get(1);

  // Assert
  ASSERT_NE(nullptr, item0);
  EXPECT_THAT(*item0, testing::ElementsAre(0U));

  ASSERT_NE(nullptr, item1);
  EXPECT_THAT(*item1, testing::ElementsAre(1U));

  EXPECT_THAT(*index_.get_all(), testing::ElementsAre(0U, 1U));
}

TEST_F(LabelReverseIndexFixture, AddOutOfOrderLabelId) {
  // Arrange

  // Act
  index_.add(1, 1);
  const auto item0 = index_.get(0);
  const auto item1 = index_.get(1);

  // Assert
  ASSERT_NE(nullptr, item0);
  EXPECT_THAT(*item0, testing::ElementsAre());

  ASSERT_NE(nullptr, item1);
  EXPECT_THAT(*item1, testing::ElementsAre(1U));

  EXPECT_THAT(*index_.get_all(), testing::ElementsAre(1U));
}

class SeriesReverseIndexFixture : public testing::Test {
 protected:
  struct Label {
    uint32_t label_name_id;
    uint32_t label_value_id;

    [[nodiscard]] PROMPP(inline) uint32_t name_id() const noexcept { return label_name_id; }
    [[nodiscard]] PROMPP(inline) uint32_t value_id() const noexcept { return label_value_id; }
  };

  SeriesReverseIndex index_;
};

TEST_F(SeriesReverseIndexFixture, GetNonExistingLabelName) {
  // Arrange

  // Act
  const auto item = index_.get(0);

  // Assert
  EXPECT_EQ(nullptr, item);
}

TEST_F(SeriesReverseIndexFixture, AddIntoNewLabelName) {
  // Arrange

  // Act
  index_.add(Label{.label_name_id = 0, .label_value_id = 0}, 0);
  const auto item = index_.get(0);

  // Assert
  ASSERT_NE(nullptr, item);
  EXPECT_THAT(*item, testing::ElementsAre(0U));
}

TEST_F(SeriesReverseIndexFixture, AddIntoExistingLabelName) {
  // Arrange

  // Act
  index_.add(Label{.label_name_id = 0, .label_value_id = 0}, 0);
  index_.add(Label{.label_name_id = 0, .label_value_id = 0}, 1);
  const auto item = index_.get(0);

  // Assert
  ASSERT_NE(nullptr, item);
  EXPECT_THAT(*item, testing::ElementsAre(0U, 1U));
}

TEST_F(SeriesReverseIndexFixture, AddMultipleLabelNames) {
  // Arrange

  // Act
  index_.add(Label{.label_name_id = 0, .label_value_id = 0}, 0);
  index_.add(Label{.label_name_id = 1, .label_value_id = 0}, 1);
  const auto item0 = index_.get(0);
  const auto item1 = index_.get(1);

  // Assert
  ASSERT_NE(nullptr, item0);
  EXPECT_THAT(*item0, testing::ElementsAre(0U));

  ASSERT_NE(nullptr, item1);
  EXPECT_THAT(*item1, testing::ElementsAre(1U));
}

TEST_F(SeriesReverseIndexFixture, GetByNameAndValueId) {
  // Arrange

  // Act
  index_.add(Label{.label_name_id = 0, .label_value_id = 0}, 0);
  index_.add(Label{.label_name_id = 0, .label_value_id = 1}, 1);
  const auto item0 = index_.get(0, 0);
  const auto item1 = index_.get(0, 1);
  const auto item2 = index_.get(0, 2);

  // Assert
  ASSERT_NE(nullptr, item0);
  EXPECT_THAT(*item0, testing::ElementsAre(0U));

  ASSERT_NE(nullptr, item1);
  EXPECT_THAT(*item1, testing::ElementsAre(1U));

  EXPECT_EQ(nullptr, item2);
}

TEST_F(SeriesReverseIndexFixture, AddOutOfOrderNameId) {
  // Arrange

  // Act
  index_.add(Label{.label_name_id = 1, .label_value_id = 0}, 0);
  const auto item0 = index_.get(0, 0);
  const auto item1 = index_.get(1, 0);

  // Assert
  ASSERT_EQ(nullptr, item0);

  ASSERT_NE(nullptr, item1);
  EXPECT_THAT(*item1, testing::ElementsAre(0U));
}

}  // namespace
