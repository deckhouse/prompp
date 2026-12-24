#pragma once

#include <cassert>

#include <algorithm>
#include <atomic>
#include <bitset>
#include <limits>
#include <numeric>
#include <ranges>

#include "bit.h"
#include "concepts.h"
#include "memory.h"
#include "streams.h"
#include "type_traits.h"

namespace BareBones {

template <ReallocatorInterface Reallocator = DefaultReallocator>
class GenericBitset {
  /**
   * Why??? Why another bitset??? Why no std::bitset?
   *
   * I've tested std::vector<bool> and roaring bitset, they both are significantly
   * slower:
   * - std::vector<bool> has no way of quickly iterating through set items
   * - roaring bitmap is not that quick if you can afford to hold the whole
   *   bitset in memory (including unset parts), which is the case
   */
  using Memory = BareBones::Memory<MemoryControlBlockWithItemCount, uint64_t, Reallocator>;
  Memory data_;

 public:
  static constexpr auto kNotFound = std::numeric_limits<uint32_t>::max();

  void reserve(size_t size) noexcept {
    if (__builtin_expect(size > std::numeric_limits<uint32_t>::max(), false))
      std::abort();

    const auto size_in_uint64_elements = Bit::to_ceil_units<uint64_t>(size);

    if (size_in_uint64_elements <= data_.size()) {
      return;
    }

    data_.grow_to_fit_at_least_and_fill_with_zeros(size_in_uint64_elements);
  }

  void resize(size_t new_size) noexcept {
    reserve(new_size);

    // unset on downsize
    if (new_size < size()) {
      const uint64_t new_size_in_uint64_elements = (new_size + 63) >> 6;
      const uint64_t original_size_in_uint64_elements = (size() + 63) >> 6;
      std::memset(data_ + new_size_in_uint64_elements, 0, (original_size_in_uint64_elements - new_size_in_uint64_elements) << 3);
      data_[new_size >> 6] &= ~(0xFFFFFFFFFFFFFFFF << (new_size & 0x3F));
    }

    set_size(static_cast<uint32_t>(new_size));
  }

  // TODO shrink_to_fit

  [[nodiscard]] PROMPP(inline) size_t size() const noexcept { return data_.control_block().items_count; }

  [[nodiscard]] PROMPP(inline) size_t capacity() const noexcept { return static_cast<size_t>(data_.size()) * 64; }

  [[nodiscard]] PROMPP(inline) bool empty() const noexcept {
    return std::ranges::all_of(data_, [](const uint64_t v) { return v == 0; });
  }

  [[nodiscard]] PROMPP(inline) bool is_set(uint32_t v) const noexcept { return v < size() && (data_[v >> 6] & (1ull << (v & 0x3F))) != 0; }

  // Like set_atomic, the caller guarantees v < size(): only the word load races with concurrent set_atomic calls.
  [[nodiscard]] PROMPP(inline) bool is_set_atomic(uint32_t v) const noexcept {
    assert(v < size());
    return (std::atomic_ref{const_cast<uint64_t&>(data_[v >> 6])}.load(std::memory_order_relaxed) & (1ull << (v & 0x3F))) != 0;
  }

  PROMPP(inline) void set(uint32_t v) noexcept {
    if (v >= size()) [[unlikely]] {
      resize(v + 1);
    }

    data_[v >> 6] |= (1ull << (v & 0x3F));
  }

  PROMPP(inline) void set_atomic(uint32_t v) noexcept {
    assert(v < size());
    std::atomic_ref{data_[v >> 6]} |= (1ull << (v & 0x3F));
  }

  template <class It>
  PROMPP(inline) void set(It begin, It end) noexcept {
    for (auto it = begin; it != end; ++it) {
      set(*it);
    }
  }

  PROMPP(inline) void set(std::initializer_list<uint32_t> values) noexcept { set(values.begin(), values.end()); }

  PROMPP(inline) void reset(uint32_t v) noexcept {
    assert(v < size());
    data_[v >> 6] &= ~(1ull << (v & 0x3F));
  }

  PROMPP(inline) void reset_atomic(uint32_t v) noexcept {
    assert(v < size());
    std::atomic_ref{data_[v >> 6]} &= ~(1ull << (v & 0x3F));
  }

  template <class It>
  PROMPP(inline) void reset(It begin, It end) noexcept {
    for (auto it = begin; it != end; ++it) {
      reset(*it);
    }
  }

  PROMPP(inline) void reset(std::initializer_list<uint32_t> values) noexcept { reset(values.begin(), values.end()); }

  PROMPP(inline) bool operator[](uint32_t v) const noexcept {
    assert(v < size());
    return (data_[v >> 6] & (1ull << (v & 0x3F))) > 0;
  }

  void clear() noexcept {
    if (size() != 0) {
      const uint64_t size_in_uint64_elements = (size() + 63) >> 6;
      assert(size_in_uint64_elements <= data_.size());
      std::memset(data_, 0, size_in_uint64_elements << 3);
    }
    set_size(0);
  }

