// Shard.UnloadUnusedSeriesData runs the Unloader in three steps:
//   shared lock:    create_snapshot() remembers (ls_id, chunk_id = open chunk index, trim_bytes) per series
//   no lock:        the snapshot is written to disk; commits, queries and MergeOutOfOrderChunks keep running
//   exclusive lock: the snapshot is indexed, then unload() trims trim_bytes from chunk #chunk_id
// These tests change one series inside that window the way a commit or an outdated merge does. A chunk holds at most
// 4 samples here, so a handful of samples is enough to finalize or split one. The pin logic of unload() alone is covered
// in unloader_tests.cpp, the pin set by the merge in outdated_chunk_merger_tests.cpp.

#include <gtest/gtest.h>

#include <initializer_list>
#include <vector>

#include "bare_bones/bit.h"
#include "bare_bones/streams.h"
#include "series_data/data_storage.h"
#include "series_data/decoder.h"
#include "series_data/encoder.h"
#include "series_data/outdated_chunk_merger.h"
#include "series_data/unloading/loader.h"
#include "series_data/unloading/unloader.h"

namespace {

using series_data::Decoder;
using series_data::EncodingType;
using series_data::OutdatedChunkMerger;
using series_data::chunk::DataChunk;
using series_data::encoder::Sample;
using series_data::encoder::SampleList;
using series_data::unloading::get_chunk_stream;
using series_data::unloading::Loader;
using series_data::unloading::Unloader;

class UnloadWindowFixture : public testing::Test {
 protected:
  static constexpr uint8_t kSamplesPerChunk = 4;

  using Storage = series_data::DataStorage<>;
  using Encoder = series_data::Encoder<Storage, kSamplesPerChunk>;
  using Snapshot = BareBones::ShrinkedToFitOStringStream;

  Storage storage_;
  Encoder encoder_{storage_};
  OutdatedChunkMerger<Encoder> merger_{encoder_};
  Unloader<> unloader_{storage_};
  Snapshot earlier_snapshot_;
  Snapshot snapshot_;

  // The Loader part of Shard.LoadAndQuerySeriesData: it reads every indexed snapshot, in the order they were taken.
  void load(uint32_t ls_id, std::initializer_list<const Snapshot*> snapshots) {
    const std::vector<uint32_t> ls_ids{ls_id};
    Loader loader(storage_, ls_ids, ls_ids.size());
    for (const auto* snapshot : snapshots) {
      loader.load_next(snapshot->span<uint8_t>());
    }
    loader.load_finalize<Encoder>();
  }

  [[nodiscard]] EncodingType open_chunk_encoding(uint32_t ls_id) const { return storage_.open_chunks[ls_id].encoding_state.encoding_type; }

  [[nodiscard]] uint32_t open_chunk_stream_bits(uint32_t ls_id) {
    return get_chunk_stream<DataChunk::Type::kOpen>(storage_, storage_.open_chunks[ls_id]).size_in_bits();
  }

