// Shard.UnloadUnusedSeriesData runs the Unloader in three steps:
//   shared lock:    create_snapshot() remembers (ls_id, chunk_id = open chunk index, trim_bytes) per series
//   no lock:        the snapshot is written to disk; commits and MergeOutOfOrderChunks keep running
//   exclusive lock: the snapshot is indexed, then unload() trims trim_bytes from chunk #chunk_id
// These tests change the storage inside that window the way a commit, an outdated merge or a query with a load does,
// and check against a reference storage that gets the same samples and is never unloaded.

#include <gtest/gtest.h>

#include <algorithm>
#include <deque>
#include <numeric>
#include <random>
#include <set>
#include <vector>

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
using series_data::encoder::SampleList;
using series_data::unloading::Loader;
using series_data::unloading::Unloader;

using Storage = series_data::DataStorage<>;
using Snapshot = BareBones::ShrinkedToFitOStringStream;

constexpr int64_t kStep = 15'000;

SampleList decode_series(const Storage& storage, uint32_t ls_id) {
  SampleList samples;
  for (const auto& chunk_data : storage.chunks(ls_id)) {
    Decoder::create_decode_iterator(chunk_data, [&samples](auto&& begin, auto&& end) {
      for (auto it = begin; it != end; ++it) {
        samples.emplace_back(*it);
      }
    });
  }
  return samples;
}

class UnloadWindowFixture : public testing::Test {
 protected:
  Storage storage_;
  series_data::Encoder<> encoder_{storage_};
  OutdatedChunkMerger<series_data::Encoder<>> merger_{encoder_};
  Unloader<> unloader_{storage_};

  Storage reference_;
  series_data::Encoder<> reference_encoder_{reference_};
  OutdatedChunkMerger<series_data::Encoder<>> reference_merger_{reference_encoder_};

  void encode(uint32_t ls_id, int64_t timestamp, double value) {
    encoder_.encode(ls_id, timestamp, value);
    reference_encoder_.encode(ls_id, timestamp, value);
  }

  void merge() {
    merger_.merge();
    reference_merger_.merge();
  }

  [[nodiscard]] uint32_t finalized_count(uint32_t ls_id) const { return storage_.get_open_chunk_index(ls_id); }

  // What Shard.LoadAndQuerySeriesData does for the given series: a Loader over every indexed snapshot, in order.
  // Only the first indexed_count snapshots are indexed; the rest are still being written.
  void load(const std::vector<uint32_t>& ls_ids, const std::deque<Snapshot>& snapshots, size_t indexed_count) {
    Loader loader(storage_, ls_ids, ls_ids.size());
    for (size_t i = 0; i < indexed_count; ++i) {
      loader.load_next(snapshots[i].span<uint8_t>());
    }
    loader.load_finalize();
  }

  void load_all(const std::deque<Snapshot>& snapshots, size_t indexed_count) {
    std::vector<uint32_t> ls_ids(storage_.open_chunks.size());
    std::iota(ls_ids.begin(), ls_ids.end(), 0);
    load(ls_ids, snapshots, indexed_count);
  }

  void expect_matches_reference() {
    // Merge outdated samples that came after the last periodic merge; the Loader has merged those of loaded series.
    merge();
    ASSERT_EQ(reference_.open_chunks.size(), storage_.open_chunks.size());
    for (uint32_t ls_id = 0; ls_id < storage_.open_chunks.size(); ++ls_id) {
      ASSERT_FALSE(storage_.unloaded_series_bitmap.is_set(ls_id)) << "ls_id " << ls_id;
      const auto expected = decode_series(reference_, ls_id);
      const auto actual = decode_series(storage_, ls_id);
      size_t first_mismatch = 0;
      while (first_mismatch < std::min(expected.size(), actual.size()) && expected[first_mismatch] == actual[first_mismatch]) {
        ++first_mismatch;
      }
      ASSERT_TRUE(first_mismatch == expected.size() && expected.size() == actual.size())
          << "ls_id " << ls_id << ": expected " << expected.size() << " samples, got " << actual.size() << ", first mismatch at " << first_mismatch
          << (first_mismatch < expected.size() ? " expected ts=" + std::to_string(expected[first_mismatch].timestamp) : std::string{})
          << (first_mismatch < actual.size() ? " actual ts=" + std::to_string(actual[first_mismatch].timestamp) : std::string{});
    }
  }
};

