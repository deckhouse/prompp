#pragma once

#include "snappy.h"

#include <experimental/scope>
#include <limits>
#include <type_traits>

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

  [[nodiscard]] PROMPP(inline) const auto& floats() const noexcept { return floats_; }
  [[nodiscard]] PROMPP(inline) const auto& metadata() const noexcept { return metadata_; }

  // skipped_series_with_duplicate_label_name returns the number of series that presharding skipped,
  // because they have a repeated label name.
  [[nodiscard]] PROMPP(inline) uint32_t skipped_series_with_duplicate_label_name() const noexcept { return skipped_series_with_duplicate_label_name_; }

 private:
  // A typical remote write has a run of short name/value pairs.
  // Probing this exact encoding avoids two nested protozero readers per
  // label, first during sharding and again during the shard's LSS lookup.
  // Every length must fit a single varint byte. Check the enclosing size
  // before using either inner length as an offset. A mismatch leaves the
  // cursor untouched so that the full decoder owns all unusual wire forms.
  static PROMPP(inline) bool read_short_pair(std::string_view& wire, Primitives::LabelView& label) noexcept {
    if (wire.size() < 6 || wire[0] != 0x0a) {
      return false;
    }
    const auto len = static_cast<uint8_t>(wire[1]);
    const auto key = static_cast<uint8_t>(wire[3]);
    if (len >= 128 || len + 2U > wire.size() || wire[2] != 0x0a || key + 4U > len || wire[4 + key] != 0x12) {
      return false;
    }
    const auto value = static_cast<uint8_t>(wire[5 + key]);
    if (key + value + 4 != len || value == 0) {
      return false;
    }
    label = {{wire.data() + 4, key}, {wire.data() + 6 + key, value}};
    wire.remove_prefix(len + 2U);
    return true;
  }

  // Only accept strictly sorted, unique names and complete sample
  // envelopes. Samples are still parsed by read_timeseries on the
  // selected shard, preserving omitted fields, NaNs and error timing.
  // Return zero on *any* uncertainty, including a possible limit violation.
  // The caller then restarts from byte zero with the original validator.
  [[nodiscard]] uint32_t short_label_prefix(std::string_view wire) {
    const auto original_size = wire.size();
    const auto count_limit = limits_.max_label_names_per_timeseries;
    Primitives::LabelView label;
    while (read_short_pair(wire, label)) {
      if ((!labels_.empty() && labels_.back().first >= label.first) ||
          (count_limit && labels_.size() >= count_limit) ||
          (limits_.max_label_name_length && label.first.size() > limits_.max_label_name_length) ||
          (limits_.max_label_value_length && label.second.size() > limits_.max_label_value_length)) [[unlikely]] {
        return 0;
      }
      labels_.push_back(label);
    }
    if (labels_.empty() || wire.empty()) {
      return 0;
    }
    const auto prefix = static_cast<uint32_t>(original_size - wire.size());
    // Batches with several samples per series would otherwise pay for a
    // failed probe plus the full parser on every row. Validate only the
    // envelopes here, including the zero-length representation of (0, 0).
    do {
      if (wire.size() < 2 || wire[0] != 0x12) {
        return 0;
      }
      const auto len = static_cast<uint8_t>(wire[1]);
      if (len >= 128 || len + 2U > wire.size()) {
        return 0;
      }
      wire.remove_prefix(len + 2U);
    } while (!wire.empty());
    return prefix;
  }

  class Item {
    size_t hash_;
    // protozero length-delimited fields have a uint32 length. Split the
    // old string_view size slot into two lengths instead of retaining a
    // vector of string_views for every series in the request.
    // Item borrows the decoded request bytes, not the temporary labels_
    // vector cleared after each row. Keep that buffer alive and unchanged
    // through shard processing, including when prefix_ is zero.
    const char* data_;
    uint32_t size_;
    uint32_t prefix_;

   public:
    explicit PROMPP(inline) Item(size_t hash, std::string_view data, uint32_t prefix) noexcept
        : hash_(hash), data_(data.data()), size_(static_cast<uint32_t>(data.size())), prefix_(prefix) {
      static_assert(sizeof(protozero::pbf_length_type) == sizeof(uint32_t));
      assert(data.size() <= std::numeric_limits<uint32_t>::max());
    }
    [[nodiscard]] PROMPP(inline) size_t hash() const { return hash_; }

    template <class Timeseries>
    PROMPP(inline) void read(Timeseries& timeseries) const {
      const std::string_view wire(data_, size_);
      if constexpr (std::is_same_v<Timeseries, Primitives::TimeseriesSemiview>) {
        // The batch is immutable until all shard readers release it. We
        // proved ordering at presharding, so append without re-sorting.
        if (prefix_ != 0 && timeseries.label_set().size() == 0) {
          auto labels = wire.substr(0, prefix_);
          Primitives::LabelView label;
          while (read_short_pair(labels, label)) {
            timeseries.label_set().append(label.first, label.second);
          }
          if (labels.empty()) {
            Prometheus::RemoteWrite::read_timeseries(protozero::pbf_reader(wire.substr(prefix_)), timeseries);
            return;
          }
          timeseries.label_set().clear();
        }
      }
      Prometheus::RemoteWrite::read_timeseries(protozero::pbf_reader(wire), timeseries);
    }
  };

  std::string protobuf_;
  BareBones::Vector<Item> floats_;
  BareBones::Vector<Metadata> metadata_;
  const Prometheus::RemoteWrite::PbLabelSetMemoryLimits limits_{};
  BareBones::Vector<Primitives::LabelView> labels_;
  uint32_t skipped_series_with_duplicate_label_name_{};

  void parse_timeseries(protozero::pbf_reader& pb, bool skip_no_samples_series) {
    if (limits_.max_timeseries_count && floats_.size() >= limits_.max_timeseries_count) [[unlikely]] {
      throw BareBones::Exception(0xdedb5b24d946cc4d, "Max Timeseries count limit exceeded");
    }
    auto pb_view = pb.get_view();
    const auto clear_labels = std::experimental::scope_exit([this]() noexcept { labels_.clear(); });
    const auto prefix = short_label_prefix(pb_view);
    if (prefix != 0) {
      add_metric(pb_view, prefix);
      return;
    }
    // A rejected probe may have consumed the beginning of the label set.
    // In particular, a duplicate with an empty value must still be counted.
    labels_.clear();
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

    add_metric(pb_view, 0);
  }

  void add_metric(std::string_view pb_view, uint32_t prefix) {
    if (floats_.empty()) [[unlikely]] {
      set_cluser_and_replica_values(labels_);
    }

    floats_.emplace_back(Primitives::hash::hash_of_label_set(labels_), pb_view, prefix);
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
