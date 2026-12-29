#include <initializer_list>
#include <string_view>
#include <vector>

#include <gtest/gtest.h>

#include "primitives/label_set.h"
#include "primitives/snug_composites.h"
#include "prometheus/relabeler.h"
#include "series_index/queryable_encoding_bimap.h"

namespace {

using PromPP::Primitives::Label;
using PromPP::Primitives::LabelsBuilder;
using PromPP::Primitives::LabelSet;
using PromPP::Primitives::LabelView;
using PromPP::Primitives::LabelViewSet;
using PromPP::Primitives::Sample;
using PromPP::Primitives::TimeInterval;
using PromPP::Primitives::Timestamp;
using PromPP::Primitives::Go::SliceView;
using PromPP::Primitives::SnugComposites::LabelSet::EncodingBimap;
using PromPP::Prometheus::Relabel::hard_validate;
using PromPP::Prometheus::Relabel::InnerSerie;
using PromPP::Prometheus::Relabel::InnerSeries;
using PromPP::Prometheus::Relabel::MetricLimits;
using PromPP::Prometheus::Relabel::RelabeledSeries;
using PromPP::Prometheus::Relabel::RelabelerStateUpdate;
using PromPP::Prometheus::Relabel::relabelStatus;
using PromPP::Prometheus::Relabel::StaleNaNsState;
using PromPP::Prometheus::Relabel::StatelessRelabeler;
using series_index::QueryableEncodingBimap;
using enum PromPP::Prometheus::Relabel::rAction;
using enum relabelStatus;

using GoString = PromPP::Primitives::Go::String;
using PromPP::Primitives::kNullTimestamp;
using PromPP::Prometheus::kStaleNan;

using GoLabel = std::pair<GoString, GoString>;

struct RelabelConfig {
  std::vector<std::string_view> source_labels{};
  std::string_view separator{};
  std::string_view regex{};
  uint64_t modulus{0};
  std::string_view target_label{};
  std::string_view replacement{};
  uint8_t action{0};
};

class ItemTest {
 public:
  ItemTest(LabelViewSet&& label_set, std::vector<Sample>&& samples)
      : label_set_(std::move(label_set)), samples_(std::move(samples)), hash_(hash_value(label_set_)) {}

  [[nodiscard]] PROMPP(inline) size_t hash() const { return hash_; }

  template <class Timeseries>
  PROMPP(inline) void read(Timeseries& timeseries) const {
    timeseries.label_set().add(label_set_);
    for (const auto& sample : samples_) {
      timeseries.samples().emplace_back(sample.timestamp(), sample.value());
    }
  }

 private:
  LabelViewSet label_set_;
  std::vector<Sample> samples_;
  size_t hash_;
};

class HashdexTest : public std::vector<ItemTest> {
  using Base = std::vector<ItemTest>;

 public:
  using Base::Base;

  void emplace_back(LabelViewSet&& label_set, std::vector<Sample>&& samples) { Base::emplace_back(std::move(label_set), std::move(samples)); }

  [[nodiscard]] PROMPP(inline) const auto& floats() const noexcept { return *this; }
  [[nodiscard]] static PROMPP(inline) auto metadata() noexcept {
    struct Stub {};
    return Stub{};
  }
};

static_assert(PromPP::Prometheus::hashdex::HashdexInterface<HashdexTest>);

struct HardValidateCase {
  LabelViewSet labels;
  std::optional<MetricLimits> limits{std::nullopt};
  relabelStatus expected;
};

class HardValidateFixture : public testing::TestWithParam<HardValidateCase> {
 protected:
  LabelsBuilder builder_;
  relabelStatus rstatus_{rsKeep};
};

TEST_P(HardValidateFixture, Test) {
  // Arrange
  builder_.reset(GetParam().labels);

  // Act
  hard_validate(rstatus_, builder_, GetParam().limits ? &GetParam().limits.value() : nullptr);

  // Assert
  EXPECT_EQ(GetParam().expected, rstatus_);
}

INSTANTIATE_TEST_SUITE_P(Valid, HardValidateFixture, testing::Values(HardValidateCase{.labels = {{"__name__", "value"}, {"job", "abc"}}, .expected = rsKeep}));
INSTANTIATE_TEST_SUITE_P(Invalid,
                         HardValidateFixture,
                         testing::Values(HardValidateCase{.labels = {{"__value__", "value"}, {"job", "abc"}}, .expected = rsInvalid}));
INSTANTIATE_TEST_SUITE_P(
    NoLimit,
    HardValidateFixture,
    testing::Values(HardValidateCase{.labels = {{"__name__", "value"}, {"job", "abc"}, {"jub", "buj"}}, .limits = MetricLimits{}, .expected = rsKeep}));
INSTANTIATE_TEST_SUITE_P(LabelCountLimitExceeded,
                         HardValidateFixture,
                         testing::Values(HardValidateCase{.labels = {{"__name__", "value"}, {"job", "abc"}, {"jub", "buj"}},
                                                          .limits = MetricLimits{.label_limit = 2},
                                                          .expected = rsInvalid}));
INSTANTIATE_TEST_SUITE_P(LabelNameLengthLimitExceeded,
                         HardValidateFixture,
                         testing::Values(HardValidateCase{.labels = {{"__name__", "value"}, {"job", "abc"}, {"jub", "buj"}},
                                                          .limits = MetricLimits{.label_name_length_limit = 3},
                                                          .expected = rsInvalid}));
INSTANTIATE_TEST_SUITE_P(LabelValueLengthLimitExceeded,
                         HardValidateFixture,
                         testing::Values(HardValidateCase{.labels = {{"__name__", "value"}, {"job", "abc"}, {"jub", "buj"}},
                                                          .limits = MetricLimits{.label_value_length_limit = 3},
                                                          .expected = rsInvalid}));

class InnerSeriesTimeIntervalFixture : public testing::Test {
 protected:
  static constexpr uint32_t kLsId = 0;

  InnerSeries inner_series_;
};

TEST_F(InnerSeriesTimeIntervalFixture, EmptySeriesHasInvalidTimeInterval) {
  // Act
  const auto interval = inner_series_.time_interval();

  // Assert
  EXPECT_EQ(TimeInterval{}, interval);
}

TEST_F(InnerSeriesTimeIntervalFixture, SampleExtendsTimeInterval) {
  // Act
  inner_series_.emplace_back(Sample(1000, 0.1), kLsId, false);

  // Assert
  EXPECT_EQ((TimeInterval{.min = 1000, .max = 1000}), inner_series_.time_interval());
}

TEST_F(InnerSeriesTimeIntervalFixture, SamplesBatchExtendsTimeIntervalToItsBounds) {
  // Arrange
  const std::vector<Sample> samples{Sample(3000, 0.3), Sample(1000, 0.1), Sample(2000, 0.2)};

  // Act
  inner_series_.emplace_back(samples, kLsId, false);

  // Assert
  EXPECT_EQ((TimeInterval{.min = 1000, .max = 3000}), inner_series_.time_interval());
}

TEST_F(InnerSeriesTimeIntervalFixture, TimeIntervalSpansSamplesAddedByBothOverloads) {
  // Arrange
  const std::vector<Sample> samples{Sample(2000, 0.2), Sample(3000, 0.3)};
  inner_series_.emplace_back(samples, kLsId, false);

  // Act
  inner_series_.emplace_back(Sample(1000, 0.1), kLsId, false);

  // Assert
  EXPECT_EQ((TimeInterval{.min = 1000, .max = 3000}), inner_series_.time_interval());
}

TEST_F(InnerSeriesTimeIntervalFixture, ResetInvalidatesTimeInterval) {
  // Arrange
  inner_series_.emplace_back(Sample(1000, 0.1), kLsId, false);

  // Act
  inner_series_.reset();

  // Assert
  EXPECT_EQ(TimeInterval{}, inner_series_.time_interval());
}

struct Stats {
  uint32_t samples_added{0};
  uint32_t series_added{0};
  uint32_t series_drop{0};
  uint32_t series_accepted{0};

