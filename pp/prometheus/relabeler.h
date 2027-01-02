#pragma once

#include <algorithm>
#include <bit>
#include <cstdint>
#include <cstring>
#include <string>
#include <string_view>
#include <type_traits>
#include <utility>
#include <vector>

#include <parallel_hashmap/phmap.h>
#include <roaring/roaring.hh>

#include "bare_bones/allocator.h"
#include "bare_bones/preprocess.h"
#include "bare_bones/vector.h"
#include "hashdex.h"
#include "primitives/go_slice.h"
#include "primitives/labels_builder.h"
#include "primitives/sample.h"
#include "primitives/timeseries.h"
#include "stateless_relabeler.h"
#include "value.h"

namespace PromPP::Prometheus::Relabel {

// MetricLimits limits on label set and samples.
struct MetricLimits {
  size_t label_limit{0};
  size_t label_name_length_limit{0};
  size_t label_value_length_limit{0};
  size_t sample_limit{0};

  [[nodiscard]] PROMPP(inline) bool label_limit_exceeded(size_t labels_count) const { return label_limit > 0 && labels_count > label_limit; }
  [[nodiscard]] PROMPP(inline) bool samples_limit_exceeded(size_t samples_count) const { return sample_limit > 0 && samples_count >= sample_limit; }
  [[nodiscard]] PROMPP(inline) bool label_name_length_limit_exceeded(size_t label_name_length) const {
    return label_name_length_limit > 0 && label_name_length > label_name_length_limit;
  }
  [[nodiscard]] PROMPP(inline) bool label_value_length_limit_exceeded(size_t label_value_length) const {
    return label_value_length_limit > 0 && label_value_length > label_value_length_limit;
  }
};

// hard_validate on empty, name label(__name__) mandatory, valid label name and value) validate label set.
template <class LabelsBuilder>
PROMPP(inline) void hard_validate(relabelStatus& rstatus, LabelsBuilder& builder, const MetricLimits* limits) {
  if (rstatus == rsDrop) {
    return;
  }

  // check on empty labels set
  if (builder.is_empty()) [[unlikely]] {
    rstatus = rsDrop;
    return;
  }

  // check on contains metric name labels set
  if (!builder.contains(kMetricLabelName)) [[unlikely]] {
    rstatus = rsInvalid;
    return;
  }

  // validate labels
  builder.range([&](const auto& lname, const auto& lvalue) PROMPP(lambda_inline) -> bool {
    if (lname == kMetricLabelName) [[unlikely]] {
      if (!metric_name_value_is_valid(lvalue)) [[unlikely]] {
        rstatus = rsInvalid;
        return false;
      }

      return true;
    }

    if (!label_name_is_valid(lname) || !label_value_is_valid(lvalue)) [[unlikely]] {
      rstatus = rsInvalid;
      return false;
    }

    return true;
  });
  if (rstatus == rsInvalid) [[unlikely]] {
    return;
  }

  if (limits == nullptr) {
    return;
  }

  // check limit len serie
  if (limits->label_limit_exceeded(builder.size())) {
    rstatus = rsInvalid;
    return;
  }

  if (limits->label_name_length_limit == 0 && limits->label_value_length_limit == 0) {
    return;
  }

  // check limit len label name and value
  builder.range([&](const auto& lname, auto& lvalue) PROMPP(lambda_inline) -> bool {
    if (limits->label_name_length_limit_exceeded(lname.size())) {
      rstatus = rsInvalid;
      return false;
    }

    if (limits->label_value_length_limit_exceeded(lvalue.size())) {
      rstatus = rsInvalid;
      return false;
    }

    return true;
  });
};

// InnerSerie - timeserie after relabeling.
//
// samples - incoming samples;
// ls_id   - relabeling ls id from lss;
#pragma pack(push, 1)
struct InnerSerie {
  Primitives::Sample sample;
  uint32_t ls_id;

  PROMPP(inline) bool operator==(const InnerSerie& rt) const noexcept = default;
};
#pragma pack(pop)

// InnerSeries - vector with relabeled result.
//
// size          - number of samples collected;
// data          - vector with samples;
// time_interval - timestamp bounds of the collected samples, invalid while empty;
class InnerSeries {
  size_t size_{0};
  BareBones::Vector<InnerSerie> data_;
  roaring::Roaring tracked_stale_nans_;
  Primitives::TimeInterval time_interval_;

 public:
  [[nodiscard]] PROMPP(inline) const BareBones::Vector<InnerSerie>& data() const { return data_; }

  [[nodiscard]] PROMPP(inline) size_t size() const { return size_; }

  // time_interval returns the timestamp bounds of the collected samples. The samples land in the data storage as they
  // are, so the bounds are maintained here to keep the head time bounds up to date without rescanning the storage.
  [[nodiscard]] PROMPP(inline) const Primitives::TimeInterval& time_interval() const noexcept { return time_interval_; }

  PROMPP(inline) void reserve(size_t n) { data_.reserve(n); }

  PROMPP(inline) void emplace_back(const Primitives::Sample& sample, uint32_t ls_id, bool track_stale_nans) {
    data_.emplace_back(sample, ls_id);
    extend_time_interval(sample.timestamp());

    if (track_stale_nans) [[likely]] {
      tracked_stale_nans_.add(ls_id);
    }

    ++size_;
  }

  PROMPP(inline) void emplace_back(auto const& samples, uint32_t ls_id, bool track_stale_nans) {
    data_.reserve_and_write(samples.size(), [&](InnerSerie* series_buffer, uint32_t series_size) {
      for (const auto& sample : samples) {
        std::construct_at(series_buffer, sample, ls_id);
        extend_time_interval(sample.timestamp());
        ++series_buffer;
      }
      return series_size;
    });
    size_ += samples.size();

    if (track_stale_nans) [[likely]] {
      tracked_stale_nans_.add(ls_id);
    }
  }

  PROMPP(inline) void reset() noexcept {
    data_.clear();
    size_ = 0;
    tracked_stale_nans_ = roaring::Roaring{};
    time_interval_.reset();
  }

