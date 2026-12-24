#include <gtest/gtest.h>

#include <initializer_list>
#include <string>
#include <utility>

#include "metric.h"
#include "protobuf.h"
#include "wal/hashdex/test_fixture.h"

#include "primitives/label_set.h"
#include "primitives/sample.h"
#include "third_party/protozero/pbf_writer.hpp"

namespace {

using PromPP::Primitives::LabelViewSet;
using PromPP::Primitives::Sample;
using PromPP::Prometheus::MetadataType;
using PromPP::WAL::hashdex::Metadata;
using PromPP::WAL::hashdex::Metric;
using std::operator""sv;

struct ProtobufCase {
  std::string_view protobuf;
  std::vector<Metadata> metadata{};
  std::vector<Metric> metrics{};
};

class ProtobufFixture : public ::testing::TestWithParam<ProtobufCase> {
 protected:
  PromPP::WAL::hashdex::Protobuf hashdex_;

  void SetUp() override { calculate_labelset_hash(const_cast<ProtobufCase&>(GetParam()).metrics); }
};

TEST_P(ProtobufFixture, Test) {
  // Arrange

  // Act
  hashdex_.presharding(GetParam().protobuf, false);
  const auto metrics = get_metrics(hashdex_);
  const auto metadata = get_metadata(hashdex_.metadata());

  // Assert
  EXPECT_EQ(GetParam().metrics, metrics);
  EXPECT_EQ(GetParam().metadata, metadata);
}

INSTANTIATE_TEST_SUITE_P(
    Tests,
    ProtobufFixture,
    testing::Values(ProtobufCase{
        .protobuf =
            "\x0a\x58\x0a\x10\x0a\x08\x5f\x5f\x6e\x61\x6d\x65\x5f\x5f\x12\x04\x74\x65\x73\x74\x0a\x14\x0a\x07\x63\x6c\x75\x73\x74\x65\x72\x12\x09\x63\x6c\x75"
            "\x73\x74\x65\x72\x2d\x30\x0a\x18\x0a\x0b\x5f\x5f\x72\x65\x70\x6c\x69\x63\x61\x5f\x5f\x12\x09\x72\x65\x70\x6c\x69\x63\x61\x2d\x31\x12\x14\x09\x00"
            "\x00\x00\x00\x00\x5c\xb1\x40\x10\xe0\xc6\x9c\x8d\xec\xcf\xff\xff\xff\x01\x1a\x15\x12\x05\x74\x65\x73\x74\x31\x22\x0c\x74\x65\x73\x74\x20\x63\x6f"
            "\x75\x6e\x74\x65\x72\x1a\x12\x12\x05\x74\x65\x73\x74\x32\x2a\x09\x74\x65\x73\x74\x20\x75\x6e\x69\x74\x1a\x09\x08\x01\x12\x05\x74\x65\x73\x74\x33"sv,
        .metadata = {Metadata{.metric_name = "test1", .text = "test counter", .type = MetadataType::kHelp},
                     Metadata{.metric_name = "test2", .text = "test unit", .type = MetadataType::kUnit},
                     Metadata{.metric_name = "test3", .text = "COUNTER", .type = MetadataType::kType}},
        .metrics = {Metric{.timeseries = {LabelViewSet{
                                              {"__name__", "test"},
                                              {"__replica__", "replica-1"},
                                              {"cluster", "cluster-0"},
                                          },
                                          BareBones::Vector<Sample>{Sample{-1654608420000, 4444}}}}}}));

TEST(ProtobufNoSamples, ThrowsWhenTimeseriesHasNoSamples) {
  // Arrange
  constexpr auto protobuf =
      "\x0a\x27\x0a\x1b\x0a\x08\x5f\x5f\x6e\x61\x6d\x65\x5f\x5f\x12\x0f\x74\x65\x73\x74\x5f\x6e\x6f\x5f\x73\x61\x6d\x70\x6c\x65\x73\x0a\x08\x0a\x03\x6a\x6f"
      "\x62\x12\x01\x78"sv;
  PromPP::WAL::hashdex::Protobuf hashdex;

  // Act & Assert
  EXPECT_THROW(hashdex.presharding(protobuf, false), BareBones::Exception);
}

TEST(ProtobufNoSamples, DoesNotThrowWhenSkippingTimeseriesWithNoSamples) {
  // Arrange
  constexpr auto protobuf =
      "\x0a\x27\x0a\x1b\x0a\x08\x5f\x5f\x6e\x61\x6d\x65\x5f\x5f\x12\x0f\x74\x65\x73\x74\x5f\x6e\x6f\x5f\x73\x61\x6d\x70\x6c\x65\x73\x0a\x08\x0a\x03\x6a\x6f"
      "\x62\x12\x01\x78"sv;
  PromPP::WAL::hashdex::Protobuf hashdex;

  // Act & Assert
  EXPECT_NO_THROW(hashdex.presharding(protobuf, true));
  EXPECT_TRUE(get_metrics(hashdex).empty());
}

using LabelList = std::initializer_list<std::pair<std::string_view, std::string_view>>;

void write_series(protozero::pbf_writer& writer, LabelList labels, bool with_sample) {
  protozero::pbf_writer series(writer, 1);
  for (const auto& [name, value] : labels) {
    PromPP::Prometheus::RemoteWrite::write_label(series, name, value);
  }
  if (with_sample) {
    PromPP::Prometheus::RemoteWrite::write_sample(series, Sample{1, 1.0});
  }
}

std::string make_protobuf(LabelList first, LabelList second) {
  std::string protobuf;
  {
    protozero::pbf_writer writer(protobuf);
    write_series(writer, first, true);
    write_series(writer, second, true);
  }
  return protobuf;
}

class ProtobufDuplicateLabelNamesFixture : public ::testing::Test {
 protected:
  PromPP::WAL::hashdex::Protobuf hashdex_;
};

TEST_F(ProtobufDuplicateLabelNamesFixture, SkipsOnlySeriesWithDuplicateLabelName) {
  // Arrange
  const auto protobuf = make_protobuf({{"__name__", "metric"}, {"job", "api"}, {"zone", "east"}, {"job", "worker"}}, {{"__name__", "metric"}, {"job", "api"}});
  const LabelViewSet expected{{"__name__", "metric"}, {"job", "api"}};

  // Act
  hashdex_.presharding(protobuf, false);
  const auto metrics = get_metrics(hashdex_);

  // Assert
  ASSERT_EQ(1U, metrics.size());
  EXPECT_EQ(expected, metrics.front().timeseries.label_set());
  EXPECT_EQ(hash_value(expected), metrics.front().hash);
  EXPECT_EQ(1U, hashdex_.skipped_series_with_duplicate_label_name());
}

TEST_F(ProtobufDuplicateLabelNamesFixture, SkipsSeriesWhenOneOfDuplicateValuesIsEmpty) {
  // Arrange
  const auto protobuf = make_protobuf({{"__name__", "metric"}, {"job", ""}, {"job", "api"}}, {{"__name__", "metric"}, {"job", "api"}});
  const LabelViewSet expected{{"__name__", "metric"}, {"job", "api"}};

  // Act
  hashdex_.presharding(protobuf, false);
  const auto metrics = get_metrics(hashdex_);

  // Assert
  ASSERT_EQ(1U, metrics.size());
  EXPECT_EQ(expected, metrics.front().timeseries.label_set());
  EXPECT_EQ(1U, hashdex_.skipped_series_with_duplicate_label_name());
}

TEST_F(ProtobufDuplicateLabelNamesFixture, SkipsSeriesWithOnlyEmptyDuplicateValues) {
  // Arrange
  const auto protobuf = make_protobuf({{"job", ""}, {"job", ""}}, {{"__name__", "metric"}, {"job", "api"}});

  // Act
  hashdex_.presharding(protobuf, false);

  // Assert
  EXPECT_EQ(1U, hashdex_.metrics().size());
  EXPECT_EQ(1U, hashdex_.skipped_series_with_duplicate_label_name());
}

TEST_F(ProtobufDuplicateLabelNamesFixture, SkipsSeriesWithoutSamplesWhenSkippingIsDisabled) {
  // Arrange
  std::string protobuf;
  protozero::pbf_writer writer(protobuf);
  write_series(writer, {{"__name__", "metric"}, {"job", "api"}, {"job", "worker"}}, false);

  // Act
  hashdex_.presharding(protobuf, false);

  // Assert
  EXPECT_TRUE(hashdex_.metrics().empty());
  EXPECT_EQ(1U, hashdex_.skipped_series_with_duplicate_label_name());
}

TEST_F(ProtobufDuplicateLabelNamesFixture, TakesClusterAndReplicaFromFirstWrittenSeries) {
  // Arrange
  const auto protobuf = make_protobuf({{"cluster", "skipped"}, {"__replica__", "skipped"}, {"job", "api"}, {"job", "worker"}},
                                      {{"__name__", "metric"}, {"__replica__", "replica-1"}, {"cluster", "cluster-0"}});

  // Act
  hashdex_.presharding(protobuf, false);

  // Assert
  EXPECT_EQ(1U, hashdex_.metrics().size());
  EXPECT_EQ("cluster-0", hashdex_.cluster());
  EXPECT_EQ("replica-1", hashdex_.replica());
}

TEST_F(ProtobufDuplicateLabelNamesFixture, SortsUnsortedSeriesWithoutDuplicate) {
  // Arrange
  const auto protobuf = make_protobuf({{"zone", "east"}, {"job", "api"}, {"__name__", "metric"}}, {{"__name__", "metric"}, {"job", "worker"}});
  const LabelViewSet expected{{"__name__", "metric"}, {"job", "api"}, {"zone", "east"}};

  // Act
  hashdex_.presharding(protobuf, false);
  const auto metrics = get_metrics(hashdex_);

  // Assert
  ASSERT_EQ(2U, metrics.size());
  EXPECT_EQ(expected, metrics.front().timeseries.label_set());
  EXPECT_EQ(hash_value(expected), metrics.front().hash);
  EXPECT_EQ(0U, hashdex_.skipped_series_with_duplicate_label_name());
}

TEST(ProtobufLabelNormalization, RemovesUniqueEmptyValueBeforeHashing) {
  // Arrange
  std::string protobuf;
  {
    protozero::pbf_writer writer(protobuf);
    protozero::pbf_writer series(writer, 1);
    PromPP::Prometheus::RemoteWrite::write_label(series, "job", "api");
    PromPP::Prometheus::RemoteWrite::write_label(series, "instance", "");
    PromPP::Prometheus::RemoteWrite::write_sample(series, Sample{1, 1.0});
  }
  PromPP::WAL::hashdex::Protobuf hashdex;
  const LabelViewSet expected{{"job", "api"}};

  // Act
  hashdex.presharding(protobuf, false);
  const auto metrics = get_metrics(hashdex);

  // Assert
  ASSERT_EQ(1U, metrics.size());
  EXPECT_EQ(expected, metrics.front().timeseries.label_set());
  EXPECT_EQ(hash_value(expected), metrics.front().hash);
}

std::string make_wide_protobuf_series() {
  std::string protobuf;
  {
    protozero::pbf_writer writer(protobuf);
    protozero::pbf_writer series(writer, 1);
    PromPP::Prometheus::RemoteWrite::write_label(series, "__name__", "metric");
    PromPP::Prometheus::RemoteWrite::write_label(series, "label_1000", "east");
    for (unsigned index = 1001; index <= 1300; ++index) {
      PromPP::Prometheus::RemoteWrite::write_label(series, "label_" + std::to_string(index), "");
    }
    PromPP::Prometheus::RemoteWrite::write_label(series, "job", "api");
    PromPP::Prometheus::RemoteWrite::write_sample(series, Sample{1, 1.0});
  }
  return protobuf;
}

TEST(ProtobufLabelNormalization, PreservesHashWithWideLabelSet) {
  // Arrange
  const std::string protobuf = make_wide_protobuf_series();
  PromPP::WAL::hashdex::Protobuf hashdex;
  const LabelViewSet expected{{"__name__", "metric"}, {"job", "api"}, {"label_1000", "east"}};

  // Act
  hashdex.presharding(protobuf, false);
  const auto metrics = get_metrics(hashdex);

  // Assert
  ASSERT_EQ(1U, metrics.size());
  EXPECT_EQ(expected, metrics.front().timeseries.label_set());
  EXPECT_EQ(hash_value(expected), metrics.front().hash);
}

}  // namespace
