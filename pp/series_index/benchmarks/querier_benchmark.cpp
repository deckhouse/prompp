#include <benchmark/benchmark.h>

#include <algorithm>
#include <cstdint>
#include <fstream>
#include <memory>
#include <span>
#include <string>
#include <string_view>
#include <vector>

#include "bare_bones/xxhash.h"
#include "benchmark/statistic.h"
#include "primitives/label_set.h"
#include "primitives/snug_composites.h"
#include "profiling/profiling.h"
#include "series_index/querier/label_names_querier.h"
#include "series_index/querier/label_values_querier.h"
#include "series_index/querier/querier.h"
#include "series_index/queryable_encoding_bimap.h"

namespace {

using PromPP::Primitives::LabelViewSet;
using PromPP::Prometheus::LabelMatchers;
using PromPP::Prometheus::MatcherType;
using series_index::querier::MatchResolver;
using series_index::querier::QuerierStatus;
using series_index::querier::SelectorQuerier;

template <class T>
using SharedVector = BareBones::SharedVector<T, BareBones::AtomicSharedPtrControlBlockWithItemCount, BareBones::DefaultReallocator>;
template <class T>
using SharedSpan = BareBones::SharedSpan<T, BareBones::AtomicSharedPtrControlBlockWithItemCount, BareBones::DefaultReallocator>;

using FileIndex = series_index::QueryableEncodingBimap<BareBones::Vector>;
using GeneratedIndex = series_index::QueryableEncodingBimap<SharedVector>;
using Querier = series_index::querier::Querier<BareBones::Vector>;
using LabelSnapshot = PromPP::Primitives::SnugComposites::LabelSet::DecodingTable<SharedSpan>;
using SortingSnapshot = series_index::SortingIndex<SharedSpan>;

const FileIndex* get_lss() {
  static const auto lss = []() -> std::unique_ptr<FileIndex> {
    const auto* context = benchmark::internal::GetGlobalContext();
    if (context == nullptr) {
      return {};
    }
    const auto file = context->find("lss_file");
    if (file == context->end() || file->second.empty()) {
      return {};
    }

    std::ifstream input(file->second, std::ios_base::binary);
    if (!input) {
      return {};
    }
    auto index = std::make_unique<FileIndex>();
    input >> *index;
    if (!input || index->items_count() == 0) {
      return {};
    }
    return index;
  }();
  return lss.get();
}

struct IdBufferReallocator : BareBones::DefaultReallocator {
  static inline thread_local size_t max_request{};

