#include <gtest/gtest.h>

#include "bare_bones/streams.h"
#include "series_data/data_storage.h"
#include "series_data/encoder.h"
#include "series_data/unloading/unloader.h"

namespace {

using series_data::Decoder;
using series_data::chunk::DataChunk;
using series_data::unloading::Unloader;
using std::operator""sv;

class UnloaderFixture : public ::testing::Test {
 protected:
  static constexpr auto kEmptySnapshot = "\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"sv;

  series_data::DataStorage<> storage_;
  series_data::Encoder<> encoder_{storage_};
  Unloader<> unloader_{storage_};
  BareBones::ShrinkedToFitOStringStream stream_;
};

TEST_F(UnloaderFixture, EmptyDataStorage) {
  // Arrange

  // Act
  unloader_.create_snapshot(stream_);
  unloader_.unload();

  // Assert
  EXPECT_EQ(stream_.view(), kEmptySnapshot);
  EXPECT_EQ(0U, storage_.unloaded_series_bitmap.popcount());
}

TEST_F(UnloaderFixture, NoUnloadableSeries) {
  // Arrange
  encoder_.encode(0, 1, 1.0);
  encoder_.encode(1, 1, -1.0);

  encoder_.encode(2, 1, 1.1);

  encoder_.encode(3, 1, 1.0);
  encoder_.encode(3, 1, 1.1);

  // Act
  unloader_.create_snapshot(stream_);
  unloader_.unload();

  // Assert
  EXPECT_EQ(stream_.view(), kEmptySnapshot);
  EXPECT_EQ(0U, storage_.unloaded_series_bitmap.popcount());
}

TEST_F(UnloaderFixture, DontUnloadPinnedSeries) {
  // Arrange
  encoder_.encode(0, 1, 1.0);
  encoder_.encode(0, 2, 2.0);
  encoder_.encode(0, 3, 3.0);

  storage_.pinned_series_bitmap.set(0);

  // Act
  unloader_.create_snapshot(stream_);
  unloader_.unload();

  // Assert
  EXPECT_EQ(stream_.view(), kEmptySnapshot);
  EXPECT_EQ(0U, storage_.unloaded_series_bitmap.popcount());
}

TEST_F(UnloaderFixture, CreateSnapshotLeavesStorageUntouched) {
  // Arrange
  encoder_.encode(0, 1, 1.0);
  encoder_.encode(0, 2, 2.0);
  encoder_.encode(0, 3, 3.0);

  const auto& encoder_stream = storage_.get_asc_integer_stream<DataChunk::Type::kOpen>(storage_.open_chunks[0].encoder.external_index);
  const uint32_t chunk_stream_size = encoder_stream.size_in_bits();

  // Act
  unloader_.create_snapshot(stream_);

  // Assert
  EXPECT_NE(stream_.view(), kEmptySnapshot);
  EXPECT_EQ(chunk_stream_size, encoder_stream.size_in_bits());
  EXPECT_EQ(0U, storage_.unloaded_series_bitmap.popcount());
}

// A query or the out-of-order merge between create_snapshot and unload() pins the series, and it may have been rewritten.
TEST_F(UnloaderFixture, DontUnloadSeriesPinnedAfterCreateSnapshot) {
  // Arrange
  encoder_.encode(0, 1, 1.0);
  encoder_.encode(0, 2, 2.0);
  encoder_.encode(0, 3, 3.0);

  const auto& encoder_stream = storage_.get_asc_integer_stream<DataChunk::Type::kOpen>(storage_.open_chunks[0].encoder.external_index);
  const uint32_t chunk_stream_size = encoder_stream.size_in_bits();

  // Act
  unloader_.create_snapshot(stream_);
  storage_.pinned_series_bitmap.set(0);
  unloader_.unload();

  // Assert
  EXPECT_EQ(chunk_stream_size, encoder_stream.size_in_bits());
  EXPECT_EQ(0U, storage_.unloaded_series_bitmap.popcount());
}

// A series unloaded by an earlier cycle and queried in the window is loaded after unload(), from this snapshot too,
// so it is trimmed even though it is pinned.
TEST_F(UnloaderFixture, UnloadPreviouslyUnloadedSeriesPinnedAfterCreateSnapshot) {
  // Arrange
  encoder_.encode(0, 1, 1.0);
  encoder_.encode(0, 2, 2.0);
  encoder_.encode(0, 3, 3.0);
  storage_.unloaded_series_bitmap.set(0);

  const auto& encoder_stream = storage_.get_asc_integer_stream<DataChunk::Type::kOpen>(storage_.open_chunks[0].encoder.external_index);
  const uint32_t chunk_stream_size = encoder_stream.size_in_bits();

  // Act
  unloader_.create_snapshot(stream_);
  storage_.pinned_series_bitmap.set(0);
  unloader_.unload();

  // Assert
  EXPECT_EQ(chunk_stream_size % 8, encoder_stream.size_in_bits());
  EXPECT_TRUE(storage_.unloaded_series_bitmap.is_set(0));
}

class UnloaderTestFixture : public ::testing::Test {
 protected:
  series_data::DataStorage<> storage_;
  series_data::Encoder<> encoder_{storage_};
  Unloader<> unloader_{storage_};
  BareBones::ShrinkedToFitOStringStream stream_;
};

class UnloaderSelectionTestFixture : public UnloaderTestFixture {
 protected:
  void SetUp() override {
    encoder_.encode(0, 1, 0.0);
    encoder_.encode(0, 2, 0.0);
    encoder_.encode(0, 3, 0.0);
    encoder_.encode(0, 4, 0.0);
    encoder_.encode(0, 5, 0.0);

    encoder_.encode(1, 1, 1.0);
    encoder_.encode(1, 2, 1.0);
    encoder_.encode(1, 3, 1.0);
    encoder_.encode(1, 4, 1.0);
    encoder_.encode(1, 5, 1.0);

    encoder_.encode(2, 1, 1.0);
    encoder_.encode(2, 2, 2.0);
    encoder_.encode(2, 3, 3.0);
    encoder_.encode(2, 4, 4.0);
    encoder_.encode(2, 5, 5.0);

    encoder_.encode(3, 1, 6.0);
    encoder_.encode(3, 2, 7.0);
    encoder_.encode(3, 3, 8.0);
    encoder_.encode(3, 4, 9.0);
    encoder_.encode(3, 5, 10.0);
  }
};

TEST_F(UnloaderTestFixture, UnloadOpenChunk) {
  // Arrange
  encoder_.encode(0, 1, 1.0);
  encoder_.encode(0, 2, 2.0);
  encoder_.encode(0, 3, 3.0);
  encoder_.encode(0, 4, 4.0);
  encoder_.encode(0, 5, 5.0);

  const uint32_t chunk_stream_size_in_bits =
      storage_.get_asc_integer_stream<DataChunk::Type::kOpen>(storage_.open_chunks[0].encoder.external_index).size_in_bits();
  // Act
  unloader_.create_snapshot(stream_);
  unloader_.unload();

  // Assert
  ASSERT_EQ(chunk_stream_size_in_bits % 8,
            storage_.get_asc_integer_stream<DataChunk::Type::kOpen>(storage_.open_chunks[0].encoder.external_index).size_in_bits());
  ASSERT_EQ(1U, storage_.unloaded_series_bitmap.popcount());
  ASSERT_TRUE(storage_.unloaded_series_bitmap.is_set(0));
}

TEST_F(UnloaderSelectionTestFixture, UnloadAfterQuery) {
  // Arrange
  storage_.pinned_series_bitmap.set({0, 1, 3});
  const uint32_t chunk_stream_size_in_bits =
      storage_.get_asc_integer_stream<DataChunk::Type::kOpen>(storage_.open_chunks[2].encoder.external_index).size_in_bits();
  // Act
  unloader_.create_snapshot(stream_);
  unloader_.unload();

  // Assert
  ASSERT_EQ(chunk_stream_size_in_bits % 8,
            storage_.get_asc_integer_stream<DataChunk::Type::kOpen>(storage_.open_chunks[2].encoder.external_index).size_in_bits());
  ASSERT_EQ(1U, storage_.unloaded_series_bitmap.popcount());
  ASSERT_TRUE(storage_.unloaded_series_bitmap.is_set(2));
}

// A series that holds data always keeps an initialized open chunk, and its timestamps stay readable;
// the rationale is on OpenChunkContractTestFixture in encoder_tests.cpp. Unloading trims the value
// stream of a chunk, so it must leave both the chunk itself and the timestamp stream alone — otherwise
// the head time bounds would lose the unloaded data.
TEST_F(UnloaderFixture, UnloadingLeavesTheSeriesWithAnOpenChunkAndItsTimeBounds) {
  // Arrange
  encoder_.encode(0, 1, 1.0);
  encoder_.encode(0, 2, 2.0);
  encoder_.encode(0, 3, 3.0);

  const auto time_interval_before_unload = Decoder::get_time_interval(storage_);

  // Act
  unloader_.create_snapshot(stream_);
  unloader_.unload();

  // Assert
  ASSERT_EQ(1U, storage_.unloaded_series_bitmap.popcount());
  EXPECT_FALSE(storage_.open_chunks[0].is_empty());
  EXPECT_EQ((PromPP::Primitives::TimeInterval{.min = 1, .max = 3}), time_interval_before_unload);
  EXPECT_EQ(time_interval_before_unload, Decoder::get_time_interval(storage_));
}

}  // namespace
