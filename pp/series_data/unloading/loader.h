#pragma once

#include <algorithm>
#include <utility>

#include "common.h"
#include "snapshot.h"

#include "bare_bones/preprocess.h"
#include "bare_bones/type_traits.h"
#include "series_data/concepts.h"
#include "series_data/data_storage.h"
#include "series_data/encoder.h"
#include "series_data/outdated_chunk_merger.h"

namespace series_data::unloading {

template <BareBones::ReallocatorInterface Reallocator = DataStorage<>::Reallocator>
struct PROMPP(packed) SeriesToLoadInfo {
  uint8_t chunk_id = 0;
  encoder::CompactBitSequence<Reallocator> buffer{};

  void reset() noexcept {
    chunk_id = 0;
    buffer.rewind();
  }
};

}  // namespace series_data::unloading

template <BareBones::ReallocatorInterface Reallocator>
struct BareBones::IsTriviallyReallocatable<series_data::unloading::SeriesToLoadInfo<Reallocator>> : std::true_type {};

namespace series_data::unloading {

template <class Storage = DataStorage<>>
class Loader {
 public:
  using Reallocator = typename Storage::Reallocator;
  using SeriesToLoadInfo = series_data::unloading::SeriesToLoadInfo<Reallocator>;

  class UnorderedVector {
   public:
    [[nodiscard]] PROMPP(inline) bool empty() const noexcept { return ls_id_to_offset_.empty(); }

    [[nodiscard]] PROMPP(inline) size_t size() const noexcept { return ls_id_to_offset_.size(); }

    PROMPP(inline) void reserve(size_t size) noexcept {
      series_to_load_infos_.resize(size);
      ls_id_to_offset_.reserve(size);
    }

    PROMPP(inline) void clear() noexcept {
      ls_id_to_offset_.erase(ls_id_to_offset_.begin(), ls_id_to_offset_.end());
      for (auto& info : series_to_load_infos_) {
        info.reset();
      }
    }

    template <class MapIterator, class Vector>
    class Iterator {
      using RefType = Vector::value_type&;
      using PairType = std::pair<uint32_t, RefType>;

     public:
      using iterator_category = std::input_iterator_tag;
      using value_type = PairType;
      using difference_type = std::ptrdiff_t;

      PROMPP(inline) Iterator() noexcept = default;
      PROMPP(inline) Iterator(MapIterator map_it, Vector* parent) noexcept : map_it_(map_it), vector_ptr_(parent) {}

      PROMPP(inline) PairType operator*() const noexcept { return {map_it_->first, vector_ptr_->operator[](map_it_->second)}; }

      PROMPP(inline) Iterator& operator++() noexcept {
        ++map_it_;
        return *this;
      }

      PROMPP(inline) Iterator operator++(int) noexcept {
        Iterator retval = *this;
        ++map_it_;
        return retval;
      }

      PROMPP(inline) bool operator==(const Iterator& other) const { return vector_ptr_ == other.vector_ptr_ && map_it_ == other.map_it_; }

     private:
      MapIterator map_it_{};
      Vector* vector_ptr_{nullptr};
    };

    [[nodiscard]] PROMPP(inline) auto begin() noexcept { return Iterator{ls_id_to_offset_.begin(), &series_to_load_infos_}; }
    [[nodiscard]] PROMPP(inline) auto begin() const noexcept { return Iterator{ls_id_to_offset_.begin(), &series_to_load_infos_}; }

    [[nodiscard]] PROMPP(inline) auto end() noexcept { return Iterator{ls_id_to_offset_.end(), &series_to_load_infos_}; }
    [[nodiscard]] PROMPP(inline) auto end() const noexcept { return Iterator{ls_id_to_offset_.end(), &series_to_load_infos_}; }

    [[nodiscard]] PROMPP(inline) auto find(uint32_t key) noexcept {
      if (const auto it = ls_id_to_offset_.find(key); it != ls_id_to_offset_.end()) [[likely]] {
        return Iterator{it, &series_to_load_infos_};
      }
      return Iterator{ls_id_to_offset_.end(), &series_to_load_infos_};
    }

    [[nodiscard]] PROMPP(inline) auto find(uint32_t key) const noexcept {
      if (const auto it = ls_id_to_offset_.find(key); it != ls_id_to_offset_.end()) [[likely]] {
        return Iterator{it, &series_to_load_infos_};
      }
      return Iterator{ls_id_to_offset_.end(), &series_to_load_infos_};
    }

    PROMPP(inline) auto insert(uint32_t key) noexcept {
      if (const auto it = find(key); it != end()) [[unlikely]] {
        (*it).second.reset();
        return it;
      }

      if (ls_id_to_offset_.size() == series_to_load_infos_.size()) [[unlikely]] {
        series_to_load_infos_.emplace_back();
      }
      const auto map_it = ls_id_to_offset_.insert({key, ls_id_to_offset_.size()});

      return Iterator{map_it.first, &series_to_load_infos_};
    }

   private:
    BareBones::Vector<SeriesToLoadInfo> series_to_load_infos_{};
    phmap::flat_hash_map<uint32_t, uint32_t> ls_id_to_offset_{};
  };

