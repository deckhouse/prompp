#pragma once

#include <algorithm>
#include <limits>

#include "bare_bones/algorithm.h"
#include "bare_bones/bitset.h"
#include "bare_bones/jemalloc.h"
#include "bare_bones/preprocess.h"
#include "chunk/data_chunk.h"
#include "chunk/finalized_chunk.h"
#include "chunk/outdated_chunk.h"
#include "encoder/encoder_variant.h"
#include "encoder/timestamp/sequence_dictionary.h"
#include "metrics.h"
#include "metrics/storage.h"

namespace series_data {

template <bool kUseArenas = true>
struct DataStorage {
#if PROMPP(feature, jemalloc)
  struct DataStorageAllocatorTag {};
  using Reallocator = std::conditional_t<kUseArenas, BareBones::jemalloc::ArenaReallocator<DataStorageAllocatorTag>, BareBones::DefaultReallocator>;
#else
  using Reallocator = BareBones::DefaultReallocator;
#endif
  using BitSequenceWithItemsCount = encoder::BitSequenceWithItemsCount<Reallocator>;
  using CompactBitSequence = encoder::CompactBitSequence<Reallocator>;
  using OutdatedChunk = chunk::OutdatedChunk<Reallocator>;
  using FinalizedChunkList = chunk::FinalizedChunkList<Reallocator>;

  class SeriesChunkIterator {
   public:
    class Data {
     public:
      explicit Data(const DataStorage* storage, uint32_t ls_id) : storage_(storage) {
        if (storage_->open_chunks.size() > ls_id) {
          open_chunk_ = &storage_->open_chunks[ls_id];

          if (const auto it = storage_->finalized_chunks.find(ls_id); it != storage_->finalized_chunks.end()) {
            finalized_chunk_iterator_ = it->second.begin();
            finalized_chunk_end_iterator_ = it->second.end();
          }
        }
      }

      [[nodiscard]] PROMPP(inline) const DataStorage* storage() const noexcept { return storage_; }
      [[nodiscard]] PROMPP(inline) uint32_t series_id() const noexcept { return std::distance(storage_->open_chunks.begin(), open_chunk_); }
      [[nodiscard]] PROMPP(inline) chunk::DataChunk::Type chunk_type() const noexcept {
        return finalized_chunk_iterator_ == finalized_chunk_end_iterator_ ? chunk::DataChunk::Type::kOpen : chunk::DataChunk::Type::kFinalized;
      }
      [[nodiscard]] PROMPP(inline) bool is_open() const noexcept { return chunk_type() == chunk::DataChunk::Type::kOpen; }
      [[nodiscard]] PROMPP(inline) const chunk::DataChunk& chunk() const noexcept {
        return chunk_type() == chunk::DataChunk::Type::kOpen ? *open_chunk_ : *finalized_chunk_iterator_;
      }
      [[nodiscard]] PROMPP(inline) FinalizedChunkList::ChunksList::const_iterator finalized_chunk_iterator() const noexcept {
        return finalized_chunk_iterator_;
      }
      [[nodiscard]] PROMPP(inline) FinalizedChunkList::ChunksList::const_iterator finalized_chunk_end_iterator() const noexcept {
        return finalized_chunk_end_iterator_;
      }

     private:
      friend class SeriesChunkIterator;

      const DataStorage* storage_;
      FinalizedChunkList::ChunksList::const_iterator finalized_chunk_iterator_;
      FinalizedChunkList::ChunksList::const_iterator finalized_chunk_end_iterator_;
      const chunk::DataChunk* open_chunk_{};

      PROMPP(inline) void next_value() noexcept {
        if (finalized_chunk_iterator_ != finalized_chunk_end_iterator_) {
          ++finalized_chunk_iterator_;
          return;
        }

        open_chunk_ = nullptr;
      }

      [[nodiscard]] PROMPP(inline) bool has_value() const noexcept { return open_chunk_ != nullptr; }
    };