  class IteratorSentinel {};

  class Iterator {
    const uint64_t* data_{};

    uint32_t last_block_n_{};
    uint32_t block_n_{};
    uint64_t block_;
    uint32_t j_{64};

    PROMPP(inline) void next() noexcept {
      if (!block_ && block_n_ != last_block_n_) {
        while (++block_n_ != last_block_n_ && !data_[block_n_]) {
        }
        block_ = data_[block_n_];
      }

      j_ = std::countr_zero(block_);
      block_ &= ~(1ull << j_);
    }

   public:
    using iterator_category = std::input_iterator_tag;
    using value_type = uint32_t;
    using difference_type = std::ptrdiff_t;

    Iterator() = default;
    explicit PROMPP(inline) Iterator(const uint64_t* data, uint32_t size, uint32_t i) noexcept
        : data_(data), last_block_n_(size ? ((size - 1) >> 6) : 0), block_n_(i >> 6), j_(i & 0x3F) {
      block_ = size ? data_[block_n_] : 0;
      next();
    }

    PROMPP(inline) uint32_t operator*() const noexcept { return (block_n_ << 6) | j_; }
    PROMPP(inline) Iterator& operator++() noexcept {
      next();
      return *this;
    }
    PROMPP(inline) Iterator operator++(int) noexcept {
      const Iterator retval = *this;
      next();
      return retval;
    }
    PROMPP(inline) bool operator==(const Iterator& other) const noexcept { return block_n_ == other.block_n_ && j_ == other.j_; }
    PROMPP(inline) bool operator==(const IteratorSentinel&) const noexcept { return block_n_ == last_block_n_ && j_ == 64; }
  };

  using const_iterator = Iterator;

  [[nodiscard]] PROMPP(inline) auto begin() const noexcept { return Iterator(data_, size(), 0); }
  [[nodiscard]] static PROMPP(inline) auto end() noexcept { return IteratorSentinel(); }

  class ZeroIterator {
    const uint64_t* data_{};
    uint32_t size_{};
    uint32_t last_block_n_{};
    uint32_t block_n_{};
    uint32_t j_{64};
    uint64_t block_{};

    [[nodiscard]] PROMPP(inline) uint64_t build_zero_masked_block(uint32_t block_n) const noexcept {
      uint64_t block = ~data_[block_n];
      if (block_n == last_block_n_) [[unlikely]] {
        const uint32_t last_bits = size_ & 0x3F;
        if (last_bits != 0) {
          block &= ((uint64_t{1} << last_bits) - 1);
        }
      }
      return block;
    }

    PROMPP(inline) void next() noexcept {
      while (true) {
        if (!block_) {
          if (block_n_ == last_block_n_) [[unlikely]] {
            j_ = 64;
            return;
          }
          ++block_n_;
          block_ = build_zero_masked_block(block_n_);
          continue;
        }

        j_ = std::countr_zero(block_);
        block_ &= ~(uint64_t{1} << j_);
        return;
      }
    }

   public:
    using iterator_category = std::input_iterator_tag;
    using value_type = uint32_t;
    using difference_type = std::ptrdiff_t;

    ZeroIterator() = default;
    explicit PROMPP(inline) ZeroIterator(const uint64_t* data, uint32_t size) noexcept : data_(data), size_(size) {
      if (size_ == 0 || !data_) {
        return;
      }

      last_block_n_ = (size_ - 1) >> 6;
      block_ = build_zero_masked_block(block_n_);
      next();
    }

    PROMPP(inline) uint32_t operator*() const noexcept { return (block_n_ << 6) | j_; }
    PROMPP(inline) ZeroIterator& operator++() noexcept {
      next();
      return *this;
    }
    PROMPP(inline) ZeroIterator operator++(int) noexcept {
      const ZeroIterator retval = *this;
      next();
      return retval;
    }
    PROMPP(inline) bool operator==(const ZeroIterator& other) const noexcept { return block_n_ == other.block_n_ && j_ == other.j_; }
    PROMPP(inline) bool operator==(const IteratorSentinel&) const noexcept { return j_ == 64; }
  };

  struct Zeroes {
    const uint64_t* data{};
    uint32_t size{};

    [[nodiscard]] PROMPP(inline) auto begin() const noexcept { return ZeroIterator(data, size); }
    [[nodiscard]] static PROMPP(inline) auto end() noexcept { return IteratorSentinel(); }
  };

  [[nodiscard]] PROMPP(inline) Zeroes zeroes() const noexcept { return Zeroes{.data = data_, .size = static_cast<uint32_t>(size())}; }

  [[nodiscard]] PROMPP(inline) uint32_t zerocount() const noexcept { return static_cast<uint32_t>(size()) - popcount(); }

