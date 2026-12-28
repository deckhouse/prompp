#pragma once

#include <algorithm>
#include <cstddef>
#include <cstdint>
#include <cstring>
#include <new>
#include <span>
#include <string_view>
#include <type_traits>

#include "bare_bones/varint.h"
#include "primitives/snug_composites_filaments.h"

namespace entrypoint::snapshot_label_serialization {

using BareBones::Encoding::VarInt;
using LabelIterator = PromPP::Primitives::SnugComposites::Filaments::LabelSetComposite::iterator_type;

struct LabelSetPrefixSize {
  size_t count{};
  uint64_t bytes{};
};
static_assert(sizeof(LabelSetPrefixSize) == 2 * sizeof(uint64_t) && offsetof(LabelSetPrefixSize, bytes) == sizeof(uint64_t));

// The compressed value IDs have a forward iterator. Keep its position in caller-owned opaque storage rather than
// repeatedly seeking forward from the beginning of the row. The iterator only points into the immutable snapshot.
struct LabelSetCursor {
  LabelIterator label;
  size_t string_offset{};
  uint32_t remaining_labels;
  bool is_value{};
};
static_assert(sizeof(LabelSetCursor) <= 12 * sizeof(uint64_t) && alignof(LabelSetCursor) <= alignof(uint64_t));
static_assert(std::is_trivially_destructible_v<LabelSetCursor>);

struct LabelSetSizeStep {
  uint64_t bytes{};
  bool has_more{};
};
static_assert(sizeof(LabelSetSizeStep) == 2 * sizeof(uint64_t) && offsetof(LabelSetSizeStep, has_more) == sizeof(uint64_t));

[[nodiscard]] PROMPP(inline) uint64_t label_size(std::string_view name, std::string_view value) noexcept {
  return VarInt::length(name.size()) + name.size() + VarInt::length(value.size()) + value.size();
}

// When the first row does not fit, report its partial size and initialize the cursor at the first uncounted label.
// Otherwise the byte count is exact and the cursor is untouched.
[[nodiscard]] LabelSetPrefixSize prefix_size(const auto& snapshot, const auto& ids, uint64_t max_bytes, void* cursor) noexcept {
  LabelSetPrefixSize result;
  for (const auto id : ids) {
    const auto row = snapshot[id];
    auto label = row.begin();
    uint64_t row_bytes = 0;
    for (auto remaining = row.size(); remaining != 0; --remaining, ++label) {
      const auto [name, value] = *label;
      const auto bytes = label_size(name, value);
      if (bytes > max_bytes - result.bytes - row_bytes) [[unlikely]] {
        if (result.count == 0) [[unlikely]] {
          new (cursor) LabelSetCursor{.label = label, .remaining_labels = remaining};
          result.bytes = row_bytes;
        }

        return result;
      }

      row_bytes += bytes;
    }

    ++result.count;
    result.bytes += row_bytes;
  }
  return result;
}

[[nodiscard]] inline LabelSetSizeStep size_step(LabelSetCursor& cursor) noexcept {
  // String sizes are available without scanning their bytes. Limit the number of decoded pairs instead.
  constexpr uint32_t kMaxLabelsPerStep = 256;
  const auto count = std::min(cursor.remaining_labels, kMaxLabelsPerStep);
  LabelSetSizeStep result;
  for (uint32_t i = 0; i < count; ++i, ++cursor.label) {
    const auto [name, value] = *cursor.label;
    result.bytes += label_size(name, value);
  }

  cursor.remaining_labels -= count;
  result.has_more = cursor.remaining_labels != 0;
  return result;
}

[[nodiscard]] bool write(const auto& snapshot, const auto& ids, std::span<uint8_t> data, std::span<uint64_t> offsets) noexcept {
  if (offsets.empty() || offsets.size() - 1 != ids.size()) [[unlikely]] {
    return false;
  }

  auto* cursor = data.data();
  auto remaining = data.size();
  auto* offset = offsets.data();
  *offset++ = 0;

  const auto write_string = [&cursor](std::string_view text) PROMPP(lambda_inline) {
    cursor += VarInt::write(cursor, static_cast<uint64_t>(text.size()));
    if (!text.empty()) [[likely]] {
      std::memcpy(cursor, text.data(), text.size());
      cursor += text.size();
    }
  };
  for (const auto id : ids) {
    for (const auto& [name, value] : snapshot[id]) {
      if (name.size() > remaining || value.size() > remaining - name.size()) [[unlikely]] {
        return false;
      }

      const auto prefix_budget = remaining - name.size() - value.size();
      if (prefix_budget < 2 * VarInt::kMaxVarIntLength && VarInt::length(name.size()) + VarInt::length(value.size()) > prefix_budget) [[unlikely]] {
        return false;
      }

      const auto* start = cursor;
      write_string(name);
      write_string(value);
      remaining -= cursor - start;
    }
    *offset++ = static_cast<uint64_t>(data.size() - remaining);
  }
  return remaining == 0;
}

// String offsets include the length prefix so even a split inside the varint can resume without changing the format.
[[nodiscard]] inline bool write_string_part(std::span<uint8_t>& out, std::string_view text, size_t& offset) noexcept {
  const auto prefix_size = VarInt::length(text.size());
  if (offset < prefix_size) {
    uint8_t prefix[VarInt::kMaxVarIntLength];
    VarInt::write(prefix, static_cast<uint64_t>(text.size()));
    const auto count = std::min(prefix_size - offset, out.size());
    std::memcpy(out.data(), prefix + offset, count);
    out = out.subspan(count);
    offset += count;
    if (offset != prefix_size) {
      return false;
    }
  }

  const auto count = std::min(text.size() - (offset - prefix_size), out.size());
  if (count != 0) {
    std::memcpy(out.data(), text.data() + (offset - prefix_size), count);
    out = out.subspan(count);
    offset += count;
  }

  return offset - prefix_size == text.size();
}

// A step must fill its entire destination and only the final step may finish the row.
[[nodiscard]] inline bool write_step(LabelSetCursor& cursor, std::span<uint8_t> out, bool is_last) noexcept {
  while (!out.empty() && cursor.remaining_labels != 0) {
    const auto [name, value] = *cursor.label;
    if (!write_string_part(out, cursor.is_value ? value : name, cursor.string_offset)) {
      break;
    }

    cursor.string_offset = 0;
    if (cursor.is_value) {
      ++cursor.label;
      --cursor.remaining_labels;
    }

    cursor.is_value = !cursor.is_value;
  }

  return out.empty() && (cursor.remaining_labels == 0) == is_last;
}

}  // namespace entrypoint::snapshot_label_serialization