  bool operator==(const Stats& other) const noexcept = default;
};

class PerGoroutineRelabelerFixture : public testing::Test {
 protected:
  using PerGoroutineRelabeler = PromPP::Prometheus::Relabel::PerGoroutineRelabeler<std::vector>;

  static constexpr uint16_t kNumberOfShards = 2;

  std::vector<InnerSeries> shards_inner_series_;
  std::vector<RelabeledSeries> relabeled_results_;

  std::vector<GoLabel> vector_target_labels_{};
  PromPP::Prometheus::Relabel::RelabelerOptions o_;
  Stats stats_;
  HashdexTest hx_;
  EncodingBimap<BareBones::Vector> lss_;
  PromPP::Prometheus::Relabel::Cache cache_{};

  void reset() {
    TearDown();
    SetUp();
  }

  void add_target_labels(const LabelViewSet& target_labels) {
    vector_target_labels_.resize(target_labels.size());
    for (size_t i = 0; i < vector_target_labels_.size(); i++) {
      vector_target_labels_[i].first.reset_to(target_labels[i].first.data(), target_labels[i].first.size());
      vector_target_labels_[i].second.reset_to(target_labels[i].second.data(), target_labels[i].second.size());
    }
    o_.target_labels.reset_to(vector_target_labels_.data(), vector_target_labels_.size(), vector_target_labels_.size());
  }

  void SetUp() final {
    shards_inner_series_.resize(kNumberOfShards);
    relabeled_results_.resize(kNumberOfShards);
    o_.target_labels.reset_to(vector_target_labels_.data(), vector_target_labels_.size(), vector_target_labels_.size());
  }

  void TearDown() final {
    shards_inner_series_.clear();
    relabeled_results_.clear();
  }
};

TEST_F(PerGoroutineRelabelerFixture, KeepOnNotFoundInCache) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "value"}, {"job", "abc"}}, {{1000, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 0);
  EXPECT_EQ(relabeled_results_[1].size(), 0);
  EXPECT_EQ(shards_inner_series_[0].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(1000, 0.1), .ls_id = 0}}, shards_inner_series_[1].data()));
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
}

TEST_F(PerGoroutineRelabelerFixture, KeepOnFoundInCache) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "value"}, {"job", "abc"}}, {{1000, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);
  shards_inner_series_[1].reset();
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 0);
  EXPECT_EQ(relabeled_results_[1].size(), 0);
  EXPECT_EQ(shards_inner_series_[0].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(1000, 0.1), .ls_id = 0}}, shards_inner_series_[1].data()));
  EXPECT_EQ((Stats{.samples_added = 2, .series_added = 1, .series_accepted = 2}), stats_);
}

TEST_F(PerGoroutineRelabelerFixture, KeepNotEqual) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "no-match", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "value"}, {"job", "abc"}}, {{1000, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 0);
  EXPECT_EQ(relabeled_results_[1].size(), 0);
  EXPECT_EQ(shards_inner_series_[0].size(), 0);
  EXPECT_EQ(shards_inner_series_[1].size(), 0);
  EXPECT_EQ(Stats{.series_drop = 1}, stats_);
}

TEST_F(PerGoroutineRelabelerFixture, KeepEqualThenNotEqual) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "value"}, {"job", "abc"}}, {{1000, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);
  reset();
  hx_ = HashdexTest{{{{"__name__", "value"}, {"job", "abcd"}}, {{1000, 0.1}}}};
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 0);
  EXPECT_EQ(relabeled_results_[1].size(), 0);
  EXPECT_EQ(shards_inner_series_[0].size(), 0);
  EXPECT_EQ(shards_inner_series_[1].size(), 0);
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_drop = 1, .series_accepted = 1}), stats_);
}

TEST_F(PerGoroutineRelabelerFixture, ReplaceToNewLS2) {
  // Arrange
  const RelabelConfig config{
      .source_labels = {{"__name__"}}, .separator = ";", .regex = ".*(o).*", .target_label = "replaced", .replacement = "$1", .action = rReplace};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "booom"}, {"jab", "baj"}, {"job", "baj"}}, {{1000, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};
  RelabelerStateUpdate update_data;

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[1], relabeled_results_[1], update_data);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 0);
  EXPECT_EQ(relabeled_results_[1].size(), 1);
  EXPECT_EQ(shards_inner_series_[0].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(1000, 0.1), .ls_id = 1}}, shards_inner_series_[1].data()));
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
  ASSERT_EQ(1U, update_data.size());
  EXPECT_EQ((LabelViewSet{{"__name__", "booom"}, {"jab", "baj"}, {"job", "baj"}, {"replaced", "o"}}), lss_[update_data[0].relabeled_ls_id]);
}

TEST_F(PerGoroutineRelabelerFixture, ReplaceToNewLS3) {
  // Arrange
  const RelabelConfig config{.separator = ";", .regex = ".*", .target_label = "replaced", .replacement = "blabla", .action = rReplace};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "booom"}, {"jab", "baj"}, {"job", "baj"}}, {{1000, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};
  RelabelerStateUpdate update_data;

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[0], relabeled_results_[0], update_data);
  cache_.update(update_data, 1);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 1);
  EXPECT_EQ(relabeled_results_[1].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(1000, 0.1), .ls_id = 1}}, shards_inner_series_[0].data()));
  EXPECT_EQ(shards_inner_series_[1].size(), 0);
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
  EXPECT_EQ(update_data.size(), 1);
  EXPECT_EQ((LabelViewSet{{"__name__", "booom"}, {"jab", "baj"}, {"job", "baj"}, {"replaced", "blabla"}}), lss_[update_data[0].relabeled_ls_id]);
}

TEST_F(PerGoroutineRelabelerFixture, InputRelabelingWithStalenans_Default) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "value"}, {"job", "abc"}}, {{kNullTimestamp, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};
  StaleNaNsState state;
  RelabelerStateUpdate update_data;

  // Act
  relabeler.input_relabeling_with_stalenans(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_, 1000);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[1], relabeled_results_[1], update_data);
  PerGoroutineRelabeler::track_stale_nans(shards_inner_series_, state, 1000);
  reset();
  relabeler.input_relabeling_with_stalenans(lss_, lss_, cache_, HashdexTest{}, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_, 2000);
  PerGoroutineRelabeler::track_stale_nans(shards_inner_series_, state, 2000);

  // Assert
  EXPECT_EQ(shards_inner_series_[0].size(), 1);
  EXPECT_EQ(shards_inner_series_[1].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(2000, kStaleNan), .ls_id = 0}}, shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
  EXPECT_EQ(update_data.size(), 0);
}