  PROMPP(inline) roaring::Roaring& tracked_stale_nans() { return tracked_stale_nans_; }

 private:
  PROMPP(inline) void extend_time_interval(Primitives::Timestamp timestamp) noexcept {
    time_interval_.min = std::min(time_interval_.min, timestamp);
    time_interval_.max = std::max(time_interval_.max, timestamp);
  }
};

// RelabeledSerie - element after relabeling with new ls(for next step).
//
// ls      - relabeling new label set;
// samples - incoming samples;
// hash    - hash sum from ls;
// ls_id   - incoming ls id from lss;
struct RelabeledSerie {
  Primitives::LabelSet ls;
  BareBones::Vector<Primitives::Sample> samples;
  size_t hash;
  uint32_t ls_id;
};

// RelabeledSeries - vector with relabeling elements.
//
// size - number of timeseries processed;
// data - vector with RelabelElement;
class RelabeledSeries {
  size_t size_{0};
  std::vector<RelabeledSerie> data_;
  roaring::Roaring tracked_stale_nans_;

 public:
  [[nodiscard]] PROMPP(inline) const std::vector<RelabeledSerie>& data() const { return data_; }

  [[nodiscard]] PROMPP(inline) size_t size() const { return size_; }

  template <class Samples>
  PROMPP(inline) void emplace_back(const Primitives::LabelSet& ls, Samples&& samples, const size_t hash, const uint32_t ls_id, bool track_stale_nans) {
    data_.emplace_back(ls, std::forward<Samples>(samples), hash, ls_id);
    ++size_;

    if (track_stale_nans) {
      tracked_stale_nans_.add(ls_id);
    }
  }

  [[nodiscard]] PROMPP(inline) bool is_stale_nan_tracked(uint32_t ls_id) const { return tracked_stale_nans_.contains(ls_id); }

  PROMPP(inline) void reset() noexcept {
    data_.clear();
    size_ = 0;
    tracked_stale_nans_ = roaring::Roaring{};
  }
};

// CacheValue - value for cache map.
//
// ls_id    - relabeled ls id;
// shard_id - relabeled shard id;
struct PROMPP(packed) CacheValue {
  uint32_t ls_id{};
  uint16_t shard_id{};
};

// IncomingAndRelabeledLsID - for update cache.
struct IncomingAndRelabeledLsID {
  uint32_t incoming_ls_id{};
  uint32_t relabeled_ls_id{};
};

// RelabelerStateUpdate - container for update states.
using RelabelerStateUpdate = Primitives::Go::Slice<IncomingAndRelabeledLsID>;

class NoOpStaleNaNsState {
 public:
  static PROMPP(inline) void add_input([[maybe_unused]] uint32_t id) {}
  static PROMPP(inline) void add_target([[maybe_unused]] uint32_t id) {}

  template <typename InputCallback, typename TargetCallback>
  static PROMPP(inline) void swap([[maybe_unused]] InputCallback input_fn, [[maybe_unused]] TargetCallback target_fn) {}
};

class StaleNaNsState {
 public:
  template <class Callback>
  PROMPP(inline) void swap(roaring::Roaring&& current, Callback callback) {
    previous_ -= current;
    for (uint32_t ls_id : previous_) {
      callback(ls_id);
    }
    previous_ = std::move(current);
  }

  template <class Container>
  void remap(const Container& dst_src_ls_ids_mapping) {
    roaring::Roaring new_state;

    uint32_t dst_ls_id = 0;
    for (auto src_ls_id : dst_src_ls_ids_mapping) {
      if (previous_.contains(src_ls_id)) {
        new_state.add(dst_ls_id);
      }

      ++dst_ls_id;
    }

    previous_ = std::move(new_state);
  }

  [[nodiscard]] PROMPP(inline) const roaring::Roaring& state() const noexcept { return previous_; }

 private:
  roaring::Roaring previous_;
};

// Cache stateless cache for relabeler.
class Cache {
  // The input LSS assigns IDs consecutively while a target is relabeled.
  // A full hash slot per ID wastes memory and turns subsequent ordered
  // scrapes into random probes. Keep each dense update as an immutable
  // range. The input ID is implicit, but every lookup still checks bounds
  // and holes. A range belongs to just one Cache and thus one LSS lifetime.
  struct Run {
    uint32_t first, last;
    uint32_t base[2];
    unsigned shard_bits;
    std::vector<uint16_t> local;
    std::vector<uint32_t> absolute;

    [[nodiscard]] PROMPP(inline) bool lookup(uint32_t id, CacheValue& result) const noexcept {
      if (id < first || id > last) {
        return false;
      }
      if (!local.empty()) {
        const auto word = local[id - first];
        if (word == UINT16_MAX) {
          return false;
        }
        const auto shard = static_cast<uint16_t>(word & 1);
        result = {base[shard] + (word >> 1), shard};
      } else {
        const auto word = absolute[id - first];
        if (word == UINT32_MAX) {
          return false;
        }
        result = {word >> shard_bits, static_cast<uint16_t>(word & ((1U << shard_bits) - 1))};
      }
      return true;
    }
  };

  std::vector<Run> runs_;
  size_t dense_size_{};
  size_t dense_bytes_{};
  // One past every key ever inserted, including sparse ones. Widen *before*
  // adding one, so UINT32_MAX never wraps into an apparently empty cache.
  uint64_t high_water_{};

