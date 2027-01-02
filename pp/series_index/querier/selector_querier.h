#pragma once

#include <cassert>

#include "match_resolver.h"
#include "prometheus/label_matcher.h"
#include "regexp/regexp_searcher.h"

namespace series_index::querier {

enum class QuerierStatus : uint8_t {
  kNoPositiveMatchers = 0,
  kRegexpError,
  kNoMatch,
  kMatch,
};

PROMPP(inline) bool is_querier_status_error(QuerierStatus status) noexcept {
  return status != QuerierStatus::kMatch && status != QuerierStatus::kNoMatch;
}

template <class TrieIndex, class Selector, MatchResolverInterface MatchResolver>
class SelectorQuerier {
 public:
  using MatcherType = PromPP::Prometheus::MatcherType;
  using MatchStatus = PromPP::Prometheus::MatchStatus;
  using Trie = TrieIndex::Trie;

  static constexpr auto kInvalidLabelNameId = std::numeric_limits<uint32_t>::max();

  // Enable label reads when row and posting symbols share the same IDs.
  explicit SelectorQuerier(const TrieIndex& index, const MatchResolver& match_resolver, bool read_label_values = false)
      : index_(index), match_resolver_(match_resolver), read_label_values_(read_label_values) {}

  template <class LabelMatchers>
  [[nodiscard]] PROMPP(inline) QuerierStatus query(const LabelMatchers& label_matchers, Selector& selector) {
    const auto status = query_impl(label_matchers, selector);
    value_ids_ = {};
    return status;
  }

 private:
  const TrieIndex& index_;
  const MatchResolver& match_resolver_;
  bool read_label_values_;
  BareBones::Vector<uint32_t> value_ids_;

  template <class LabelMatchers>
  [[nodiscard]] QuerierStatus query_impl(const LabelMatchers& label_matchers, Selector& selector) {
    selector.matchers.reserve(label_matchers.size());

    for (auto& label_matcher : label_matchers) {
      auto& matcher = selector.matchers.emplace_back();
      matcher.type = label_matcher.type;

      if (matcher.is_positive()) {
        if (auto status = query(label_matcher, matcher, selector); status != QuerierStatus::kMatch) {
          return status;
        }
      }
    }

    const auto matchers_size = label_matchers.size();
    for (size_t i = 0; i < matchers_size; ++i) {
      auto& label_matcher = label_matchers[i];
      auto& matcher = selector.matchers[i];

      if (matcher.is_negative() && matcher.status == MatchStatus::kUnknown) {
        if (auto status = query(label_matcher, matcher, selector); status != QuerierStatus::kMatch && status != QuerierStatus::kNoMatch) {
          return status;
        }

        if (selector.matchers[i].is_unknown()) {
          return QuerierStatus::kNoMatch;
        }
      }
    }

    if (!selector.have_positive_matchers()) [[unlikely]] {
      return QuerierStatus::kNoPositiveMatchers;
    }

    return QuerierStatus::kMatch;
  }

  template <class LabelMatcher>
  PROMPP(inline) QuerierStatus query(const LabelMatcher& label_matcher, Selector::Matcher& matcher, Selector& selector) {
    return query_values(label_matcher, get_values_trie(label_matcher, matcher), matcher, selector);
  }

  template <class LabelMatcher>
  PROMPP(inline) uint32_t get_values_trie(const LabelMatcher& label_matcher, Selector::Matcher& matcher) const noexcept {
    if (auto index = index_.names_trie().lookup(static_cast<std::string_view>(label_matcher.name)); index) {
      const auto name_id = *index;
      matcher.label_name_match = match_resolver_.resolve_name(name_id);
      return name_id;
    }

    return kInvalidLabelNameId;
  }

  template <class LabelMatcher>
  QuerierStatus query_values(const LabelMatcher& label_matcher, uint32_t label_name_id, Selector::Matcher& matcher, Selector& selector) {
    if (label_matcher.value.empty()) {
      process_empty_matcher(matcher, label_name_id);
      return QuerierStatus::kMatch;
    }

    switch (matcher.type) {
      case MatcherType::kExactMatch:
      case MatcherType::kExactNotMatch: {
        return query_exact_value(label_matcher, label_name_id, matcher);
      }

      case MatcherType::kRegexpMatch:
      case MatcherType::kRegexpNotMatch: {
        return query_values_by_regexp(label_matcher, label_name_id, matcher, selector);
      }

      default: {
        assert(false);
        return QuerierStatus::kNoMatch;
      }
    }
  }