  [[nodiscard]] PROMPP(inline) size_t allocated_memory() const noexcept { return data_.allocated_memory(); }

  [[nodiscard]] PROMPP(inline) uint32_t popcount() const noexcept {
    return std::accumulate(data_.begin(), data_.end(), 0U, [](uint32_t count, uint64_t word) { return count + std::popcount(word); });
  }

  // The caller must prevent resizing and non-atomic access to the words during the count.
  [[nodiscard]] PROMPP(inline) uint32_t popcount_atomic() const noexcept {
    uint32_t count = 0;
    const auto word_count = Bit::to_ceil_units<uint64_t>(size());
    for (size_t i = 0; i < word_count; ++i) {
      count += std::popcount(std::atomic_ref<const uint64_t>{data_[i]}.load(std::memory_order_relaxed));
    }

    return count;
  }

  [[nodiscard]] PROMPP(inline) uint32_t last_significant_bit() const noexcept {
    const auto begin = data_.begin();
    for (auto ptr = begin + data_.size(); ptr-- != begin;) {
      if (*ptr != 0) {
        return static_cast<uint32_t>((ptr - begin) * Bit::unit_bits<uint64_t> + std::bit_width(*ptr) - 1);
      }
    }

    return kNotFound;
  }

  [[nodiscard]] PROMPP(inline) uint32_t get_write_size() const noexcept {
    const uint32_t data_size_in_bytes = memory_size_in_bytes();
    return sizeof(data_size_in_bytes) + data_size_in_bytes;
  }

  template <OutputStream S>
  PROMPP(inline) void write_to(S& stream) const noexcept {
    const uint32_t data_size_in_bits = size();
    const uint32_t data_size_in_bytes = memory_size_in_bytes();

    if constexpr (BareBones::concepts::has_reserve<S>) {
      stream.reserve(sizeof(data_size_in_bits) + data_size_in_bytes);
    }

    stream.write(reinterpret_cast<const char*>(&data_size_in_bits), sizeof(data_size_in_bits));
    stream.write(reinterpret_cast<const char*>(data_.begin()), data_size_in_bytes);
  }

  static PROMPP(inline) Iterator create_read_iterator(std::span<const uint8_t>& buffer) noexcept {
    if (buffer.size() < sizeof(uint32_t)) [[unlikely]] {
      return Iterator{nullptr, 0, 0};
    }

    uint32_t bit_count = 0;
    std::memcpy(&bit_count, buffer.data(), sizeof(uint32_t));
    buffer = buffer.subspan(sizeof(uint32_t));

    const uint32_t uint64_count = BareBones::Bit::to_ceil_units<uint64_t>(bit_count);
    const uint32_t byte_count = uint64_count * sizeof(uint64_t);
    if (buffer.size() < byte_count) [[unlikely]] {
      return Iterator{nullptr, 0, 0};
    }

    const std::span bit_data(reinterpret_cast<const uint64_t*>(buffer.data()), uint64_count);
    buffer = buffer.subspan(byte_count);

    return Iterator(bit_data.data(), bit_count, 0);
  }

  [[nodiscard]] bool read_from(std::istream& stream) {
    uint32_t bit_count{};
    stream.read(reinterpret_cast<char*>(&bit_count), sizeof(uint32_t));
    if (stream.gcount() != sizeof(uint32_t)) [[unlikely]] {
      return false;
    }

    if (bit_count == 0) {
      return true;
    }

    resize(bit_count);
    const auto size_in_bytes = static_cast<std::streamsize>(memory_size_in_bytes(bit_count));
    stream.read(reinterpret_cast<char*>(data_.begin()), size_in_bytes);

    return stream.gcount() == size_in_bytes;
  }

 private:
  PROMPP(inline) void set_size(uint32_t new_size) noexcept { data_.control_block().items_count = new_size; }

  [[nodiscard]] static PROMPP(inline) size_t memory_size_in_bytes(uint32_t bytes) noexcept {
    return Bit::to_ceil_units<uint64_t>(bytes) * sizeof(uint64_t);
  }
  [[nodiscard]] PROMPP(inline) size_t memory_size_in_bytes() const noexcept { return memory_size_in_bytes(size()); }
};

using Bitset = GenericBitset<DefaultReallocator>;

template <ReallocatorInterface Reallocator>
struct IsTriviallyReallocatable<GenericBitset<Reallocator>> : std::true_type {};

template <ReallocatorInterface Reallocator>
struct IsZeroInitializable<GenericBitset<Reallocator>> : std::true_type {};

}  // namespace BareBones

// GenericBitset::size() is the allocated bit width, not ranges::distance(begin, end) (set-bit
// count). GCC 14+ libstdc++ uses sized-range fast paths in std::ranges::equal; disable them.
namespace std::ranges {

template <BareBones::ReallocatorInterface R>
inline constexpr bool disable_sized_range<BareBones::GenericBitset<R>> = true;

}  // namespace std::ranges
