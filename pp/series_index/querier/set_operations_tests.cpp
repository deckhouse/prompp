#include <gtest/gtest.h>

#include <vector>

#include "primitives/label_set.h"
#include "series_index/querier/set_operations.h"

namespace {

using PromPP::Primitives::LabelViewSet;
using series_index::SeriesIdSequence;
using series_index::SeriesIdSequenceSnapshot;
using series_index::querier::MatchesMerger;
using series_index::querier::Selector;
using series_index::querier::SeriesIdSpan;
using series_index::querier::SetFilter;

struct MatchesMergerCase {
  std::vector<std::vector<uint32_t>> matches;
  std::vector<uint32_t> expected;
};

class PostingSequencesFixture : public testing::Test {
 protected:
  Selector<SeriesIdSequenceSnapshot>::Matcher::Matches make_matches(const std::vector<std::vector<uint32_t>>& raw_matches) {
    Selector<SeriesIdSequenceSnapshot>::Matcher::Matches matches;

    sequences_.reserve(raw_matches.size());
    for (const auto& ids : raw_matches) {
      auto& sequence = sequences_.emplace_back();
      for (const auto id : ids) {
        sequence.push_back(id);
      }
      matches.emplace_back(sequence);
    }

    return matches;
  }

 private:
  std::vector<SeriesIdSequence> sequences_;
};

class MatchesMergerFixture : public PostingSequencesFixture, public testing::WithParamInterface<MatchesMergerCase> {};

TEST_P(MatchesMergerFixture, Test) {
  // Arrange
  const auto matches = make_matches(GetParam().matches);
  std::vector<uint32_t> memory(GetParam().expected.size());
  MatchesMerger merger;

  // Act
  auto result = merger.merge(matches, memory.data());

  // Assert
  EXPECT_TRUE(std::ranges::equal(GetParam().expected, result));
}

INSTANTIATE_TEST_SUITE_P(
    TestCases,
    MatchesMergerFixture,
    testing::Values(MatchesMergerCase{.matches = {}, .expected = {}},
                    MatchesMergerCase{.matches = {{}}, .expected = {}},
                    MatchesMergerCase{.matches = {{0, 1, 2, 3}}, .expected = {0, 1, 2, 3}},
                    MatchesMergerCase{.matches = {{0, 1, 2}, {3, 4, 5}}, .expected = {0, 1, 2, 3, 4, 5}},
                    MatchesMergerCase{.matches = {{3, 4, 5}, {0, 1, 2}}, .expected = {0, 1, 2, 3, 4, 5}},
                    MatchesMergerCase{.matches = {{0, 2, 4}, {1, 3, 5}}, .expected = {0, 1, 2, 3, 4, 5}},
                    MatchesMergerCase{.matches = {{0, 1, 2, 3}, {2, 3, 4, 5}}, .expected = {0, 1, 2, 3, 4, 5}},
                    MatchesMergerCase{.matches = {{0, 1, 2}, {0, 1, 2}}, .expected = {0, 1, 2}},
                    MatchesMergerCase{.matches = {{}, {0, 1, 2}, {}}, .expected = {0, 1, 2}},
                    MatchesMergerCase{.matches = {{0, 5, 10}, {1, 5, 11}, {2, 10, 12}}, .expected = {0, 1, 2, 5, 10, 11, 12}},
                    MatchesMergerCase{.matches = {{}, {}, {}}, .expected = {}},
                    MatchesMergerCase{.matches = {{5}, {5}, {5}}, .expected = {5}},
                    MatchesMergerCase{.matches = {{1, 2, 3, 4, 5}, {1, 2, 3, 4, 5}, {1, 2, 3, 4, 5}}, .expected = {1, 2, 3, 4, 5}},
                    MatchesMergerCase{.matches = {{0, 10, 20, 30}, {1, 2, 3}}, .expected = {0, 1, 2, 3, 10, 20, 30}},
                    MatchesMergerCase{.matches = {{0, 1, 2, 3, 4, 5, 6, 7}, {2, 5}, {6}}, .expected = {0, 1, 2, 3, 4, 5, 6, 7}},
                    MatchesMergerCase{.matches = {{100, 200}, {150, 250}, {50, 300}}, .expected = {50, 100, 150, 200, 250, 300}},
                    MatchesMergerCase{.matches = {{0, 4, 8}, {1, 5, 9}, {2, 6, 10}, {3, 7, 11}}, .expected = {0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}},
                    MatchesMergerCase{.matches = {{0, 6}, {1, 7}, {2, 8}, {3, 9}, {4, 10}, {5, 11}}, .expected = {0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}},
                    MatchesMergerCase{.matches = {{9}, {3}, {6}, {1}, {8}, {2}, {5}, {0}, {7}, {4}}, .expected = {0, 1, 2, 3, 4, 5, 6, 7, 8, 9}},
                    MatchesMergerCase{.matches = {{0, 4, 8, 12}, {2, 4, 6, 8}, {1, 4, 7, 12}, {3, 4, 5, 12}}, .expected = {0, 1, 2, 3, 4, 5, 6, 7, 8, 12}}));

struct SetDifferenceCase {
  std::vector<uint32_t> set1;
  std::vector<uint32_t> set2;
  std::vector<uint32_t> expected;
};

class SetDifferenceFixture : public testing::TestWithParam<SetDifferenceCase> {};

TEST_P(SetDifferenceFixture, Test) {
  // Arrange
  auto set1 = GetParam().set1;

  // Act
  auto result = SetFilter::filter<false>(SeriesIdSpan(set1.data(), set1.size()), GetParam().set2);

  // Assert
  EXPECT_TRUE(std::ranges::equal(GetParam().expected, result));
}

INSTANTIATE_TEST_SUITE_P(TestCases,
                         SetDifferenceFixture,
                         testing::Values(SetDifferenceCase{.set1 = {}, .set2 = {0, 1, 2}, .expected = {}},
                                         SetDifferenceCase{.set1 = {0, 1, 2, 3}, .set2 = {}, .expected = {0, 1, 2, 3}},
                                         SetDifferenceCase{.set1 = {0, 1, 2, 3}, .set2 = {4}, .expected = {0, 1, 2, 3}},
                                         SetDifferenceCase{.set1 = {0, 1, 2, 3}, .set2 = {0, 1, 2, 3}, .expected = {}},
                                         SetDifferenceCase{.set1 = {0, 1, 2, 3}, .set2 = {0, 1, 2, 3}, .expected = {}},
                                         SetDifferenceCase{.set1 = {5, 6, 7}, .set2 = {0, 1, 2, 3, 4, 5}, .expected = {6, 7}}));

TEST(SetFilterTest, IntersectCompactsIntoInput) {
  // Arrange
  std::vector<uint32_t> candidates{0, 2, 4, 6, 8, 10};
  const std::vector<uint32_t> posting{1, 2, 8, 11};
  const std::vector<uint32_t> expected{2, 8};

  // Act
  const auto result = SetFilter::filter<true>(SeriesIdSpan(candidates), posting);

  // Assert
  EXPECT_EQ(candidates.data(), result.data());
  EXPECT_TRUE(std::ranges::equal(expected, result));
}

TEST_F(PostingSequencesFixture, FilterByUnion) {
  // Arrange
  const auto matches = make_matches({{2, 4, 7}, {4, 6, 8}});
  std::vector<uint32_t> retained{0, 2, 4, 6, 8, 10};
  auto removed = retained;
  const std::vector<uint32_t> expected_retained{2, 4, 6, 8};
  const std::vector<uint32_t> expected_removed{0, 10};
  MatchesMerger merger;

  // Act
  const auto intersection = SetFilter::filter<true>(SeriesIdSpan(retained), merger, matches);
  const auto difference = SetFilter::filter<false>(SeriesIdSpan(removed), merger, matches);

  // Assert
  EXPECT_TRUE(std::ranges::equal(expected_retained, intersection));
  EXPECT_TRUE(std::ranges::equal(expected_removed, difference));
}

TEST_F(PostingSequencesFixture, IntersectWideUnionSkipsGapsAndKeepsEachCandidateOnce) {
  // Arrange
  std::vector<uint32_t> alternating_deltas;
  for (uint32_t i = 0; i < 160; ++i) {
    alternating_deltas.push_back(3 * (i / 2) + i % 2);
  }
  const auto matches = make_matches({alternating_deltas, {1, 5, 110, 120, 150, 903}, {0, 23, 110, 250}});
  std::vector<uint32_t> candidates{110, 120, 150, 250, 900};
  const std::vector<uint32_t> expected{110, 120, 150, 250};
  MatchesMerger merger;

  // Act
  const auto result = merger.intersect(SeriesIdSpan(candidates), matches);

  // Assert
  EXPECT_TRUE(std::ranges::equal(expected, result));
}

}  // namespace
