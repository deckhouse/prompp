#include <benchmark/benchmark.h>

#include <fstream>
#include <string>

#include "benchmark/statistic.h"
#include "profiling/profiling.h"
#include "series_index/querier/querier.h"
#include "series_index/queryable_encoding_bimap.h"

namespace {

using PromPP::Prometheus::LabelMatchers;
using enum PromPP::Prometheus::MatcherType;
using FileIndex = series_index::QueryableEncodingBimap<BareBones::Vector>;
using Querier = series_index::querier::Querier<BareBones::Vector>;

std::string get_lss_file() {
  if (auto& context = benchmark::internal::GetGlobalContext(); context != nullptr) {
    return context->operator[]("lss_file");
  }

  return {};
}

const FileIndex& get_lss() {
  static FileIndex lss;
  if (lss.items_count() == 0) {
    std::ifstream infile(get_lss_file(), std::ios_base::binary);
    infile >> lss;
  }

  return lss;
}

// Single exact matcher: the smallest set is decoded and returned as is (short RLE runs).
const LabelMatchers kMetricOnly{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = kExactMatch},
};

// Two postings made of long RLE runs of consecutive ids.
const LabelMatchers kMetricByTarget{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "instance", .value = "192.168.199.131:6443", .type = kExactMatch},
};

// Filter of similar size whose ids interleave with the smallest set (short runs).
const LabelMatchers kMetricByInterleavedLabel{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "scope", .value = "resource", .type = kExactMatch},
};

// Tiny smallest set against a filter hundreds of times larger.
const LabelMatchers kSmallMetricByLargeLabel{
    {.name = "__name__", .value = "up", .type = kExactMatch},
    {.name = "job", .value = "kube-state-metrics", .type = kExactMatch},
};

// `l!=""` becomes a positive kAllMatch over every series having the label.
const LabelMatchers kMetricWithLabelPresent{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = kExactMatch},
    {.name = "container", .value = "", .type = kExactNotMatch},
};

// `l=""` becomes a negative kAllMatch that removes most of the smallest set.
const LabelMatchers kMetricWithLabelAbsent{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "resource", .value = "", .type = kExactMatch},
};

// Positive filter with two values.
const LabelMatchers kMetricByTwoValues{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "verb", .value = "GET|LIST", .type = kRegexpMatch},
};

// Positive filter with dozens of values, much larger than the smallest set.
const LabelMatchers kMetricByManyValues{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = kExactMatch},
    {.name = "namespace", .value = "d8-.*", .type = kRegexpMatch},
};

// Negative filter with one value.
const LabelMatchers kMetricExcludingValue{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "verb", .value = "LIST", .type = kExactNotMatch},
};

// Negative filter with two values.
const LabelMatchers kMetricExcludingValues{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "verb", .value = "GET|LIST", .type = kRegexpNotMatch},
};

// Match series with a missing resource label or with resource equal to pods.
const LabelMatchers kMetricByEmptyOrValue{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "resource", .value = "|pods", .type = kRegexpMatch},
};

// The smallest set is a union of two postings whose ids interleave (short runs).
const LabelMatchers kTwoMetricsUnion{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total|container_memory_failures_total", .type = kRegexpMatch},
};

// The smallest set is a union of a hundred postings made of long runs.
const LabelMatchers kMetricPrefixUnion{
    {.name = "__name__", .value = "apiserver_.+", .type = kRegexpMatch},
};

// Typical dashboard selector mixing an exact filter, a label presence check and an exclusion.
const LabelMatchers kDashboardQuery{
    {.name = "__name__", .value = "container_cpu_usage_seconds_total", .type = kExactMatch},
    {.name = "namespace", .value = "d8-monitoring", .type = kExactMatch},
    {.name = "container", .value = "", .type = kExactNotMatch},
    {.name = "container", .value = "POD", .type = kExactNotMatch},
};

// The first two sets do not intersect; the remaining filter is the most expensive one.
const LabelMatchers kEmptyIntersection{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "node", .value = "kube-node-test-d-magton-e3d1bdf6-74547-hkcrr", .type = kExactMatch},
    {.name = "verb", .value = "GET|LIST", .type = kRegexpMatch},
};

constexpr char kResources[] = "configmaps|cronjobs|daemonsets|deployments|endpoints|ingresses|jobs|nodes|pods|roles|secrets|services|statefulsets";

// Intersect two read verbs with a list of resources in the LSS.
const LabelMatchers kReadSelectedResources{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "verb", .value = "GET|LIST", .type = kRegexpMatch},
    {.name = "resource", .value = kResources, .type = kRegexpMatch},
};

// Subtract the same resource postings from series for the two read verbs.
const LabelMatchers kReadOtherResources{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "verb", .value = "GET|LIST", .type = kRegexpMatch},
    {.name = "resource", .value = kResources, .type = kRegexpNotMatch},
};

// Keep read requests with a missing resource or a resource matching either prefix.
const LabelMatchers kReadMissingOrPrefixedResource{
    {.name = "__name__", .value = "apiserver_request_duration_seconds_bucket", .type = kExactMatch},
    {.name = "verb", .value = "GET|LIST", .type = kRegexpMatch},
    {.name = "resource", .value = "machine.*|pod.*|", .type = kRegexpMatch},
};

void LssQuery(benchmark::State& state, const LabelMatchers& matchers) {
  PROMPP_PROFILE(function);
  const auto& lss = get_lss();
  for ([[maybe_unused]] auto _ : state) {
    auto result = Querier::query(lss, matchers);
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
BENCHMARK_CAPTURE(LssQuery, EmptyIntersection, kEmptyIntersection)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, ReadSelectedResources, kReadSelectedResources)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, ReadOtherResources, kReadOtherResources)->ComputeStatistics("min", benchmark::min_time);
BENCHMARK_CAPTURE(LssQuery, ReadMissingOrPrefixedResource, kReadMissingOrPrefixedResource)->ComputeStatistics("min", benchmark::min_time);

}  // namespace
