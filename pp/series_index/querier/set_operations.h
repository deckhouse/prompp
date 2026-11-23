#pragma once

#include <algorithm>
#include <span>
#include <vector>

#include "bare_bones/preprocess.h"
#include "primitives/primitives.h"
#include "selector.h"
#include "series_index/reverse_index.h"

namespace series_index::querier {

using SeriesIdSpan = std::span<uint32_t>;

inline constexpr uint32_t kMinPostingToCandidateRatioForSeek = 8;

class MatchesMerger {
 public:
  using Matches = Selector<SeriesIdSequenceSnapshot>::Matcher::Matches;

  SeriesIdSpan merge(const Matches& matches, uint32_t* memory) noexcept {
    auto* output = memory;
    uint32_t previous = PromPP::Primitives::kInvalidLabelSetID;
    visit(matches, [&](uint32_t id) {
      if (id != previous) {
        *output++ = id;
        previous = id;
      }
      return true;
    });
    return {memory, output};
  }

  // Visit IDs in ascending order, including duplicates. A false result ends traversal.
  template <class Visitor>
  void visit(const Matches& matches, Visitor&& visitor) noexcept {
    if (matches.size() == 2) {
      visit_pair(matches, visitor);
      return;
    }

    make_heap(matches);
    while (!merge_iterators_.empty() && visitor(*merge_iterators_.front())) {
      if (++merge_iterators_.front() == SeriesIdSequenceSnapshot::end()) {
        std::ranges::pop_heap(merge_iterators_, greater_);
        merge_iterators_.pop_back();
      } else {
        sift_down_root();
      }
    }
  }

  SeriesIdSpan intersect(SeriesIdSpan ids, const Matches& matches) {
    if (ids.empty()) {
      return ids;
    }
    make_heap(matches);
    auto read = ids.begin();
    auto write = read;
    const auto end = ids.end();
    const auto last = ids.back();
    while (read != end && !merge_iterators_.empty()) {
      auto& cursor = merge_iterators_.front();
      const auto id = *cursor;
      if (id > last) {
        break;
      }

      if (*read < id) {
        ++read;
        continue;
      }
      if (id == *read) {
        *write++ = *read++;
        ++cursor;
      } else {
        cursor.skip_to(*read);
      }

      if (cursor == SeriesIdSequenceSnapshot::end()) {
        std::ranges::pop_heap(merge_iterators_, greater_);
        merge_iterators_.pop_back();
      } else {
        sift_down_root();
      }
    }
    return ids.first(static_cast<size_t>(write - ids.begin()));
  }

 private:
  template <class Visitor>
  static void visit_pair(const Matches& matches, const Visitor& visitor) noexcept {
    auto left = matches[0].begin();
    auto right = matches[1].begin();
    const auto end = SeriesIdSequenceSnapshot::end();

    while (left != end && right != end) {
      if (*left <= *right) {
        if (!visitor(*left)) {
          return;
        }
        ++left;
      } else {
        if (!visitor(*right)) {
          return;
        }
        ++right;
      }
    }
    for (auto it = left != end ? left : right; it != end; ++it) {
      if (!visitor(*it)) {
        break;
      }
    }
  }

  [[no_unique_address]] struct IteratorGreaterByValue {
    PROMPP(inline) bool operator()(const SeriesIdSequenceSnapshot::Iterator& lhs, const SeriesIdSequenceSnapshot::Iterator& rhs) const noexcept {
      return *lhs > *rhs;
    }
  } greater_;

  std::vector<SeriesIdSequenceSnapshot::Iterator> merge_iterators_;

  PROMPP(inline) void make_heap(const Matches& matches) {
    merge_iterators_.clear();
    merge_iterators_.reserve(matches.size());
    for (const auto& label_value_match : matches) {
      if (!label_value_match.empty()) {
        merge_iterators_.emplace_back(label_value_match.begin());
      }
    }

    std::ranges::make_heap(merge_iterators_, greater_);
  }