  static void* reallocate(void* memory, size_t size) {
    max_request = std::max(max_request, size);
    return BareBones::DefaultReallocator::reallocate(memory, size);
  }
};

template <class T>
using TrackedIdBuffer = BareBones::Vector<T, IdBufferReallocator>;

struct BenchmarkCase {
  LabelMatchers matchers;
  bool expect_empty{};
};

// Single exact matcher: the smallest set is decoded and returned as is (short RLE runs).
const BenchmarkCase kMetricOnly{
    .matchers =
        {
            {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = MatcherType::kExactMatch},
        },
};

// Two postings made of long RLE runs of consecutive ids.
const BenchmarkCase kMetricByTarget{
    .matchers =
        {
            {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = MatcherType::kExactMatch},
            {.name = "instance", .value = "192.168.199.131:6443", .type = MatcherType::kExactMatch},
        },
};

// Filter of similar size whose ids interleave with the smallest set (short runs).
const BenchmarkCase kMetricByInterleavedLabel{
    .matchers =
        {
            {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = MatcherType::kExactMatch},
            {.name = "scope", .value = "resource", .type = MatcherType::kExactMatch},
        },
};

// Tiny smallest set against a filter hundreds of times larger.
const BenchmarkCase kSmallMetricByLargeLabel{
    .matchers =
        {
            {.name = "__name__", .value = "up", .type = MatcherType::kExactMatch},
            {.name = "job", .value = "kube-state-metrics", .type = MatcherType::kExactMatch},
        },
};

// `l!=""` becomes a positive kAllMatch over every series having the label.
const BenchmarkCase kMetricWithLabelPresent{
    .matchers =
        {
            {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = MatcherType::kExactMatch},
            {.name = "container", .value = "", .type = MatcherType::kExactNotMatch},
        },
};

// `l=""` becomes a negative kAllMatch that removes most of the smallest set.
const BenchmarkCase kMetricWithLabelAbsent{
    .matchers =
        {
            {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = MatcherType::kExactMatch},
            {.name = "resource", .value = "", .type = MatcherType::kExactMatch},
        },
};

// Positive filter with two values.
const BenchmarkCase kMetricByTwoValues{
    .matchers =
        {
            {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = MatcherType::kExactMatch},
            {.name = "verb", .value = "GET|LIST", .type = MatcherType::kRegexpMatch},
        },
};

// Positive filter with dozens of values, much larger than the smallest set.
const BenchmarkCase kMetricByManyValues{
    .matchers =
        {
            {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = MatcherType::kExactMatch},
            {.name = "namespace", .value = "d8-.*", .type = MatcherType::kRegexpMatch},
        },
};

// Negative filter with one value.
const BenchmarkCase kMetricExcludingValue{
    .matchers =
        {
            {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = MatcherType::kExactMatch},
            {.name = "verb", .value = "LIST", .type = MatcherType::kExactNotMatch},
        },
};

// Negative filter with two values.
const BenchmarkCase kMetricExcludingValues{
    .matchers =
        {
            {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = MatcherType::kExactMatch},
            {.name = "verb", .value = "GET|LIST", .type = MatcherType::kRegexpNotMatch},
        },
};

// `l=~"|v"` becomes a negative filter over every other value of the label (hundreds of postings).
const BenchmarkCase kMetricByEmptyOrValue{
    .matchers =
        {
            {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = MatcherType::kExactMatch},
            {.name = "resource", .value = "|pods", .type = MatcherType::kRegexpMatch},
        },
};

// The smallest set is a union of two postings whose ids interleave (short runs).
const BenchmarkCase kTwoMetricsUnion{
    .matchers =
        {
            {.name = "__name__", .value = "container_cpu_usage_seconds_total|container_memory_failures_total", .type = MatcherType::kRegexpMatch},
        },
};

// The smallest set is a union of a hundred postings made of long runs.
const BenchmarkCase kMetricPrefixUnion{
    .matchers =
        {
            {.name = "__name__", .value = "apiserver_.+", .type = MatcherType::kRegexpMatch},
        },
};

// Typical dashboard selector mixing an exact filter, a label presence check and an exclusion.
const BenchmarkCase kDashboardQuery{
    .matchers =
        {
            {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = MatcherType::kExactMatch},
            {.name = "namespace", .value = "d8-monitoring", .type = MatcherType::kExactMatch},
            {.name = "container", .value = "", .type = MatcherType::kExactNotMatch},
            {.name = "container", .value = "POD", .type = MatcherType::kExactNotMatch},
        },
};

// The first two sets do not intersect; the remaining filter is the most expensive one.
const BenchmarkCase kEmptyIntersection{
    .matchers =
        {
            {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = MatcherType::kExactMatch},
            {.name = "node", .value = "kube-node-test-d-magton-e3d1bdf6-74547-hkcrr", .type = MatcherType::kExactMatch},
            {.name = "verb", .value = "GET|LIST", .type = MatcherType::kRegexpMatch},
        },
    .expect_empty = true,
};

template <class Index>
void run_query(benchmark::State& state, const Index& lss, const BenchmarkCase& benchmark_case, const std::vector<uint32_t>* expected_ids = nullptr) {
  IdBufferReallocator::max_request = 0;
  const auto sample = series_index::querier::Querier<TrackedIdBuffer>::query(lss, benchmark_case.matchers);
  if (sample.is_error() || sample.series_ids.empty() != benchmark_case.expect_empty ||
      (expected_ids != nullptr && !std::ranges::equal(sample.series_ids, *expected_ids))) {
    state.SkipWithError("The query did not return the expected result for this fixture.");
    return;
  }

  state.counters["fixture_series"] = static_cast<double>(lss.items_count());
  state.counters["result_ids"] = static_cast<double>(sample.series_ids.size());
  const auto ids_hash = BareBones::XXHash3::hash(std::span(sample.series_ids.data(), sample.series_ids.size()));
  state.counters["result_hash_high"] = static_cast<double>(ids_hash >> 32);
  state.counters["result_hash_low"] = static_cast<double>(static_cast<uint32_t>(ids_hash));
  state.counters["result_status"] = static_cast<double>(sample.status);
  state.counters["result_capacity_bytes"] = static_cast<double>(sample.series_ids.capacity() * sizeof(uint32_t));
  state.counters["max_id_request_bytes"] = static_cast<double>(IdBufferReallocator::max_request);

  for ([[maybe_unused]] auto _ : state) {
    auto result = Querier::query(lss, benchmark_case.matchers);
    benchmark::DoNotOptimize(result);
    benchmark::ClobberMemory();
  }
}

void LssQuery(benchmark::State& state, const BenchmarkCase& benchmark_case) {
  PROMPP_PROFILE(function);
  const auto* lss = get_lss();
  if (lss == nullptr) {
    state.SkipWithError("Set lss_file to a readable, nonempty LSS fixture.");
    return;
  }
  run_query(state, *lss, benchmark_case);
}

BENCHMARK_CAPTURE(LssQuery, MetricOnly, kMetricOnly)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MetricByTarget, kMetricByTarget)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MetricByInterleavedLabel, kMetricByInterleavedLabel)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, SmallMetricByLargeLabel, kSmallMetricByLargeLabel)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MetricWithLabelPresent, kMetricWithLabelPresent)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MetricWithLabelAbsent, kMetricWithLabelAbsent)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MetricByTwoValues, kMetricByTwoValues)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MetricByManyValues, kMetricByManyValues)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MetricExcludingValue, kMetricExcludingValue)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MetricExcludingValues, kMetricExcludingValues)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MetricByEmptyOrValue, kMetricByEmptyOrValue)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, TwoMetricsUnion, kTwoMetricsUnion)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MetricPrefixUnion, kMetricPrefixUnion)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, DashboardQuery, kDashboardQuery)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, EmptyIntersection, kEmptyIntersection)->ComputeStatistics("min", benchmark::min_time);

