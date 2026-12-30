#pragma once

#include <algorithm>
#include <bit>
#include <cstdlib>
#include <fstream>

#include <experimental/scope>
#include <span>

#include "bit.h"
#include "exception.h"
#include "memory.h"
#include "preprocess.h"
#include "streams.h"
#include "type_traits.h"

namespace BareBones {

struct AllocationSize {
  uint32_t bits{};

  constexpr AllocationSize() = default;
  explicit constexpr AllocationSize(uint32_t size_in_bytes) : bits(Bit::to_bits(size_in_bytes)) {}

  friend PROMPP(inline) constexpr bool operator>(AllocationSize a, uint32_t b) noexcept { return a.bits > b; }
  friend PROMPP(inline) constexpr bool operator>(uint32_t a, AllocationSize b) noexcept { return a > b.bits; }

  [[nodiscard]] PROMPP(inline) constexpr uint32_t bytes() const noexcept { return Bit::to_bytes(bits); }
};

class BitSequenceReader {
 public:
  constexpr BitSequenceReader(const uint8_t* begin, uint64_t size) noexcept : begin_(begin), size_(size) {}

  [[nodiscard]] PROMPP(inline) uint32_t read_bits_u32(uint8_t size) const noexcept {
    assert(size <= 32);
    return Bit::bextr(*reinterpret_cast<const uint64_t*>(begin_ + (i_ >> 3)), i_ & 0b111, size);
  }

  [[nodiscard]] PROMPP(inline) uint64_t read_bits_u56(uint8_t size) const noexcept {
    assert(size <= 56);
    return Bit::bextr(*reinterpret_cast<const uint64_t*>(begin_ + (i_ >> 3)), i_ & 0b111, size);
  }

  [[nodiscard]] PROMPP(inline) uint64_t read_bits_u64(uint8_t size) const noexcept {
    assert(size <= 64);
    return Bit::bextr(Bit::bextr(*reinterpret_cast<const uint64_t*>(begin_ + (i_ >> 3)), i_ & 0b111, 8 - (i_ & 0b111)) |
                          (Bit::bextr(*reinterpret_cast<const uint64_t*>(begin_ + (i_ >> 3) + 1), 0, 64) << (8 - (i_ & 0b111))),
                      0, size);
  }

  [[nodiscard]] PROMPP(inline) uint32_t read_u32() const noexcept { return *reinterpret_cast<const uint64_t*>(begin_ + (i_ >> 3)) >> (i_ & 0b111); }

  [[nodiscard]] PROMPP(inline) uint64_t read_u56() const noexcept {
    return Bit::bextr(*reinterpret_cast<const uint64_t*>(begin_ + (i_ >> 3)), i_ & 0b111, 56);
  }

  [[nodiscard]] PROMPP(inline) uint64_t read_u64() const noexcept {
    return Bit::bextr(*reinterpret_cast<const uint64_t*>(begin_ + (i_ >> 3)), i_ & 0b111, 8 - (i_ & 0b111)) |
           (Bit::bextr(*reinterpret_cast<const uint64_t*>(begin_ + (i_ >> 3) + 1), 0, 64) << (8 - (i_ & 0b111)));
  }

  PROMPP(inline) void ff(uint64_t size) noexcept {
    // it is sufficient to check range only here, because it is not allowed to read more than 28 bytes ahead of
    // i_ before calling ff and function reserve_enough_memory always reserve extra 28 bytes on the tail
    assert(i_ + size <= size_);

    i_ += size;
  }

  [[nodiscard]] PROMPP(inline) uint64_t left() const noexcept { return i_ <= size_ ? size_ - i_ : 0; }

  [[nodiscard]] PROMPP(inline) bool eof() const noexcept { return i_ == size_; }
  [[nodiscard]] PROMPP(inline) uint64_t position() const noexcept { return i_; }

  [[nodiscard]] PROMPP(inline) uint32_t consume_bits_u32(uint8_t size) noexcept {
    const uint32_t res = read_bits_u32(size);
    ff(size);
    return res;
  }

  [[nodiscard]] PROMPP(inline) uint64_t consume_bits_u56(uint8_t size) noexcept {
    const uint64_t res = read_bits_u56(size);
    ff(size);
    return res;
  }

  [[nodiscard]] PROMPP(inline) uint64_t consume_bits_u64(uint8_t size) noexcept {
    const uint64_t res = read_bits_u64(size);
    ff(size);
    return res;
  }

