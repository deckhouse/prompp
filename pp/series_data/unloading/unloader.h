#pragma once

#include "common.h"
#include "snapshot.h"

#include "bare_bones/bit.h"
#include "bare_bones/preprocess.h"
#include "series_data/data_storage.h"
#include "series_data/encoder/bit_sequence.h"

namespace series_data::unloading {

template <class Storage = DataStorage<>>
class Unloader {
 public:
  explicit Unloader(Storage& storage) : storage_(storage) {}

  // create_snapshot runs under a shared lock, the snapshot is then written to disk with no lock held, and unload() runs later
  // under the exclusive lock that also indexes the snapshot. The snapshot stores, per series, the open chunk index and the byte
  // count to trim, and unload() applies them as they are. Appends keep them valid: the encoder only appends to the open chunk,
  // finalizes it under the same index with the same stream, or moves the stream into kAscIntegerThenValuesGorilla, keeping its
  // prefix. Whatever may rewrite chunks pins the series first: queriers, and OutdatedChunkMerger for every series it merges into.
  // So the selection made here under the shared lock is only a hint, and unload() checks the pins again.
  template <class Stream>
  void create_snapshot(Stream& stream) {
    unloaded_chunks_.clear();
    select_chunks_to_unload();
    SnapshotWriter::write_to(stream, SnapshotChunkRange{storage_, unloaded_chunks_});
  }

  // Must run under the exclusive lock that also indexes the snapshot, so that no query sees one without the other.
  void unload() {
    for (const auto chunk : unloaded_chunks_) {
      if (can_trim(chunk.ls_id)) {
        auto& stream = get_chunk_stream(storage_, chunk.ls_id, chunk.chunk_id);
        if (storage_.pinned_series_bitmap.is_set(chunk.ls_id)) [[unlikely]] {
          // A range may have returned a shared view of this resident chunk
          // between snapshot creation and commit. An earlier trim still makes
          // this commit mandatory. Detach the suffix so the view stays intact.
          // Snapshot records contain whole bytes. Appends since preparation
          // may end partway through a byte, so copy the exact remaining bits.
          // The loader will prepend the snapshotted bytes once on restore.
          typename Storage::CompactBitSequence suffix;
          suffix.push_back_bytes(stream.raw_bytes() + chunk.trim_bytes, stream.size_in_bits() - BareBones::Bit::to_bits(chunk.trim_bytes));
          stream = std::move(suffix);
        } else {
          stream.trim_lower_bytes(chunk.trim_bytes);
        }
        storage_.mark_chunk_unloaded(chunk.ls_id, chunk.chunk_id);
      }
    }

    unloaded_chunks_.clear();
  }

  [[nodiscard]] PROMPP(inline) Storage& storage() noexcept { return storage_; }

 private:
  struct ChunkSize {
    uint32_t ls_id;
    uint16_t trim_bytes;
    uint8_t chunk_id;
  };

  class SnapshotChunkRange {
   public:
    class Iterator {
     public:
      Iterator(Storage& storage, const ChunkSize* chunk) noexcept : storage_(storage), chunk_(chunk) {}

      [[nodiscard]] SnapshotChunkView operator*() const noexcept {
        const auto& bitseq = get_chunk_stream<chunk::DataChunk::Type::kOpen>(storage_, storage_.open_chunks[chunk_->ls_id]);
        return {chunk_->ls_id, chunk_->chunk_id, {bitseq.raw_bytes(), chunk_->trim_bytes}};
      }

      Iterator& operator++() noexcept {
        ++chunk_;
        return *this;
      }

      [[nodiscard]] bool operator==(const Iterator& other) const noexcept { return chunk_ == other.chunk_; }

     private:
      Storage& storage_;
      const ChunkSize* chunk_;
    };

    SnapshotChunkRange(Storage& storage, const BareBones::Vector<ChunkSize>& chunks) noexcept : storage_(storage), chunks_(chunks) {}

    [[nodiscard]] Iterator begin() const noexcept { return {storage_, chunks_.data()}; }
    [[nodiscard]] Iterator end() const noexcept { return {storage_, chunks_.data() + chunks_.size()}; }

   private:
    Storage& storage_;
    const BareBones::Vector<ChunkSize>& chunks_;
  };

  Storage& storage_;
  BareBones::Vector<ChunkSize> unloaded_chunks_;

  void select_chunks_to_unload() noexcept {
    for (uint32_t ls_id = 0; ls_id < storage_.open_chunks.size(); ++ls_id) {
      if (storage_.pinned_series_bitmap.is_set_atomic(ls_id)) {
        continue;
      }

      const auto& open_chunk = storage_.open_chunks[ls_id];
      if (!is_unloadable_encoder(open_chunk.encoding_state.encoding_type)) {
        continue;
      }

      const auto& bitseq = get_chunk_stream<chunk::DataChunk::Type::kOpen>(storage_, open_chunk);
      if (bitseq.size_in_bits() < BareBones::Bit::kByteBits) {
        continue;
      }

      // Both the snapshot and the trim descriptor use an 8-bit ordinal.
      // Keep later chunks resident so neither operation aliases chunk zero.
      const uint32_t chunk_id = storage_.get_open_chunk_index(ls_id);
      if (chunk_id > Storage::kLastSnapshotChunk) [[unlikely]] {
        continue;
      }

      unloaded_chunks_.emplace_back(ChunkSize{
          .ls_id = ls_id,
          .trim_bytes = static_cast<uint16_t>(BareBones::Bit::to_bytes(bitseq.size_in_bits())),
          .chunk_id = static_cast<uint8_t>(chunk_id),
      });
    }
  }

  // A series pinned after create_snapshot may have been rewritten, so it is not trimmed. Its bytes in the indexed snapshot stay
  // unused, since a pinned series is never unloaded and therefore never loaded again. The exception is a series still unloaded
  // by an earlier cycle: the merger skips it and the Loader, which clears the mark, has not run for it yet, so its chunks are as
  // snapshotted. A pending load for it reads this snapshot too, so it must be trimmed, or its bytes would be loaded twice.
  [[nodiscard]] PROMPP(inline) bool can_trim(uint32_t ls_id) const noexcept {
    return !storage_.pinned_series_bitmap.is_set(ls_id) || storage_.unloaded_series_bitmap.is_set(ls_id);
  }
};
}  // namespace series_data::unloading