TEST_F(PerGoroutineRelabelerFixture, InputRelabelingWithStalenans_DefaultHonorTimestamps) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "value"}, {"job", "abc"}}, {{kNullTimestamp, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};
  StaleNaNsState state;
  RelabelerStateUpdate update_data;
  o_.honor_timestamps = true;

  // Act
  relabeler.input_relabeling_with_stalenans(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_, 1000);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[1], relabeled_results_[1], update_data);
  PerGoroutineRelabeler::track_stale_nans(shards_inner_series_, state, 1000);

  reset();
  relabeler.input_relabeling_with_stalenans(lss_, lss_, cache_, HashdexTest{}, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_, 2000);
  PerGoroutineRelabeler::track_stale_nans(shards_inner_series_, state, 2000);

  // Assert
  EXPECT_EQ(shards_inner_series_[0].size(), 1);
  EXPECT_EQ(shards_inner_series_[1].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(2000, kStaleNan), .ls_id = 0}}, shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
  EXPECT_EQ(update_data.size(), 0);
}

TEST_F(PerGoroutineRelabelerFixture, InputRelabelingWithStalenans_WithMetricTimestamp) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "value"}, {"job", "abc"}}, {{1712567046855, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};
  StaleNaNsState state;
  RelabelerStateUpdate update_data;

  // Act
  relabeler.input_relabeling_with_stalenans(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_, 1000);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[1], relabeled_results_[1], update_data);
  PerGoroutineRelabeler::track_stale_nans(shards_inner_series_, state, 1000);

  reset();
  relabeler.input_relabeling_with_stalenans(lss_, lss_, cache_, HashdexTest{}, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_, 2000);
  PerGoroutineRelabeler::track_stale_nans(shards_inner_series_, state, 2000);

  // Assert
  EXPECT_EQ(shards_inner_series_[0].size(), 1);
  EXPECT_EQ(shards_inner_series_[1].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(2000, kStaleNan), .ls_id = 0}}, shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
  EXPECT_EQ(update_data.size(), 0);
}

TEST_F(PerGoroutineRelabelerFixture, InputRelabelingWithStalenans_HonorTimestamps) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "value"}, {"job", "abc"}}, {{1500, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};
  o_.honor_timestamps = true;
  StaleNaNsState state;
  RelabelerStateUpdate update_data;

  // Act
  relabeler.input_relabeling_with_stalenans(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_, 1000);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[1], relabeled_results_[1], update_data);
  PerGoroutineRelabeler::track_stale_nans(shards_inner_series_, state, 1000);

  relabeler.input_relabeling_with_stalenans(lss_, lss_, cache_, HashdexTest{}, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_, 2000);
  PerGoroutineRelabeler::track_stale_nans(shards_inner_series_, state, 2000);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 0);
  EXPECT_EQ(relabeled_results_[1].size(), 0);
  EXPECT_EQ(shards_inner_series_[0].size(), 0);
  EXPECT_EQ(shards_inner_series_[1].size(), 1);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(1500, 0.1), .ls_id = 0}}, shards_inner_series_[1].data()));
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
  EXPECT_EQ(update_data.size(), 0);
}

TEST_F(PerGoroutineRelabelerFixture, InputRelabelingWithStalenans_HonorTimestampsAndTrackStaleness) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "value"}, {"job", "abc"}}, {{1500, 0.1}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};
  o_.honor_timestamps = true;
  o_.track_timestamps_staleness = true;
  StaleNaNsState state;
  RelabelerStateUpdate update_data;

  // Act
  relabeler.input_relabeling_with_stalenans(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_, 1000);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[1], relabeled_results_[1], update_data);
  PerGoroutineRelabeler::track_stale_nans(shards_inner_series_, state, 1000);

  reset();
  relabeler.input_relabeling_with_stalenans(lss_, lss_, cache_, HashdexTest{}, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_, 2000);
  PerGoroutineRelabeler::track_stale_nans(shards_inner_series_, state, 2000);

  // Assert
  EXPECT_EQ(shards_inner_series_[0].size(), 1);
  EXPECT_EQ(shards_inner_series_[1].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(2000, kStaleNan), .ls_id = 0}}, shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
  EXPECT_EQ(update_data.size(), 0);
}

TEST_F(PerGoroutineRelabelerFixture, TargetLabels_HappyPath) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "booom"}, {"jab", "baj"}, {"job", "abc"}}, {{1000, 0.1}});
  add_target_labels(LabelViewSet{{"a_name", "target_a_value"}, {"z_name", "target_z_value"}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 0};
  RelabelerStateUpdate update_data;

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[1], relabeled_results_[1], update_data);
  cache_.update(update_data, 1);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 0);
  EXPECT_EQ(relabeled_results_[1].size(), 1);
  EXPECT_EQ(shards_inner_series_[0].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(1000, 0.1), .ls_id = 1}}, shards_inner_series_[1].data()));
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
  EXPECT_EQ(update_data.size(), 1);
  EXPECT_EQ((LabelViewSet{{"__name__", "booom"}, {"a_name", "target_a_value"}, {"jab", "baj"}, {"job", "abc"}, {"z_name", "target_z_value"}}),
            lss_[update_data[0].relabeled_ls_id]);
}

TEST_F(PerGoroutineRelabelerFixture, TargetLabels_ExportedLabel) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rsKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "booom"}, {"jab", "baj"}, {"job", "abc"}}, {{1000, 0.1}});
  add_target_labels(LabelViewSet{{"jab", "target_a_value"}, {"z_name", "target_z_value"}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 0};
  RelabelerStateUpdate update_data;

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[0], relabeled_results_[0], update_data);
  cache_.update(update_data, 1);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 1);
  EXPECT_EQ(relabeled_results_[1].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(1000, 0.1), .ls_id = 1}}, shards_inner_series_[0].data()));
  EXPECT_EQ(shards_inner_series_[1].size(), 0);
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
  EXPECT_EQ(update_data.size(), 1);
  EXPECT_EQ((LabelViewSet{{"__name__", "booom"}, {"exported_jab", "baj"}, {"jab", "target_a_value"}, {"job", "abc"}, {"z_name", "target_z_value"}}),
            lss_[update_data[0].relabeled_ls_id]);
}

