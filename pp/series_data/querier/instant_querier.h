#pragma once

#include "bare_bones/bitset.h"
#include "primitives/primitives.h"
#include "series_data/concepts.h"
#include "series_data/data_storage.h"
#include "series_data/decoder.h"
#include "series_data/encoder/sample.h"

#include <array>
#include <ranges>
#include <type_traits>

namespace series_data {

template <class Storage = DataStorage<>>
class InstantQuerier {
  using Timestamp = PromPP::Primitives::Timestamp;
  using LabelSetID = PromPP::Primitives::LabelSetID;
  using Sample = encoder::Sample;
  using ChunkType = chunk::DataChunk::Type;

 public:
  explicit InstantQuerier(Storage& storage) : storage_(storage) {}

  template <typename LsIDStorage, typename SampleStorage>
  void query(SampleStorage& samples, const LsIDStorage& label_set_ids, const Timestamp& timestamp) noexcept {
    assert(std::size(samples) == std::size(label_set_ids));

    ConstantPositions positions;
    for (auto&& [sample, ls_id] : std::ranges::views::zip(samples, label_set_ids)) {
      store_series_id(sample, ls_id);
      query_sample(sample, ls_id, timestamp, positions);
    }
  }

  template <typename LsIDStorage, typename SampleStorage>
  void query_reload(SampleStorage& samples, const LsIDStorage& label_set_ids, const Timestamp& timestamp) noexcept {
    assert(std::size(samples) == std::size(label_set_ids));

    ConstantPositions positions;
    for (auto&& [sample, ls_id] : std::ranges::views::zip(samples, label_set_ids)) {
      if (series_to_load_.is_set(ls_id)) {
        query_sample(sample, ls_id, timestamp, positions);
      }
    }
  }

  [[nodiscard]] PROMPP(inline) const Storage& get_storage() const noexcept { return storage_; }
  [[nodiscard]] PROMPP(inline) Storage& get_storage() noexcept { return storage_; }
  [[nodiscard]] bool need_loading() const noexcept { return series_to_load_.empty() == false; }
  [[nodiscard]] const BareBones::Bitset& get_series_to_load() const noexcept { return series_to_load_; }

 private:
  // The timestamp dictionary deduplicates exact sequences under one ID.
  // Many constant series from a scrape therefore walk the same Gorilla
  // timestamp stream to find the same point. Remember only that position
  // for this read pass. No values, chunk pointers or iterator ownership.
  // IDs can be reused on append or reload, so even query_reload creates
  // its own table instead of carrying state on the querier.
  struct ConstantPositions {
    using SequenceId = encoder::timestamp::SequenceId;
    static constexpr unsigned kSlots = 32;

    // The evaluation timestamp is implicit in the table's lifetime. All
    // series in one query() or query_reload() share the same cutoff. Reusing
    // this table for another step would require that cutoff in the key.
    struct Entry {
      Timestamp selected;
      SequenceId id;
      uint8_t count;
      bool last;
    };
    std::array<Entry, kSlots> slots;
    uint32_t valid{};  // Avoid clearing the table for latest-only queries.

    // Unrelated exporters may all have different timestamp grids. In
    // that case bookkeeping is pure overhead. Stop this pass if fewer
    // than half of the first 64 positions, then half of any subsequent
    // window of 128, save a walk beyond the initial sample.
    uint8_t remaining{64};
    uint8_t hits{};
    uint8_t required{32};

    PROMPP(inline) void observe(bool useful) noexcept {
      hits += useful;
      if (--remaining == 0 && hits >= required) {
        remaining = 128;
        required = 64;
        hits = 0;
      }
    }

    void select(Sample& sample, const chunk::DataChunk& data, Timestamp timestamp, decoder::ConstantDecodeIterator it) noexcept {
      const auto end = decoder::DecodeIteratorSentinel{};
      if (it == end || it->timestamp > timestamp) [[unlikely]] {
        return;
      }
      const auto id = data.timestamp_id;
      const auto index = id % kSlots;
      const auto bit = uint32_t{1} << index;
      const auto count = it.remaining_samples();
      auto& entry = slots[index];

      // Check the complete ID and the iterator's actual bound. A collision
      // is a miss. Never infer a value count for nonconstant codecs from
      // the length of a shared timestamp sequence.
      if ((valid & bit) && entry.id == id && entry.count == count) {
        observe(entry.selected != it->timestamp);
        sample = *it;
        sample.timestamp = entry.selected;
        // The first point is initialized directly by ConstantDecodeIterator.
        // Only an increment can deliver a terminal stale marker. Two series
        // sharing timestamps can have different values and stale states.
        if (entry.last && count > 1 && data.encoding_state.has_last_stalenan) [[unlikely]] {
          sample.value = BareBones::Encoding::Gorilla::STALE_NAN;
        }
        return;
      }

      observe(false);
      do {
        sample = *it;
        ++it;
      } while (it != end && it->timestamp <= timestamp);
      entry = {sample.timestamp, id, count, it == end};
      valid |= bit;
    }
  };

  Storage& storage_;
  BareBones::Bitset series_to_load_;

  template <typename SampleType>
  static PROMPP(inline) void store_series_id(SampleType& sample, LabelSetID ls_id) noexcept {
    if constexpr (requires { sample.series_id = ls_id; }) {
      sample.series_id = ls_id;
    }
  }

  PROMPP(inline) void query_sample(Sample& sample, LabelSetID ls_id, const Timestamp& timestamp, ConstantPositions& positions) noexcept {
    if (!storage_.series_exists(ls_id)) [[unlikely]] {
      return;
    }
    if (const auto series_last_ts = Decoder::get_series_max_timestamp(storage_, ls_id); timestamp >= series_last_ts) {
      sample = {.timestamp = series_last_ts, .value = Decoder::get_open_chunk_last_value(storage_, storage_.open_chunks[ls_id])};
    } else if (const auto series_first_ts = Decoder::get_series_min_timestamp(storage_, ls_id); timestamp >= series_first_ts) {
      storage_.pinned_series_bitmap.set_atomic(ls_id);
      if (storage_.unloaded_series_bitmap.is_set(ls_id)) {
        series_to_load_.set(ls_id);
        return;
      }
      check_inside_series(sample, ls_id, timestamp, positions);
    }
  }

  void check_inside_series(Sample& sample, LabelSetID ls_id, const Timestamp& timestamp, ConstantPositions& positions) noexcept {
    for (const auto& chunk_data : typename Storage::SeriesChunks(&storage_, ls_id)) {
      if (Decoder::get_chunk_time_interval(chunk_data).contains(timestamp)) {
        Decoder::create_decode_iterator(chunk_data, [&](auto&& begin, auto&& end) PROMPP(lambda_inline) {
          if constexpr (std::is_same_v<std::remove_cvref_t<decltype(begin)>, decoder::ConstantDecodeIterator>) {
            if (positions.remaining) {
              positions.select(sample, chunk_data.chunk(), timestamp, begin);
              return;
            }
          }
          for (auto sample_it = begin; sample_it != end && sample_it->timestamp <= timestamp; ++sample_it) {
            sample = *sample_it;
          }
        });
      }
    }
  }
};

}  // namespace series_data

static_assert(series_data::LoadableQuerierInterface<series_data::InstantQuerier<>>);
