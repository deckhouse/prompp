#pragma once

#include <algorithm>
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

void write(const auto& snapshot, const auto& ids, std::span<uint8_t> data, std::span<uint64_t> offsets) noexcept {
  using BareBones::Encoding::VarInt;

  if (data.empty()) {
    std::ranges::fill(offsets, uint64_t{0});
    return;
  }

  auto* cursor = data.data();
  auto* offset = offsets.data();
  *offset++ = 0;

  const auto write_string = [&cursor](std::string_view text) PROMPP(lambda_inline) {
    cursor += VarInt::write(cursor, static_cast<uint64_t>(text.size()));
    if (!text.empty()) {
      std::memcpy(cursor, text.data(), text.size());
      cursor += text.size();
    }
  };
  for (const auto id : ids) {
    for (const auto& [name, value] : snapshot[id]) {
      write_string(name);
      write_string(value);
    }
    *offset++ = static_cast<uint64_t>(cursor - data.data());
  }
}

}  // namespace entrypoint::snapshot_label_serialization