TEST_F(PerGoroutineRelabelerFixture, TargetLabels_ExportedLabel_Honor) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rsKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_.emplace_back({{"__name__", "booom"}, {"jab", "baj"}, {"job", "abc"}}, {{1000, 0.1}});
  add_target_labels(LabelViewSet{{"jab", "target_a_value"}, {"z_name", "target_z_value"}});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 0};
  o_.honor_labels = true;
  RelabelerStateUpdate update_data;

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[0], relabeled_results_[0], update_data);
  cache_.update(update_data, 1);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 1);
  EXPECT_EQ(relabeled_results_[1].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(1000, 0.1), .ls_id = 1}}, shards_inner_series_[0].data()));
  EXPECT_EQ(shards_inner_series_[1].size(), 0);
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_accepted = 1}), stats_);
  EXPECT_EQ(update_data.size(), 1);
  EXPECT_EQ((LabelViewSet{{"__name__", "booom"}, {"jab", "baj"}, {"job", "abc"}, {"z_name", "target_z_value"}}), lss_[update_data[0].relabeled_ls_id]);
}

TEST_F(PerGoroutineRelabelerFixture, SampleLimitExceeded) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_ = HashdexTest{
      {{{"__name__", "value"}, {"job", "abc"}}, {{1000, kStaleNan}}},
      {{{"__name__", "value"}, {"job", "abc"}}, {{2000, 0.1}}},
      {{{"__name__", "value"}, {"job", "abc"}}, {{3000, 0.1}}},
  };
  MetricLimits limits{.sample_limit = 1};
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};
  o_.metric_limits = &limits;

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);

  // Assert
  EXPECT_EQ(relabeled_results_[0].size(), 0);
  EXPECT_EQ(relabeled_results_[1].size(), 0);
  EXPECT_EQ(shards_inner_series_[0].size(), 0);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(1000, kStaleNan), .ls_id = 0}, {.sample = Sample(2000, 0.1), .ls_id = 0}},
                                 shards_inner_series_[1].data()));
  EXPECT_EQ((Stats{.samples_added = 2, .series_added = 1, .series_accepted = 2}), stats_);
}

TEST_F(PerGoroutineRelabelerFixture, AcceptedEntriesIncludeDuplicatesAndEmptyEntries) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_ = HashdexTest{
      {{{"__name__", "value"}, {"job", "abc"}}, {{1000, 0.1}, {2000, 0.2}}},
      {{{"__name__", "value"}, {"job", "abc"}}, {}},
      {{{"__name__", "value"}, {"job", "abc"}}, {{3000, 0.3}}},
  };
  PerGoroutineRelabeler relabeler{1, 0};

  // Act
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);

  // Assert
  EXPECT_EQ((Stats{.samples_added = 3, .series_added = 1, .series_accepted = 3}), stats_);
}

TEST_F(PerGoroutineRelabelerFixture, AcceptedCacheHitsIncludeEmptyEntries) {
  // Arrange
  const LabelViewSet labels{{"__name__", "value"}, {"job", "abc"}};
  cache_.add_keep(lss_.find_or_emplace(labels));
  hx_ = HashdexTest{
      {LabelViewSet(labels), {{1000, 0.1}, {2000, 0.2}}},
      {LabelViewSet(labels), {}},
  };
  PerGoroutineRelabeler relabeler{1, 0};

  // Act
  const auto result = relabeler.input_relabeling_from_cache(lss_, lss_, cache_, hx_, o_, stats_, shards_inner_series_);

  // Assert
  EXPECT_TRUE(result);
  EXPECT_EQ((Stats{.samples_added = 2, .series_accepted = 2}), stats_);
}

TEST_F(PerGoroutineRelabelerFixture, AcceptedRelabelCacheHitsCountEntriesNotSamples) {
  // Arrange
  const LabelViewSet labels{{"__name__", "value"}, {"job", "abc"}};
  const auto input_id = lss_.find_or_emplace(labels);
  const auto target_id = lss_.find_or_emplace(LabelViewSet{{"__name__", "value"}, {"job", "relabeled"}});
  cache_.add_relabel(input_id, target_id, 0);
  hx_ = HashdexTest{{LabelViewSet(labels), {{1000, 0.1}, {2000, 0.2}}}};
  PerGoroutineRelabeler relabeler{1, 0};

  // Act
  const auto result = relabeler.input_relabeling_with_stalenans_from_cache(lss_, lss_, cache_, hx_, o_, stats_, shards_inner_series_, 3000);

  // Assert
  EXPECT_TRUE(result);
  EXPECT_EQ((Stats{.samples_added = 2, .series_accepted = 1}), stats_);
}

TEST_F(PerGoroutineRelabelerFixture, CachedDropsAreNotAcceptedOnEitherPath) {
  // Arrange
  const RelabelConfig config{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  hx_ = HashdexTest{
      {{{"__name__", "value"}, {"job", "abcd"}}, {{1000, 0.1}, {2000, 0.2}}},
      {{{"__name__", "value"}, {"job", "abc"}}, {{3000, 0.3}}},
  };
  PerGoroutineRelabeler relabeler{1, 0};
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);
  const auto initial_stats = stats_;
  shards_inner_series_[0].reset();
  Stats cached_stats;
  Stats fallback_stats;

  // Act
  const auto result = relabeler.input_relabeling_from_cache(lss_, lss_, cache_, hx_, o_, cached_stats, shards_inner_series_);
  shards_inner_series_[0].reset();
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, fallback_stats, shards_inner_series_, relabeled_results_);

  // Assert
  EXPECT_EQ((Stats{.samples_added = 1, .series_added = 1, .series_drop = 1, .series_accepted = 1}), initial_stats);
  EXPECT_TRUE(result);
  EXPECT_EQ(1U, cached_stats.series_accepted);
  EXPECT_EQ(1U, fallback_stats.series_accepted);
}

TEST_F(PerGoroutineRelabelerFixture, TransitionAcceptedEntriesIncludeExistingAndEmptyEntries) {
  // Arrange
  const LabelViewSet labels{{"__name__", "value"}, {"job", "abc"}};
  lss_.find_or_emplace(labels);
  hx_ = HashdexTest{
      {LabelViewSet(labels), {{1000, 0.1}, {2000, 0.2}}},
      {LabelViewSet(labels), {}},
  };
  PerGoroutineRelabeler relabeler{1, 0};

  // Act
  relabeler.input_transition_relabeling(lss_, hx_, stats_, shards_inner_series_);

  // Assert
  EXPECT_EQ((Stats{.samples_added = 2, .series_accepted = 2}), stats_);
}

TEST_F(PerGoroutineRelabelerFixture, TransitionAcceptedEntriesContinueAfterReadMiss) {
  // Arrange
  const LabelViewSet labels{{"__name__", "value"}, {"job", "abc"}};
  lss_.find_or_emplace(labels);
  hx_ = HashdexTest{
      {LabelViewSet(labels), {{1000, 0.1}}},
      {{{"__name__", "other"}, {"job", "abc"}}, {{2000, 0.2}, {3000, 0.3}}},
  };
  PerGoroutineRelabeler relabeler{1, 0};
  Stats fallback_stats;

  // Act
  const auto result = relabeler.input_transition_relabeling_only_read(lss_, hx_, stats_, shards_inner_series_);
  relabeler.input_transition_relabeling(lss_, hx_, fallback_stats, shards_inner_series_);

  // Assert
  EXPECT_FALSE(result);
  EXPECT_EQ((Stats{.samples_added = 1, .series_accepted = 1}), stats_);
  EXPECT_EQ((Stats{.samples_added = 2, .series_added = 1, .series_accepted = 1}), fallback_stats);
}

