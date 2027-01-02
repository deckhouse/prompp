#pragma once

#include <algorithm>
#include <array>
#include <cassert>
#include <cstdint>
#include <limits>

#include "bare_bones/exception.h"
#include "bare_bones/vector.h"

namespace PromPP::Primitives::SnugComposites::Filaments {

// This two-word layout is part of the existing snapshot and delta streams.
// Keep it independent of the in-memory row directory.
struct LabelSetRow {
  uint32_t lns_id;
  uint32_t pos;
};
static_assert(sizeof(LabelSetRow) == 8);

// The input and query indexes already intern symbols, but both used another
// eight bytes per series just to locate a schema and the encoded value IDs.
// Store one absolute byte offset followed by up to 256 (schema, offset delta)
// pairs in the same word vector. Sharing the base with the data matters:
// an old SharedSpan can see newly appended rows up to the next reallocation.
// It must never see the row without seeing the corresponding base.
template <template <class> class Vector>
class LabelSetRows {
  template <template <class> class>
  friend class LabelSetRows;

  static constexpr uint32_t kRows = 256;
  static constexpr uint32_t kMask = 0xffff;
  // Vector counts use uint32_t. Stop packing before an extra base word
  // could wrap that count, even if a caller supplies billions of tiny rows.
  static constexpr uint32_t kMaxPackedRows = (UINT32_MAX / (kRows + 1)) * kRows;
  Vector<uint32_t> words_;
  Vector<LabelSetRow> full_;

  [[nodiscard]] static constexpr uint32_t word_count(uint32_t rows) noexcept { return rows + (rows + kRows - 1) / kRows; }

  [[nodiscard]] PROMPP(inline) uint32_t packed_size() const noexcept {
    const auto n = words_.size();
    // A just-published base with no row does not increase the logical size.
    return n - (static_cast<uint64_t>(n) + kRows) / (kRows + 1);
  }

 public:
  LabelSetRows() noexcept = default;

  template <template <class> class Other>
    requires BareBones::IsSharedSpan<Vector<uint32_t>>::value
  explicit LabelSetRows(const LabelSetRows<Other>& other) noexcept : words_(other.words_), full_(other.full_) {}

  [[nodiscard]] PROMPP(inline) uint32_t size() const noexcept { return packed_size() + full_.size(); }

  [[nodiscard]] PROMPP(inline) LabelSetRow operator[](uint32_t id) const noexcept {
    const uint64_t base = static_cast<uint64_t>(id / kRows) * (kRows + 1);
    const uint64_t index = base + 1 + id % kRows;
    if (index < words_.size()) [[likely]] {
      const auto packed = words_[index];
      return {packed >> 16, words_[base] + (packed & kMask)};
    }
    return full_[id - packed_size()];
  }

  PROMPP(inline) void emplace_back(uint32_t lns_id, uint32_t pos) noexcept {
    // No ID or position may be truncated. Once a row needs more bits,
    // retain the original format for the entire suffix. Existing readers
    // keep stable offsets and no per-row overflow map is needed.
    if (full_.empty() && lns_id <= kMask) [[likely]] {
      const uint32_t n = words_.size();
      const uint32_t slot = n % (kRows + 1);
      if (slot == 0) {
        if (n < word_count(kMaxPackedRows)) [[likely]] {
          // Reserve the first pair together. Growing between the two
          // appends would detach an older shared view after publishing
          // only a base, before the corresponding first row is visible.
          words_.reserve(n + 2);
          words_.emplace_back(pos);
          words_.emplace_back(lns_id << 16);
          return;
        }
      } else {
        const uint32_t base = words_[n - slot];
        if (pos >= base && pos - base <= kMask) [[likely]] {
          words_.emplace_back((lns_id << 16) | (pos - base));
          return;
        }
      }
    }
    full_.emplace_back(lns_id, pos);
  }

  void reserve(uint32_t rows) noexcept {
    if (rows <= size())
      return;
    if (full_.empty()) {
      words_.reserve(word_count(std::min(rows, kMaxPackedRows)));
    } else {
      full_.reserve(rows - packed_size());
    }
  }

  // Checkpoints count logical rows. Rollback can cross the first wide
  // row or land exactly on a block boundary. Drop unused bases as well,
  // since the next append derives the slot from the physical word count.
  void truncate(uint32_t rows) noexcept {
    assert(rows <= size());
    const auto keep = std::min(rows, packed_size());
    full_.resize(rows - keep);
    words_.resize(word_count(keep));
  }

  // The retained suffix may start in the middle of a block. Rebase it
  // into new buffers so any outstanding shared snapshots remain readable.
  void drop_front(uint32_t count) noexcept {
    const auto n = size();
    assert(count <= n);
    LabelSetRows result;
    if (count < packed_size())
      result.reserve(packed_size() - count);
    if (full_.size())
      result.full_.reserve(std::min(n - count, static_cast<uint32_t>(full_.size())));
    for (uint32_t id = count; id < n; ++id) {
      const auto row = (*this)[id];
      result.emplace_back(row.lns_id, row.pos);
    }
    *this = std::move(result);
  }

  [[nodiscard]] size_t allocated_memory() const noexcept { return BareBones::mem::allocated_memory(words_) + BareBones::mem::allocated_memory(full_); }

  // Write exactly the pre-existing bytes in bounded chunks, avoiding an
  // expanded 8-byte copy of the entire index during WAL flush and restore.
  template <class Stream>
  void save(Stream& out, uint32_t start, uint32_t count) const {
    std::array<LabelSetRow, 128> buf;
    while (count) {
      const auto n = std::min<uint32_t>(buf.size(), count);
      for (uint32_t i = 0; i < n; ++i)
        buf[i] = (*this)[start + i];
      out.write(reinterpret_cast<const char*>(buf.data()), sizeof(LabelSetRow) * n);
      start += n;
      count -= n;
    }
  }

  template <class Stream>
  void load(Stream& in, uint32_t count) {
    if (count > UINT32_MAX - size()) {
      throw BareBones::Exception(0xa736fd5786064892, "Too many rows in label set directory");
    }
    std::array<LabelSetRow, 128> buf;
    while (count) {
      const auto n = std::min<uint32_t>(buf.size(), count);
      in.read(reinterpret_cast<char*>(buf.data()), sizeof(LabelSetRow) * n);
      for (uint32_t i = 0; i < n; ++i)
        emplace_back(buf[i].lns_id, buf[i].pos);
      count -= n;
    }
  }
};

}  // namespace PromPP::Primitives::SnugComposites::Filaments