// Series 0: hour 1 is a uint32 constant chunk, hour 2 an unloadable gorilla chunk. While the snapshot is written,
// outdated samples land in hour 1 and the merge splits the 240-sample constant chunk in two, so the snapshot's chunk_id
// now points at a constant chunk, whose external_index union holds the constant (1000), not a stream index. The merge
// pins the series, so unload() leaves it alone.
TEST_F(UnloadWindowFixture, MergeSplittingFinalizedChunkBetweenSnapshotAndUnloadPinsSeries) {
  // Arrange
  for (uint32_t ls_id = 1; ls_id <= 3; ++ls_id) {
    for (uint32_t i = 0; i < 300; ++i) {
      encode(ls_id, (i + 1) * kStep, 0.5 + static_cast<double>(i % 7) * 1.3);
    }
  }
  std::mt19937 rng(42);
  for (uint32_t i = 0; i < 240; ++i) {
    encode(0, (i + 1) * kStep, 1000.0);
  }
  for (uint32_t i = 240; i < 340; ++i) {
    encode(0, (i + 1) * kStep, std::uniform_real_distribution<double>(0, 1e6)(rng));
  }
  ASSERT_EQ(1U, finalized_count(0));
  ASSERT_EQ(EncodingType::kValuesGorilla, storage_.open_chunks[0].encoding_state.encoding_type);

  std::deque<Snapshot> snapshots(1);

  // Act
  unloader_.create_snapshot(snapshots.back());
  for (uint32_t i = 0; i < 5; ++i) {
    encode(0, (i + 1) * kStep + 7, 1000.0);
  }
  merge();
  unloader_.unload();

  // Assert
  EXPECT_EQ(2U, finalized_count(0));
  EXPECT_TRUE(storage_.pinned_series_bitmap.is_set(0));
  EXPECT_FALSE(storage_.unloaded_series_bitmap.is_set(0));
  load_all(snapshots, snapshots.size());
  expect_matches_reference();
}

// Same window, but the outdated samples land in the open gorilla chunk, which the merge re-encodes.
TEST_F(UnloadWindowFixture, MergeRewritingOpenChunkBetweenSnapshotAndUnloadPinsSeries) {
  // Arrange
  std::mt19937 rng(7);
  for (uint32_t i = 0; i < 100; ++i) {
    encode(0, (i + 1) * kStep, std::uniform_real_distribution<double>(0, 1e6)(rng));
  }
  std::deque<Snapshot> snapshots(1);

  // Act
  unloader_.create_snapshot(snapshots.back());
  for (uint32_t i = 0; i < 50; ++i) {
    encode(0, (i + 1) * kStep + 3, std::uniform_real_distribution<double>(0, 1e6)(rng));
  }
  merge();
  unloader_.unload();

  // Assert
  EXPECT_TRUE(storage_.pinned_series_bitmap.is_set(0));
  EXPECT_FALSE(storage_.unloaded_series_bitmap.is_set(0));
  load_all(snapshots, snapshots.size());
  expect_matches_reference();
}

// Appends in the window, including the 240th sample that finalizes the open chunk and a switch from kAscInteger to
// kAscIntegerThenValuesGorilla, keep the chunk index and the stream prefix the snapshot refers to.
TEST_F(UnloadWindowFixture, AppendsAndFinalizationBetweenSnapshotAndUnload) {
  // Arrange
  for (uint32_t i = 0; i < 230; ++i) {
    encode(0, (i + 1) * kStep, static_cast<double>(i));  // kAscInteger
    encode(1, (i + 1) * kStep, static_cast<double>(i) + 0.25);
  }
  ASSERT_EQ(EncodingType::kAscInteger, storage_.open_chunks[0].encoding_state.encoding_type);
  std::deque<Snapshot> snapshots(1);

  // Act
  unloader_.create_snapshot(snapshots.back());
  encode(0, 231 * kStep, 0.5);  // switches series 0 to kAscIntegerThenValuesGorilla
  for (uint32_t i = 231; i < 250; ++i) {
    encode(0, (i + 1) * kStep, static_cast<double>(i));
    encode(1, (i + 1) * kStep, static_cast<double>(i) + 0.25);
  }
  merge();
  unloader_.unload();

  // Assert
  EXPECT_EQ(1U, finalized_count(0));
  EXPECT_EQ(1U, finalized_count(1));
  load_all(snapshots, snapshots.size());
  expect_matches_reference();
}

// A query in the window pins the series. Its load is a no-op, whether it comes before or after unload(), since the series
// is not unloaded yet; the merge in the window may then rewrite it, so unload() must leave it alone.
TEST_F(UnloadWindowFixture, SeriesQueriedInWindowIsNotTrimmed) {
  for (const bool load_before_unload : {true, false}) {
    SCOPED_TRACE(load_before_unload ? "load before unload" : "load after unload");
    // Arrange
    Storage storage;
    series_data::Encoder<> encoder{storage};
    OutdatedChunkMerger<series_data::Encoder<>> merger{encoder};
    Unloader<> unloader{storage};
    std::deque<Snapshot> snapshots(1);
    for (uint32_t i = 0; i < 100; ++i) {
      encoder.encode(0, (i + 1) * kStep, static_cast<double>(i) * 1.5);
    }
    const auto expected = decode_series(storage, 0);
    const auto load = [&](size_t indexed_count) {
      Loader loader(storage, std::vector<uint32_t>{0}, 1);
      for (size_t i = 0; i < indexed_count; ++i) {
        loader.load_next(snapshots[i].span<uint8_t>());
      }
      loader.load_finalize();
    };

    // Act
    unloader.create_snapshot(snapshots.back());
    storage.pinned_series_bitmap.set(0);
    if (load_before_unload) {
      load(0);
      unloader.unload();
    } else {
      unloader.unload();
      load(1);
    }

    // Assert
    EXPECT_FALSE(storage.unloaded_series_bitmap.is_set(0));
    EXPECT_EQ(expected, decode_series(storage, 0));
  }
}