TEST_F(PerGoroutineRelabelerFixture, SeriesRelabeledToAnotherShardBeforeNewSeries) {
  // Arrange
  const RelabelConfig config{.separator = ";", .regex = ".*", .target_label = "replaced", .replacement = "blabla", .action = rReplace};
  const StatelessRelabeler stateless_relabeler(std::initializer_list{&config});
  PerGoroutineRelabeler relabeler{kNumberOfShards, 1};
  RelabelerStateUpdate update_data;
  hx_.emplace_back({{"__name__", "booom"}, {"jab", "baj"}, {"job", "baj"}}, {{1000, 0.1}});
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);
  PerGoroutineRelabeler::append_relabeler_series(lss_, shards_inner_series_[0], relabeled_results_[0], update_data);
  cache_.update(update_data, 0);
  reset();
  stats_ = Stats{};
  hx_.emplace_back({{"__name__", "value"}, {"job", "abc"}}, {{2000, 0.2}});

  // Act
  const auto resolved_from_cache = relabeler.input_relabeling_from_cache(lss_, lss_, cache_, hx_, o_, stats_, shards_inner_series_);
  relabeler.input_relabeling(lss_, lss_, cache_, hx_, o_, stateless_relabeler, stats_, shards_inner_series_, relabeled_results_);

  // Assert
  EXPECT_FALSE(resolved_from_cache);
  EXPECT_TRUE(std::ranges::equal(std::vector<InnerSerie>{{.sample = Sample(1000, 0.1), .ls_id = 1}}, shards_inner_series_[0].data()));
  EXPECT_EQ(shards_inner_series_[1].size(), 0);
  EXPECT_EQ(relabeled_results_[0].size() + relabeled_results_[1].size(), 1);
  EXPECT_EQ((Stats{.samples_added = 2, .series_added = 1, .series_accepted = 2}), stats_);
}

// The pass that reads the cache stops at the first series that is not in the cache, the relabeling pass must continue
// from that series.
class RelabelingPartialMissFixture : public testing::Test {
 protected:
  using PerGoroutineRelabeler = PromPP::Prometheus::Relabel::PerGoroutineRelabeler<std::vector>;

  static constexpr uint16_t kNumberOfShards = 1;
  static constexpr uint32_t kDroppedLsId = 0;
  static constexpr uint32_t kKeptLsId = 1;
  static constexpr uint32_t kNewLsId = 2;

  const RelabelConfig config_{.source_labels = {{"job"}}, .regex = "abc", .action = rKeep};
  const StatelessRelabeler stateless_relabeler_{std::initializer_list{&config_}};
  PromPP::Prometheus::Relabel::RelabelerOptions options_;
  PromPP::Prometheus::Relabel::Cache cache_;
  EncodingBimap<BareBones::Vector> lss_;
  Stats stats_;
  PerGoroutineRelabeler relabeler_{kNumberOfShards, 0};
  std::vector<InnerSeries> shards_inner_series_{kNumberOfShards};
  std::vector<RelabeledSeries> shards_relabeled_series_{kNumberOfShards};

  void SetUp() final {
    const HashdexTest cached_series{
        {{{"__name__", "dropped"}, {"job", "other"}}, {{1000, 0.1}}},
        {{{"__name__", "kept"}, {"job", "abc"}}, {{1000, 0.2}}},
    };
    relabel(cached_series);
    shards_inner_series_[0].reset();
    stats_ = Stats{};
  }

  bool relabel(const HashdexTest& hashdex) {
    if (relabeler_.input_relabeling_from_cache(lss_, lss_, cache_, hashdex, options_, stats_, shards_inner_series_)) {
      return true;
    }

    relabeler_.input_relabeling(lss_, lss_, cache_, hashdex, options_, stateless_relabeler_, stats_, shards_inner_series_, shards_relabeled_series_);
    return false;
  }
};

TEST_F(RelabelingPartialMissFixture, CachedDropBeforeNewSeries) {
  // Arrange
  const HashdexTest hashdex{
      {{{"__name__", "dropped"}, {"job", "other"}}, {{2000, 0.1}}},
      {{{"__name__", "kept"}, {"job", "abc"}}, {{2000, 0.2}}},
      {{{"__name__", "new"}, {"job", "abc"}}, {{2000, 0.3}}},
  };

  // Act
  const auto resolved_from_cache = relabel(hashdex);

  // Assert
  EXPECT_FALSE(resolved_from_cache);
  EXPECT_TRUE(std::ranges::equal(
      std::vector<InnerSerie>{
          {.sample = Sample(2000, 0.2), .ls_id = kKeptLsId},
          {.sample = Sample(2000, 0.3), .ls_id = kNewLsId},
      },
      shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 2, .series_added = 1, .series_accepted = 2}), stats_);
}

TEST_F(RelabelingPartialMissFixture, CachedSeriesWithSeveralSamplesBeforeNewSeries) {
  // Arrange
  const HashdexTest hashdex{
      {{{"__name__", "kept"}, {"job", "abc"}}, {{2000, 0.2}, {3000, 0.3}}},
      {{{"__name__", "new"}, {"job", "abc"}}, {{2000, 0.4}}},
  };

  // Act
  const auto resolved_from_cache = relabel(hashdex);

  // Assert
  EXPECT_FALSE(resolved_from_cache);
  EXPECT_TRUE(std::ranges::equal(
      std::vector<InnerSerie>{
          {.sample = Sample(2000, 0.2), .ls_id = kKeptLsId},
          {.sample = Sample(3000, 0.3), .ls_id = kKeptLsId},
          {.sample = Sample(2000, 0.4), .ls_id = kNewLsId},
      },
      shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 3, .series_added = 1, .series_accepted = 2}), stats_);
}

TEST_F(RelabelingPartialMissFixture, RelabelingWithoutCachePassStartsFromFirstSeries) {
  // Arrange
  const HashdexTest partially_cached{
      {{{"__name__", "kept"}, {"job", "abc"}}, {{2000, 0.2}}},
      {{{"__name__", "new"}, {"job", "abc"}}, {{2000, 0.3}}},
  };
  relabel(partially_cached);
  shards_inner_series_[0].reset();
  const HashdexTest hashdex{
      {{{"__name__", "kept"}, {"job", "abc"}}, {{3000, 0.4}}},
      {{{"__name__", "new"}, {"job", "abc"}}, {{3000, 0.5}}},
  };

  // Act
  relabeler_.input_relabeling(lss_, lss_, cache_, hashdex, options_, stateless_relabeler_, stats_, shards_inner_series_, shards_relabeled_series_);

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      std::vector<InnerSerie>{
          {.sample = Sample(3000, 0.4), .ls_id = kKeptLsId},
          {.sample = Sample(3000, 0.5), .ls_id = kNewLsId},
      },
      shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 4, .series_added = 1, .series_accepted = 4}), stats_);
}