  [[nodiscard]] PROMPP(inline) uint32_t consume_u32() noexcept {
    const uint32_t res = read_u32();
    ff(32);
    return res;
  }

  [[nodiscard]] PROMPP(inline) uint64_t consume_u56() noexcept {
    const uint64_t res = read_u56();
    ff(56);
    return res;
  }

  [[nodiscard]] PROMPP(inline) uint64_t consume_u64() noexcept {
    const uint64_t res = read_u64();
    ff(64);
    return res;
  }

  [[nodiscard]] PROMPP(inline) uint64_t consume_u64_svbyte_2468() noexcept {
    const uint8_t code = consume_bits_u32(2);
    const uint8_t size_in_bits = (code + 1) << (1 + 3);

    return consume_bits_u64(size_in_bits);
  }

  PROMPP(inline) void ff_u64_svbyte_2468() noexcept {
    const uint8_t code = consume_bits_u32(2);
    const uint8_t size_in_bits = (code + 1) << (1 + 3);

    return ff(size_in_bits);
  }

  [[nodiscard]] PROMPP(inline) uint64_t consume_u64_svbyte_0248() noexcept {
    const uint8_t code = consume_bits_u32(2);

    if (const uint8_t size_in_bits = (code + (code == 3)) << (1 + 3); size_in_bits > 0) [[likely]] {
      return consume_bits_u64(size_in_bits);
    }

    return 0;
  }

  PROMPP(inline) void ff_u64_svbyte_0248() noexcept {
    const uint8_t code = consume_bits_u32(2);

    if (const uint8_t size_in_bits = (code + (code == 3)) << (1 + 3); size_in_bits > 0) [[likely]] {
      ff(size_in_bits);
    }
  }

  [[nodiscard]] PROMPP(inline) double consume_d64_svbyte_0468() noexcept {
    const uint8_t code = consume_bits_u32(2);

    if (const uint8_t size_in_bits = (code + (code != 0)) << (1 + 3); size_in_bits > 0) [[likely]] {
      return std::bit_cast<double>(consume_bits_u64(size_in_bits) << (64 - size_in_bits));
    }

    return 0.0;
  }

  PROMPP(inline) void ff_d64_svbyte_0468() noexcept {
    const uint8_t code = consume_bits_u32(2);

    if (const uint8_t size_in_bits = (code + (code != 0)) << (1 + 3); size_in_bits > 0) [[likely]] {
      ff(size_in_bits);
    }
  }

 private:
  const uint8_t* begin_;
  uint64_t i_ = 0;
  uint64_t size_;
};

#pragma pack(push, 1)

template <std::array kAllocationSizesTable, uint32_t kReservedSizeBits, ReallocatorInterface Reallocator = DefaultReallocator, uint32_t kGrowthStepBytes = 0>
  requires std::is_same_v<typename decltype(kAllocationSizesTable)::value_type, AllocationSize>
class CompactBitSequenceBase {
 public:
  static_assert(std::size(kAllocationSizesTable) > 0);
  static_assert(kAllocationSizesTable[0].bytes() == 0);

  using SharedPtr = BareBones::SharedPtr<uint8_t, SharedPtrControlBlock, Reallocator>;

  CompactBitSequenceBase() = default;
  PROMPP(inline) CompactBitSequenceBase(const CompactBitSequenceBase& other)
      : memory_(other.stream_allocated_memory(), 0), size_in_bits_(other.size_in_bits_), allocation_(other.allocation_) {
    std::memcpy(memory_.get(), other.memory_.get(), other.stream_allocated_memory());
  }
  PROMPP(inline) CompactBitSequenceBase(CompactBitSequenceBase&& other) noexcept
      : memory_(std::move(other.memory_)),
        size_in_bits_(std::exchange(other.size_in_bits_, 0)),
        allocation_(std::exchange(other.allocation_, {})) {}

  PROMPP(inline) CompactBitSequenceBase& operator=(const CompactBitSequenceBase& other) {
    if (this != &other) [[likely]] {
      const auto size = other.stream_allocated_memory();
      memory_.reallocate(0, size);
      std::memcpy(memory_.get(), other.memory_.get(), size);

      size_in_bits_ = other.size_in_bits_;
      allocation_ = other.allocation_;
    }

    return *this;
  }

