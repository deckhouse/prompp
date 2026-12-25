#include <gtest/gtest.h>

#include <string>
#include <string_view>
#include <vector>

#include "bare_bones/bit.h"
#include "primitives/label_set.h"
#include "series_data/encoder.h"
#include "series_data/outdated_chunk_merger.h"
#include "series_index/queryable_encoding_bimap.h"
#include "status.h"

namespace {

using QueryableEncodingBimap = series_index::QueryableEncodingBimap<BareBones::Vector>;
using head::DataStorageStatus;
using head::LSSStatusGetter;
using head::SeriesCounts;
using PromPP::Primitives::LabelViewSet;
using DataStorage = series_data::DataStorage<>;
using series_data::Encoder;

using LSSStatus = head::LSSStatus<std::string_view, std::vector>;

class LSSStatusFixture : public ::testing::Test {
 protected:
  QueryableEncodingBimap lss_;

  [[nodiscard]] LSSStatus get_lss_status(size_t limit) const {
    LSSStatus status;
    LSSStatusGetter<QueryableEncodingBimap, LSSStatus>{lss_, limit}.get(status);
    return status;
  }
};

class DataStorageStatusFixture : public ::testing::Test {
 protected:
  DataStorage storage_;
};

TEST_F(LSSStatusFixture, EmptyLss) {
  // Act
  const auto status = get_lss_status(10);

  // Assert
  EXPECT_EQ(LSSStatus{}, status);
}

TEST_F(LSSStatusFixture, ZeroLimitOmitsLabelStatistics) {
  // Arrange
  lss_.find_or_emplace(LabelViewSet{{"id", "1"}});
  lss_.build_deferred_indexes();

  // Act
  const auto status = get_lss_status(0);

  // Assert
  EXPECT_EQ((LSSStatus{.num_series = 1}), status);
}

TEST_F(LSSStatusFixture, SeriesCountsForEmptyLss) {
  // Act
  const auto status = head::get_series_counts(lss_);

  // Assert
  EXPECT_EQ(SeriesCounts{}, status);
}

TEST_F(LSSStatusFixture, SeriesCountsForCopiedLss) {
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
  const auto copied_status = head::get_series_counts(copied_lss);
  copied_lss.mark_active_atomic(0);
  copied_lss.mark_active_atomic(0);
  copied_lss.mark_active_atomic(kFirstSeriesInSecondWord);
  const auto marked_status = head::get_series_counts(copied_lss);

  // Assert
  EXPECT_EQ((SeriesCounts{.num_series = kSeriesCount, .active_num_series = 0}), copied_status);
  EXPECT_EQ((SeriesCounts{.num_series = kSeriesCount, .active_num_series = 2}), marked_status);
}

TEST_F(DataStorageStatusFixture, EmptyDataStorage) {
  // Act
  const auto status = head::get_data_storage_status(storage_);

  // Assert
  EXPECT_EQ(DataStorageStatus{}, status);
}

TEST_F(DataStorageStatusFixture, FinalizedChunk) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(0, 1, 1.0);
  encoder.encode(0, 2, 1.0);
  encoder.encode(0, 3, 1.0);

  // Act
  const auto status = head::get_data_storage_status(storage_);

  // Assert
  EXPECT_EQ((DataStorageStatus{.time_interval = {.min = 1, .max = 3}, .chunk_count = 2}), status);
}

TEST_F(DataStorageStatusFixture, FinalizedTimestreamChunk) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(0, 1, 1.0);
  encoder.encode(1, 1, 1.0);
  encoder.encode(0, 2, 1.0);
  encoder.encode(1, 2, 1.0);
  encoder.encode(0, 3, 1.0);

  // Act
  const auto status = head::get_data_storage_status(storage_);

  // Assert
  EXPECT_EQ((DataStorageStatus{.time_interval = {.min = 1, .max = 3}, .chunk_count = 3}), status);
}

TEST_F(DataStorageStatusFixture, OpenedChunk) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(0, 1, 1.0);
  encoder.encode(1, 2, 1.0);
  encoder.encode(2, 3, 1.0);

  // Act
  const auto status = head::get_data_storage_status(storage_);

  // Assert
  EXPECT_EQ((DataStorageStatus{.time_interval = {.min = 1, .max = 3}, .chunk_count = 3}), status);
}

TEST_F(DataStorageStatusFixture, EmptyChunk) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(5, 1, 1.0);

  // Act
  const auto status = head::get_data_storage_status(storage_);

  // Assert
  EXPECT_EQ((DataStorageStatus{.time_interval = {.min = 1, .max = 1}, .chunk_count = 1}), status);
}

TEST_F(DataStorageStatusFixture, UnmergedOutdatedSampleIsNotCovered) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(0, 10, 1.0);
  encoder.encode(0, 20, 1.0);
  encoder.encode(0, 30, 1.0);
  encoder.encode(0, 5, 1.0);

  // Act
  const auto status = head::get_data_storage_status(storage_);

  // Assert
  EXPECT_EQ((PromPP::Primitives::TimeInterval{.min = 10, .max = 30}), status.time_interval);
}

TEST_F(DataStorageStatusFixture, OutdatedSampleIsCoveredAfterMerge) {
  // Arrange
  Encoder<DataStorage, 2> encoder{storage_};
  encoder.encode(0, 10, 1.0);
  encoder.encode(0, 20, 1.0);
  encoder.encode(0, 30, 1.0);
  encoder.encode(0, 5, 1.0);
  series_data::OutdatedChunkMerger{encoder}.merge();

  // Act
  const auto status = head::get_data_storage_status(storage_);

  // Assert
  EXPECT_EQ((PromPP::Primitives::TimeInterval{.min = 5, .max = 30}), status.time_interval);
}

}  // namespace