TEST_F(RelabelingPartialMissFixture, CachePassWithoutRelabelingPassDoesNotAffectNextRequest) {
  // Arrange
  const HashdexTest abandoned{
      {{{"__name__", "kept"}, {"job", "abc"}}, {{2000, 0.2}}},
      {{{"__name__", "abandoned"}, {"job", "abc"}}, {{2000, 0.3}}},
  };
  relabeler_.input_relabeling_from_cache(lss_, lss_, cache_, abandoned, options_, stats_, shards_inner_series_);
  shards_inner_series_[0].reset();
  stats_ = Stats{};
  const HashdexTest hashdex{
      {{{"__name__", "new"}, {"job", "abc"}}, {{3000, 0.4}}},
      {{{"__name__", "kept"}, {"job", "abc"}}, {{3000, 0.5}}},
  };

  // Act
  const auto resolved_from_cache = relabel(hashdex);

  // Assert
  EXPECT_FALSE(resolved_from_cache);
  EXPECT_TRUE(std::ranges::equal(
      std::vector<InnerSerie>{
          {.sample = Sample(3000, 0.4), .ls_id = kNewLsId},
          {.sample = Sample(3000, 0.5), .ls_id = kKeptLsId},
      },
      shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 2, .series_added = 1, .series_accepted = 2}), stats_);
}

class InputTransitionRelabelingOnlyReadFixture : public testing::Test {};

TEST_F(InputTransitionRelabelingOnlyReadFixture, ShouldMarkSeriesAsActive) {
  // Arrange
  QueryableEncodingBimap<BareBones::Vector> lss;
  lss.find_or_emplace(LabelViewSet{{"name", "value"}});

  QueryableEncodingBimap<BareBones::Vector> lss_copy;

  BareBones::Vector<uint32_t> dst_src_ids_mapping;
  series_index::QueryableEncodingBimapCopier copier(lss, lss.sorting_index(), lss.added_series(), lss_copy, dst_src_ids_mapping);
  copier.copy_added_series_and_build_indexes();

  const HashdexTest hashdex{
      {{{"name", "value"}}, {{3000, 0.1}}},
  };

  Stats stats;
  PromPP::Prometheus::Relabel::PerGoroutineRelabeler<std::vector> relabeler{1, 0};
  std::vector<InnerSeries> shards_inner_series(1);

  // Act
  const auto result = relabeler.input_transition_relabeling_only_read(lss_copy, hashdex, stats, shards_inner_series);

  // Assert
  EXPECT_TRUE(result);
  EXPECT_EQ((Stats{.samples_added = 1, .series_accepted = 1}), stats);
  EXPECT_TRUE(lss_copy.added_series().is_set(0U));
}

// The read-only pass stops at the first unknown series, the write pass must continue from that series.
class TransitionRelabelingPartialMissFixture : public testing::Test {
 protected:
  using PerGoroutineRelabeler = PromPP::Prometheus::Relabel::PerGoroutineRelabeler<std::vector>;

  static constexpr uint16_t kNumberOfShards = 1;
  static constexpr uint32_t kKnownLsId = 0;
  static constexpr uint32_t kSecondKnownLsId = 1;

  QueryableEncodingBimap<BareBones::Vector> lss_;
  Stats stats_;
  PerGoroutineRelabeler relabeler_{kNumberOfShards, 0};
  std::vector<InnerSeries> shards_inner_series_{kNumberOfShards};

  void SetUp() final {
    lss_.find_or_emplace(LabelViewSet{{"__name__", "known"}});
    lss_.find_or_emplace(LabelViewSet{{"__name__", "second_known"}});
  }

  bool relabel(const HashdexTest& hashdex) {
    if (relabeler_.input_transition_relabeling_only_read(lss_, hashdex, stats_, shards_inner_series_)) {
      return true;
    }

    relabeler_.input_transition_relabeling(lss_, hashdex, stats_, shards_inner_series_);
    return false;
  }
};

TEST_F(TransitionRelabelingPartialMissFixture, KnownSeriesWithSeveralSamplesBeforeNewSeries) {
  // Arrange
  const HashdexTest hashdex{
      {{{"__name__", "known"}}, {{1000, 0.1}, {2000, 0.2}, {3000, 0.3}}},
      {{{"__name__", "new_1"}}, {{1000, 1.0}}},
      {{{"__name__", "new_2"}}, {{1000, 2.0}}},
      {{{"__name__", "new_3"}}, {{1000, 3.0}}},
  };

  // Act
  const auto resolved_by_read_only_pass = relabel(hashdex);

  // Assert
  EXPECT_FALSE(resolved_by_read_only_pass);
  EXPECT_EQ(5U, lss_.items_count());
  EXPECT_TRUE(std::ranges::equal(
      std::vector<InnerSerie>{
          {.sample = Sample(1000, 0.1), .ls_id = kKnownLsId},
          {.sample = Sample(2000, 0.2), .ls_id = kKnownLsId},
          {.sample = Sample(3000, 0.3), .ls_id = kKnownLsId},
          {.sample = Sample(1000, 1.0), .ls_id = 2},
          {.sample = Sample(1000, 2.0), .ls_id = 3},
          {.sample = Sample(1000, 3.0), .ls_id = 4},
      },
      shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 6, .series_added = 3, .series_accepted = 4}), stats_);
}

TEST_F(TransitionRelabelingPartialMissFixture, KnownSeriesWithoutSamplesBeforeNewSeries) {
  // Arrange
  const HashdexTest hashdex{
      {{{"__name__", "known"}}, {}},
      {{{"__name__", "second_known"}}, {{1000, 0.1}}},
      {{{"__name__", "new_1"}}, {{1000, 1.0}}},
  };

  // Act
  const auto resolved_by_read_only_pass = relabel(hashdex);

  // Assert
  EXPECT_FALSE(resolved_by_read_only_pass);
  EXPECT_EQ(3U, lss_.items_count());
  EXPECT_TRUE(std::ranges::equal(
      std::vector<InnerSerie>{
          {.sample = Sample(1000, 0.1), .ls_id = kSecondKnownLsId},
          {.sample = Sample(1000, 1.0), .ls_id = 2},
      },
      shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 2, .series_added = 1, .series_accepted = 3}), stats_);
}

TEST_F(TransitionRelabelingPartialMissFixture, AllSeriesKnown) {
  // Arrange
  const HashdexTest hashdex{
      {{{"__name__", "known"}}, {{1000, 0.1}, {2000, 0.2}}},
      {{{"__name__", "second_known"}}, {{1000, 0.3}}},
  };

  // Act
  const auto resolved_by_read_only_pass = relabel(hashdex);

  // Assert
  EXPECT_TRUE(resolved_by_read_only_pass);
  EXPECT_TRUE(std::ranges::equal(
      std::vector<InnerSerie>{
          {.sample = Sample(1000, 0.1), .ls_id = kKnownLsId},
          {.sample = Sample(2000, 0.2), .ls_id = kKnownLsId},
          {.sample = Sample(1000, 0.3), .ls_id = kSecondKnownLsId},
      },
      shards_inner_series_[0].data()));
  EXPECT_EQ((Stats{.samples_added = 3, .series_accepted = 2}), stats_);
}

class OutputExternalLabelsFixture : public testing::Test {};

