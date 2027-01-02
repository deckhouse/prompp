#pragma once

#include "bare_bones/bitset.h"
#include "query.h"
#include "series_data/concepts.h"
#include "series_data/data_storage.h"
#include "series_data/decoder.h"

namespace series_data::querier {

template <class Storage = DataStorage<>>
class Querier {
 public:
  explicit Querier(Storage& storage) : storage_(storage) {}

  template <typename Query>
  PROMPP(inline) const QueriedChunkList& query(const Query& query) noexcept {
    chunks_.clear();
    // The load decision belongs to this query, including on reuse after restore.
    series_to_load_.clear();
    bool defer = false;

    for (auto& ls_id : query.label_set_ids) {
      const auto first = chunks_.size();
      const auto open_index = query_finalized_chunks(ls_id, query.time_interval);
      query_opened_chunks(ls_id, query.time_interval);
      if (chunks_.size() == first) {
        continue;
      }

      // Pin even if earlier chunks remain unloaded. The result shares the
      // selected streams and a later query may still need the missing prefix.
      storage_.pinned_series_bitmap.set_atomic(ls_id);
      if (!defer && storage_.unloaded_series_bitmap.is_set(ls_id)) {
        // Chunks are selected in order. The first is sufficient to prove
        // that every selected stream is resident. Pending out-of-order data
        // requires the loader's merge, even when only recent chunks match.
        const auto& chunk = chunks_[first];
        const uint32_t index = chunk.is_open() ? open_index : chunk.finalized_chunk_id;
        // If a different series advanced the shard bound, membership at
        // that exact ordinal distinguishes its trim from our resident data.
        defer = storage_.may_need_prefix(ls_id, index) || storage_.outdated_chunks.contains(ls_id);
      }
    }

    // A deferred wrapper serializes the *original* chunk list under a later
    // lock. An in-flight unload could trim a skipped stream in between.
    // Either serialize immediately under this read lock, or load the entire
    // original set of selected unloaded series before QueryFinal.
    if (defer) {
      for (const auto& chunk : chunks_) {
        if (storage_.unloaded_series_bitmap.is_set(chunk.ls_id)) {
          series_to_load_.set(chunk.ls_id);
        }
      }
    }

    return chunks_;
  }

  [[nodiscard]] PROMPP(inline) const QueriedChunkList& chunks() const noexcept { return chunks_; }

  [[nodiscard]] PROMPP(inline) const Storage& get_storage() const noexcept { return storage_; }
  [[nodiscard]] PROMPP(inline) Storage& get_storage() noexcept { return storage_; }
  [[nodiscard]] bool need_loading() const noexcept { return series_to_load_.empty() == false; }
  [[nodiscard]] const BareBones::Bitset& get_series_to_load() const noexcept { return series_to_load_; }

 private:
  using ChunkType = chunk::DataChunk::Type;

  Storage& storage_;
  QueriedChunkList chunks_;
  BareBones::Bitset series_to_load_;

  // The open-chunk sentinel is not its ordinal. Reuse the finalized list
  // traversal to obtain it without a second linear count of this series.
  uint32_t query_finalized_chunks(PromPP::Primitives::LabelSetID ls_id, const PromPP::Primitives::TimeInterval& time_interval) noexcept {
    uint32_t finalized_chunk_index = 0;
    if (const auto it = storage_.finalized_chunks.find(ls_id); it != storage_.finalized_chunks.end()) {
      const auto& finalized_chunks = it->second;
      for (auto chunk_it = finalized_chunks.begin(); chunk_it != finalized_chunks.end(); ++chunk_it, ++finalized_chunk_index) {
        const auto chunk_start_timestamp_ms = Decoder::get_chunk_first_timestamp<ChunkType::kFinalized>(storage_, *chunk_it);
        if (chunk_start_timestamp_ms > time_interval.max) {
          return 0;  // Beyond the query end. No later chunk can match.
        }

        if (time_interval.intersect(
                {.min = chunk_start_timestamp_ms, .max = Decoder::get_finalized_chunk_last_timestamp(storage_, ls_id, chunk_it, finalized_chunks.end())})) {
          chunks_.emplace_back(ls_id, finalized_chunk_index);
        }
      }
    }
    return finalized_chunk_index;
  }

  void query_opened_chunks(PromPP::Primitives::LabelSetID ls_id, const PromPP::Primitives::TimeInterval& time_interval) noexcept {
    if (storage_.series_exists(ls_id)) [[likely]] {
      const auto& open_chunk = storage_.open_chunks[ls_id];
      const auto chunk_start_timestamp_ms = Decoder::get_chunk_first_timestamp<ChunkType::kOpen>(storage_, open_chunk);
      if (chunk_start_timestamp_ms > time_interval.max) {
        return;
      }

      if (time_interval.intersect({.min = chunk_start_timestamp_ms, .max = Decoder::get_open_chunk_last_timestamp(storage_, open_chunk)})) {
        chunks_.emplace_back(ls_id);
      }
    }
  }
};

}  // namespace series_data::querier

static_assert(series_data::LoadableQuerierInterface<series_data::querier::Querier<>>);