  [[nodiscard]] PROMPP(inline) bool find_dense(uint32_t id, CacheValue& result, size_t* hint = nullptr) const noexcept {
    if (runs_.empty() || id > runs_.back().last) {
      return false;
    }
    // An ordered scrape normally stays inside the last run. The caller
    // owns the hint. Never put mutable state in a cache shared by readers.
    // A stale hint cannot produce a false hit: lookup checks both bounds
    // and the empty marker before returning any output ID.
    if (hint && *hint < runs_.size() && runs_[*hint].lookup(id, result)) {
      return true;
    }

    // Conventional lower_bound paid a branch miss at each level on
    // shuffled scrapes. Shrink the range without a data-dependent loop
    // count, then count the ends before id in the remaining small span.
    // The last end is >= id by construction, so skip its comparison.
    size_t offset = 0;
    size_t n = runs_.size();
    while (n > 8) {
      const size_t half = n / 2;
      offset = runs_[offset + half - 1].last < id ? offset + half : offset;
      n -= half;
    }
    size_t index = offset;
    for (size_t k = 0; k + 1 < n; ++k) {
      index += runs_[offset + k].last < id;
    }
    if (hint) {
      *hint = index;
    }
    return runs_[index].lookup(id, result);
  }

  // New, non-overlapping batches only. No sort, no rewrite of old keys
  // and no optimistic equality based on a hash. Wide, interleaved or
  // sparse updates retain the existing full-width map and first-wins rule.
  bool try_dense(const Primitives::Go::SliceView<RelabelerStateUpdate>& shards) {
    constexpr size_t kMinBatch = 64;
    size_t count = 0;
    for (const auto& shard : shards) {
      count += shard.size();
    }
    if (count < kMinBatch || shards.size() > UINT16_MAX + 1U) {
      return false;
    }

    uint32_t first = UINT32_MAX, last = 0;
    uint32_t base[2] = {UINT32_MAX, UINT32_MAX};
    uint32_t max_id = 0;
    bool local = shards.size() <= 2;
    for (uint32_t i = 0; i < shards.size(); ++i) {
      uint32_t low = UINT32_MAX, high = 0;
      for (const auto& item : shards[i]) {
        first = std::min(first, item.incoming_ls_id);
        last = std::max(last, item.incoming_ls_id);
        low = std::min(low, item.relabeled_ls_id);
        high = std::max(high, item.relabeled_ls_id);
      }
      max_id = std::max(max_id, high);
      if (local && !shards[i].empty()) {
        base[i] = low;
        local = high - low < (UINT16_MAX >> 1);
      }
    }
    const uint64_t span = uint64_t{last} - first + 1;
    // The span limit bounds the temporary allocation even before deduplication.
    // A batch that fills holes in an earlier run also comes here. Route that
    // entire batch through add_relabel so an old dense mapping always wins.
    if (first < high_water_ || span > count + count / 2 || span > SIZE_MAX / sizeof(uint32_t)) {
      return false;
    }
    // Up to two output shards generally allocate contiguous target IDs too.
    // A per-shard base makes 15-bit deltas safe even near UINT32_MAX. For
    // wider ranges use absolute IDs with enough low bits for all shards.
    // All-ones denotes a hole, never an input key or actual target value.
    const unsigned bits = std::bit_width(static_cast<uint32_t>(shards.size() - 1));
    if (!local && max_id >= (UINT32_MAX >> bits)) {
      return false;
    }
    Run run{first, last, {base[0], base[1]}, bits, {}, {}};
    size_t occupied = 0;
    if (local) {
      run.local.assign(span, UINT16_MAX);
      for (uint32_t i = 0; i < shards.size(); ++i) {
        for (const auto& item : shards[i]) {
          auto& slot = run.local[item.incoming_ls_id - first];
          if (slot == UINT16_MAX) {
            slot = static_cast<uint16_t>(((item.relabeled_ls_id - base[i]) << 1) | i);
            ++occupied;
          }
        }
      }
    } else {
      run.absolute.assign(span, UINT32_MAX);
      for (uint32_t i = 0; i < shards.size(); ++i) {
        for (const auto& item : shards[i]) {
          auto& slot = run.absolute[item.incoming_ls_id - first];
          if (slot == UINT32_MAX) {
            slot = (item.relabeled_ls_id << bits) | i;
            ++occupied;
          }
        }
      }
    }
    // A burst of duplicate inputs must not leave a mostly empty run behind.
    if (span > occupied + occupied / 2) {
      return false;
    }
    const size_t bytes = run.local.capacity() * sizeof(uint16_t) + run.absolute.capacity() * sizeof(uint32_t);
    runs_.push_back(std::move(run));
    dense_bytes_ += bytes;
    dense_size_ += occupied;
    high_water_ = uint64_t{last} + 1;
    return true;
  }

  size_t cache_allocated_memory_{0};
  phmap::parallel_flat_hash_map<uint32_t, CacheValue, std::hash<uint32_t>, std::equal_to<>, BareBones::Allocator<std::pair<const uint32_t, CacheValue>>>
      cache_relabel_{{}, {}, BareBones::Allocator<std::pair<const uint32_t, CacheValue>>{cache_allocated_memory_}};
  roaring::Roaring cache_keep_{};
  roaring::Roaring cache_drop_{};

 public:
  // allocated_memory return size of allocated memory for caches.
  [[nodiscard]] PROMPP(inline) size_t allocated_memory() const noexcept {
    return cache_allocated_memory_ + dense_bytes_ + runs_.capacity() * sizeof(Run) + cache_keep_.getSizeInBytes() + cache_drop_.getSizeInBytes();
  }

  // add_drop add ls id to drop cache.
  PROMPP(inline) void add_drop(const uint32_t ls_id) {
    cache_drop_.add(ls_id);
  }

  // add_keep add ls id to keep cache.
  PROMPP(inline) void add_keep(const uint32_t ls_id) {
    cache_keep_.add(ls_id);
  }

  // add_relabel add ls id to relabel cache.
  PROMPP(inline) void add_relabel(const uint32_t ls_id, const uint32_t relabeled_ls_id, const uint16_t relabeled_shard_id) noexcept {
    CacheValue ignored;
    if (find_dense(ls_id, ignored)) {
      return;  // Same first-wins behavior as emplace, including repeated batches.
    }
    high_water_ = std::max(high_water_, uint64_t{ls_id} + 1);
    cache_relabel_.emplace(ls_id, CacheValue{.ls_id = relabeled_ls_id, .shard_id = relabeled_shard_id});
  }

