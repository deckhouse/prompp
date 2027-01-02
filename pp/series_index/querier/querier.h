#pragma once

#include <algorithm>
#include <cassert>
#include <limits>

#include "bare_bones/preprocess.h"
#include "selector.h"
#include "selector_querier.h"
#include "series_index/reverse_index.h"
#include "set_operations.h"

namespace series_index::querier {

class ValueMatchResolver {
 public:
  explicit ValueMatchResolver(const LabelReverseIndex& index) : index_(&index) {}

  [[nodiscard]] PROMPP(inline) const SeriesIdSequence& operator()(uint32_t id) const noexcept { return index_->get_existing(id); }

 private:
  const LabelReverseIndex* index_;
};

class MatchResolver {
 public:
  explicit MatchResolver(const SeriesReverseIndex& index) : index_(&index) {}

  [[nodiscard]] PROMPP(inline) const SeriesIdSequence& resolve_name(uint32_t id) const noexcept { return index_->get_existing(id); }
  [[nodiscard]] PROMPP(inline) ValueMatchResolver value_resolver(uint32_t id) const noexcept {
    return ValueMatchResolver(index_->labels_by_name()[id]);
  }

 private:
  const SeriesReverseIndex* index_;
};

static_assert(querier::ValueMatchResolverInterface<ValueMatchResolver>);
static_assert(querier::MatchResolverInterface<MatchResolver>);

class MatchersComparatorByTypeAndCardinality {
 public:
  template <class Matcher>
  PROMPP(inline) bool operator()(const Matcher& a, const Matcher& b) const noexcept {
    if (a.is_positive()) {
      if (b.is_positive()) {
        return a.cardinality < b.cardinality;
      }

      return true;
    }

    return false;
  }
};

template <template <class> class MemoryPoolContainer = std::vector>
class Querier {
 public:
  using Selector = querier::Selector<SeriesIdSequenceSnapshot>;

  using SeriesIdContainer = MemoryPoolContainer<uint32_t>;

  struct QuerierResult {
    SeriesIdContainer series_ids{};
    QuerierStatus status{QuerierStatus::kNoMatch};

    PROMPP(inline) void set_series_id_list(SeriesIdContainer&& ids) noexcept {
      series_ids = std::move(ids);
      status = series_ids.empty() ? QuerierStatus::kNoMatch : QuerierStatus::kMatch;
    }

    [[nodiscard]] PROMPP(inline) bool is_error() const noexcept { return is_querier_status_error(status); }
  };

  template <class Index, class LabelMatchers>
  [[nodiscard]] static QuerierStatus prepare_selector(const Index& index, const LabelMatchers& label_matchers, Selector& selector) {
    const MatchResolver resolver(index.reverse_index());
    SelectorQuerier<typename Index::TrieIndex, Selector, MatchResolver> planner(index.trie_index(), resolver, index.shrink_state().is_normal());
    return planner.query(label_matchers, selector);
  }

  template <class Index, class LabelMatchers>
  [[nodiscard]] static QuerierResult query(const Index& index, const LabelMatchers& label_matchers) {
    Selector selector;
    if (const auto status = prepare_selector(index, label_matchers, selector); status != QuerierStatus::kMatch) {
      return {.status = status};
    }

    return Querier().query(selector, index);
  }

