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

  // create_snapshot runs under a shared lock and unload() later under an exclusive one, with the snapshot written to disk in
  // between and no lock held. The snapshot stores, per series, the open chunk index and the byte count to trim, so nothing may
  // move chunks or rewrite the stream prefix of a selected series until unload(). The series are therefore marked in
  // unloaded_series_bitmap right here: OutdatedChunkMerger::merge() skips marked series (the per-series merge(ls_id) does not, but
  // only the Loader calls it, and the Loader clears the mark first), and the encoder only appends to the open
  // chunk, finalizes it with the same stream or moves the stream into kAscIntegerThenValuesGorilla, all of which keep the
  // chunk index and the stream prefix. If the snapshot is never unloaded, the marks stay; the series are simply snapshotted
  // again by the next unload cycle, or loaded back on the next query.
  template <class Stream>
  void create_snapshot(Stream& stream) {
    unloaded_chunks_.clear();
    select_chunks_to_unload();
    SnapshotWriter::write_to(stream, SnapshotChunkRange{storage_, unloaded_chunks_});
  }

  // Must run after the snapshot has been indexed, under the same exclusive lock.
  void unload() {
    for (const auto chunk : unloaded_chunks_) {
      // A cleared mark means the Loader ran for this series after create_snapshot: it was queried and loaded back from the
      // snapshots indexed before this one, so the data is fully in memory and the Loader may have merged its outdated
      // samples. A series that is still marked was not touched, and is trimmed even if it was queried meanwhile: this
      // snapshot is indexed already, so a pending load will read it back, and skipping the trim would load its bytes twice.
      if (storage_.unloaded_series_bitmap.is_set(chunk.ls_id)) {
        get_chunk_stream(storage_, chunk.ls_id, chunk.chunk_id).trim_lower_bytes(chunk.trim_bytes);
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
      if (storage_.queried_series_bitmap.is_set_atomic(ls_id)) {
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

      unloaded_chunks_.emplace_back(ChunkSize{
          .ls_id = ls_id,
          .trim_bytes = static_cast<uint16_t>(BareBones::Bit::to_bytes(bitseq.size_in_bits())),
          .chunk_id = static_cast<uint8_t>(storage_.get_open_chunk_index(ls_id)),
      });
      storage_.unloaded_series_bitmap.set_atomic(ls_id);
    }
  }
};
}  // namespace series_data::unloading