  // run optimization on bitset caches.
  PROMPP(inline) void optimize() {
    cache_keep_.runOptimize();
    cache_drop_.runOptimize();
  }

  [[nodiscard]] PROMPP(inline) double part_of_drops() const {
    if (cache_drop_.cardinality() == 0) {
      return 0;
    }

    return std::bit_cast<double>(cache_drop_.cardinality()) /
           std::bit_cast<double>(cache_drop_.cardinality() + cache_keep_.cardinality() + cache_relabel_.size() + dense_size_);
  }

  struct CheckResult {
    enum Status : uint8_t {
      kNotFound = 0,
      kDrop = 1,
      kKeep = 2,
      kRelabel = 3,
    };
    Status status{Status::kNotFound};
    uint16_t shard_id{};  // used only for kRelabel status
    uint32_t ls_id{};
    uint32_t source_ls_id{};  // used only for kRelabel status
  };

  template <class InputLSS, class TargetLSS, class LabelSet>
  PROMPP(inline) CheckResult check(const InputLSS& input_lss, const TargetLSS& target_lss, LabelSet& label_set, size_t hash) {
    if (const auto ls_id = input_lss.find(label_set, hash); ls_id.has_value()) {
      if (auto res = check_input(ls_id.value()); res.status != CheckResult::kNotFound) {
        return res;
      }
    }
    if (const auto ls_id = target_lss.find(label_set, hash); ls_id.has_value()) {
      return check_target(ls_id.value());
    }
    return {};
  }

  PROMPP(inline) CheckResult check_input(uint32_t ls_id, size_t* hint = nullptr) {
    if (cache_drop_.contains(ls_id)) {
      return {.status = CheckResult::Status::kDrop};
    }

    CacheValue value;
    if (find_dense(ls_id, value, hint)) {
      return {.status = CheckResult::Status::kRelabel, .shard_id = value.shard_id, .ls_id = value.ls_id, .source_ls_id = ls_id};
    }
    // A later sparse update can fill a hole without rewriting the immutable
    // run. Landing inside its interval is insufficient to rule out a map hit.
    if (const auto it = cache_relabel_.find(ls_id); it != cache_relabel_.end()) {
      return {.status = CheckResult::Status::kRelabel, .shard_id = it->second.shard_id, .ls_id = it->second.ls_id, .source_ls_id = ls_id};
    }

    return {};
  }

  [[nodiscard]] PROMPP(inline) CheckResult check_target(uint32_t ls_id) const {
    if (cache_keep_.contains(ls_id)) {
      return {.status = CheckResult::Status::kKeep, .ls_id = ls_id};
    }

    return {};
  }

  // Consider the complete transposed update at once. A single output
  // shard usually contains only half of an otherwise contiguous input run.
  void update_all(const Primitives::Go::SliceView<RelabelerStateUpdate>& shards) {
    if (!try_dense(shards)) {
      for (size_t i = 0; i < shards.size(); ++i) {
        update(shards[i], static_cast<uint16_t>(i));
      }
    }
  }

  // third stage
  // update add to cache relabled data.
  PROMPP(inline) void update(const RelabelerStateUpdate& relabeler_state_update, const uint16_t relabeled_shard_id) {
    for (const auto& update : relabeler_state_update) {
      add_relabel(update.incoming_ls_id, update.relabeled_ls_id, relabeled_shard_id);
    }
  }
};

// A stable exporter often repeats the order in which a shard first assigned
// input IDs. A verified successor lets a cache hit avoid probing a large,
// randomly accessed ID table. Never retain this hint beyond the read pass:
// other targets, later scrapes and new heads have independent ID sequences.
class ScrapeInputLookup {
  static constexpr uint8_t kMissBudget = 4;
  size_t run_hint_{};  // A numeric index only, checked on every use.
  uint32_t next_{UINT32_MAX};
  uint8_t remaining_;

 public:
  explicit ScrapeInputLookup(bool enabled) noexcept : remaining_(enabled ? kMissBudget : 0) {}

  template <class InputLSS, class TargetLSS, class LabelSet>
  PROMPP(inline) Cache::CheckResult check(const InputLSS& input_lss, const TargetLSS& target_lss, Cache& cache, LabelSet& labels, size_t hash) {
    if (remaining_ == 0) {
      return cache.check(input_lss, target_lss, labels, hash);
    }

    if (next_ != UINT32_MAX) {
      // The hint is never proof of identity. Use the same full name/value
      // comparison as EncodingBimap::find under the same LSS read lock.
      // Even a matching input still needs THIS target's relabel/drop entry.
      if (next_ < input_lss.next_item_index() && input_lss[next_] == labels) {
        const auto hit = cache.check_input(next_, &run_hint_);
        if (hit.status != Cache::CheckResult::kNotFound) {
          ++next_;
          remaining_ = kMissBudget;
          return hit;
        }
      }
      // Random order should cost only a few extra label comparisons. On an
      // isolated gap or duplicate, resynchronise using the ordinary lookup.
      --remaining_;
    }

    const auto found = cache.check(input_lss, target_lss, labels, hash);
    // The next key is in the input dictionary. A keep hit reports a target
    // ID and a drop reports no source ID, so neither can seed this prediction.
    next_ = found.status == Cache::CheckResult::kRelabel ? found.source_ls_id + 1 : UINT32_MAX;
    return found;
  }
};

struct RelabelerOptions {
  Primitives::Go::SliceView<std::pair<Primitives::Go::String, Primitives::Go::String>> target_labels{};
  MetricLimits* metric_limits{nullptr};
  bool honor_labels{false};
  bool track_timestamps_staleness{false};
  bool honor_timestamps{false};
};

// PerShardRelabeler - relabeler for shard.
//
// buf_                 - stringstream for construct pattern part;
// builder_state_       - state of label set builder;
// timeseries_buf_      - buffer for read incoming timeseries;
// stateless_relabeler_ - shared stateless relabeler, pointer;
// shard_id_            - current shard id;
// log_shards_          - logarithm to the base 2 of total shards count;
class PerShardRelabeler {
  std::string buf_;
  Primitives::LabelsBuilder builder_;
  std::vector<Primitives::LabelView> external_labels_{};
  Primitives::TimeseriesSemiview timeseries_buf_;
  StatelessRelabeler* stateless_relabeler_;
  uint16_t number_of_shards_;
  uint16_t shard_id_;