constexpr uint32_t kGeneratedSeries = 16'384;
constexpr uint32_t kSmallSeries = 64;
constexpr uint32_t kNamespaceValues = 4'096;

std::string instance_value(uint32_t id) { return std::to_string(100'000 + id); }

const GeneratedIndex& generated_lss() {
  static const auto lss = [] {
    auto index = std::make_unique<GeneratedIndex>();
    index->reserve(kGeneratedSeries);
    for (uint32_t id = 0; id < kGeneratedSeries; ++id) {
      const bool even = id % 2 == 0;
      const auto instance = instance_value(id);
      const auto namespace_value = (even ? "api-" : "web-") + instance_value(id % kNamespaceValues);
      const LabelViewSet labels{
          {"__name__", id < kSmallSeries ? "small" : "large"}, {"group", even ? "even" : "odd"}, {"instance", instance}, {"namespace", namespace_value}};
      index->find_or_emplace(labels);
    }
    index->build_deferred_indexes();
    return index;
  }();
  return *lss;
}

const BenchmarkCase kSmallWideRegex{.matchers = {
                                        {.name = "__name__", .value = "small", .type = MatcherType::kExactMatch},
                                        {.name = "namespace", .value = "api-.+", .type = MatcherType::kRegexpMatch},
                                    }};

const BenchmarkCase kLargeWideRegex{.matchers = {
                                        {.name = "__name__", .value = "large", .type = MatcherType::kExactMatch},
                                        {.name = "namespace", .value = "api-.+", .type = MatcherType::kRegexpMatch},
                                    }};

const BenchmarkCase kSmallLargePosting{.matchers = {
                                           {.name = "__name__", .value = "small", .type = MatcherType::kExactMatch},
                                           {.name = "group", .value = "even", .type = MatcherType::kExactMatch},
                                       }};

const BenchmarkCase kGeneratedEmptyIntersection{
    .matchers =
        {
            {.name = "__name__", .value = "small", .type = MatcherType::kExactMatch},
            {.name = "instance", .value = instance_value(kSmallSeries), .type = MatcherType::kExactMatch},
            {.name = "namespace", .value = "api-.+", .type = MatcherType::kRegexpMatch},
        },
    .expect_empty = true,
};

std::vector<uint32_t> expected_ids(bool small, uint32_t step) {
  std::vector<uint32_t> ids;
  const auto begin = small ? 0 : kSmallSeries;
  const auto end = small ? kSmallSeries : kGeneratedSeries;
  ids.reserve((end - begin) / step);
  for (uint32_t id = begin; id < end; id += step) {
    ids.push_back(id);
  }
  return ids;
}

void LssQueryGenerated(benchmark::State& state, const BenchmarkCase& benchmark_case, bool small) {
  const auto ids = benchmark_case.expect_empty ? std::vector<uint32_t>{} : expected_ids(small, 2);
  run_query(state, generated_lss(), benchmark_case, &ids);
}

BENCHMARK_CAPTURE(LssQueryGenerated, SmallWideRegex, kSmallWideRegex, true)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryGenerated, LargeWideRegex, kLargeWideRegex, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryGenerated, SmallLargePosting, kSmallLargePosting, true)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryGenerated, EmptyIntersection, kGeneratedEmptyIntersection, true)->ComputeStatistics("min", benchmark::min_time);