  PROMPP(inline) CompactBitSequenceBase& operator=(CompactBitSequenceBase&& other) noexcept {
    if (this != &other) [[likely]] {
      memory_ = std::move(other.memory_);
      size_in_bits_ = std::exchange(other.size_in_bits_, 0);
      allocation_ = std::exchange(other.allocation_, {});
    }

    return *this;
  }

  PROMPP(inline) bool operator==(const CompactBitSequenceBase& other) const noexcept {
    return size_in_bits_ == other.size_in_bits_ && std::memcmp(memory_.get(), other.memory_.get(), size_in_bytes()) == 0;
  }

  PROMPP(inline) void clear() noexcept {
    memory_.clear();
    size_in_bits_ = 0;
    allocation_ = {};
  }

  [[nodiscard]] static consteval uint32_t reserved_size_in_bits() noexcept { return kReservedSizeBits; }
  [[nodiscard]] static consteval uint32_t reserved_size_in_bytes() noexcept { return Bit::to_bytes(kReservedSizeBits); }
  [[nodiscard]] static consteval const auto& reserved_bytes_for_reader() noexcept {
    static constexpr std::array<char, reserved_size_in_bytes()> kReservedBytesForReader{};
    return kReservedBytesForReader;
  }

  [[nodiscard]] PROMPP(inline) uint32_t size_in_bits() const noexcept { return size_in_bits_; }
  [[nodiscard]] PROMPP(inline) uint32_t size_in_bytes() const noexcept { return Bit::to_ceil_bytes(uint64_t{size_in_bits()}); }
  [[nodiscard]] PROMPP(inline) uint32_t allocated_memory() const noexcept {
    return stream_allocated_memory() + (memory_.get() != nullptr ? SharedPtr::kControlBlockSize : 0);
  }
  [[nodiscard]] PROMPP(inline) uint8_t allocation_size_index() const noexcept { return allocation_.index; }
  [[nodiscard]] PROMPP(inline) bool is_read_only() const noexcept { return allocation_.index == kNoAllocationIndex; }
  [[nodiscard]] PROMPP(inline) bool has_extended_capacity() const noexcept { return allocation_.index == kAllocationSizesTable.size(); }
  [[nodiscard]] PROMPP(inline) std::span<const uint8_t> filled_bytes() const noexcept { return {memory_.get(), Bit::to_bytes(size_in_bits())}; }
  template <class T>
  [[nodiscard]] PROMPP(inline) std::span<const T> bytes() const noexcept {
    return {reinterpret_cast<T*>(memory_.get()), size_in_bytes() / sizeof(T)};
  }
  [[nodiscard]] PROMPP(inline) std::span<const uint8_t> bytes() const noexcept { return bytes<uint8_t>(); }
  [[nodiscard]] PROMPP(inline) const uint8_t* raw_bytes() const noexcept { return memory_.get(); }
  [[nodiscard]] PROMPP(inline) uint8_t* raw_bytes() noexcept { return memory_.get(); }
  [[nodiscard]] PROMPP(inline) SharedPtr shared_memory() const noexcept { return memory_; }

  PROMPP(inline) void shrink_to_fit() noexcept {
    const auto size = Bit::to_ceil_bytes(uint64_t{size_in_bits()} + kReservedSizeBits);
    memory_.reallocate(stream_allocated_memory(), size);
    allocation_.index = kNoAllocationIndex;
  }

  PROMPP(inline) void rewind() noexcept {
    if (size_in_bits() == 0) [[unlikely]] {
      return;
    }

    if (memory_.non_atomic_is_unique()) [[likely]] {
      memset(memory_.get(), '\0', stream_allocated_memory());
    } else {
      clear();
      return;
    }

    size_in_bits_ = 0;
  }

 protected:
  static constexpr uint8_t kNoAllocationIndex = std::numeric_limits<uint8_t>::max();
  static_assert(kAllocationSizesTable.size() < kNoAllocationIndex);

  struct FixedAllocation {
    uint8_t index{};
  };
  struct GrowingAllocation {
    uint8_t index{};
    AllocationSize capacity{};
  };

  SharedPtr memory_;
  uint32_t size_in_bits_{};
  std::conditional_t<kGrowthStepBytes == 0, FixedAllocation, GrowingAllocation> allocation_{};

  [[nodiscard]] PROMPP(inline) AllocationSize writable_capacity() const noexcept {
    if (allocation_.index < kAllocationSizesTable.size()) [[likely]] {
      return kAllocationSizesTable[allocation_.index];
    }
    if constexpr (kGrowthStepBytes != 0) {
      if (has_extended_capacity()) {
        return allocation_.capacity;
      }
    }
    std::abort();
  }