  [[nodiscard]] SampleList decode_series(uint32_t ls_id) const {
    SampleList samples;
    Decoder::decode_series(storage_, ls_id, [&samples](const Sample& sample) { samples.emplace_back(sample); });
    return samples;
  }
};

// The merge re-encodes the open chunk into a new stream, so the bytes of the snapshot are no longer its prefix.
TEST_F(UnloadWindowFixture, MergeRewritingOpenChunkBetweenSnapshotAndUnloadKeepsSeriesLoaded) {
  // Arrange
  encoder_.encode(0, 10, 1.0);
  encoder_.encode(0, 20, 2.0);
  encoder_.encode(0, 30, 3.0);
  ASSERT_EQ(EncodingType::kAscInteger, open_chunk_encoding(0));

  // Act
  unloader_.create_snapshot(snapshot_);
  encoder_.encode(0, 25, 2.0);
  merger_.merge();
  unloader_.unload();

  // Assert
  ASSERT_FALSE(storage_.unloaded_series_bitmap.is_set(0));
  EXPECT_EQ((SampleList{{10, 1.0}, {20, 2.0}, {25, 2.0}, {30, 3.0}}), decode_series(0));
}

// The merge splits the finalized chunk in two, so the chunk_id of the snapshot now points at the second half of it
// instead of the open chunk.
TEST_F(UnloadWindowFixture, MergeSplittingFinalizedChunkBetweenSnapshotAndUnloadKeepsSeriesLoaded) {
  // Arrange
  encoder_.encode(0, 10, 1.0);
  encoder_.encode(0, 20, 2.0);
  encoder_.encode(0, 30, 3.0);
  encoder_.encode(0, 40, 4.0);
  encoder_.encode(0, 50, 7.0);
  encoder_.encode(0, 60, 8.0);
  encoder_.encode(0, 70, 9.0);
  ASSERT_EQ(EncodingType::kAscInteger, open_chunk_encoding(0));

  // Act
  unloader_.create_snapshot(snapshot_);
  encoder_.encode(0, 5, 0.0);
  encoder_.encode(0, 42, 5.0);
  encoder_.encode(0, 44, 6.0);
  merger_.merge();
  unloader_.unload();

  // Assert
  EXPECT_EQ(2U, storage_.get_open_chunk_index(0));
  ASSERT_FALSE(storage_.unloaded_series_bitmap.is_set(0));
  EXPECT_EQ((SampleList{{5, 0.0}, {10, 1.0}, {20, 2.0}, {30, 3.0}, {40, 4.0}, {42, 5.0}, {44, 6.0}, {50, 7.0}, {60, 8.0}, {70, 9.0}}), decode_series(0));
}

// An append needs no pin: the fifth sample finalizes the open chunk under the same index and with the same stream.
TEST_F(UnloadWindowFixture, AppendFinalizingOpenChunkBetweenSnapshotAndUnloadKeepsSnapshotValid) {
  // Arrange
  encoder_.encode(0, 10, 1.0);
  encoder_.encode(0, 20, 2.0);
  encoder_.encode(0, 30, 3.0);
  encoder_.encode(0, 40, 4.0);

  // Act
  unloader_.create_snapshot(snapshot_);
  encoder_.encode(0, 50, 5.0);
  unloader_.unload();
  const bool unloaded = storage_.unloaded_series_bitmap.is_set(0);
  load(0, {&snapshot_});

  // Assert
  EXPECT_EQ(1U, storage_.get_open_chunk_index(0));
  EXPECT_TRUE(unloaded);
  EXPECT_EQ((SampleList{{10, 1.0}, {20, 2.0}, {30, 3.0}, {40, 4.0}, {50, 5.0}}), decode_series(0));
}

// An append needs no pin: the switch from kAscInteger to kAscIntegerThenValuesGorilla keeps the stream prefix.
TEST_F(UnloadWindowFixture, AppendSwitchingEncodingBetweenSnapshotAndUnloadKeepsSnapshotValid) {
  // Arrange
  encoder_.encode(0, 10, 1.0);
  encoder_.encode(0, 20, 2.0);
  encoder_.encode(0, 30, 3.0);

  // Act
  unloader_.create_snapshot(snapshot_);
  encoder_.encode(0, 40, 2.5);
  unloader_.unload();
  const bool unloaded = storage_.unloaded_series_bitmap.is_set(0);
  load(0, {&snapshot_});

  // Assert
  EXPECT_EQ(EncodingType::kAscIntegerThenValuesGorilla, open_chunk_encoding(0));
  EXPECT_TRUE(unloaded);
  EXPECT_EQ((SampleList{{10, 1.0}, {20, 2.0}, {30, 3.0}, {40, 2.5}}), decode_series(0));
}

// A series that an earlier cycle has unloaded is trimmed again even if a query pins it inside the window: its load comes
// after unload() and reads both snapshots, so bytes left in the stream would come back twice.
TEST_F(UnloadWindowFixture, UnloadedSeriesPinnedBetweenSnapshotAndUnloadIsTrimmedAndLoadsFromBothSnapshots) {
  // Arrange
  encoder_.encode(0, 10, 1.0);
  encoder_.encode(0, 20, 2.0);
  encoder_.encode(0, 30, 3.0);
  unloader_.create_snapshot(earlier_snapshot_);
  unloader_.unload();
  encoder_.encode(0, 40, 100.0);
  ASSERT_LE(BareBones::Bit::kByteBits, open_chunk_stream_bits(0));

  // Act
  unloader_.create_snapshot(snapshot_);
  storage_.pinned_series_bitmap.set(0);
  unloader_.unload();
  const uint32_t stream_bits_after_unload = open_chunk_stream_bits(0);
  load(0, {&earlier_snapshot_, &snapshot_});

  // Assert
  EXPECT_GT(BareBones::Bit::kByteBits, stream_bits_after_unload);
  EXPECT_EQ((SampleList{{10, 1.0}, {20, 2.0}, {30, 3.0}, {40, 100.0}}), decode_series(0));
}

TEST_F(UnloadWindowFixture, OpenChunkBeyondSnapshotOrdinalRangeStaysResident) {
  // The snapshot descriptor can represent index 255, but narrowing 256
  // would trim a prefix of the first finalized chunk.
  for (uint32_t t = 1; t <= (Storage::kLastSnapshotChunk + 1) * kSamplesPerChunk + 3; ++t) {
    encoder_.encode(0, t, t);
  }
  ASSERT_EQ(Storage::kLastSnapshotChunk + 1, storage_.get_open_chunk_index(0));
  ASSERT_GE(open_chunk_stream_bits(0), BareBones::Bit::kByteBits);
  const auto before = decode_series(0);

  unloader_.create_snapshot(snapshot_);
  unloader_.unload();

  EXPECT_FALSE(storage_.unloaded_series_bitmap.is_set(0));
  EXPECT_EQ(before, decode_series(0));
}

}  // namespace