  template <class LabelMatcher>
  QuerierStatus query_exact_value(const LabelMatcher& label_matcher, uint32_t label_name_id, Selector::Matcher& matcher) {
    if (label_name_id == kInvalidLabelNameId) {
      matcher.status = MatchStatus::kEmptyMatch;
      return QuerierStatus::kNoMatch;
    }

    if (auto value = index_.existing_values_trie(label_name_id).lookup(static_cast<std::string_view>(label_matcher.value)); value) {
      matcher.matches.emplace_back(match_resolver_.value_resolver(label_name_id)(*value));
      matcher.status = MatchStatus::kPartialMatch;
      return QuerierStatus::kMatch;
    }

    matcher.status = MatchStatus::kEmptyMatch;
    return QuerierStatus::kNoMatch;
  }

  static void process_empty_matcher(Selector::Matcher& matcher, uint32_t label_name_id) {
    if (matcher.is_positive()) {
      matcher.convert_to_negative();

      if (label_name_id != kInvalidLabelNameId) {
        matcher.status = MatchStatus::kAllMatch;
      } else {
        matcher.status = MatchStatus::kEmptyMatch;
      }
    } else {
      if (label_name_id != kInvalidLabelNameId) {
        matcher.convert_to_positive();

        matcher.status = MatchStatus::kAllMatch;
      } else {
        matcher.status = MatchStatus::kEmptyMatch;
        matcher.type = MatcherType::kUnknown;
      }
    }
  }

  template <class LabelMatcher>
  QuerierStatus query_values_by_regexp(const LabelMatcher& label_matcher, uint32_t label_name_id, Selector::Matcher& matcher, Selector& selector) {
    const auto regexp = regexp::RegexpParser::parse(static_cast<std::string_view>(label_matcher.value));
    switch (regexp::RegexpMatchAnalyzer::analyze(regexp.get())) {
      using enum regexp::RegexpMatchAnalyzer::Status;

      case kError: {
        matcher.status = MatchStatus::kError;
        return QuerierStatus::kRegexpError;
      }

      case kAllMatch: {
        if (label_name_id == kInvalidLabelNameId) {
          matcher.status = MatchStatus::kEmptyMatch;
          return QuerierStatus::kNoMatch;
        }

        matcher.status = MatchStatus::kAllMatch;
        return QuerierStatus::kMatch;
      }

      case kAllMatchWithExcludes: {
        if (label_name_id == kInvalidLabelNameId) {
          matcher.status = MatchStatus::kEmptyMatch;
          matcher.type = MatcherType::kUnknown;
          return QuerierStatus::kMatch;
        }

        if (matcher.is_positive()) {
          query_accepting_missing_label(regexp, label_name_id, matcher, selector);
          return QuerierStatus::kMatch;
        }

        if (regexp_search(regexp, label_name_id, matcher) == MatchStatus::kEmptyMatch) {
          matcher.status = MatchStatus::kAllMatch;
          matcher.invert();
        } else {
          matcher.status = MatchStatus::kPartialMatch;
          selector.matchers.emplace_back(typename Selector::Matcher{
              .label_name_match = matcher.label_name_match,
              .status = MatchStatus::kAllMatch,
              .type = MatcherType::kRegexpMatch,
          });
        }

        return QuerierStatus::kMatch;
      }

      case kPartialMatch: {
        if (label_name_id == kInvalidLabelNameId) {
          matcher.status = MatchStatus::kEmptyMatch;
          return QuerierStatus::kNoMatch;
        }

        if (const auto status = regexp_search(regexp, label_name_id, matcher); status == MatchStatus::kEmptyMatch) {
          matcher.status = MatchStatus::kEmptyMatch;
          return QuerierStatus::kNoMatch;
        }

        // Retain IDs already resolved for this positive regexp. Only the
        // normal (not compacted) dictionary shares IDs with its label rows.
        // Keep the postings as well: the most selective matcher is unknown
        // until planning ends. Empty or absent label cases stay separate.
        if (read_label_values_ && matcher.is_positive() && value_ids_.size() >= 8 && value_ids_.size() <= 1024) {
          // The trie enumerates strings, whereas the forward lookup
          // binary-searches numeric IDs. Sort only this auxiliary list
          // and leave the resolved postings available to the planner.
          std::ranges::sort(value_ids_);
          matcher.required_values = {.name_id = label_name_id, .value_ids = std::move(value_ids_)};
        }
        matcher.status = MatchStatus::kPartialMatch;
        return QuerierStatus::kMatch;
      }

      case kEmptyMatch: {
        process_empty_matcher(matcher, label_name_id);
        return QuerierStatus::kMatch;
      }

      case kAnythingMatch: {
        matcher.status = MatchStatus::kAllMatch;
        matcher.type = MatcherType::kUnknown;
        return QuerierStatus::kMatch;
      }

      default: {
        assert(false);
        return QuerierStatus::kRegexpError;
      }
    }
  }

