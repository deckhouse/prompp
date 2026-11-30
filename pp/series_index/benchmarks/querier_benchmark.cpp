#include <benchmark/benchmark.h>

#include <algorithm>
#include <cstdint>
#include <fstream>
#include <memory>
#include <span>

#include "bare_bones/xxhash.h"
#include "benchmark/statistic.h"
#include "profiling/profiling.h"
#include "series_index/querier/querier.h"
#include "series_index/queryable_encoding_bimap.h"

namespace {

using PromPP::Prometheus::LabelMatchers;
using enum PromPP::Prometheus::MatcherType;
using FileIndex = series_index::QueryableEncodingBimap<BareBones::Vector>;
using Querier = series_index::querier::Querier<BareBones::Vector>;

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

const LabelMatchers kMetricOnly{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = kExactMatch},
};

const LabelMatchers kMetricByTarget{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "instance", .value = "192.168.199.131:6443", .type = kExactMatch},
};

const LabelMatchers kMetricByInterleavedLabel{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "scope", .value = "resource", .type = kExactMatch},
};

const LabelMatchers kSmallMetricByLargeLabel{
    {.name = "__name__", .value = "up", .type = kExactMatch},
    {.name = "job", .value = "kube-state-metrics", .type = kExactMatch},
};

const LabelMatchers kMetricWithLabelPresent{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = kExactMatch},
    {.name = "container", .value = "", .type = kExactNotMatch},
};

const LabelMatchers kMetricWithLabelAbsent{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "resource", .value = "", .type = kExactMatch},
};

const LabelMatchers kMetricByTwoValues{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "verb", .value = "GET|LIST", .type = kRegexpMatch},
};

const LabelMatchers kMetricByManyValues{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = kExactMatch},
    {.name = "namespace", .value = "d8-.*", .type = kRegexpMatch},
};

const LabelMatchers kMetricExcludingValue{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "verb", .value = "LIST", .type = kExactNotMatch},
};

const LabelMatchers kMetricExcludingValues{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "verb", .value = "GET|LIST", .type = kRegexpNotMatch},
};

const LabelMatchers kMetricByEmptyOrValue{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "resource", .value = "|pods", .type = kRegexpMatch},
};

const LabelMatchers kTwoMetricsUnion{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total|container_memory_failures_total", .type = kRegexpMatch},
};

const LabelMatchers kMetricPrefixUnion{
    {.name = "__name__", .value = "apiserver_.+", .type = kRegexpMatch},
};

const LabelMatchers kDashboardQuery{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = kExactMatch},
    {.name = "namespace", .value = "d8-monitoring", .type = kExactMatch},
    {.name = "container", .value = "", .type = kExactNotMatch},
    {.name = "container", .value = "POD", .type = kExactNotMatch},
};

const LabelMatchers kEmptyIntersection{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "node", .value = "kube-node-test-d-magton-e3d1bdf6-74547-hkcrr", .type = kExactMatch},
    {.name = "verb", .value = "GET|LIST", .type = kRegexpMatch},
};

const LabelMatchers kRuleDiskBytes{
    {.name = "__name__", .value = "node_filesystem_size_bytes", .type = kExactMatch},
    {.name = "namespace", .value = "d8-.*|kube-.*|upmeter-.*|", .type = kRegexpMatch},
};

const LabelMatchers kRulePodCpu{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = kExactMatch},
    {.name = "container", .value = "POD", .type = kExactNotMatch},
    {.name = "namespace", .value = "d8-.*|kube-.*|upmeter-.*|", .type = kRegexpMatch},
    {.name = "pod", .value = "", .type = kExactNotMatch},
};

const LabelMatchers kRuleKubeletDown{
    {.name = "__name__", .value = "up", .type = kExactMatch},
    {.name = "job", .value = "kubelet", .type = kExactMatch},
    {.name = "namespace", .value = "d8-.*|kube-.*|upmeter-.*|", .type = kRegexpMatch},
};

const LabelMatchers kMonitoringPods{
    {.name = "__name__", .value = "kube_pod_container_info", .type = kExactMatch},
    {.name = "namespace", .value = "d8-monitoring", .type = kExactMatch},
    {.name = "container", .value = "POD", .type = kExactNotMatch},
    {.name = "pod", .value = "prometheus-main-0|prometheus-main-1|prometheus-longterm-0", .type = kRegexpMatch},
};

const LabelMatchers kExcludingMonitoringPods{
    {.name = "__name__", .value = "kube_pod_container_info", .type = kExactMatch},
    {.name = "namespace", .value = "d8-monitoring", .type = kExactMatch},
    {.name = "container", .value = "POD", .type = kExactNotMatch},
    {.name = "pod", .value = "prometheus-main-0|prometheus-main-1|prometheus-longterm-0", .type = kRegexpNotMatch},
};

void LssQuery(benchmark::State& state, const LabelMatchers& matchers, bool expect_empty = false) {
  PROMPP_PROFILE(function);
  const auto* lss = get_lss();
  if (lss == nullptr) {
    state.SkipWithError("Set lss_file to a readable, nonempty LSS fixture.");
    return;
  }
  IdBufferReallocator::max_request = 0;
  const auto sample = series_index::querier::Querier<TrackedIdBuffer>::query(*lss, matchers);
  if (sample.is_error() || sample.series_ids.empty() != expect_empty) {
    state.SkipWithError("The query did not return the expected result for this fixture.");
    return;
  }

  state.counters["fixture_series"] = static_cast<double>(lss->items_count());
  state.counters["result_ids"] = static_cast<double>(sample.series_ids.size());
  const auto ids_hash = BareBones::XXHash3::hash(std::span(sample.series_ids.data(), sample.series_ids.size()));
  state.counters["result_hash_high"] = static_cast<double>(ids_hash >> 32);
  state.counters["result_hash_low"] = static_cast<double>(static_cast<uint32_t>(ids_hash));
  state.counters["result_status"] = static_cast<double>(sample.status);
  state.counters["result_capacity_bytes"] = static_cast<double>(sample.series_ids.capacity() * sizeof(uint32_t));
  state.counters["max_id_request_bytes"] = static_cast<double>(IdBufferReallocator::max_request);

  for ([[maybe_unused]] auto _ : state) {
    auto result = Querier::query(*lss, matchers);
    benchmark::DoNotOptimize(result);
    benchmark::ClobberMemory();
  }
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
BENCHMARK_CAPTURE(LssQuery, EmptyIntersection, kEmptyIntersection, true)->ComputeStatistics("min", benchmark::min_time);

BENCHMARK_CAPTURE(LssQuery, RuleDiskBytes, kRuleDiskBytes)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, RulePodCpu, kRulePodCpu)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, RuleKubeletDown, kRuleKubeletDown)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, MonitoringPods, kMonitoringPods)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, ExcludingMonitoringPods, kExcludingMonitoringPods)->ComputeStatistics("min", benchmark::min_time);

}  // namespace
