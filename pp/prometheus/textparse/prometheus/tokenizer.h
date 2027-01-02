#pragma once

#include <bit>
#include <cstdint>
#include <cstring>
#include <limits>
#include <string_view>

#if defined(__AVX2__)
#  include <immintrin.h>
#endif

#include "prometheus/textparse/types.h"

namespace PromPP::Prometheus::textparse::Prometheus {

class Tokenizer {
 public:
  Tokenizer();
  explicit Tokenizer(std::string_view str);

  void tokenize(std::string_view str) noexcept;

  Token next() noexcept {
    token_ = next_impl();
    return token_;
  }
  Token next_non_whitespace() noexcept {
    if (const auto token = next(); token == Token::kWhitespace) {
      return next();
    } else {
      return token;
    }
  }

  // Ordinary exporters emit key="value",... with no escapes or spaces
  // between tokens. Avoid a lexer dispatch for every punctuation mark.
  // Commit only after a complete pair and delimiter. At the start of
  // each name the lexer is in its labels state, exactly as after '{'.
  // An escape near the end of a long list must not rescan the prefix.
  template <class Visit>
  [[nodiscard]] bool try_plain_label_set(Visit&& visit) noexcept {
    if (token_ != Token::kBraceOpen) {
      return false;
    }
    const auto letter = [](char c) { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'; };
    auto p = cursor_ptr_;
    while (p < limit_ptr_ && letter(*p)) {
      // Keep a scalar path for the unpadded end of the HTTP body and
      // uncommon long labels. A failed SIMD probe does not advance p or
      // call visit, so the lexer can still recover at the original name.
      const auto name_start = p;
      const char* name_end;
      const char* end;
#if defined(__AVX2__)
      if (limit_ptr_ - p < 32 || !plain_pair(p, name_end, end))
#endif
      {
        ++p;
        while (p < limit_ptr_ && (letter(*p) || (*p >= '0' && *p <= '9'))) {
          ++p;
        }
        if (limit_ptr_ - p < 5 || p[0] != '=' || p[1] != '"') {
          return false;
        }
        name_end = p;
        p += 2;
        end = static_cast<const char*>(std::memchr(p, '"', limit_ptr_ - p));
        if (end == nullptr || end == p || end + 1 == limit_ptr_) {
          return false;
        }
        if (name_end - name_start > std::numeric_limits<uint32_t>::max() || end - p > std::numeric_limits<uint32_t>::max() ||
            std::memchr(p, '\\', end - p) != nullptr) {
          return false;
        }
      }
      const std::string_view name{name_start, name_end};
      const std::string_view value{name_end + 2, end};
      p = end + 1;
      if (*p != ',' && *p != '}') {
        return false;
      }
      visit(name, value);
      if (*p == '}') {
        // The generated lexer still owns the transition to its value state.
        cursor_ptr_ = p;
        next();
        return true;
      }
      cursor_ptr_ = ++p;
    }
    return false;
  }

  Token consume_comment(Token token = Token::kComment) noexcept;

  [[nodiscard]] std::string_view buffer() const noexcept { return {start_ptr_, limit_ptr_}; }

  [[nodiscard]] std::string_view token_str() const noexcept { return {token_ptr_, static_cast<size_t>(cursor_ptr_ - token_ptr_)}; }
  [[nodiscard]] Token token() const noexcept { return token_; }

 private:
#if defined(__AVX2__)
  static __m256i name_bytes(__m256i bytes) noexcept {
    // Map the upper endpoint to 127. Signed 8-bit comparison then selects
    // exactly the inclusive interval, including for bytes with the high bit set.
    const auto in_range = [](__m256i v, char lo, char hi) {
      return _mm256_cmpgt_epi8(_mm256_add_epi8(v, _mm256_set1_epi8(127 - hi)), _mm256_set1_epi8(126 - (hi - lo)));
    };
    const auto letters = in_range(_mm256_or_si256(bytes, _mm256_set1_epi8(0x20)), 'a', 'z');
    const auto digits = in_range(bytes, '0', '9');
    const auto underscore = _mm256_cmpeq_epi8(bytes, _mm256_set1_epi8('_'));
    return _mm256_or_si256(letters, _mm256_or_si256(digits, underscore));
  }

  // Most name="value" pairs fit in one register. Check the name and find
  // the first two quote/escape bytes together instead of walking each name
  // byte and making two memchr calls per short value. No padding is assumed.
  // The caller checks the initial letter and the byte after the closing quote.
  static bool plain_pair(const char* p, const char*& name_end, const char*& end) noexcept {
    __m256i bytes;
    std::memcpy(&bytes, p, sizeof(bytes));
    const auto valid = name_bytes(bytes);
    const auto n = std::countr_zero(~static_cast<uint32_t>(_mm256_movemask_epi8(valid)));
    // Leave room in the same 32 bytes for '=', two quotes, a nonempty
    // value and the following delimiter. countr_zero also returns 32 for
    // an all-name block, so test the bound before indexing the input.
    if (n > 27 || p[n] != '=' || p[n + 1] != '"') {
      return false;
    }

    // No quote or backslash can occur in a valid name. The first set bit
    // therefore denotes the opening quote just verified. Drop that bit.
    const auto quotes = _mm256_cmpeq_epi8(bytes, _mm256_set1_epi8('"'));
    const auto escapes = _mm256_cmpeq_epi8(bytes, _mm256_set1_epi8('\\'));
    const auto mask = static_cast<uint32_t>(_mm256_movemask_epi8(_mm256_or_si256(quotes, escapes)));
    const auto q = std::countr_zero(mask & (mask - 1));
    if (q > 30 || q == n + 2 || p[q] != '"') {
      return false;
    }
    name_end = p + n;
    end = p + q;
    return true;
  }
#endif

  const char* start_ptr_{};
  const char* cursor_ptr_{};
  const char* limit_ptr_{};
  const char* marker_ptr_{};
  const char* token_ptr_{};
  int condition_;
  Token token_{Token::kInvalid};

  Token next_impl() noexcept;

  Token consume_escaped_string(Token token) noexcept;
};

static_assert(TokenizerInterface<Tokenizer>);

}  // namespace PromPP::Prometheus::textparse::Prometheus
