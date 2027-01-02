#include <cstring>

#include "prometheus/textparse/escape.h"
#include "tokenizer.h"

// NOLINTBEGIN
/*!conditions:re2c*/
// NOLINTEND

namespace PromPP::Prometheus::textparse::Prometheus {

Tokenizer::Tokenizer() : condition_{yycinit} {}

Tokenizer::Tokenizer(std::string_view str)
    : start_ptr_(str.data()),
      cursor_ptr_(start_ptr_),
      limit_ptr_(start_ptr_ + str.size()),
      marker_ptr_(start_ptr_),
      token_ptr_(start_ptr_),
      condition_{yycinit} {}

void Tokenizer::tokenize(std::string_view str) noexcept {
  start_ptr_ = str.data();
  cursor_ptr_ = start_ptr_;
  limit_ptr_ = start_ptr_ + str.size();
  marker_ptr_ = start_ptr_;
  token_ptr_ = start_ptr_;

  condition_ = yycinit;
}

Token Tokenizer::consume_comment(Token token) noexcept {
  if (cursor_ptr_ = static_cast<const char*>(std::memchr(cursor_ptr_, '\n', limit_ptr_ - cursor_ptr_)); cursor_ptr_ == nullptr) [[unlikely]] {
    cursor_ptr_ = limit_ptr_;
  }

  condition_ = yycinit;
  return token;
}

Token Tokenizer::consume_escaped_string(Token token) noexcept {
  while (true) {
    if (cursor_ptr_ = static_cast<const char*>(std::memchr(cursor_ptr_, '"', limit_ptr_ - cursor_ptr_)); cursor_ptr_ == nullptr) [[unlikely]] {
      cursor_ptr_ = limit_ptr_;
      return Token::kInvalid;
    }

    if (is_escaped_char(cursor_ptr_, token_ptr_ + 1)) [[unlikely]] {
      ++cursor_ptr_;
      continue;
    }

    break;
  }

  ++cursor_ptr_;
  return token;
}

// NOLINTBEGIN
Token Tokenizer::next_impl() noexcept {
  token_ptr_ = cursor_ptr_;

#if defined(__AVX2__)
  // Metric names are often the longest identifiers on an exporter line.
  // Only accelerate the init -> value edge. No state is committed unless
  // the complete ASCII name and its first non-name byte are in bounds.
  // Comments, quoted forms, short tails and partial input use re2c.
  if (condition_ == yycinit && limit_ptr_ - cursor_ptr_ >= 32 && !(*cursor_ptr_ >= '0' && *cursor_ptr_ <= '9')) {
    const char* p = cursor_ptr_;
    do {
      __m256i bytes;
      std::memcpy(&bytes, p, sizeof(bytes));
      const auto colon = _mm256_cmpeq_epi8(bytes, _mm256_set1_epi8(':'));
      const auto valid = _mm256_or_si256(name_bytes(bytes), colon);
      const auto n = std::countr_zero(~static_cast<uint32_t>(_mm256_movemask_epi8(valid)));
      p += n;
      if (n != 32) {
        if (p != cursor_ptr_) {
          cursor_ptr_ = p;
          condition_ = yycvalue;
          return Token::kMetricName;
        }
        break;
      }
    } while (limit_ptr_ - p >= 32);
  }
#endif

  /*!re2c
      // The input has no terminator and may end in the middle of a token. YYPEEK returns the
      // sentinel 0 past the end of the input and `re2c:eof = 0` makes the lexer check the real
      // end of the input only when it reads the sentinel, so a byte past `limit_ptr_` is never
      // dereferenced. A token cut by the end of the input falls back to the longest match or to
      // the empty rule of its condition. `re2c:eof` is not compatible with `--bit-vectors` and
      // `--computed-gotos-relative`, see README.md for the generation command.
      re2c:api = custom;
      re2c:api:style = free-form;
      re2c:define:YYCTYPE = "unsigned char";
      re2c:define:YYPEEK = "(cursor_ptr_ < limit_ptr_ ? static_cast<unsigned char>(*cursor_ptr_) : 0)";
      re2c:define:YYSKIP = "++cursor_ptr_;";
      re2c:define:YYBACKUP = "marker_ptr_ = cursor_ptr_;";
      re2c:define:YYRESTORE = "cursor_ptr_ = marker_ptr_;";
      re2c:define:YYLESSTHAN = "(limit_ptr_ - cursor_ptr_ < @@)";
      re2c:define:YYGETCONDITION = "condition_";
      re2c:define:YYSETCONDITION = "condition_ = @@;";
      re2c:yyfill:enable = 0;
      re2c:eof = 0;

      DIGIT = [0-9];
      LETTER = [a-zA-Z_];
      METRIC_NAME_CHAR = [a-zA-Z_:];
      METRIC_NAME = METRIC_NAME_CHAR(METRIC_NAME_CHAR|DIGIT)*;
      LABEL_NAME = LETTER(LETTER|DIGIT)*;
      SPACE = [ \t];

      <init> [\x00] {
        return Token::kEOF;
      }
      <init> [\n] => init {
        return Token::kLinebreak;
      }
      <*> SPACE+ {
        return Token::kWhitespace;
      }
      <init> [#] {
        token_ptr_ = cursor_ptr_;
        return consume_comment();
      }
      <init> [{] => labels {
        return Token::kBraceOpen;
      }

      // meta
      <init> [#]SPACE+ => comment {
        token_ptr_ = cursor_ptr_;
      }
      <comment>"HELP" SPACE+ => meta_name {
        return Token::kHelp;
      }
      <comment>"TYPE" SPACE+ => meta_name {
        return Token::kType;
      }
      <comment>"" => init {
        return consume_comment();
      }
      <meta_name> METRIC_NAME => meta_text_with_leading_spaces {
        return Token::kMetricName;
      }
      <meta_name> ["] => meta_text_with_leading_spaces {
        return consume_escaped_string(Token::kMetricName);
      }
      <meta_text_with_leading_spaces> SPACE* => init {
        token_ptr_ = cursor_ptr_;
        return consume_comment(Token::kText);
      }

      // metrics
      <init> METRIC_NAME => value {
        return Token::kMetricName;
      }
      <labels> LABEL_NAME {
        return Token::kLabelName;
      }
      <labels> [=] => label_value {
        return Token::kEqual;
      }
      <labels> [,] {
        return Token::kComma;
      }
      <labels> ["] {
        return consume_escaped_string(Token::kQuotedString);
      }
      <label_value> ["] => labels {
        return consume_escaped_string(Token::kLabelValue);
      }
      <labels> [}] => value {
        return Token::kBraceClose;
      }

      // sample
      <value> [{] => labels {
        return Token::kBraceOpen;
      }
      <value> [^{ \t\n]+ => timestamp {
        return Token::kValue;
      }
      <timestamp> DIGIT+ {
        return Token::kTimestamp;
      }
      <timestamp> [\n] => init {
        return Token::kLinebreak;
      }

      <label_value, value, timestamp, labels, init, meta_name>"" {
        return cursor_ptr_ == limit_ptr_ ? Token::kEOF : Token::kInvalid;
      }
  */
}
// NOLINTEND

}  // namespace PromPP::Prometheus::textparse::Prometheus