TEST_F(OutputExternalLabelsFixture, PreserveSeriesLabelsBeforeRelabeling) {
  // Arrange
  QueryableEncodingBimap<BareBones::Vector> lss;
  const auto ls_id = lss.find_or_emplace(LabelViewSet{{"__name__", "node_dmi_info"}, {"aaa", "1"}, {"job", "node"}, {"zzz", "9"}});
  std::vector<GoLabel> external_labels{{GoString("cluster"), GoString("production")}, {GoString("job"), GoString("external-job")}};
  SliceView<GoLabel> external_labels_view(external_labels.data(), external_labels.size(), external_labels.size());
  RelabelConfig keep_job{.source_labels = {"job"}, .regex = "node", .action = rKeep};
  RelabelConfig keep_cluster{.source_labels = {"cluster"}, .regex = "production", .action = rKeep};
  StatelessRelabeler stateless_relabeler(std::vector{&keep_job, &keep_cluster});
  PromPP::Prometheus::Relabel::PerShardRelabeler relabeler(external_labels_view, &stateless_relabeler, 1, 0);
  PromPP::Prometheus::Relabel::Cache cache;
  InnerSeries incoming;
  incoming.emplace_back(Sample(10, 1), ls_id, false);
  SliceView<InnerSeries> incoming_view(&incoming, 1, 1);
  InnerSeries encoded;
  SliceView<InnerSeries> encoded_view(&encoded, 1, 1);
  RelabeledSeries relabeled;

  // Act
  relabeler.output_relabeling(lss, cache, &relabeled, incoming_view, encoded_view);

  // Assert
  ASSERT_EQ(1U, relabeled.size());
  EXPECT_EQ((LabelViewSet{{"__name__", "node_dmi_info"}, {"aaa", "1"}, {"cluster", "production"}, {"job", "node"}, {"zzz", "9"}}), relabeled.data()[0].ls);
  EXPECT_EQ((BareBones::Vector{Sample(10, 1)}), relabeled.data()[0].samples);
}

class TargetLabelsFixture : public testing::Test {
 protected:
  static constexpr uint16_t kNumberOfShards = 2;

  std::vector<GoLabel> vector_target_labels_;

  PromPP::Prometheus::Relabel::RelabelerOptions o_;
  std::vector<GoLabel> vector_external_labels_;
  SliceView<GoLabel> external_labels_{};

  LabelsBuilder builder_;

  PromPP::Prometheus::Relabel::PerGoroutineRelabeler<std::vector> relabeler_{kNumberOfShards, 1};

  void SetUp() final {
    o_.target_labels.reset_to(vector_target_labels_.data(), vector_target_labels_.size(), vector_target_labels_.size());
    external_labels_.reset_to(vector_external_labels_.data(), vector_external_labels_.size(), vector_external_labels_.size());
  }

  void add_target_labels(const LabelViewSet& list_target_labels) {
    vector_target_labels_.resize(list_target_labels.size());
    for (size_t i = 0; i < vector_target_labels_.size(); i++) {
      vector_target_labels_[i].first.reset_to(list_target_labels[i].first.data(), list_target_labels[i].first.size());
      vector_target_labels_[i].second.reset_to(list_target_labels[i].second.data(), list_target_labels[i].second.size());
    }
    o_.target_labels.reset_to(vector_target_labels_.data(), vector_target_labels_.size(), vector_target_labels_.size());
  }
};

TEST_F(TargetLabelsFixture, ResolveConflictingExposedLabels_EmptyConflictingLabels) {
  // Arrange
  const LabelViewSet labels{{"c_name", "c_value"}};

  builder_.reset(labels);

  std::vector<Label> conflicting_exposed_labels{};

  // Act
  relabeler_.resolve_conflicting_exposed_labels(builder_, conflicting_exposed_labels);

  // Assert
  EXPECT_EQ(labels, builder_.label_view_set());
  EXPECT_EQ(labels, builder_.label_set());
}

TEST_F(TargetLabelsFixture, ResolveConflictingExposedLabels) {
  // Arrange
  builder_.reset(LabelViewSet{{"c_name", "c_value"}});

  std::vector<Label> conflicting_exposed_labels{{"c_name", "a_value"}};
  const LabelViewSet expected_labels{{"c_name", "c_value"}, {"exported_c_name", "a_value"}};

  // Act
  relabeler_.resolve_conflicting_exposed_labels(builder_, conflicting_exposed_labels);

  // Assert
  EXPECT_EQ(expected_labels, builder_.label_view_set());
  EXPECT_EQ(expected_labels, builder_.label_set());
}

TEST_F(TargetLabelsFixture, ResolveConflictingExposedLabels_ExportedLabel) {
  // Arrange
  builder_.reset(LabelViewSet{{"c_name", "c_value"}});

  std::vector<Label> conflicting_exposed_labels{{"exported_c_name", "a_value"}};
  const LabelViewSet expected_labels{{"c_name", "c_value"}, {"exported_exported_c_name", "a_value"}};

  // Act
  relabeler_.resolve_conflicting_exposed_labels(builder_, conflicting_exposed_labels);

  // Assert
  EXPECT_EQ(expected_labels, builder_.label_view_set());
  EXPECT_EQ(expected_labels, builder_.label_set());
}

TEST_F(TargetLabelsFixture, InjectTargetLabels_EmptyLabels) {
  // Arrange
  const LabelViewSet labels{{"c_name", "c_value"}};

  builder_.reset(labels);

  // Act
  const auto changed = relabeler_.inject_target_labels(builder_, o_);

  // Assert
  EXPECT_FALSE(changed);
  EXPECT_EQ(labels, builder_.label_view_set());
}

TEST_F(TargetLabelsFixture, InjectTargetLabels_HappyPath) {
  // Arrange
  builder_.reset(LabelViewSet{{"c_name", "c_value"}});
  add_target_labels(LabelViewSet{{"a_name", "target_a_value"}, {"b_name", "target_b_value"}});

  // Act
  const auto changed = relabeler_.inject_target_labels(builder_, o_);

  // Assert
  EXPECT_TRUE(changed);
  EXPECT_EQ((LabelViewSet{{"a_name", "target_a_value"}, {"b_name", "target_b_value"}, {"c_name", "c_value"}}), builder_.label_view_set());
}

TEST_F(TargetLabelsFixture, InjectTargetLabels_ConflictingLabels) {
  // Arrange
  builder_.reset(LabelViewSet{{"a_name", "a_value"}, {"c_name", "c_value"}});

  add_target_labels(LabelViewSet{{"a_name", "target_a_value"}, {"b_name", "target_b_value"}});

  // Act
  const auto changed = relabeler_.inject_target_labels(builder_, o_);

  // Assert
  EXPECT_TRUE(changed);
  EXPECT_EQ((LabelViewSet{{"a_name", "target_a_value"}, {"b_name", "target_b_value"}, {"c_name", "c_value"}, {"exported_a_name", "a_value"}}),
            builder_.label_view_set());
}