const BenchmarkCase kDisjointValueGroups{
    .matchers = {{.name = "namespace", .value = "api-.+", .type = MatcherType::kRegexpMatch},
                 {.name = "namespace", .value = "web-.+", .type = MatcherType::kRegexpMatch}},
    .expect_empty = true,
};

BENCHMARK_CAPTURE(LssQueryGenerated, DisjointValueGroups, kDisjointValueGroups, true)->ComputeStatistics("min", benchmark::min_time);

void LssQueryGeneratedValueGroup(benchmark::State& state, bool) {
  static const BenchmarkCase benchmark_case{
      .matchers = {{.name = "namespace", .value = "api-.+", .type = MatcherType::kRegexpMatch},
                   {.name = "namespace", .value = "api-100000", .type = MatcherType::kExactMatch},
                   {.name = "namespace", .value = "api-100002", .type = MatcherType::kExactNotMatch}},
  };
  const std::vector<uint32_t> ids{0, 4096, 8192, 12288};
  run_query(state, generated_lss(), benchmark_case, &ids);
}

BENCHMARK_CAPTURE(LssQueryGeneratedValueGroup, NarrowValueGroup, true)->ComputeStatistics("min", benchmark::min_time);

void LssQueryPrepare(benchmark::State& state, const BenchmarkCase& benchmark_case) {
  const auto& lss = generated_lss();
  using Planner = SelectorQuerier<GeneratedIndex::TrieIndex, Querier::Selector, MatchResolver>;
  const MatchResolver resolver(lss.reverse_index());
  const auto prepare = [&](auto& selector) { return Planner(lss.trie_index(), resolver).query(benchmark_case.matchers, selector); };
  Querier::Selector sample;
  if (prepare(sample) != QuerierStatus::kMatch) {
    state.SkipWithError("The fixture must produce a valid selector.");
    return;
  }
  size_t value_postings = 0;
  size_t plan_bytes = sample.matchers.capacity() * sizeof(Querier::Selector::Matcher);
  for (const auto& matcher : sample.matchers) {
    value_postings += matcher.matches.size();
    plan_bytes += matcher.matches.capacity() * sizeof(series_index::SeriesIdSequenceSnapshot);
  }
  state.counters["value_postings"] = static_cast<double>(value_postings);
  state.counters["plan_capacity_bytes"] = static_cast<double>(plan_bytes);

  for ([[maybe_unused]] auto _ : state) {
    Querier::Selector selector;
    auto status = prepare(selector);
    benchmark::DoNotOptimize(status);
    benchmark::DoNotOptimize(selector);
    benchmark::ClobberMemory();
  }
}

BENCHMARK_CAPTURE(LssQueryPrepare, Exact, kSmallLargePosting)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryPrepare, WideRegex, kSmallWideRegex)->ComputeStatistics("min", benchmark::min_time);

void LssQueryCaptureSnapshot(benchmark::State& state) {
  const auto& lss = generated_lss();
  for ([[maybe_unused]] auto _ : state) {
    LabelSnapshot labels(lss);
    SortingSnapshot sorting(lss.sorting_index());
    benchmark::DoNotOptimize(labels);
    benchmark::DoNotOptimize(sorting);
  }
}

BENCHMARK(LssQueryCaptureSnapshot)->ComputeStatistics("min", benchmark::min_time);

