#pragma once

#include "bit_sequence.h"
#include "timestamp/encoder.h"

namespace series_data::encoder {

template <BareBones::ReallocatorInterface Reallocator>
class PROMPP(packed) OutdatedEncoder {
 public:
  using Stream = BareBones::CompactBitSequence<kAllocationSizesTable, Reallocator, 1024>;

  PROMPP(inline) OutdatedEncoder(int64_t timestamp, double value) : count_{1} {
    timestamp_encoder_.encode(timestamp, stream_);
    values_encoder_.encode_first(value, stream_);
  }

  [[nodiscard]] PROMPP(inline) double last_value() const noexcept { return values_encoder_.value(); }
  [[nodiscard]] PROMPP(inline) int64_t timestamp() const noexcept { return timestamp_encoder_.timestamp(); }

  [[nodiscard]] PROMPP(inline) uint32_t samples_count() const noexcept { return count_; }

  PROMPP(inline) void encode(int64_t timestamp, double value) {
    if (count_ == 1) [[unlikely]] {
      timestamp_encoder_.encode_delta(timestamp, stream_);
    } else {
      timestamp_encoder_.encode_delta_of_delta(timestamp, stream_);
    }
    values_encoder_.encode(value, stream_);
    ++count_;
  }

  [[nodiscard]] PROMPP(inline) size_t allocated_memory() const noexcept { return stream_.allocated_memory(); }
  [[nodiscard]] PROMPP(inline) const Stream& stream() const noexcept { return stream_; }

 private:
  using TimestampEncoder = BareBones::Encoding::Gorilla::ZigZagTimestampEncoder<>;
  using ValuesEncoder = BareBones::Encoding::Gorilla::ValuesEncoder;

  TimestampEncoder timestamp_encoder_;
  ValuesEncoder values_encoder_;
  Stream stream_;
  uint32_t count_{};
};

}  // namespace series_data::encoder

template <BareBones::ReallocatorInterface Reallocator>
struct BareBones::IsTriviallyReallocatable<series_data::encoder::OutdatedEncoder<Reallocator>> : std::true_type {};