 public:
  // PerShardRelabeler - constructor. Init only with pre-initialized LSS* and StatelessRelabeler*.
  PROMPP(inline) PerShardRelabeler(Primitives::Go::SliceView<std::pair<Primitives::Go::String, Primitives::Go::String>>& external_labels,
                                            StatelessRelabeler* stateless_relabeler,
                                            const uint16_t number_of_shards,
                                            const uint16_t shard_id)
      : stateless_relabeler_(stateless_relabeler), number_of_shards_(number_of_shards), shard_id_(shard_id) {
    if (stateless_relabeler_ == nullptr) [[unlikely]] {
      throw BareBones::Exception(0xabd6db40882fd6aa, "stateless relabeler is null pointer");
    }

    external_labels_.reserve(external_labels.size());
    for (const auto& [ln, lv] : external_labels) {
      external_labels_.emplace_back(static_cast<std::string_view>(ln), static_cast<std::string_view>(lv));
    }
  }

 public:
  // update_relabeler_state - add to cache relabled data(third stage).
  static PROMPP(inline) void update_relabeler_state(Cache& cache,
                                                            const RelabelerStateUpdate& relabeler_state_update,
                                                            const uint16_t relabeled_shard_id) {
    for (const auto& update : relabeler_state_update) {
      cache.add_relabel(update.incoming_ls_id, update.relabeled_ls_id, relabeled_shard_id);
    }
  }

  // output_relabeling - relabeling output series(fourth stage).
  template <class LSS>
  PROMPP(inline) void output_relabeling(const LSS& lss,
                                                 Cache& cache,
                                                 RelabeledSeries* relabeled_series,
                                                 Primitives::Go::SliceView<InnerSeries>& incoming_inner_series,
                                                 Primitives::Go::SliceView<InnerSeries>& encoders_inner_series) {
    for (const auto& inner_series : incoming_inner_series) {
      if (inner_series.size() == 0) {
        continue;
      }

      std::ranges::for_each(inner_series.data(), [&](const InnerSerie& inner_serie) PROMPP(lambda_inline) {
        const auto res = cache.check_input(inner_serie.ls_id);
        if (res.status == Cache::CheckResult::kDrop) {
          return;
        }

        if (res.status == Cache::CheckResult::kRelabel) {
          encoders_inner_series[res.shard_id].emplace_back(inner_serie.sample, res.ls_id, false);
          return;
        }

        if (inner_serie.ls_id >= lss.next_item_index()) [[unlikely]] {
          throw BareBones::Exception(0x7763a97e1717e835, "ls_id out of range: %d next_item_index: %d shard_id: %d", inner_serie.ls_id, lss.next_item_index(),
                                     shard_id_);
        }
        const auto& label_set = lss[inner_serie.ls_id];
        builder_.reset(label_set);
        process_external_labels(builder_, external_labels_, label_set);

        relabelStatus rstatus = stateless_relabeler_->relabeling_process(buf_, builder_);
        soft_validate(rstatus, builder_);
        if (rstatus == rsDrop) {
          cache.add_drop(inner_serie.ls_id);
          return;
        }

        const auto& new_label_set = builder_.label_set();
        relabeled_series->emplace_back(new_label_set, BareBones::Vector{inner_serie.sample}, hash_value(new_label_set), inner_serie.ls_id, false);
      });
    }

    cache.optimize();
  }

  // reset set new number_of_shards and external_labels.
  PROMPP(inline) void reset_to(const Primitives::Go::SliceView<std::pair<Primitives::Go::String, Primitives::Go::String>>& external_labels,
                                        const uint16_t number_of_shards) {
    number_of_shards_ = number_of_shards;
    external_labels_.clear();
    external_labels_.reserve(external_labels.size());
    for (const auto& [ln, lv] : external_labels) {
      external_labels_.emplace_back(static_cast<std::string_view>(ln), static_cast<std::string_view>(lv));
    }
  }
};

//
// PerGoroutineRelabeler
//

template <class Lss>
concept LssWithActiveSeriesMark = requires(Lss& lss) {
  { lss.mark_active(uint32_t()) };
  { lss.mark_active_atomic(uint32_t()) };
};

// PerGoroutineRelabeler stateful relabeler for shard goroutines.
template <template <class> class SeriesContainer>
class PerGoroutineRelabeler {
  std::string buf_;
  Primitives::LabelsBuilder builder_;
  Primitives::TimeseriesSemiview timeseries_buf_;
  uint16_t number_of_shards_;
  uint16_t shard_id_;
  // Number of this shard's series that the read-only pass has handled before the series it could not resolve.
  // The next relabeling pass continues from that series, so it must get the same hashdex. Each read-only pass sets
  // the position again, and the relabeling pass clears it.
  size_t resume_position_{0};

 public:
  // PerShardRelabeler constructor.
  PROMPP(inline) PerGoroutineRelabeler(const uint16_t number_of_shards, const uint16_t shard_id)
      : number_of_shards_(number_of_shards), shard_id_(shard_id) {}

 private:
  static PROMPP(inline) size_t non_stale_nan_samples_count(const BareBones::Vector<Primitives::Sample>& samples) noexcept {
    return std::ranges::count_if(samples, [](const Primitives::Sample& sample) { return !is_stale_nan(sample.value()); });
  }

