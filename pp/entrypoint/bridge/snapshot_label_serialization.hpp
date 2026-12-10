#pragma once

#include <cstdint>
#include <cstring>
#include <span>
#include <string_view>

#include "bare_bones/varint.h"

namespace entrypoint::snapshot_label_serialization {

[[nodiscard]] uint64_t size(const auto& snapshot, const auto& ids) noexcept {
  using BareBones::Encoding::VarInt;

  uint64_t size = 0;
  for (const auto id : ids) {
    for (const auto& [name, value] : snapshot[id]) {
      size += VarInt::length(name.size()) + name.size() + VarInt::length(value.size()) + value.size();
    }
  }
  return size;
}

[[nodiscard]] bool write(const auto& snapshot, const auto& ids, std::span<uint8_t> data, std::span<uint64_t> offsets) noexcept {
  using BareBones::Encoding::VarInt;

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

}  // namespace entrypoint::snapshot_label_serialization