    using iterator_category = std::forward_iterator_tag;
    using value_type = Data;
    using difference_type = ptrdiff_t;
    using pointer = Data*;
    using reference = Data&;

    explicit SeriesChunkIterator(const DataStorage* data_storage, uint32_t ls_id) : data_(data_storage, ls_id) {}

    [[nodiscard]] PROMPP(inline) const Data& operator*() const noexcept { return data_; }
    [[nodiscard]] PROMPP(inline) const Data* operator->() const noexcept { return &data_; }

    PROMPP(inline) SeriesChunkIterator& operator++() noexcept {
      data_.next_value();
      return *this;
    }

    PROMPP(inline) SeriesChunkIterator operator++(int) noexcept {
      const auto it = *this;
      ++*this;
      return it;
    }

    PROMPP(inline) bool operator==(const IteratorSentinel&) const noexcept { return !data_.has_value(); }

   private:
    Data data_;
  };

  class ChunkIterator {
   public:
    using iterator_category = std::forward_iterator_tag;
    using value_type = SeriesChunkIterator::Data;
    using difference_type = ptrdiff_t;
    using pointer = SeriesChunkIterator::Data*;
    using reference = SeriesChunkIterator::Data&;

    explicit ChunkIterator(const DataStorage* storage) : storage_(storage), iterator_(storage->open_chunks.begin()), series_chunk_iterator_(storage, 0U) {}

    [[nodiscard]] PROMPP(inline) const SeriesChunkIterator::Data& operator*() const noexcept { return *series_chunk_iterator_; }
    [[nodiscard]] PROMPP(inline) const SeriesChunkIterator::Data* operator->() const noexcept { return series_chunk_iterator_.operator->(); }

    PROMPP(inline) ChunkIterator& operator++() noexcept {
      if (++series_chunk_iterator_ == IteratorSentinel{}) {
        if (++iterator_ != storage_->open_chunks.end()) {
          series_chunk_iterator_ = SeriesChunkIterator{storage_, static_cast<uint32_t>(std::distance(storage_->open_chunks.begin(), iterator_))};
        }
      }
      return *this;
    }

    PROMPP(inline) ChunkIterator operator++(int) noexcept {
      const auto it = *this;
      ++*this;
      return it;
    }

    PROMPP(inline) bool operator==(const IteratorSentinel&) const noexcept {
      return iterator_ == storage_->open_chunks.end() && series_chunk_iterator_ == IteratorSentinel{};
    }

   private:
    const DataStorage* storage_;
    BareBones::Vector<chunk::DataChunk>::const_iterator iterator_;
    SeriesChunkIterator series_chunk_iterator_;
  };

  class SeriesChunks {
   public:
    explicit SeriesChunks(const DataStorage* storage, uint32_t series_id) : storage_(storage), series_id_(series_id) {}

    [[nodiscard]] PROMPP(inline) SeriesChunkIterator begin() const noexcept { return SeriesChunkIterator{storage_, series_id_}; }
    [[nodiscard]] static PROMPP(inline) IteratorSentinel end() noexcept { return {}; }

   private:
    const DataStorage* storage_;
    const uint32_t series_id_;
  };

  class Chunks {
   public:
    explicit Chunks(const DataStorage* storage) : storage_(storage) {}

    [[nodiscard]] PROMPP(inline) uint32_t non_empty_chunk_count() const noexcept { return non_empty_open_chunk_count() + finalized_chunk_count(); }

    [[nodiscard]] PROMPP(inline) uint32_t non_empty_open_chunk_count() const noexcept {
      return std::ranges::count_if(storage_->open_chunks, [](const chunk::DataChunk& chunk) { return !chunk.is_empty(); });
    }

    [[nodiscard]] PROMPP(inline) uint32_t finalized_chunk_count() const noexcept {
      return std::accumulate(storage_->finalized_chunks.begin(), storage_->finalized_chunks.end(), uint32_t{},
                             [](uint32_t count, const auto& chunks_pair) PROMPP(lambda_inline) { return count + chunks_pair.second.count(); });
    }