  PromPP::Prometheus::MatchStatus regexp_search(const regexp::RegexpPtr& regexp, uint32_t label_name_id, Selector::Matcher& matcher) noexcept {
    const auto status = collect_regexp_value_ids(regexp, *index_.values_trie(label_name_id));
    const auto value_resolver = match_resolver_.value_resolver(label_name_id);
    matcher.matches.reserve(value_ids_.size());
    for (const auto value_id : value_ids_) {
      matcher.matches.emplace_back(value_resolver(value_id));
    }
    return status;
  }

  void query_accepting_missing_label(const regexp::RegexpPtr& regexp, uint32_t name_id, Selector::Matcher& matcher, Selector& selector) {
    const auto& values_trie = *index_.values_trie(name_id);
    if (collect_regexp_value_ids(regexp, values_trie, true) == MatchStatus::kEmptyMatch) {
      matcher.status = MatchStatus::kAllMatch;
      matcher.invert();
      return;
    }

    if (read_label_values_) {
      if (value_ids_.size() != values_trie.count()) {
        selector.label_value_filters.push_back({.name_id = name_id, .value_ids = std::move(value_ids_)});
      }
      matcher = {};
      return;
    }

    append_complement_postings(values_trie.count(), value_ids_, match_resolver_.value_resolver(name_id), matcher.matches);
    matcher.status = MatchStatus::kPartialMatch;
    matcher.invert();
  }

  PromPP::Prometheus::MatchStatus collect_regexp_value_ids(const regexp::RegexpPtr& regexp, const auto& values_trie, bool ordered = false) noexcept {
    value_ids_.clear();
    const ValueMatchIdResolver id_resolver;
    typename TrieIndex::Trie::MatchesList matches_list(value_ids_, id_resolver);
    regexp::RegexpSearcher<typename TrieIndex::Trie, decltype(matches_list)> searcher(matches_list);
    const auto status = searcher.search(values_trie, regexp);

    // Several regex alternatives can find the same value. Capture its posting once.
    if (ordered || searcher.visited_alternatives()) {
      std::ranges::sort(value_ids_);
      const auto duplicates = std::ranges::unique(value_ids_);
      value_ids_.resize(duplicates.begin() - value_ids_.begin());
    }
    return status;
  }

  static void append_complement_postings(uint32_t values_trie_count,
                                         const BareBones::Vector<uint32_t>& sorted_allowed_value_ids,
                                         const auto& value_resolver,
                                         Selector::Matcher::Matches& matches) {
    assert(sorted_allowed_value_ids.size() <= values_trie_count);
    matches.reserve(values_trie_count - sorted_allowed_value_ids.size());

    uint32_t value_id = 0;
    for (const auto allowed_id : sorted_allowed_value_ids) {
      for (; value_id < allowed_id; ++value_id) {
        matches.emplace_back(value_resolver(value_id));
      }

      value_id = allowed_id + 1;
    }

    for (; value_id < values_trie_count; ++value_id) {
      matches.emplace_back(value_resolver(value_id));
    }
  }
};

}  // namespace series_index::querier