  PROMPP(inline) void sift_down_root() noexcept {
    const size_t size = merge_iterators_.size();
    for (size_t parent = 0;;) {
      size_t child = 2 * parent + 1;
      if (child >= size) {
        break;
      }

      if (child + 1 < size && greater_(merge_iterators_[child], merge_iterators_[child + 1])) {
        ++child;
      }

      if (!greater_(merge_iterators_[parent], merge_iterators_[child])) {
        break;
      }

      std::swap(merge_iterators_[parent], merge_iterators_[child]);
      parent = child;
    }
  }
};

class SetFilter {
 public:
  template <class LabelIndex>
  static SeriesIdSpan filter_label_values(SeriesIdSpan ids, const MissingOrAllowedValues& filter, const LabelIndex& labels) {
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

  template <bool kKeepMatches, class Posting>
  static PROMPP(inline) SeriesIdSpan filter(SeriesIdSpan ids, const Posting& posting) {
    if (ids.empty()) {
      return ids;
    }

    if constexpr (requires {
                    posting.count();
                    posting.begin().skip_to(uint32_t{});
                  }) {
      if (posting.count() / kMinPostingToCandidateRatioForSeek >= ids.size()) {
        return filter_posting<kKeepMatches, true>(ids, posting);
      }
    }
    return filter_posting<kKeepMatches, false>(ids, posting);
  }

  template <bool kKeepMatches>
  static SeriesIdSpan filter(SeriesIdSpan ids, MatchesMerger& merger, const MatchesMerger::Matches& matches) {
    return filter_with<kKeepMatches>(ids, [&](const auto& visit) { merger.visit(matches, visit); });
  }

 private:
  template <bool kKeepMatches, bool kSeek, class Posting>
  static PROMPP(inline) SeriesIdSpan filter_posting(SeriesIdSpan ids, const Posting& posting) {
    auto read = ids.begin();
    auto write = read;
    const auto end = ids.end();
    auto right = posting.begin();
    const auto right_end = posting.end();
    while (read != end && right != right_end) {
      const auto left_id = *read;
      const auto right_id = *right;
      if (left_id < right_id) {
        if constexpr (!kKeepMatches) {
          *write++ = left_id;
        }
        ++read;
      } else if (right_id < left_id) {
        if constexpr (kSeek) {
          right.skip_to(left_id);
        } else {
          ++right;
        }
      } else {
        if constexpr (kKeepMatches) {
          *write++ = left_id;
        }
        ++read;
        ++right;
      }
    }
    return retained_prefix<kKeepMatches>(ids, read, write);
  }

  // The left range contains strictly increasing IDs. The right stream is nondecreasing.
  // Write only to the consumed part of the left range and return its retained prefix.
  template <bool kKeepMatches, class Feed>
  static PROMPP(inline) SeriesIdSpan filter_with(SeriesIdSpan ids, const Feed& feed) {
    if (ids.empty()) {
      return ids;
    }

    auto read = ids.begin();
    auto write = read;
    const auto end = ids.end();
    feed([&](uint32_t right) {
      while (read != end && *read < right) {
        if constexpr (!kKeepMatches) {
          *write++ = *read;
        }
        ++read;
      }

      if (read != end && *read == right) {
        if constexpr (kKeepMatches) {
          *write++ = *read;
        }
        ++read;
      }
      return read != end;
    });

    return retained_prefix<kKeepMatches>(ids, read, write);
  }

  template <bool kKeepMatches>
  static PROMPP(inline) SeriesIdSpan retained_prefix(SeriesIdSpan ids, SeriesIdSpan::iterator read, SeriesIdSpan::iterator write) {
    if constexpr (!kKeepMatches) {
      write = write == read ? ids.end() : std::copy(read, ids.end(), write);
    }
    return ids.first(static_cast<size_t>(write - ids.begin()));
  }
};

}  // namespace series_index::querier