    [[nodiscard]] PROMPP(inline) ChunkIterator begin() const noexcept { return ChunkIterator{storage_}; }
    [[nodiscard]] static PROMPP(inline) IteratorSentinel end() noexcept { return {}; }

   private:
    const DataStorage* storage_;
  };

  union {
    BareBones::Vector<chunk::DataChunk, Reallocator> open_chunks{};
  };

  union {
    encoder::timestamp::SequenceDictionary<Reallocator> timestamp_store{};
  };

  union {
    BareBones::VectorWithHoles<encoder::EncoderVariant<Reallocator>, Reallocator> variant_encoders{};
  };

  size_t outdated_chunks_map_allocated_memory{};
  union {
    phmap::flat_hash_map<uint32_t,
                         OutdatedChunk,
                         std::hash<uint32_t>,
                         std::equal_to<>,
                         BareBones::Allocator<std::pair<const uint32_t, OutdatedChunk>, Reallocator>>
        outdated_chunks;
  };

  union {
    BareBones::VectorWithHoles<encoder::CompactBitSequence<Reallocator>, Reallocator> finalized_data_streams{};
  };
  size_t finalized_chunks_map_allocated_memory{};
  union {
    phmap::flat_hash_map<uint32_t,
                         FinalizedChunkList,
                         std::hash<uint32_t>,
                         std::equal_to<>,
                         BareBones::Allocator<std::pair<const uint32_t, FinalizedChunkList>, Reallocator>>
        finalized_chunks;
  };

  union {
    BareBones::GenericBitset<Reallocator> unloaded_series_bitmap{};
  };
  // Series that are never unloaded again: those that were queried and those rewritten by the out-of-order merge. Queriers set
  // it under a shared lock, so only the encoder grows it, under the exclusive one.
  union {
    BareBones::GenericBitset<Reallocator> pinned_series_bitmap{};
  };

  Metrics<Reallocator>* metrics;

  BareBones::ArenaIndex arena_index{BareBones::kInvalidArenaIndex};

  // Snapshot descriptors and the restore decoder have 8-bit ordinals. An
  // open chunk above this limit stays resident rather than aliasing chunk 0.
  static constexpr uint32_t kLastSnapshotChunk = std::numeric_limits<uint8_t>::max();

  // The bitmap tracks whole series, but only prefixes of individual streams
  // were trimmed. This exclusive upper bound covers every trimmed ordinal in
  // the shard, including those later restored. It never decreases until reset.
  // Zero means unknown, 256 is a valid bound. The shard lock protects both.
  uint32_t unloaded_chunk_limit{};

  // A single long-lived series can advance the shard bound and force a
  // reload of unrelated, already pinned ranges. Track only series trimmed
  // at the current highest ordinal. No second bitmap is needed for chunk
  // zero. Stale bits after a restore can only cause an extra load.
  union {
    BareBones::GenericBitset<Reallocator> trimmed_at_highest{};
  };

  [[nodiscard]] PROMPP(inline) bool may_need_prefix(uint32_t ls_id, uint32_t first) const noexcept {
    if (unloaded_chunk_limit == 0 || unloaded_chunk_limit > kLastSnapshotChunk + 1) [[unlikely]] {
      return true;  // Missing provenance. Never trust negative bitmap results.
    }
    const auto highest = unloaded_chunk_limit - 1;
    // Only the maximum ordinal has per-series evidence. Below it we
    // cannot prove residency, even for IDs absent from trimmed_at_highest.
    // Above it no snapshot has trimmed the selected range. Neither case
    // says whether there are late samples to merge (checked by the caller).
    if (first != highest) {
      return first < highest;
    }
    return highest == 0 || trimmed_at_highest.is_set(ls_id);
  }