  PROMPP(inline) void reserve_enough_memory_if_needed(uint32_t additional_bits = 0) noexcept {
    const auto needed_bits = uint64_t{size_in_bits()} + additional_bits + kReservedSizeBits;
    const auto capacity = writable_capacity();
    if (needed_bits > capacity.bits) [[unlikely]] {
      grow(capacity.bytes(), needed_bits);
    }
  }

  void grow(uint32_t old_size, uint64_t needed_bits) noexcept {
    if (needed_bits > std::numeric_limits<uint32_t>::max()) [[unlikely]] {
      std::abort();
    }

    size_t index = allocation_.index;
    while (index < kAllocationSizesTable.size() && needed_bits > kAllocationSizesTable[index].bits) {
      ++index;
    }

    AllocationSize capacity;
    if (index < kAllocationSizesTable.size()) {
      capacity = kAllocationSizesTable[index];
    } else if constexpr (kGrowthStepBytes != 0) {
      constexpr auto kHeader = SharedPtr::kControlBlockSize;
      const auto required = Bit::to_ceil_bytes(needed_bits) + kHeader;
      const auto request = std::max(required, uint64_t{old_size} + kHeader + kGrowthStepBytes);
      const auto total = Reallocator::allocation_size(request);
      if (total < request || total > Bit::to_bytes(std::numeric_limits<uint32_t>::max()) + kHeader) [[unlikely]] {
        std::abort();
      }
      capacity = AllocationSize(total - kHeader);
    } else {
      std::abort();
    }

    const auto new_size = capacity.bytes();
    memory_.reallocate(old_size, new_size);
    std::memset(memory_.get() + old_size, 0, new_size - old_size);
    allocation_.index = index;
    if constexpr (kGrowthStepBytes != 0) {
      allocation_.capacity = capacity;
    }
  }

  template <class T>
  [[nodiscard]] PROMPP(inline) T* unfilled_memory() const noexcept {
    return reinterpret_cast<T*>(memory_.get() + Bit::to_bytes(size_in_bits()));
  }

  [[nodiscard]] PROMPP(inline) uint32_t unfilled_bits_in_byte() const noexcept { return size_in_bits() % Bit::kByteBits; }

