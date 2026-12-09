#include <gtest/gtest.h>

#include <string>

#include "bare_bones/bit.h"
#include "primitives/label_set.h"
#include "series_data/encoder.h"
#include "series_data/outdated_chunk_merger.h"
#include "series_index/queried_series.h"
#include "series_index/queryable_encoding_bimap.h"
#include "status.h"

namespace {

using QueryableEncodingBimap = series_index::QueryableEncodingBimap<BareBones::Vector>;
using head::StatusGetterLSS;
using PromPP::Primitives::LabelViewSet;
using DataStorage = series_data::DataStorage<>;
using series_data::Encoder;
using QuerySource = series_index::QueriedSeries::Source;

using Status = head::Status<std::string_view, std::vector>;

class StatusFixture : public ::testing::Test {
 protected:
  static constexpr size_t kTopItemsCount = 10;

  QueryableEncodingBimap lss_;
  DataStorage storage_;

  [[nodiscard]] Status get_status() const {
    Status status;
    StatusGetterLSS<QueryableEncodingBimap, Status>{lss_, kTopItemsCount}.get(status);
    status.min_max_timestamp = series_data::Decoder::get_time_interval(storage_);
    status.chunk_count = storage_.chunks().non_empty_chunk_count();
    return status;
  }

  [[nodiscard]] static Status get_lss_counts(const QueryableEncodingBimap& lss) {
    Status status;
    StatusGetterLSS<QueryableEncodingBimap, Status>{lss, 0}.get(status);
    return status;
  }
};

TEST_F(StatusFixture, EmptyLssAndStorage) {
  // Arrange

  // Act
  const auto status = get_status();

  // Assert
  EXPECT_EQ(Status{}, status);
}

TEST_F(StatusFixture, SeriesCountsForEmptyLss) {
  // Act
  const auto status = get_lss_counts(lss_);

  // Assert
  EXPECT_EQ(Status{}, status);
}

TEST_F(StatusFixture, SeriesCountsForCopiedLss) {
  // Arrange
  constexpr uint32_t kFirstSeriesInSecondWord = BareBones::Bit::kUint64Bits;
  constexpr uint32_t kSeriesCount = kFirstSeriesInSecondWord + 1;
  for (uint32_t id = 0; id < kSeriesCount; ++id) {
    const auto value = std::to_string(id);
    lss_.find_or_emplace(LabelViewSet{{"id", value}});
  }
  lss_.build_deferred_indexes();

  QueryableEncodingBimap copied_lss;
  BareBones::Vector<uint32_t> copied_to_source_ids;
  series_index::QueryableEncodingBimapCopier copier(lss_, lss_.sorting_index(), lss_.added_series(), copied_lss, copied_to_source_ids);
  copier.copy_added_series_and_build_indexes();

  // Act
  const auto copied_status = get_lss_counts(copied_lss);
  copied_lss.mark_active_atomic(0);
  copied_lss.mark_active_atomic(0);
  copied_lss.mark_active_atomic(kFirstSeriesInSecondWord);
  const auto marked_status = get_lss_counts(copied_lss);

  // Assert
  EXPECT_EQ((Status{.num_lss_series = kSeriesCount}), copied_status);
  EXPECT_EQ((Status{.num_series = 2, .num_lss_series = kSeriesCount}), marked_status);
}

TEST_F(StatusFixture, FinalizedChunk) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(0, 1, 1.0);
  encoder.encode(0, 2, 1.0);
  encoder.encode(0, 3, 1.0);

  // Act
  const auto status = get_status();

  // Assert
  EXPECT_EQ((Status{.min_max_timestamp = {.min = 1, .max = 3}, .chunk_count = 2}), status);
}

TEST_F(StatusFixture, FinalizedTimestreamChunk) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(0, 1, 1.0);
  encoder.encode(1, 1, 1.0);
  encoder.encode(0, 2, 1.0);
  encoder.encode(1, 2, 1.0);
  encoder.encode(0, 3, 1.0);

  // Act
  const auto status = get_status();

  // Assert
  EXPECT_EQ((Status{.min_max_timestamp = {.min = 1, .max = 3}, .chunk_count = 3}), status);
}

TEST_F(StatusFixture, OpenedChunk) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(0, 1, 1.0);
  encoder.encode(1, 2, 1.0);
  encoder.encode(2, 3, 1.0);

  // Act
  const auto status = get_status();

  // Assert
  EXPECT_EQ((Status{.min_max_timestamp = {.min = 1, .max = 3}, .chunk_count = 3}), status);
}

TEST_F(StatusFixture, EmptyChunk) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(5, 1, 1.0);

  // Act
  const auto status = get_status();

  // Assert
  EXPECT_EQ((Status{.min_max_timestamp = {.min = 1, .max = 1}, .chunk_count = 1}), status);
}

TEST_F(StatusFixture, UnmergedOutdatedSampleIsNotCovered) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(0, 10, 1.0);
  encoder.encode(0, 20, 1.0);
  encoder.encode(0, 30, 1.0);
  encoder.encode(0, 5, 1.0);

  // Act
  const auto status = get_status();

  // Assert
  EXPECT_EQ((PromPP::Primitives::TimeInterval{.min = 10, .max = 30}), status.min_max_timestamp);
}

TEST_F(StatusFixture, OutdatedSampleIsCoveredAfterMerge) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(0, 10, 1.0);
  encoder.encode(0, 20, 1.0);
  encoder.encode(0, 30, 1.0);
  encoder.encode(0, 5, 1.0);
  series_data::OutdatedChunkMerger{encoder}.merge();

  // Act
  const auto status = get_status();

  // Assert
  EXPECT_EQ((PromPP::Primitives::TimeInterval{.min = 5, .max = 30}), status.min_max_timestamp);
}

}  // namespace