  explicit Loader(Storage& storage) : storage_(storage) {}

  template <LsIDStorageInterface LsIDStorage>
  explicit Loader(Storage& storage, const LsIDStorage& ls_id_range, uint32_t ls_id_range_count) : storage_(storage) {
    add_series_to_load(ls_id_range, ls_id_range_count);
  }

  template <LsIDStorageInterface LsIDStorage>
  void add_series_to_load(const LsIDStorage& ls_id_range, uint32_t ls_id_range_count) {
    add_series_to_load(ls_id_range.begin(), ls_id_range.end(), ls_id_range_count);
  }

  template <class LsIdSetIterator, class LsIdSetIteratorSentinel>
  void add_series_to_load(LsIdSetIterator ls_id_iterator, LsIdSetIteratorSentinel ls_id_end_iterator, uint32_t count) noexcept {
    ls_id_to_infos_.reserve(ls_id_to_infos_.size() + count);

    for (; ls_id_iterator != ls_id_end_iterator; ++ls_id_iterator) {
      if (const auto ls_id = *ls_id_iterator; storage_.unloaded_series_bitmap.is_set(ls_id)) {
        ls_id_to_infos_.insert(ls_id);
        last_id_ = std::max(last_id_, static_cast<uint32_t>(ls_id));
      }
    }
  }

  void load_next(std::span<const uint8_t> buffer) {
    if (empty()) {
      return;
    }

    // A sparse set of sorted IDs lets us scan in lockstep with the snapshot
    // without a random hash lookup per unrelated series. Keep the original
    // dense path once a list would exceed the size of the shard bitmap.
    // IDs are only added between resets. Equal cardinality therefore means
    // the sorted projection can be reused across successive snapshots.
    // The factor 32 compares four bytes per ID to one bit per series.
    if (requested_.size() != ls_id_to_infos_.size()) {
      requested_.clear();
      if (ls_id_to_infos_.size() <= storage_.unloaded_series_bitmap.size() / 32) {
        requested_.reserve(ls_id_to_infos_.size());
        for (const auto id : std::views::keys(ls_id_to_infos_)) {
          requested_.push_back(id);
        }
        std::sort(requested_.begin(), requested_.end());
      }
    }

    // A snapshot starts new metadata streams. Skip probes for unrelated
    // IDs, but let the reader advance both streams up to the final request.
    auto wanted = requested_.begin();
    SnapshotReader::visit(
        buffer,
        [&](const SnapshotChunkView& chunk) {
          while (wanted != requested_.end() && *wanted < chunk.ls_id()) {
            ++wanted;
          }
          if (requested_.empty() || (wanted != requested_.end() && *wanted == chunk.ls_id())) {
            process_snapshot_chunk(chunk);
          }
        },
        last_id_);
  }

  template <EncoderInterface Encoder = series_data::Encoder<Storage, kSamplesPerChunkDefault>>
  void load_finalize() {
    for (const auto& [ls_id, info] : ls_id_to_infos_) {
      if (info.buffer.size_in_bits() != 0) {
        load_chunk_id(ls_id, info);
      }
    }

    Encoder encoder{storage_};
    OutdatedChunkMerger<Encoder> outdated_chunk_merger{encoder};
    for (const auto& ls_id : std::views::keys(ls_id_to_infos_)) {
      outdated_chunk_merger.merge(ls_id);
      storage_.unloaded_series_bitmap.reset(ls_id);
    }

    ls_id_to_infos_.clear();
    requested_.clear();
    last_id_ = 0;
  }

  [[nodiscard]] bool empty() const noexcept { return ls_id_to_infos_.empty(); }

  [[nodiscard]] PROMPP(inline) Storage& storage() noexcept { return storage_; }

 private:
  void process_snapshot_chunk(const SnapshotChunkView& chunk) {
    if (auto infos_it = ls_id_to_infos_.find(chunk.ls_id()); infos_it != ls_id_to_infos_.end()) {
      auto& info = (*infos_it).second;
      if (chunk.chunk_id() != info.chunk_id) {
        if (info.buffer.size_in_bits() != 0) {
          load_chunk_id(chunk.ls_id(), info);
        }
        info.chunk_id = chunk.chunk_id();
        info.buffer.rewind();
      }
      info.buffer.push_back_bytes(chunk.bytes().data(), BareBones::Bit::to_bits(chunk.bytes().size()));
    }
  }

  void load_chunk_id(uint32_t ls_id, SeriesToLoadInfo& info) const {
    auto& chunk_bit_sequence = get_chunk_stream(storage_, ls_id, info.chunk_id);

    info.buffer.push_back_bytes(chunk_bit_sequence.raw_bytes(), chunk_bit_sequence.size_in_bits());

    chunk_bit_sequence = std::move(info.buffer);
  }

  Storage& storage_;

  UnorderedVector ls_id_to_infos_{};
  BareBones::Vector<uint32_t> requested_{};
  uint32_t last_id_{};
};

}  // namespace series_data::unloading