  // Use the label rows from the LSS that prepared the selector.
  template <class LabelRows>
  [[nodiscard]] QuerierResult query(Selector& selector, const LabelRows& label_rows) {
    for (auto& matcher : selector.matchers) {
      if (matcher.is_positive()) {
        matcher.cardinality = get_cardinality(matcher);
      }
    }
    std::ranges::sort(selector.matchers, MatchersComparatorByTypeAndCardinality{});

    QuerierResult result;
    const auto& first = selector.matchers[0];
    if (first.cardinality == 0) {
      return result;
    }

    SeriesIdContainer buffer(first.cardinality);
    auto ids = materialize(first, buffer.data());
    assert(ids.size() == first.cardinality);
    for (auto it = std::next(selector.matchers.begin()); it != selector.matchers.end(); ++it) {
      if (it->is_positive()) {
        // A small metric posting often meets a broad regexp. Merging many
        // much longer lists through a heap scans unrelated series. In this
        // case only, inspect the current candidates in their original order.
        // Missing labels must fail this *positive* matcher. Matchers that
        // accept a missing label use label_value_filters further below.
        if (!it->required_values.value_ids.empty() && it->cardinality / 16 >= ids.size()) {
          // Each row emits at most one ID. The write cursor cannot pass the
          // current input, so later posting intersections still receive sorted
          // candidates without a second allocation. The 16x cutoff only selects
          // a traversal strategy and must never change which rows survive.
          const auto& allowed = it->required_values;
          auto write = ids.begin();
          for (const auto id : ids) {
            const auto row = label_rows[id];
            for (auto label = row.begin(); label != row.end(); ++label) {
              if (label.name_id() == allowed.name_id) {
                if (std::ranges::binary_search(allowed.value_ids, label.value_id())) {
                  *write++ = id;
                }
                break;
              }
            }
          }
          ids = ids.first(static_cast<size_t>(write - ids.begin()));
        } else {
          ids = filter<true>(ids, *it);
        }
      } else if (it->is_negative()) {
        ids = filter<false>(ids, *it);
      }

      if (ids.empty()) {
        return result;
      }
    }

    for (const auto& filter : selector.label_value_filters) {
      ids = retain_missing_or_allowed_values(ids, filter, label_rows);
      if (ids.empty()) {
        return result;
      }
    }

    if (ids.size() < buffer.size()) {
      buffer.resize(ids.size());
      buffer.shrink_to_fit();
    }
    result.set_series_id_list(std::move(buffer));
    return result;
  }

 private:
  MatchesMerger matches_merger_;

  [[nodiscard]] static PROMPP(inline) Cardinality get_cardinality(const Selector::Matcher& matcher) noexcept {
    if (matcher.status == PromPP::Prometheus::MatchStatus::kAllMatch) {
      return matcher.label_name_match.count();
    }

    // Each posting belongs to a distinct value of the same label. A series has one value for that label.
    uint64_t count = 0;
    for (const auto& posting : matcher.matches) {
      count += posting.count();
    }
    assert(count <= std::numeric_limits<Cardinality>::max());
    return static_cast<Cardinality>(count);
  }

  template <class LabelRows>
  static SeriesIdSpan retain_missing_or_allowed_values(SeriesIdSpan ids, const MissingOrAllowedValues& filter, const LabelRows& labels) {
    auto write = ids.begin();
    for (const auto id : ids) {
      const auto series = labels[id];
      auto label = series.begin();
      const auto end = series.end();
      while (label != end && label.name_id() != filter.name_id) {
        ++label;
      }
      if (label == end || std::ranges::binary_search(filter.value_ids, label.value_id())) {
        *write++ = id;
      }
    }
    return ids.first(static_cast<size_t>(write - ids.begin()));
  }

  template <bool kKeepMatches>
  PROMPP(inline) SeriesIdSpan filter(SeriesIdSpan ids, const Selector::Matcher& matcher) {
    using enum PromPP::Prometheus::MatchStatus;
    if (matcher.status == kAllMatch) {
      return SetFilter::filter<kKeepMatches>(ids, matcher.label_name_match);
    }
    if (matcher.status != kPartialMatch) {
      return ids;
    }
    if (matcher.matches.size() == 1) {
      return SetFilter::filter<kKeepMatches>(ids, matcher.matches[0]);
    }
    if constexpr (kKeepMatches) {
      if (matcher.matches.size() > 2 && matcher.cardinality / kMinPostingToCandidateRatioForSeek >= ids.size()) {
        return matches_merger_.intersect(ids, matcher.matches);
      }
      return SetFilter::intersect_union(ids, matches_merger_, matcher.matches);
    } else {
      for (const auto& posting : matcher.matches) {
        ids = SetFilter::filter<false>(ids, posting);
        if (ids.empty()) {
          break;
        }
      }
      return ids;
    }
  }

  SeriesIdSpan materialize(const Selector::Matcher& matcher, uint32_t* output) {
    if (matcher.status == PromPP::Prometheus::MatchStatus::kAllMatch) {
      return decode_sequence(matcher.label_name_match, output);
    }
    if (matcher.matches.size() == 1) {
      return decode_sequence(matcher.matches[0], output);
    }
    return matches_merger_.merge(matcher.matches, output);
  }

  static PROMPP(inline) SeriesIdSpan decode_sequence(const SeriesIdSequenceSnapshot& sequence, uint32_t* output) {
    return {output, std::ranges::copy(sequence, output).out};
  }
};

}  // namespace series_index::querier