  void mark_chunk_unloaded(uint32_t ls_id, uint32_t chunk_id) noexcept {
    // An existing bitmap without provenance must not acquire a partial bound.
    if (unloaded_chunk_limit == 0 && !unloaded_series_bitmap.empty()) [[unlikely]] {
      unloaded_chunk_limit = std::numeric_limits<uint32_t>::max();
    }
    assert(chunk_id <= kLastSnapshotChunk);
    // This runs under the exclusive shard lock for both trims and
    // reversions. At a new maximum no earlier trim could have touched
    // this ordinal. Keep accumulating IDs across commits at the same one.
    if (chunk_id + 1 > unloaded_chunk_limit) {
      trimmed_at_highest.clear();
      unloaded_chunk_limit = chunk_id + 1;
    }
    if (chunk_id != 0 && chunk_id + 1 == unloaded_chunk_limit) {
      trimmed_at_highest.set(ls_id);
    }
    unloaded_series_bitmap.set(ls_id);
  }

  [[nodiscard]] PROMPP(inline) SeriesChunks chunks(uint32_t ls_id) const noexcept { return SeriesChunks{this, ls_id}; }
  [[nodiscard]] PROMPP(inline) Chunks chunks() const noexcept { return Chunks{this}; }

  [[nodiscard]] PROMPP(inline) bool series_exists(uint32_t ls_id) const noexcept {
    return open_chunks.size() > ls_id && !open_chunks[ls_id].is_empty();
  }

  void delete_finalized_chunk(uint32_t ls_id, const chunk::DataChunk& chunk) noexcept {
    if (const auto finalized_it = finalized_chunks.find(ls_id); finalized_it != finalized_chunks.end()) {
      metrics->dec_chunk_count(chunk.encoding_state.encoding_type);
      metrics->finalized_chunks().dec();

      erase_chunk_timestamp_and_encoder<chunk::DataChunk::Type::kFinalized>(chunk);
      finalized_it->second.erase(chunk);
      if (finalized_it->second.count() == 0) {
        finalized_chunks.erase(finalized_it);
      }
    }
  }

  void delete_open_chunk(uint32_t ls_id) noexcept {
    auto& chunk = open_chunks[ls_id];
    assert(!chunk.is_empty());
    metrics->dec_chunk_count(chunk.encoding_state.encoding_type);

    erase_chunk_timestamp_and_encoder<chunk::DataChunk::Type::kOpen>(chunk);
    chunk.reset();
  }

  [[nodiscard]] PROMPP(inline) const BitSequenceWithItemsCount& get_timestamp_stream(encoder::timestamp::SequenceId timestamp_id) const noexcept {
    return timestamp_store.stream(timestamp_id);
  }

  template <chunk::DataChunk::Type chunk_type>
  [[nodiscard]] PROMPP(inline) const CompactBitSequence& get_asc_integer_stream(uint32_t stream_id) const noexcept {
    if constexpr (chunk_type == chunk::DataChunk::Type::kOpen) {
      return variant_encoders[stream_id].asc_integer.stream();
    } else {
      return finalized_data_streams[stream_id];
    }
  }

  template <chunk::DataChunk::Type chunk_type>
  [[nodiscard]] PROMPP(inline) CompactBitSequence& get_asc_integer_stream(uint32_t stream_id) noexcept {
    if constexpr (chunk_type == chunk::DataChunk::Type::kOpen) {
      return variant_encoders[stream_id].asc_integer.stream();
    } else {
      return finalized_data_streams[stream_id];
    }
  }

  template <chunk::DataChunk::Type chunk_type>
  [[nodiscard]] PROMPP(inline) const CompactBitSequence& get_values_gorilla_stream(uint32_t stream_id) const noexcept {
    if constexpr (chunk_type == chunk::DataChunk::Type::kOpen) {
      return variant_encoders[stream_id].values_gorilla.stream();
    } else {
      return finalized_data_streams[stream_id];
    }
  }

  template <chunk::DataChunk::Type chunk_type>
  [[nodiscard]] PROMPP(inline) CompactBitSequence& get_values_gorilla_stream(uint32_t stream_id) noexcept {
    if constexpr (chunk_type == chunk::DataChunk::Type::kOpen) {
      return variant_encoders[stream_id].values_gorilla.stream();
    } else {
      return finalized_data_streams[stream_id];
    }
  }