  [[nodiscard]] PROMPP(inline) uint32_t stream_allocated_memory() const noexcept {
    return is_read_only() ? (size_in_bytes() + reserved_size_in_bytes()) : writable_capacity().bytes();
  }
};

#pragma pack(pop)

template <size_t size>
consteval std::array<AllocationSize, size> prepare_allocation_sizes_table(const std::array<AllocationSize, size>& table) {
  std::array<AllocationSize, size> new_table;
  for (size_t i = 1; i < size; ++i) {
    new_table[i] = AllocationSize(table[i].bytes() - sizeof(SharedPtrControlBlock));
  }
  return new_table;
}

template <const std::array kAllocationSizesTable, ReallocatorInterface Reallocator = DefaultReallocator, uint32_t kGrowthStepBytes = 0>
  requires std::is_same_v<typename decltype(kAllocationSizesTable)::value_type, AllocationSize>
class PROMPP(packed) CompactBitSequence
    : public CompactBitSequenceBase<kAllocationSizesTable, Bit::to_bits(sizeof(uint64_t) + 1), Reallocator, kGrowthStepBytes> {
 public:
  using Base = CompactBitSequenceBase<kAllocationSizesTable, Bit::to_bits(sizeof(uint64_t) + 1), Reallocator, kGrowthStepBytes>;
  using Base::size_in_bits;

  [[nodiscard]] PROMPP(inline) BitSequenceReader reader() const noexcept { return {Base::memory_.get(), size_in_bits()}; };

  PROMPP(inline) void trim_lower_bytes(uint32_t bytes_count) {
    assert(Bit::to_bits(bytes_count) <= Base::size_in_bits());
    const size_t new_size_in_bytes = Base::size_in_bytes() - bytes_count;
    memmove(Base::memory_.get(), Base::memory_.get() + bytes_count, new_size_in_bytes);
    memset(Base::memory_.get() + new_size_in_bytes, '\0', bytes_count);
    size_in_bits_ -= Bit::to_bits(bytes_count);
  }

  PROMPP(inline) void push_back_single_zero_bit() noexcept {
    reserve_enough_memory_if_needed();
    ++size_in_bits_;
  }
  PROMPP(inline) void push_back_single_zero_bit(uint32_t count) noexcept {
    reserve_enough_memory_if_needed(count);
    size_in_bits_ += count;
  }
  PROMPP(inline) void push_back_single_one_bit() noexcept {
    reserve_enough_memory_if_needed();
    *Base::template unfilled_memory<uint32_t>() |= 0b1u << unfilled_bits_in_byte();
    ++size_in_bits_;
  }
  PROMPP(inline) void push_back_bits_u32(uint32_t size, uint32_t data) noexcept {
    assert(size <= Bit::to_bits(sizeof(uint32_t)));

    reserve_enough_memory_if_needed();
    *Base::template unfilled_memory<uint64_t>() |= static_cast<uint64_t>(data) << unfilled_bits_in_byte();
    size_in_bits_ += size;
  }
  PROMPP(inline) void push_back_u64(uint64_t data) noexcept { push_back_bits_u64(64, data); }
  PROMPP(inline) void push_back_bits_u64(uint32_t size, uint64_t data) noexcept {
    assert(size <= Bit::to_bits(sizeof(uint64_t)));

    reserve_enough_memory_if_needed();

    auto* memory = Base::template unfilled_memory<uint8_t>();
    *reinterpret_cast<uint64_t*>(memory) |= data << unfilled_bits_in_byte();
    *reinterpret_cast<uint64_t*>(memory + 1) |= data >> (8 - unfilled_bits_in_byte());

    size_in_bits_ += size;
  }
  PROMPP(inline) void push_back_d64_svbyte_0468(double val) noexcept {
    // for double skip trail z instead of lead z

    uint8_t size_in_bytes = Bit::to_bytes(64 + 15 - std::countr_zero(std::bit_cast<uint64_t>(val))) & 0b1110;
    size_in_bytes += static_cast<bool>(size_in_bytes & 0b111) << 1;
    const uint8_t code = (size_in_bytes >> 1) - (size_in_bytes != 0);

    push_back_bits_u32(2, code);
    if (size_in_bytes != 0) [[likely]] {
      push_back_bits_u64(Bit::to_bits(size_in_bytes), (std::bit_cast<uint64_t>(val)) >> (64 - Bit::to_bits(size_in_bytes)));
    }
  }
  PROMPP(inline) void push_back_u64_svbyte_2468(uint64_t val) noexcept {
    uint8_t size_in_bytes = ((64 + 15 - std::countl_zero(val)) >> 3) & 0b1110;

    size_in_bytes += (size_in_bytes == 0) << 1;
    const uint8_t code = (size_in_bytes >> 1) - 1;

    push_back_bits_u32(2, code);
    push_back_bits_u64(size_in_bytes << 3, val);
  }
  PROMPP(inline) void push_back_u64_svbyte_0248(uint64_t val) noexcept {
    uint8_t size_in_bytes = ((64 + 15 - std::countl_zero(val)) >> 3) & 0b1110;

    size_in_bytes += (size_in_bytes == 6) << 1;
    const uint8_t code = (size_in_bytes >> 1) - (size_in_bytes == 8);

    push_back_bits_u32(2, code);
    push_back_bits_u64(size_in_bytes << 3, val);
  }

  PROMPP(inline) void push_back_bytes(const uint8_t* bytes, uint32_t bit_count) noexcept {
    reserve_enough_memory_if_needed(bit_count);

    uint32_t count = Bit::to_ceil_bytes(bit_count);

    if (unfilled_bits_in_byte() == 0) [[unlikely]] {
      std::memcpy(Base::memory_.get() + Base::size_in_bytes(), bytes, count);
      size_in_bits_ += bit_count;
    } else {
      for (; count >= sizeof(uint64_t); count -= sizeof(uint64_t), bytes += sizeof(uint64_t)) {
        push_back_u64(*reinterpret_cast<const uint64_t*>(bytes));
      }

      for (; count >= sizeof(uint32_t); count -= sizeof(uint32_t), bytes += sizeof(uint32_t)) {
        push_back_bits_u32(Bit::to_bits(sizeof(uint32_t)), *reinterpret_cast<const uint32_t*>(bytes));
      }

      for (; count > 0; --count) {
        push_back_bits_u32(Bit::kByteBits, *bytes++);
      }
    }
  }

  PROMPP(inline) void push_back_bytes(std::span<const uint8_t> bytes) noexcept {
    if (bytes.size() > Bit::to_bytes(std::numeric_limits<uint32_t>::max())) [[unlikely]] {
      std::abort();
    }
    push_back_bytes(bytes.data(), Bit::to_bits(bytes.size()));
  }

 protected:
  using Base::size_in_bits_;

 private:
  using Base::reserve_enough_memory_if_needed;
  using Base::unfilled_bits_in_byte;
  using Base::unfilled_memory;
};

class BitSequence {
  size_t size_ = 0;