size_t read_namespace_bytes(const LabelSnapshot& labels, std::span<const uint32_t> ids, uint32_t name_id) {
  size_t bytes = 0;
  for (const auto id : ids) {
    const auto label_set = labels[id];
    for (auto it = label_set.begin(); it != label_set.end(); ++it) {
      if (it.name_id() == name_id) {
        bytes += (*it).second.size();
        break;
      }
    }
  }
  return bytes;
}

void LssQueryReadLabels(benchmark::State& state, bool small) {
  const auto& lss = generated_lss();
  const LabelSnapshot labels(lss);
  const auto name_id = lss.trie_index().names_trie().lookup("namespace");
  const auto ids = expected_ids(small, 1);
  if (!name_id || read_namespace_bytes(labels, ids, *name_id) != 10 * ids.size()) {
    state.SkipWithError("The snapshot must resolve all candidate labels.");
    return;
  }
  for ([[maybe_unused]] auto _ : state) {
    benchmark::DoNotOptimize(read_namespace_bytes(labels, ids, *name_id));
    benchmark::ClobberMemory();
  }
  state.counters["candidates"] = static_cast<double>(ids.size());
}

BENCHMARK_CAPTURE(LssQueryReadLabels, Small, true)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryReadLabels, Large, false)->ComputeStatistics("min", benchmark::min_time);

void LssQueryOutput(benchmark::State& state, bool small, bool sort_series) {
  const auto& lss = generated_lss();
  const LabelSnapshot labels(lss);
  const SortingSnapshot sorting(lss.sorting_index());
  const auto ids = expected_ids(small, 1);
  auto sorted = ids;
  BareBones::Vector<uint16_t> lengths;
  const auto project = [&] {
    if (sort_series) {
      sorting.sort(sorted);
    }
    lengths.clear();
    lengths.reserve(sorted.size());
    for (const auto id : sorted) {
      lengths.emplace_back(static_cast<uint16_t>(labels[id].size()));
    }
  };
  project();
  const bool valid_order = sort_series ? sorted != ids && std::ranges::is_sorted(sorted, sorting.get_comparator()) : sorted == ids;
  if (!valid_order || lengths.size() != ids.size() || !std::ranges::all_of(lengths, [](uint16_t length) { return length == 4; })) {
    state.SkipWithError("The output order and label counts must match the fixture.");
    return;
  }
  for ([[maybe_unused]] auto _ : state) {
    state.PauseTiming();
    std::ranges::copy(ids, sorted.begin());
    lengths = {};
    state.ResumeTiming();
    project();
    benchmark::DoNotOptimize(sorted);
    benchmark::DoNotOptimize(lengths);
    benchmark::ClobberMemory();
  }
  state.counters["result_ids"] = static_cast<double>(ids.size());
}

BENCHMARK_CAPTURE(LssQueryOutput, SortedSmall, true, true)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryOutput, UnsortedSmall, true, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryOutput, SortedLarge, false, true)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryOutput, UnsortedLarge, false, false)->ComputeStatistics("min", benchmark::min_time);

void LssQueryMetadata(benchmark::State& state, bool values, bool filtered) {
  const auto& lss = generated_lss();
  const LabelMatchers no_matchers;
  const auto& matchers = filtered ? kSmallWideRegex.matchers : no_matchers;
  const auto collect = [&](auto& result) {
    const auto append = [&](std::string_view value) { result.push_back(value); };
    return values ? series_index::querier::LabelValuesQuerier(lss).query("namespace", matchers, append)
                  : series_index::querier::LabelNamesQuerier(lss).query(matchers, append);
  };
  const size_t expected_count = values ? (filtered ? kSmallSeries / 2 : kNamespaceValues) : 4;
  std::vector<std::string_view> sample;
  if (collect(sample) != QuerierStatus::kMatch || sample.size() != expected_count) {
    state.SkipWithError("The metadata query did not return the expected number of labels.");
    return;
  }
  for ([[maybe_unused]] auto _ : state) {
    std::vector<std::string_view> result;
    auto status = collect(result);
    benchmark::DoNotOptimize(status);
    benchmark::DoNotOptimize(result);
    benchmark::ClobberMemory();
  }
  state.counters["result_labels"] = static_cast<double>(expected_count);
}