  template <class InputLSS, class TargetLSS, hashdex::HashdexInterface Hashdex, class Stats>
  PROMPP(inline) bool input_relabeling_from_cache_internal(InputLSS& input_lss,
                                                                    TargetLSS& target_lss,
                                                                    Cache& cache,
                                                                    const Hashdex& hashdex,
                                                                    const RelabelerOptions& options,
                                                                    Stats& stats,
                                                                    SeriesContainer<InnerSeries>& shards_inner_series,
                                                                    Primitives::Timestamp def_timestamp) {
    bool result{true};
    size_t samples_count{};
    // Restrict the prediction to scrapes. Keep the existing stop/resume
    // point, sample limits, stale tracking and timestamp handling intact.
    const auto& floats = hashdex.floats();
    ScrapeInputLookup lookup(def_timestamp != Primitives::kNullTimestamp);
    const size_t handled_series = fill_inner_series(floats, floats.begin(), shards_inner_series, [&](auto& item) {
      const auto check_result = lookup.check(input_lss, target_lss, cache, timeseries_buf_.label_set(), item.hash());
      switch (check_result.status) {
        case Cache::CheckResult::kNotFound: {
          result = false;
          return false;
        };

        case Cache::CheckResult::kKeep: {
          auto& samples = timeseries_buf_.samples();
          const bool all_samples_reseted_to_scrape_ts = resolve_timestamps(def_timestamp, samples, options);
          shards_inner_series[shard_id_].emplace_back(samples, check_result.ls_id, options.track_timestamps_staleness || all_samples_reseted_to_scrape_ts);
          break;
        }

        case Cache::CheckResult::kRelabel: {
          auto& samples = timeseries_buf_.samples();
          const bool all_samples_reseted_to_scrape_ts = resolve_timestamps(def_timestamp, samples, options);
          shards_inner_series[check_result.shard_id].emplace_back(samples, check_result.ls_id,
                                                                  options.track_timestamps_staleness || all_samples_reseted_to_scrape_ts);
          break;
        }

        default: {
          return true;
        }
      }

      stats.samples_added += timeseries_buf_.samples().size();

      if (options.metric_limits != nullptr) {
        samples_count += non_stale_nan_samples_count(timeseries_buf_.samples());
        if (options.metric_limits->samples_limit_exceeded(samples_count)) {
          return false;
        }
      }

      return true;
    });

    resume_position_ = result ? 0 : handled_series;
    return result;
  }

  template <class InputLSS, class TargetLSS, hashdex::HashdexInterface Hashdex, class Stats>
  PROMPP(inline) void input_relabeling_internal(InputLSS& input_lss,
                                                         TargetLSS& target_lss,
                                                         Cache& cache,
                                                         const Hashdex& hashdex,
                                                         const RelabelerOptions& options,
                                                         const StatelessRelabeler& stateless_relabeler,
                                                         Stats& stats,
                                                         SeriesContainer<InnerSeries>& shards_inner_series,
                                                         SeriesContainer<RelabeledSeries>& shards_relabeled_series,
                                                         Primitives::Timestamp def_timestamp) {
    size_t samples_count{};
    const auto& floats = hashdex.floats();
    fill_inner_series(floats, skip_shard_inner_series(floats, std::exchange(resume_position_, 0)), shards_inner_series, [&](auto& item) {
      const auto check_result = cache.check(input_lss, target_lss, timeseries_buf_.label_set(), item.hash());
      switch (check_result.status) {
        case Cache::CheckResult::kNotFound: {
          builder_.reset(timeseries_buf_.label_set());
          switch (relabel(options, stateless_relabeler, builder_)) {
            case rsDrop:
            case rsInvalid: {
              cache.add_drop(input_lss.find_or_emplace(timeseries_buf_.label_set(), item.hash()));
              ++stats.series_drop;
              return true;
            }

            case rsKeep: {
              auto ls_id = target_lss.find_or_emplace(timeseries_buf_.label_set(), item.hash());
              cache.add_keep(ls_id);
              auto& samples = timeseries_buf_.samples();
              const bool all_samples_reseted_to_scrape_ts = resolve_timestamps(def_timestamp, samples, options);
              shards_inner_series[shard_id_].emplace_back(samples, ls_id, options.track_timestamps_staleness || all_samples_reseted_to_scrape_ts);
              ++stats.series_added;

              break;
            }

            case rsRelabel: {
              auto ls_id = input_lss.find_or_emplace(timeseries_buf_.label_set(), item.hash());
              const auto& new_label_set = builder_.label_set();
              size_t new_hash = hash_value(new_label_set);
              const size_t new_shard_id = new_hash % number_of_shards_;
              auto& samples = timeseries_buf_.samples();
              const bool all_samples_reseted_to_scrape_ts = resolve_timestamps(def_timestamp, samples, options);
              shards_relabeled_series[new_shard_id].emplace_back(new_label_set, samples, new_hash, ls_id,
                                                                 options.track_timestamps_staleness || all_samples_reseted_to_scrape_ts);
              ++stats.series_added;

              break;
            }
          }

          break;
        }

        case Cache::CheckResult::kKeep: {
          auto& samples = timeseries_buf_.samples();
          const bool all_samples_reseted_to_scrape_ts = resolve_timestamps(def_timestamp, samples, options);
          shards_inner_series[shard_id_].emplace_back(samples, check_result.ls_id, options.track_timestamps_staleness || all_samples_reseted_to_scrape_ts);
          break;
        }

        case Cache::CheckResult::kRelabel: {
          auto& samples = timeseries_buf_.samples();
          const bool all_samples_reseted_to_scrape_ts = resolve_timestamps(def_timestamp, samples, options);
          shards_inner_series[check_result.shard_id].emplace_back(samples, check_result.ls_id,
                                                                  options.track_timestamps_staleness || all_samples_reseted_to_scrape_ts);
          break;
        }

        default: {
          break;
        }
      }

      stats.samples_added += timeseries_buf_.samples().size();

      if (options.metric_limits != nullptr) {
        samples_count += non_stale_nan_samples_count(timeseries_buf_.samples());
        if (options.metric_limits->samples_limit_exceeded(samples_count)) {
          return false;
        }
      }

      return true;
    });

    cache.optimize();
  }