  size_t max_size_for_current_data_size_ = 0;
  Memory<MemoryControlBlock, uint8_t> data_;

  PROMPP(inline) void reserve_enough_memory_if_needed() noexcept {
    if (size_ >= max_size_for_current_data_size_) [[unlikely]] {
      reserve_memory(size_);
    }
  }

  PROMPP(inline) void reserve_memory(size_t bits_count) noexcept {
    // always reserve at least 12 extra bytes at the tail, because read/write can touch up to 12 bytes
    data_.grow_to_fit_at_least_and_fill_with_zeros((bits_count + 12 * 8 + 7) >> 3);
    max_size_for_current_data_size_ = (data_.size() << 3) - 12 * 8;
  }

  [[nodiscard]] PROMPP(inline) uint8_t unfilled_bits_count() const noexcept { return 8 - (size_ % 8); }

  static PROMPP(inline) void zero_bits(uint8_t& byte, uint8_t bits_count) noexcept {
    static constexpr uint8_t kFilledByte = 0b11111111;

    if (bits_count < 8) {
      byte &= kFilledByte >> bits_count;
    }
  }

 public:
  BitSequence() = default;
  BitSequence(const BitSequence&) = default;
  BitSequence(BitSequence&&) noexcept = default;

  PROMPP(inline) BitSequence(const BitSequence& other, size_t bits_count) : size_(bits_count) {
    if (!other.empty()) {
      reserve_memory(other.size_);
    }

    if (!empty()) {
      const auto bytes = size_in_bytes();
      std::memcpy(data_, other.data_, bytes);
      zero_bits(data_[bytes - 1], unfilled_bits_count());
    }
  }

  BitSequence& operator=(const BitSequence&) = default;
  BitSequence& operator=(BitSequence&&) noexcept = default;

  [[nodiscard]] PROMPP(inline) size_t size() const noexcept { return size_; }
  [[nodiscard]] PROMPP(inline) size_t size_in_bytes() const noexcept { return (size_ + 7) >> 3; }
  [[nodiscard]] PROMPP(inline) std::span<const uint8_t> filled_bytes() const noexcept { return {data_.operator const uint8_t*(), size_ / 8}; }
  [[nodiscard]] PROMPP(inline) std::span<const uint8_t> bytes() const noexcept { return {data_.operator const uint8_t*(), size_in_bytes()}; }

  [[nodiscard]] PROMPP(inline) size_t allocated_memory() const noexcept { return data_.allocated_memory(); }

  [[nodiscard]] PROMPP(inline) bool empty() const noexcept { return !size_; }

  PROMPP(inline) void clear() noexcept {
    if (size_ != 0 && !data_.empty())
      std::memset(data_, 0, (size_ + 7) >> 3);
    size_ = 0;
  }

  PROMPP(inline) void push_back_bits_u64(uint8_t size, uint64_t data) noexcept {
    assert(size <= 64);

    reserve_enough_memory_if_needed();

    *reinterpret_cast<uint64_t*>(data_ + (size_ >> 3)) |= data << (size_ & 0b111u);
    *reinterpret_cast<uint64_t*>(data_ + (size_ >> 3) + 4) |= data >> (32 - (size_ & 0b111u));

    size_ += size;
  }

  PROMPP(inline) void push_back_bits_u32(uint8_t size, uint32_t data) noexcept {
    assert(size <= 32);

    reserve_enough_memory_if_needed();

    *reinterpret_cast<uint64_t*>(data_ + (size_ >> 3)) |= static_cast<uint64_t>(data) << (size_ & 0b111u);

    size_ += size;
  }

  PROMPP(inline) void push_back_u64(uint64_t data) noexcept { push_back_bits_u64(64, data); }

  PROMPP(inline) void push_back_u32(uint64_t data) noexcept { push_back_bits_u32(32, data); }