TEST_F(TargetLabelsFixture, InjectTargetLabels_ConflictingLabels_ExportedLabel) {
  // Arrange
  builder_.reset(LabelViewSet{{"a_name", "a_value"}, {"c_name", "c_value"}});

  add_target_labels(LabelViewSet{{"a_name", "target_a_value"}, {"exported_a_name", "exported_target_a_value"}});
  LabelViewSet expected_labels{
      {"a_name", "target_a_value"}, {"c_name", "c_value"}, {"exported_a_name", "exported_target_a_value"}, {"exported_exported_a_name", "a_value"}};

  // Act
  const auto changed = relabeler_.inject_target_labels(builder_, o_);

  // Assert
  EXPECT_TRUE(changed);
  EXPECT_EQ((LabelViewSet{
                {"a_name", "target_a_value"}, {"c_name", "c_value"}, {"exported_a_name", "exported_target_a_value"}, {"exported_exported_a_name", "a_value"}}),
            builder_.label_view_set());
}

TEST_F(TargetLabelsFixture, InjectTargetLabels_ConflictingLabels_Honor) {
  // Arrange
  builder_.reset(LabelViewSet{{"a_name", "a_value"}, {"c_name", "c_value"}});

  add_target_labels(LabelViewSet{{"a_name", "target_a_value"}, {"b_name", "target_b_value"}});
  o_.honor_labels = true;

  // Act
  const auto changed = relabeler_.inject_target_labels(builder_, o_);

  // Assert
  EXPECT_TRUE(changed);
  EXPECT_EQ((LabelViewSet{{"a_name", "a_value"}, {"b_name", "target_b_value"}, {"c_name", "c_value"}}), builder_.label_view_set());
}

struct ValidateCase {
  std::string_view value;
  bool expected;
};

class LabelsNameIsValidFixture : public testing::TestWithParam<ValidateCase> {};

TEST_P(LabelsNameIsValidFixture, Test) {
  // Arrange

  // Act
  const auto result = PromPP::Prometheus::Relabel::label_name_is_valid(GetParam().value);

  // Assert
  EXPECT_EQ(GetParam().expected, result);
}

INSTANTIATE_TEST_SUITE_P(Valid,
                         LabelsNameIsValidFixture,
                         testing::Values(ValidateCase{.value = "Avalid_23name", .expected = true},
                                         ValidateCase{.value = "_Avalid_23name", .expected = true},
                                         ValidateCase{.value = "avalid_23name", .expected = true}));

INSTANTIATE_TEST_SUITE_P(Invalid,
                         LabelsNameIsValidFixture,
                         testing::Values(ValidateCase{.value = "", .expected = false},
                                         ValidateCase{.value = "1valid_23name", .expected = false},
                                         ValidateCase{.value = "Ava:lid_23name", .expected = false},
                                         ValidateCase{.value = "a lid_23name", .expected = false},
                                         ValidateCase{.value = ":leading_colon", .expected = false},
                                         ValidateCase{.value = "colon:in:the:middle", .expected = false},
                                         ValidateCase{.value = "a\xc5z", .expected = false}));

class MetricNameIsValidFixture : public testing::TestWithParam<ValidateCase> {};

TEST_P(MetricNameIsValidFixture, Test) {
  // Arrange

  // Act
  const auto result = PromPP::Prometheus::Relabel::metric_name_value_is_valid(GetParam().value);

  // Assert
  EXPECT_EQ(GetParam().expected, result);
}

INSTANTIATE_TEST_SUITE_P(Valid,
                         MetricNameIsValidFixture,
                         testing::Values(ValidateCase{.value = "Avalid_23name", .expected = true},
                                         ValidateCase{.value = "_Avalid_23name", .expected = true},
                                         ValidateCase{.value = "avalid_23name", .expected = true},
                                         ValidateCase{.value = "Ava:lid_23name", .expected = true},
                                         ValidateCase{.value = ":leading_colon", .expected = true},
                                         ValidateCase{.value = "colon:in:the:middle", .expected = true}));

INSTANTIATE_TEST_SUITE_P(Invalid,
                         MetricNameIsValidFixture,
                         testing::Values(ValidateCase{.value = "", .expected = false},
                                         ValidateCase{.value = "1valid_23name", .expected = false},
                                         ValidateCase{.value = "a lid_23name", .expected = false},
                                         ValidateCase{.value = "a\xc5z", .expected = false}));

class LabelValueIsValidFixture : public testing::TestWithParam<ValidateCase> {};

TEST_P(LabelValueIsValidFixture, Test) {
  // Arrange

  // Act
  const auto result = PromPP::Prometheus::Relabel::label_value_is_valid(GetParam().value);

  // Assert
  EXPECT_EQ(GetParam().expected, result);
}

INSTANTIATE_TEST_SUITE_P(Valid,
                         LabelValueIsValidFixture,
                         testing::Values(ValidateCase{.value = "Avalid_23name", .expected = true},
                                         ValidateCase{.value = "_Avalid_23name", .expected = true},
                                         ValidateCase{.value = "avalid_23name", .expected = true},
                                         ValidateCase{.value = "", .expected = true},
                                         ValidateCase{.value = "1valid_23name", .expected = true},
                                         ValidateCase{.value = "Ava:lid_23name", .expected = true},
                                         ValidateCase{.value = "a lid_23name", .expected = true},
                                         ValidateCase{.value = ":leading_colon", .expected = true},
                                         ValidateCase{.value = "colon:in:the:middle", .expected = true},
                                         ValidateCase{.value = "ol\xc3\xa1 mundo", .expected = true},
                                         ValidateCase{.value = "\xe4\xbd\xa0\xe5\xa5\xbd\xe4\xb8\x96\xe7\x95\x8c", .expected = true},
                                         ValidateCase{.value = "\x7e", .expected = true}));

INSTANTIATE_TEST_SUITE_P(Invalid,
                         LabelValueIsValidFixture,
                         testing::Values(ValidateCase{.value = "\xa0\xa1", .expected = false},
                                         ValidateCase{.value = "a\xc5z", .expected = false},
                                         ValidateCase{.value = "\x80\x8F\x90\x9FzxcasdAA:", .expected = false}));

class StaleNaNsStateFixture : public testing::Test {
 protected:
  StaleNaNsState state_;
};

TEST_F(StaleNaNsStateFixture, TestRemapOnEmptyState) {
  // Arrange

  // Act
  state_.remap(std::initializer_list{3U, 1U, 0U, 2U});

  // Assert
  EXPECT_EQ((std::initializer_list<uint32_t>{}), state_.state());
}

TEST_F(StaleNaNsStateFixture, TestRemapWithFullFilledState) {
  // Arrange
  state_.swap(roaring::Roaring{0, 1, 2, 3}, [](auto&) {});

  // Act
  state_.remap(std::initializer_list{3U, 1U, 0U, 2U});

  // Assert
  EXPECT_EQ((roaring::Roaring{0, 1, 2, 3}), state_.state());
}

TEST_F(StaleNaNsStateFixture, TestRemapWithPartialFilledState) {
  // Arrange
  state_.swap(roaring::Roaring{0, 3}, [](auto&) {});

  // Act
  state_.remap(std::initializer_list{3U, 1U, 0U, 2U});

  // Assert
  EXPECT_EQ((roaring::Roaring{0, 2}), state_.state());
}

}  // namespace