// Same two orders for a series that an earlier cycle has unloaded already.
TEST_F(UnloadWindowFixture, PreviouslyUnloadedSeriesQueriedInWindow) {
  for (const bool load_before_unload : {true, false}) {
    SCOPED_TRACE(load_before_unload ? "load before unload" : "load after unload");
    // Arrange
    Storage storage;
    series_data::Encoder<> encoder{storage};
    Unloader<> unloader{storage};
    std::deque<Snapshot> snapshots(1);
    SampleList expected;
    for (uint32_t i = 0; i < 100; ++i) {
      encoder.encode(0, (i + 1) * kStep, static_cast<double>(i) * 1.5);
    }
    unloader.create_snapshot(snapshots.back());
    unloader.unload();
    for (uint32_t i = 100; i < 200; ++i) {
      encoder.encode(0, (i + 1) * kStep, static_cast<double>(i) * 1.5);
    }
    for (uint32_t i = 0; i < 200; ++i) {
      expected.emplace_back((i + 1) * kStep, static_cast<double>(i) * 1.5);
    }
    // Act
    unloader.create_snapshot(snapshots.emplace_back());
    storage.pinned_series_bitmap.set(0);
    const auto load = [&](size_t indexed_count) {
      Loader loader(storage, std::vector<uint32_t>{0}, 1);
      for (size_t i = 0; i < indexed_count; ++i) {
        loader.load_next(snapshots[i].span<uint8_t>());
      }
      loader.load_finalize();
    };
    if (load_before_unload) {
      load(1);
      unloader.unload();
    } else {
      unloader.unload();
      load(2);
    }

    // Assert
    EXPECT_FALSE(storage.unloaded_series_bitmap.is_set(0));
    EXPECT_EQ(expected, decode_series(storage, 0));
  }
}

// Randomized: hours of 15s scrapes over many series, outdated samples, periodic merges, unload cycles whose snapshot
// and unload are a few scrapes and merges apart, and queries that load a few series back, sometimes inside the window.
// As in production, indexed snapshots are never dropped: a pinned series is not selected again, so its old snapshot
// bytes are never read twice.
TEST_F(UnloadWindowFixture, RandomizedUnloadWindow) {
  // Arrange
  constexpr uint32_t kSeries = 400;
  constexpr uint32_t kSteps = 1000;
  std::mt19937 rng(2026);
  std::vector<std::set<int64_t>> outdated_timestamps(kSeries);
  std::deque<Snapshot> snapshots;
  bool pending = false;

  // Act
  for (uint32_t step = 0; step < kSteps; ++step) {
    for (uint32_t ls_id = 0; ls_id < kSeries; ++ls_id) {
      const int64_t ts = static_cast<int64_t>(step + 1) * kStep;
      const bool constant_hour = (ls_id % 3 == 0) && (step / 240) % 2 == 0;
      const double value = constant_hour ? 1000.0 + ls_id % 5 : std::uniform_real_distribution<double>(0, 1e6)(rng);
      encode(ls_id, ts, value);
      if (step > 10 && rng() % 200 == 0) {
        const int64_t back = static_cast<int64_t>(1 + rng() % std::min<uint32_t>(step, 300)) * kStep;
        if (const int64_t outdated_ts = ts - back + 1 + static_cast<int64_t>(rng() % 5); outdated_timestamps[ls_id].insert(outdated_ts).second) {
          encode(ls_id, outdated_ts, constant_hour ? 1000.0 + ls_id % 5 : 3.0);
        }
      }
    }

    if (step % 5 == 0) {
      merge();
    }

    if (!pending && step % 37 == 0) {
      unloader_.create_snapshot(snapshots.emplace_back());
      pending = true;
    } else if (pending && rng() % 4 == 0) {
      pending = false;
      unloader_.unload();
    }

    if (step % 23 == 0) {
      std::vector<uint32_t> queried;
      for (uint32_t i = 0; i < 8; ++i) {
        const uint32_t ls_id = rng() % kSeries;
        storage_.pinned_series_bitmap.set(ls_id);
        queried.push_back(ls_id);
      }
      std::ranges::sort(queried);
      queried.erase(std::ranges::unique(queried).begin(), queried.end());
      load(queried, snapshots, snapshots.size() - (pending ? 1 : 0));
    }
  }

  // Assert
  if (pending) {
    unloader_.unload();
  }
  load_all(snapshots, snapshots.size());
  expect_matches_reference();
}

}  // namespace