  PROMPP(inline) void push_back_single_zero_bit() noexcept {
    reserve_enough_memory_if_needed();
    ++size_;
  }

  PROMPP(inline) void push_back_single_one_bit() noexcept {
    reserve_enough_memory_if_needed();
    *reinterpret_cast<uint32_t*>(data_ + (size_ >> 3)) |= 0b1u << (size_ & 0b111u);
    ++size_;
  }

  PROMPP(inline) void push_back_u64_svbyte_2468(uint64_t val) noexcept {
    uint8_t size_in_bytes = ((64 + 15 - std::countl_zero(val)) >> 3) & 0b1110;

    size_in_bytes += (size_in_bytes == 0) << 1;
    const uint8_t code = (size_in_bytes >> 1) - 1;

    push_back_bits_u32(2, code);
    push_back_bits_u64(size_in_bytes << 3, val);
  }

  PROMPP(inline) void push_back_u64_svbyte_0248(uint64_t val) noexcept {
    uint8_t size_in_bytes = ((64 + 15 - std::countl_zero(val)) >> 3) & 0b1110;

    size_in_bytes += (size_in_bytes == 6) << 1;
    const uint8_t code = (size_in_bytes >> 1) - (size_in_bytes == 8);

    push_back_bits_u32(2, code);
    if (const auto size_in_bits = Bit::to_bits(size_in_bytes); size_in_bits > 0) [[likely]] {
      push_back_bits_u64(size_in_bits, val);
    }
  }

  PROMPP(inline) void push_back_d64_svbyte_0468(double val) noexcept {
    // for double skip trail z instead of lead z

    uint8_t size_in_bytes = ((64 + 15 - std::countr_zero(std::bit_cast<uint64_t>(val))) >> 3) & 0b1110;
    size_in_bytes += static_cast<bool>(size_in_bytes & 0b111) << 1;
    const uint8_t code = (size_in_bytes >> 1) - (size_in_bytes != 0);

    push_back_bits_u32(2, code);
    if (const auto size_in_bits = Bit::to_bits(size_in_bytes); size_in_bits > 0) [[likely]] {
      push_back_bits_u64(size_in_bits, (std::bit_cast<uint64_t>(val)) >> (64 - size_in_bits));
    }
  }

  [[nodiscard]] PROMPP(inline) BitSequenceReader reader() const noexcept { return {data_, size_}; }

  [[nodiscard]] PROMPP(inline) size_t save_size() const noexcept {
    // version is written and read by methods put() and get() and they write and read 1 byte
    return 1 + sizeof(size_) + size_in_bytes();
  }

  template <OutputStream S>
  friend S& operator<<(S& out, const BitSequence& seq) {
    const auto exception_guard = scoped_stream_exceptions(out, std::ifstream::failbit | std::ifstream::badbit);

    // write version
    out.put(1);

    // write size
    out.write(reinterpret_cast<const char*>(&seq.size_), sizeof(seq.size_));

    // if there is nothing to write, we finish here
    if (!seq.size_) {
      return out;
    }

    // write data
    out.write(reinterpret_cast<const char*>(static_cast<const uint8_t*>(seq.data_)), seq.size_in_bytes());

    return out;
  }

  template <InputStream S>
  friend S& operator>>(S& in, BitSequence& seq) {
    assert(seq.empty());
    auto sg1 = std::experimental::scope_fail([&]() { seq.clear(); });

    // read version
    const uint8_t version = in.get();

    // return successfully, if stream is empty
    if (in.eof())
      return in;

    // check version
    if (version != 1) {
      throw BareBones::Exception(0x0c91c5ebad288f61, "Invalid BitSequence version %d got from input, only version 1 is supported", version);
    }

    const auto exception_guard = scoped_stream_exceptions(in, std::ifstream::failbit | std::ifstream::badbit | std::ifstream::eofbit);

    // read size
    in.read(reinterpret_cast<char*>(&seq.size_), sizeof(seq.size_));

    // read is completed, if there are no items
    if (!seq.size_) {
      return in;
    }

    // read data
    seq.reserve_enough_memory_if_needed();
    in.read(reinterpret_cast<char*>(static_cast<uint8_t*>(seq.data_)), seq.size_in_bytes());

    return in;
  }
};

template <>
struct IsTriviallyReallocatable<BitSequence> : std::true_type {};

template <>
struct IsZeroInitializable<BitSequence> : std::true_type {};

}  // namespace BareBones