  template <chunk::DataChunk::Type chunk_type>
  [[nodiscard]] PROMPP(inline) const CompactBitSequence& get_asc_integer_then_values_gorilla_stream(uint32_t stream_id) const noexcept {
    if constexpr (chunk_type == chunk::DataChunk::Type::kOpen) {
      return variant_encoders[stream_id].asc_integer_then_values_gorilla.stream();
    } else {
      return finalized_data_streams[stream_id];
    }
  }

  template <chunk::DataChunk::Type chunk_type>
  [[nodiscard]] PROMPP(inline) CompactBitSequence& get_asc_integer_then_values_gorilla_stream(uint32_t stream_id) noexcept {
    if constexpr (chunk_type == chunk::DataChunk::Type::kOpen) {
      return variant_encoders[stream_id].asc_integer_then_values_gorilla.stream();
    } else {
      return finalized_data_streams[stream_id];
    }
  }

  [[nodiscard]] PROMPP(inline) size_t allocated_memory() const noexcept { return allocated_memory_impl<Reallocator>(); }

  [[nodiscard]] PROMPP(inline) size_t allocated_memory(EncodingType encoding_type) const noexcept {
    if (is_variant_encoder(encoding_type)) {
      return BareBones::accumulate(open_chunks, 0ULL, [this, encoding_type](size_t allocated_memory, const auto& chunk) {
        if (chunk.encoding_state.encoding_type == encoding_type) {
          return allocated_memory + variant_encoders[chunk.encoder.external_index].allocated_memory(encoding_type);
        }

        return allocated_memory;
      });
    }
    return 0;
  }

  [[nodiscard]] PROMPP(inline) uint32_t get_open_chunk_index(uint32_t ls_id) const noexcept {
    if (const auto it = finalized_chunks.find(ls_id); it != finalized_chunks.end()) [[unlikely]] {
      return it->second.count();
    }

    return 0;
  }

  explicit DataStorage(bool collect_metrics = false) noexcept
      : outdated_chunks{{}, {}, BareBones::Allocator<std::pair<const uint32_t, OutdatedChunk>, Reallocator>{outdated_chunks_map_allocated_memory}},
        finalized_chunks{{}, {}, BareBones::Allocator<std::pair<const uint32_t, FinalizedChunkList>, Reallocator>{finalized_chunks_map_allocated_memory}} {
    constructor_impl<Reallocator>();

    // metrics should be constructed after constructor_impl because this affects the encoding speed of the samples. (see SeriesDataEncoder benchmark)
    if (collect_metrics) {
      // The address label string is owned by the metrics page (not by DataStorage) so that its lifetime matches the page and a
      // concurrent scrape can never read a label value whose backing storage was freed when this DataStorage was destroyed.
      metrics = metrics::CreateMetricsPage<Metrics<Reallocator>>(std::to_string(std::bit_cast<uint64_t>(this)));
    } else {
      static Metrics<Reallocator> dummy_metrics_{""};
      metrics = &dummy_metrics_;
    }

    // The metrics-owned gauge outlives the store; scraping must not access a destroyed store.
    timestamp_store.set_slot_count_gauge(&metrics->timestamp_states());
  }

  ~DataStorage() { destructor_impl<Reallocator>(); }

  void reset(bool collect_metrics = false) noexcept {
    std::destroy_at(this);
    std::construct_at(this, collect_metrics);
  }

 private:
  template <chunk::DataChunk::Type chunk_type>
  void erase_chunk_timestamp_and_encoder(const chunk::DataChunk& chunk) {
    erase_timestamp_stream<chunk_type>(chunk.timestamp_id);
    erase_encoder_data<chunk_type>(chunk);
  }

  template <chunk::DataChunk::Type chunk_type>
  void erase_timestamp_stream(uint32_t timestamp_id) {
    if constexpr (chunk_type == chunk::DataChunk::Type::kOpen) {
      timestamp_store.release(timestamp_id);
    } else {
      timestamp_store.release_finalized(timestamp_id);
    }
  }