  template <class LabelsBuilder>
  PROMPP(inline) relabelStatus relabel(const RelabelerOptions& options, const StatelessRelabeler& stateless_relabeler, LabelsBuilder& builder) {
    const bool changed = inject_target_labels(builder, options);

    relabelStatus rstatus = stateless_relabeler.relabeling_process(buf_, builder);
    hard_validate(rstatus, builder, options.metric_limits);
    if (changed && rstatus == rsKeep) {
      rstatus = rsRelabel;
    }

    return rstatus;
  }

  static PROMPP(inline) bool resolve_timestamps(Primitives::Timestamp def_timestamp,
                                                        BareBones::Vector<Primitives::Sample>& samples,
                                                        const RelabelerOptions& options) {
    // skip resolve without stalenans
    if (def_timestamp == Primitives::kNullTimestamp) {
      return false;
    }

    bool track_staleness{true};
    for (auto& sample : samples) {
      // replace null timestamp on def timestamp
      if (sample.timestamp() == Primitives::kNullTimestamp) {
        sample.timestamp() = def_timestamp;
        continue;
      }

      // replace incoming timestamp on def timestamp
      if (!options.honor_timestamps) {
        sample.timestamp() = def_timestamp;
        continue;
      }

      track_staleness = false;
    }

    return track_staleness;
  }

  template <hashdex::HashdexFloats Floats>
  [[nodiscard]] PROMPP(inline) auto skip_shard_inner_series(const Floats& floats, size_t i) {
    auto it = floats.begin();
    for (; it != floats.end() && i > 0; ++it) {
      if ((it->hash() % number_of_shards_) != shard_id_) {
        continue;
      }
      --i;
    }

    return it;
  }

 public:
  // inject_target_labels add labels from target to builder.
  template <class LabelsBuilder>
  PROMPP(inline) bool inject_target_labels(LabelsBuilder& target_builder, const RelabelerOptions& options) {
    if (options.target_labels.empty()) {
      return false;
    }

    bool changed{false};

    if (options.honor_labels) {
      for (const auto& [lname, lvalue] : options.target_labels) {
        if (target_builder.contains(static_cast<std::string_view>(lname))) [[unlikely]] {
          continue;
        }

        target_builder.set(static_cast<std::string_view>(lname), static_cast<std::string_view>(lvalue));
        changed = true;
      }

      return changed;
    }

    std::vector<Primitives::Label> conflicting_exposed_labels;
    for (const auto& [lname, lvalue] : options.target_labels) {
      Primitives::Label existing_label = target_builder.extract(static_cast<std::string_view>(lname));
      if (!existing_label.second.empty()) [[likely]] {
        conflicting_exposed_labels.emplace_back(std::move(existing_label));
      }

      // It is now safe to set the target label.
      target_builder.set(static_cast<std::string_view>(lname), static_cast<std::string_view>(lvalue));
      changed = true;
    }

    // resolve conflict
    if (!conflicting_exposed_labels.empty()) {
      resolve_conflicting_exposed_labels(target_builder, conflicting_exposed_labels);
    }

    return changed;
  }

  // resolve_conflicting_exposed_labels add prefix to conflicting label name.
  template <class LabelsBuilder>
  PROMPP(inline) void resolve_conflicting_exposed_labels(LabelsBuilder& builder, std::vector<Primitives::Label>& conflicting_exposed_labels) {
    std::stable_sort(conflicting_exposed_labels.begin(), conflicting_exposed_labels.end(),
                     [](const Primitives::LabelView& a, const Primitives::LabelView& b) { return a.first.size() < b.first.size(); });

    for (auto& [ln, lv] : conflicting_exposed_labels) {
      while (true) {
        ln.insert(0, "exported_");
        if (builder.get(ln).empty()) {
          builder.set(ln, lv);
          break;
        }
      }
    }
  }

  // first stage
  template <class InputLSS, class TargetLSS, hashdex::HashdexInterface Hashdex, class Stats>
  PROMPP(inline) void input_relabeling(InputLSS& input_lss,
                                                TargetLSS& target_lss,
                                                Cache& cache,
                                                const Hashdex& hashdex,
                                                const RelabelerOptions& options,
                                                const StatelessRelabeler& stateless_relabeler,
                                                Stats& stats,
                                                SeriesContainer<InnerSeries>& shards_inner_series,
                                                SeriesContainer<RelabeledSeries>& shards_relabeled_series) {
    input_relabeling_internal(input_lss, target_lss, cache, hashdex, options, stateless_relabeler, stats, shards_inner_series, shards_relabeled_series,
                              Primitives::kNullTimestamp);
  }

  template <class InputLSS, class TargetLSS, hashdex::HashdexInterface Hashdex, class Stats>
  PROMPP(inline) bool input_relabeling_from_cache(InputLSS& input_lss,
                                                           TargetLSS& target_lss,
                                                           Cache& cache,
                                                           const Hashdex& hashdex,
                                                           const RelabelerOptions& options,
                                                           Stats& stats,
                                                           SeriesContainer<InnerSeries>& shards_inner_series) {
    return input_relabeling_from_cache_internal(input_lss, target_lss, cache, hashdex, options, stats, shards_inner_series, Primitives::kNullTimestamp);
  }

  template <class InputLSS, class TargetLSS, hashdex::HashdexInterface Hashdex, class Stats>
  PROMPP(inline) void input_relabeling_with_stalenans(InputLSS& input_lss,
                                                               TargetLSS& target_lss,
                                                               Cache& cache,
                                                               const Hashdex& hashdex,
                                                               const RelabelerOptions& options,
                                                               const StatelessRelabeler& stateless_relabeler,
                                                               Stats& stats,
                                                               SeriesContainer<InnerSeries>& shards_inner_series,
                                                               SeriesContainer<RelabeledSeries>& shards_relabeled_series,
                                                               Primitives::Timestamp def_timestamp) {
    input_relabeling_internal(input_lss, target_lss, cache, hashdex, options, stateless_relabeler, stats, shards_inner_series, shards_relabeled_series,
                              def_timestamp);
  }

