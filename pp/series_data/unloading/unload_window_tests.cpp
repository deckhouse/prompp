// Shard.UnloadUnusedSeriesData runs the Unloader in three steps:
//   shared lock:    create_snapshot() remembers (ls_id, chunk_id = open chunk index, trim_bytes) per series
//   no lock:        the snapshot is written to disk; commits, queries and MergeOutOfOrderChunks keep running
//   exclusive lock: the snapshot is indexed, then unload() trims trim_bytes from chunk #chunk_id
// These tests change the storage inside that window the way a commit or an outdated merge does, and check against a
// reference storage that gets the same samples and is never unloaded. Pins set by queries are covered in unloader_tests.cpp.

#include <gtest/gtest.h>

#include <algorithm>
#include <deque>
#include <iterator>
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
using series_data::encoder::Sample;
using series_data::encoder::SampleList;
using series_data::unloading::Loader;
using series_data::unloading::Unloader;

using Storage = series_data::DataStorage<>;
using Snapshot = BareBones::ShrinkedToFitOStringStream;

constexpr int64_t kStep = 15'000;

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

  [[nodiscard]] static SampleList decode_series(const Storage& storage, uint32_t ls_id) {
    SampleList samples;
    Decoder::decode_series(storage, ls_id, [&samples](const Sample& sample) { samples.emplace_back(sample); });
    return samples;
  }

  void expect_matches_reference() {
    // Merge outdated samples that came after the last periodic merge; the Loader has merged those of loaded series.
    merge();
    ASSERT_EQ(reference_.open_chunks.size(), storage_.open_chunks.size());
    for (uint32_t ls_id = 0; ls_id < storage_.open_chunks.size(); ++ls_id) {
      ASSERT_FALSE(storage_.unloaded_series_bitmap.is_set(ls_id)) << "ls_id " << ls_id;
      const auto expected = decode_series(reference_, ls_id);
      const auto actual = decode_series(storage_, ls_id);
      const auto [expected_it, actual_it] = std::ranges::mismatch(expected, actual);
      ASSERT_TRUE(expected_it == expected.end() && actual_it == actual.end())
          << "ls_id " << ls_id << ": expected " << expected.size() << " samples, got " << actual.size() << ", first mismatch at "
          << std::distance(expected.begin(), expected_it);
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

// Hours of 15s scrapes over many series, with everything that runs concurrently with an unload cycle in production:
// out-of-order samples, periodic merges, and queries that pin series and load them back. Each unload cycle's unload()
// comes a random number of scrapes after its create_snapshot(), so merges and queries also land inside the window.
// As in production, indexed snapshots are never dropped.
class RandomizedUnloadWindowFixture : public UnloadWindowFixture {
 protected:
  static constexpr uint32_t kSeries = 400;
  static constexpr uint32_t kScrapes = 1000;
  static constexpr uint32_t kFirstOutdatedScrape = 10;
  static constexpr uint32_t kOutdatedOneIn = 200;   // chance of an out-of-order sample per series and scrape
  static constexpr uint32_t kMaxOutdatedAge = 300;  // in scrapes
  static constexpr uint32_t kMergeEvery = 5;
  static constexpr uint32_t kUnloadEvery = 37;
  static constexpr uint32_t kUnloadOneIn = 4;  // chance per scrape that a pending unload() runs
  static constexpr uint32_t kQueryEvery = 23;
  static constexpr uint32_t kSeriesPerQuery = 8;
  static constexpr uint32_t kScrapesPerHour = 240;

  std::mt19937 rng_{2026};
  std::vector<std::set<int64_t>> outdated_timestamps_ = std::vector<std::set<int64_t>>(kSeries);
  std::deque<Snapshot> snapshots_;
  bool unload_pending_ = false;

  [[nodiscard]] uint32_t below(uint32_t n) { return std::uniform_int_distribution<uint32_t>(0, n - 1)(rng_); }
  [[nodiscard]] bool one_in(uint32_t n) { return below(n) == 0; }

  // Every third series is constant in even hours, so it gets uint32 constant chunks that a merge can split.
  [[nodiscard]] static bool is_constant(uint32_t ls_id, uint32_t scrape) { return ls_id % 3 == 0 && (scrape / kScrapesPerHour) % 2 == 0; }

  [[nodiscard]] double value(uint32_t ls_id, uint32_t scrape) {
    return is_constant(ls_id, scrape) ? 1000.0 + ls_id % 5 : std::uniform_real_distribution<double>(0, 1e6)(rng_);
  }

  void scrape_all(uint32_t scrape) {
    for (uint32_t ls_id = 0; ls_id < kSeries; ++ls_id) {
      encode(ls_id, (scrape + 1) * kStep, value(ls_id, scrape));
      if (scrape > kFirstOutdatedScrape && one_in(kOutdatedOneIn)) {
        encode_outdated(ls_id, scrape);
      }
    }
  }

  // A sample off the scrape grid, up to kMaxOutdatedAge scrapes old, at a timestamp the series has not had yet.
  void encode_outdated(uint32_t ls_id, uint32_t scrape) {
    const int64_t age = (1 + below(std::min(scrape, kMaxOutdatedAge))) * kStep;
    const int64_t timestamp = (scrape + 1) * kStep - age + 1 + below(5);
    if (outdated_timestamps_[ls_id].insert(timestamp).second) {
      encode(ls_id, timestamp, is_constant(ls_id, scrape) ? 1000.0 + ls_id % 5 : 3.0);
    }
  }

  void start_unload() {
    unloader_.create_snapshot(snapshots_.emplace_back());
    unload_pending_ = true;
  }

  void finish_unload() {
    unloader_.unload();
    unload_pending_ = false;
  }

  [[nodiscard]] size_t indexed_snapshots() const { return snapshots_.size() - (unload_pending_ ? 1 : 0); }

  void query_random_series() {
    std::set<uint32_t> queried;
    while (queried.size() < kSeriesPerQuery) {
      queried.insert(below(kSeries));
    }
    for (const auto ls_id : queried) {
      storage_.pinned_series_bitmap.set(ls_id);
    }
    load({queried.begin(), queried.end()}, snapshots_, indexed_snapshots());
  }
};

TEST_F(RandomizedUnloadWindowFixture, MatchesReference) {
  // Act
  for (uint32_t scrape = 0; scrape < kScrapes; ++scrape) {
    scrape_all(scrape);

    if (scrape % kMergeEvery == 0) {
      merge();
    }

    if (!unload_pending_ && scrape % kUnloadEvery == 0) {
      start_unload();
    } else if (unload_pending_ && one_in(kUnloadOneIn)) {
      finish_unload();
    }

    if (scrape % kQueryEvery == 0) {
      query_random_series();
    }
  }
  if (unload_pending_) {
    finish_unload();
  }

  // Assert
  load_all(snapshots_, snapshots_.size());
  expect_matches_reference();
}

}  // namespace
