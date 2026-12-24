#pragma once

#include "snappy.h"

#include <experimental/scope>

#include "bare_bones/vector.h"
#include "metric.h"
#include "primitives/hash.h"
#include "primitives/primitives.h"
#include "prometheus/hashdex.h"
#include "prometheus/remote_write.h"

namespace PromPP::WAL::hashdex {

class Protobuf : public Prometheus::hashdex::Abstract {
 public:
  Protobuf() noexcept = default;
  explicit PROMPP(inline) Protobuf(const Prometheus::hashdex::Limits& limits) noexcept
      : limits_{
            .max_label_name_length = limits.max_label_name_length,
            .max_label_value_length = limits.max_label_value_length,
            .max_label_names_per_timeseries = limits.max_label_names_per_timeseries,
            .max_timeseries_count = limits.max_timeseries_count,
        } {}

  [[nodiscard]] PROMPP(inline) size_t size() const noexcept { return metrics_.size(); }
  [[nodiscard]] PROMPP(inline) const auto& limits() const noexcept { return limits_; }

  void presharding(std::string_view protobuf, bool skip_no_samples_series) {
    enum Tag : uint8_t {
      kTimeseries = 1,
      kMetadata = 3,
    };

    protozero::pbf_reader pb(protobuf);

    try {
      while (pb.next()) {
        switch (pb.tag()) {
          case kTimeseries: {
            parse_timeseries(pb, skip_no_samples_series);
            break;
          }

          case kMetadata: {
            parse_metadata(pb.get_message());
            break;
          }

          default: {
            pb.skip();
          }
        }
      }
    } catch (protozero::exception& e) {
      throw BareBones::Exception(0xbe40bda82f01b869, "Protobuf parsing timeseries exception: %s", e.what());
    }
  };

  // snappy_presharding uncompress protobuf via snappy and make presharding slice with hash and proto.
  PROMPP(inline) void snappy_presharding(std::string_view snappy_protobuf, bool skip_no_samples_series) {
    snappy::Uncompress(snappy_protobuf.data(), snappy_protobuf.size(), &protobuf_);
    presharding(protobuf_, skip_no_samples_series);
  };

  [[nodiscard]] PROMPP(inline) auto begin() const noexcept { return std::begin(metrics_); }
  [[nodiscard]] PROMPP(inline) auto end() const noexcept { return std::end(metrics_); }

  [[nodiscard]] PROMPP(inline) const auto& metrics() const noexcept { return metrics_; }
  [[nodiscard]] PROMPP(inline) const auto& metadata() const noexcept { return metadata_; }

  // skipped_series_with_duplicate_label_name returns the number of series that presharding skipped,
  // because they have a repeated label name.
  [[nodiscard]] PROMPP(inline) uint32_t skipped_series_with_duplicate_label_name() const noexcept { return skipped_series_with_duplicate_label_name_; }

 private:
  class Item {
    size_t hash_;
    std::string_view data_;

   public:
    explicit PROMPP(inline) Item(size_t hash, std::string_view data) noexcept : hash_(hash), data_(data) {}
    [[nodiscard]] PROMPP(inline) size_t hash() const { return hash_; }

    template <class Timeseries>
    PROMPP(inline) void read(Timeseries& timeseries) const {
      Prometheus::RemoteWrite::read_timeseries(protozero::pbf_reader(data_), timeseries);
    }
  };

  std::string protobuf_;
  BareBones::Vector<Item> metrics_;
  BareBones::Vector<Metadata> metadata_;
  const Prometheus::RemoteWrite::PbLabelSetMemoryLimits limits_{};
  BareBones::Vector<Primitives::LabelView> labels_;
  uint32_t skipped_series_with_duplicate_label_name_{};

  void parse_timeseries(protozero::pbf_reader& pb, bool skip_no_samples_series) {
    if (limits_.max_timeseries_count && metrics_.size() >= limits_.max_timeseries_count) [[unlikely]] {
      throw BareBones::Exception(0xdedb5b24d946cc4d, "Max Timeseries count limit exceeded");
    }
    auto pb_view = pb.get_view();
    const auto clear_labels = std::experimental::scope_exit([this]() noexcept { labels_.clear(); });
    const auto [has_samples, has_duplicate_label_name] = read_timeseries_label_set(protozero::pbf_reader{pb_view}, labels_, limits_);

    if (has_duplicate_label_name) [[unlikely]] {
      ++skipped_series_with_duplicate_label_name_;
      return;
    }

    if (!has_samples) [[unlikely]] {
      if (skip_no_samples_series) [[unlikely]] {
        return;
      }

      throw BareBones::Exception(0x2609ba8d388d48aa, "Protobuf message has no samples for label set");
    }

    if (metrics_.empty()) [[unlikely]] {
      set_cluser_and_replica_values(labels_);
    }

    metrics_.emplace_back(Primitives::hash::hash_of_label_set(labels_), pb_view);
  }

  void parse_metadata(protozero::pbf_reader pb_metadata) {
    enum Tag : uint8_t {
      kType = 1,
      kMetricName = 2,
      kHelp = 4,
      kUnit = 5,
    };

    auto& metadata = metadata_.emplace_back();

    while (pb_metadata.next()) {
      switch (pb_metadata.tag()) {
        case kType: {
          metadata.type = Prometheus::MetadataType::kType;
          metadata.text = Prometheus::MetricTypeToString(pb_metadata.get_uint32());
          break;
        }

        case kHelp: {
          metadata.type = Prometheus::MetadataType::kHelp;
          metadata.text = pb_metadata.get_view();
          break;
        }

        case kUnit: {
          metadata.type = Prometheus::MetadataType::kUnit;
          metadata.text = pb_metadata.get_view();
          break;
        }

        case kMetricName: {
          metadata.metric_name = pb_metadata.get_view();
          break;
        }

        default: {
          pb_metadata.skip();
        }
      }
    };
  }
};

static_assert(Prometheus::hashdex::HashdexInterface<Protobuf>);

}  // namespace PromPP::WAL::hashdex