  template <class InputLSS, class TargetLSS, hashdex::HashdexInterface Hashdex, class Stats>
  PROMPP(inline) bool input_relabeling_with_stalenans_from_cache(InputLSS& input_lss,
                                                                          TargetLSS& target_lss,
                                                                          Cache& cache,
                                                                          const Hashdex& hashdex,
                                                                          const RelabelerOptions& options,
                                                                          Stats& stats,
                                                                          SeriesContainer<InnerSeries>& shards_inner_series,
                                                                          Primitives::Timestamp def_timestamp) {
    return input_relabeling_from_cache_internal(input_lss, target_lss, cache, hashdex, options, stats, shards_inner_series, def_timestamp);
  }

  // input_transition_relabeling transparent relabeling.
  template <class TargetLSS, hashdex::HashdexInterface Hashdex, class Stats>
  PROMPP(inline) void input_transition_relabeling(TargetLSS& target_lss,
                                                           const Hashdex& hashdex,
                                                           Stats& stats,
                                                           SeriesContainer<InnerSeries>& shards_inner_series) {
    const auto& floats = hashdex.floats();
    fill_inner_series(
        floats, skip_shard_inner_series(floats, std::exchange(resume_position_, 0)), shards_inner_series,
        [&](auto& item) {
          const auto previous_size = target_lss.items_count();
          auto ls_id = target_lss.find_or_emplace(timeseries_buf_.label_set(), item.hash());
          shards_inner_series[shard_id_].emplace_back(timeseries_buf_.samples(), ls_id, false);

          if (target_lss.items_count() > previous_size) {
            ++stats.series_added;
          }
          stats.samples_added += timeseries_buf_.samples().size();
          return true;
        },
        &target_lss);
  }

  // input_transition_relabeling_from_cache transparent relabeling with only reading from the lss.
  template <class TargetLSS, hashdex::HashdexInterface Hashdex, class Stats>
  PROMPP(inline) bool input_transition_relabeling_only_read(TargetLSS& target_lss,
                                                                     const Hashdex& hashdex,
                                                                     Stats& stats,
                                                                     SeriesContainer<InnerSeries>& shards_inner_series) {
    bool result = true;
    const auto& floats = hashdex.floats();
    const size_t handled_series = fill_inner_series(
        floats, floats.begin(), shards_inner_series,
        [&](auto& item) {
          if (auto ls_id = target_lss.find(timeseries_buf_.label_set(), item.hash()); ls_id.has_value()) {
            shards_inner_series[shard_id_].emplace_back(timeseries_buf_.samples(), *ls_id, false);

            if constexpr (LssWithActiveSeriesMark<TargetLSS>) {
              target_lss.mark_active_atomic(*ls_id);
            }

            stats.samples_added += timeseries_buf_.samples().size();
            return true;
          }

          result = false;
          return false;
        },
        &target_lss);

    resume_position_ = result ? 0 : handled_series;
    return result;
  }

  // second stage
  // append_relabeler_series add relabeled ls to lss, add to result and add to cache update.
  template <class LSS>
  static PROMPP(inline) void append_relabeler_series(LSS& target_lss,
                                                             InnerSeries& inner_series,
                                                             const RelabeledSeries& relabeled_series,
                                                             RelabelerStateUpdate& relabeler_state_update) {
    relabeler_state_update.reserve(relabeler_state_update.size() + relabeled_series.size());
    inner_series.reserve(inner_series.size() + relabeled_series.size());
    if constexpr (BareBones::concepts::has_reserve<LSS>) {
      target_lss.reserve(target_lss.items_count() + relabeled_series.size());
    }

    for (const auto& relabeled_serie : relabeled_series.data()) {
      uint32_t ls_id = target_lss.find_or_emplace(relabeled_serie.ls, relabeled_serie.hash);
      inner_series.emplace_back(relabeled_serie.samples, ls_id, relabeled_series.is_stale_nan_tracked(relabeled_serie.ls_id));
      relabeler_state_update.emplace_back(relabeled_serie.ls_id, ls_id);
    }
  }

  // fill_inner_series returns the number of this shard's series for which the handler returned true.
  template <hashdex::HashdexFloats Floats, class Handler, class LocalLSS = void>
  size_t fill_inner_series(const Floats& floats,
                           auto floats_it,
                           SeriesContainer<InnerSeries>& shards_inner_series,
                           Handler handler,
                           LocalLSS* local_lss = nullptr) {
    assert(number_of_shards_ > 0);

    const size_t n = std::min(static_cast<size_t>(floats.size()), static_cast<size_t>((floats.size() * 1.1) / number_of_shards_));
    if constexpr (!std::is_void_v<LocalLSS>) {
      // A transparent write cannot move a series across shards. Reserving
      // the whole row allocated S buffers per shard for one diagonal entry.
      shards_inner_series[shard_id_].reserve(n);
    } else {
      for (uint16_t i = 0; i < number_of_shards_; ++i) {
        shards_inner_series[i].reserve(n);
      }
    }

    size_t handled_series = 0;
    for (; floats_it != floats.end(); ++floats_it) {
      if ((floats_it->hash() % number_of_shards_) != shard_id_) {
        continue;
      }

      timeseries_buf_.clear();
      if constexpr (requires { local_lss->prefetch_series(floats_it->hash()); }) {
        local_lss->prefetch_series(floats_it->hash());
      }
      floats_it->read(timeseries_buf_);

      if (!handler(*floats_it)) {
        break;
      }
      ++handled_series;
    }

    return handled_series;
  }

  static void track_stale_nans(SeriesContainer<InnerSeries>& inner_series, StaleNaNsState& state, Primitives::Timestamp def_timestamp) {
    roaring::Roaring current_state;

    for (auto& series : inner_series) {
      if (series.size() > 0) {
        current_state |= series.tracked_stale_nans();
      }
    }

    const Primitives::Sample sample{def_timestamp, kStaleNan};
    state.swap(std::move(current_state), [&](uint32_t ls_id) { inner_series[0].emplace_back(sample, ls_id, false); });
  }
};

}  // namespace PromPP::Prometheus::Relabel