BENCHMARK_CAPTURE(LssQueryMetadata, LabelNames, false, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryMetadata, FilteredLabelNames, false, true)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryMetadata, LabelValues, true, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryMetadata, FilteredLabelValues, true, true)->ComputeStatistics("min", benchmark::min_time);

constexpr uint32_t kClientSeries = 262144;
constexpr uint32_t kClientPodCount = 512;

uint32_t client_pod(uint32_t id) {
  auto hash = id * uint32_t{0x9E3779B9};
  hash ^= hash >> 16;
  hash *= uint32_t{0x7FEB352D};
  return (hash ^ (hash >> 15)) % kClientPodCount;
}

std::string client_pod_name(uint32_t pod) { return "pod-" + std::to_string(1000 + pod); }

bool client_cohort_contains(std::string_view cohort, uint32_t id) {
  if (cohort == "tiny") {
    return id % 4096 == 0;
  }
  if (cohort == "dense") {
    return id < 16384;
  }
  return id % 4 == 0;
}

const GeneratedIndex& client_stress_lss() {
  static const auto data = [] {
    auto index = std::make_unique<GeneratedIndex>();
    index->reserve(kClientSeries);
    for (uint32_t id = 0; id < kClientSeries; ++id) {
      const auto pod = client_pod_name(client_pod(id));
      const auto unique = instance_value(id);
      const LabelViewSet ls{
          {"dense", client_cohort_contains("dense", id) ? "yes" : "no"},
          {"instance", unique},
          {"interleaved", client_cohort_contains("interleaved", id) ? "yes" : "no"},
          {"pod", pod},
          {"tiny", client_cohort_contains("tiny", id) ? "yes" : "no"},
      };
      index->find_or_emplace(ls);
    }
    index->build_deferred_indexes();
    return index;
  }();
  return *data;
}

void LssQueryClientStress(benchmark::State& state, std::string_view cohort, uint32_t width, uint32_t existing_values, bool negative) {
  std::string values;
  for (uint32_t value = 0; value < width; ++value) {
    if (!values.empty()) {
      values += '|';
    }
    values += client_pod_name(value < existing_values ? value : kClientPodCount + value);
  }
  const BenchmarkCase query{
      .matchers = {{.name = std::string{cohort}, .value = "yes", .type = MatcherType::kExactMatch},
                   {.name = "pod", .value = values, .type = negative ? MatcherType::kRegexpNotMatch : MatcherType::kRegexpMatch}},
  };
  std::vector<uint32_t> expected;
  size_t candidate_count = 0;
  size_t posting_ids = 0;
  for (uint32_t id = 0; id < kClientSeries; ++id) {
    const bool matches = client_pod(id) < existing_values;
    posting_ids += matches;
    if (client_cohort_contains(cohort, id)) {
      ++candidate_count;
      if (matches != negative) {
        expected.emplace_back(id);
      }
    }
  }
  run_query(state, client_stress_lss(), query, &expected);
  state.counters["cohort_count"] = static_cast<double>(candidate_count);
  state.counters["posting_ids"] = static_cast<double>(posting_ids);
  state.counters["finite_alternatives"] = static_cast<double>(width);
  state.counters["existing_alternatives"] = static_cast<double>(existing_values);
}

BENCHMARK_CAPTURE(LssQueryClientStress, TinyKeep56, "tiny", 56U, 56U, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryClientStress, TinyKeep256, "tiny", 256U, 256U, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryClientStress, TinyKeep1024With56Hits, "tiny", 1024U, 56U, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryClientStress, DenseKeep56, "dense", 56U, 56U, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryClientStress, DenseKeep256, "dense", 256U, 256U, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryClientStress, InterleavedKeep56, "interleaved", 56U, 56U, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryClientStress, InterleavedKeep256, "interleaved", 256U, 256U, false)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryClientStress, TinyDrop56, "tiny", 56U, 56U, true)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryClientStress, DenseDrop56, "dense", 56U, 56U, true)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryClientStress, DenseDrop256, "dense", 256U, 256U, true)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQueryClientStress, InterleavedDrop256, "interleaved", 256U, 256U, true)->ComputeStatistics("min", benchmark::min_time);

}  // namespace