  template <chunk::DataChunk::Type chunk_type>
  void erase_encoder_data(const chunk::DataChunk& chunk) {
    using enum EncodingType;

    if constexpr (chunk_type == chunk::DataChunk::Type::kFinalized) {
      if (is_gorilla_based_encoder(chunk.encoding_state.encoding_type)) {
        finalized_data_streams.erase(chunk.encoder.external_index);
        return;
      }
    }
    if (is_variant_encoder(chunk.encoding_state.encoding_type)) {
      variant_encoders.erase(chunk.encoder.external_index, chunk.encoding_state.encoding_type);
    }
  }

  void destroy_open_chunk_encoder(const chunk::DataChunk& chunk) {
    if (is_variant_encoder(chunk.encoding_state.encoding_type)) {
      variant_encoders[chunk.encoder.external_index].destroy(chunk.encoding_state.encoding_type);
    }
  }

  template <BareBones::ReallocatorInterface Reallocator>
  PROMPP(inline) void constructor_impl() noexcept {
    if constexpr (BareBones::ArenaAllocatorInterface<Reallocator>) {
      arena_index = Reallocator::create_arena();
    }
  }

  template <BareBones::ReallocatorInterface Reallocator>
  PROMPP(inline) void destructor_impl() noexcept {
    metrics->detach();

    if constexpr (BareBones::ArenaAllocatorInterface<Reallocator>) {
      Reallocator::release_arena(arena_index);
    } else {
      for (const auto& chunk : open_chunks) {
        destroy_open_chunk_encoder(chunk);
      }

      std::destroy_at(&open_chunks);
      std::destroy_at(&timestamp_store);
      std::destroy_at(&variant_encoders);
      std::destroy_at(&outdated_chunks);
      std::destroy_at(&finalized_data_streams);
      std::destroy_at(&finalized_chunks);
      std::destroy_at(&trimmed_at_highest);
      std::destroy_at(&unloaded_series_bitmap);
      std::destroy_at(&pinned_series_bitmap);
    }
  }

  template <BareBones::ReallocatorInterface Reallocator>
  [[nodiscard]] PROMPP(inline) size_t allocated_memory_impl() const noexcept {
    using enum EncodingType;

    if constexpr (BareBones::ArenaAllocatorInterface<Reallocator>) {
      return Reallocator::arena_allocated_memory(arena_index);
    } else {
      const size_t outdated_chunks_allocated_memory =
          BareBones::accumulate(outdated_chunks, 0, [](auto& local, const auto& p) { return local + p.second.allocated_memory(); });

      size_t encoders_memory = variant_encoders.allocated_memory();

      for (const auto& chunk : open_chunks) {
        if (is_variant_encoder(chunk.encoding_state.encoding_type)) {
          encoders_memory += variant_encoders[chunk.encoder.external_index].allocated_memory(chunk.encoding_state.encoding_type);
        }
      }

      return open_chunks.allocated_memory() + encoders_memory + timestamp_store.allocated_memory() + finalized_data_streams.allocated_memory() +
             finalized_chunks_map_allocated_memory + outdated_chunks_map_allocated_memory + outdated_chunks_allocated_memory +
             unloaded_series_bitmap.allocated_memory() + pinned_series_bitmap.allocated_memory() + trimmed_at_highest.allocated_memory();
    }
  }

  template <BareBones::ReallocatorInterface Reallocator>
  [[nodiscard]] PROMPP(inline) auto thread_arena_guard_impl() const noexcept {
    if constexpr (BareBones::ArenaAllocatorInterface<Reallocator>) {
      return Reallocator::thread_arena_guard(arena_index);
    } else {
      struct NoGuard {
        ~NoGuard() = default;
      };
      return NoGuard{};
    }
  }

 public:
  [[nodiscard]] PROMPP(inline) auto thread_arena_guard() const noexcept { return thread_arena_guard_impl<Reallocator>(); }
};

}  // namespace series_data
