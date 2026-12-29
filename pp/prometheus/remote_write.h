#pragma once

#include <algorithm>
#include <cassert>
#include <sstream>
#include <string_view>

#define PROTOZERO_USE_VIEW std::string_view
#include "third_party/protozero/basic_pbf_writer.hpp"
#include "third_party/protozero/pbf_reader.hpp"

#include "bare_bones/exception.h"
#include "bare_bones/vector.h"
#include "primitives/primitives.h"

namespace PromPP {
namespace Prometheus {
namespace RemoteWrite {

// Use for setting the limits on pb message properties to avoid memory DoS.
// 0 means no limits.
struct PbLabelSetMemoryLimits {
  uint32_t max_label_name_length;
  uint32_t max_label_value_length;
  uint32_t max_label_names_per_timeseries;
  size_t max_timeseries_count;
};

struct TimeseriesProtobufHashdexRecord {
  size_t labelset_hashval;
  std::string_view timeseries_protobuf_message;

  explicit PROMPP(inline) TimeseriesProtobufHashdexRecord(size_t lshv, std::string_view& tpm) noexcept
      : labelset_hashval(lshv), timeseries_protobuf_message(tpm) {}
};

template <class Output, class Sample>
PROMPP(inline) void write_sample(protozero::basic_pbf_writer<Output>& pb, const Sample& sample) {
  protozero::basic_pbf_writer<Output> pb_sample(pb, 2);

  if (__builtin_expect(sample.value() != 0.0, true)) {
    pb_sample.add_double(1, sample.value());
  }

  if (__builtin_expect(sample.timestamp() != 0, true)) {
    pb_sample.add_int64(2, sample.timestamp());
  }
}

template <class Output>
PROMPP(inline) void write_label(protozero::basic_pbf_writer<Output>& pb, const std::string_view& label_name, const std::string_view& label_value) {
  protozero::basic_pbf_writer<Output> pb_label(pb, 1);
  pb_label.add_string(1, label_name);
  pb_label.add_string(2, label_value);
}

template <class Output, class LabelSet>
PROMPP(inline) void write_label_set(protozero::basic_pbf_writer<Output>& pb, const LabelSet& label_set) {
  for (const auto& [label_name, label_value] : label_set) {
    write_label(pb, label_name, label_value);
  }
}

template <class Output, class Timeseries>
PROMPP(inline) void write_timeseries(protozero::basic_pbf_writer<Output>& pb, const Timeseries& timeseries) {
  protozero::basic_pbf_writer<Output> pb_timeseries(pb, 1);

  write_label_set(pb_timeseries, timeseries.label_set());

  for (const auto& sample : timeseries.samples()) {
    write_sample(pb_timeseries, sample);
  }
}

template <class ProtobufReader, class Sample>
PROMPP(inline) void read_sample(ProtobufReader& pb_sample, Sample& sample) {
  uint8_t parsed = 0;

  while (pb_sample.next()) {
    switch (pb_sample.tag()) {
      case 1:  // value
        sample.value() = pb_sample.get_double();
        parsed |= 0b01;
        break;
      case 2:  // timestamp
        sample.timestamp() = pb_sample.get_int64();
        parsed |= 0b010;
        break;
      default:
        pb_sample.skip();
    }
  }

  if (__builtin_expect((parsed & 0b10) == 0, false)) {
    sample.timestamp() = 0;
  }

  if (__builtin_expect((parsed & 0b01) == 0, false)) {
    sample.value() = 0.0;
  }
}

template <class ProtobufReader, class Label>
PROMPP(inline) void read_label(ProtobufReader& pb_label, Label& label) {
  uint8_t parsed = 0;

  while (pb_label.next()) {
    switch (pb_label.tag()) {
      case 1:  // label name
        std::get<0>(label) = pb_label.get_view();
        parsed |= 0b01;
        break;
      case 2:  // label value
        std::get<1>(label) = pb_label.get_view();
        parsed |= 0b10;
        break;
      default:
        pb_label.skip();
    }
  }

  if (__builtin_expect(parsed != 0b11, false)) {
    throw BareBones::Exception(0xf355fc833ca6be64, "Protobuf message has incomplete key-value pair");
  }
}

template <class ProtobufReader, class LabelSet>
PROMPP(inline) void read_only_label_set(ProtobufReader& pb_timeseries, LabelSet& label_set) {
  while (pb_timeseries.next(1)) {
    auto pb_label = pb_timeseries.get_message();
    typename LabelSet::label_type label;
    read_label(pb_label, label);
    label_set.add(label);
  }

  if (__builtin_expect(!label_set.size(), false)) {
    throw BareBones::Exception(0xea6db0e3b0bc6feb, "Protobuf message has an empty label set, can't read labels");
  }
}

template <class ProtobufReader, class Timeseries>
PROMPP(inline) void read_timeseries(ProtobufReader&& pb_timeseries, Timeseries& timeseries) {
  while (pb_timeseries.next()) {
    switch (pb_timeseries.tag()) {
      case 1: {  // label
        auto pb_label = pb_timeseries.get_message();
        typename Timeseries::label_set_type::label_type label;
        read_label(pb_label, label);
        timeseries.label_set().add(label);
      } break;

      case 2: {  // sample
        auto& samples = timeseries.samples();
        samples.resize(samples.size() + 1);
        auto pb_sample = pb_timeseries.get_message();
        try {
          read_sample(pb_sample, samples.back());
        } catch (...) {
          samples.resize(samples.size() - 1);
          throw;
        }
      } break;

      default:
        pb_timeseries.skip();
    }
  }

  if (__builtin_expect(!timeseries.label_set().size() || !timeseries.samples().size(), false)) {
    throw BareBones::Exception(0x75a82db7eb2779f1, "Protobuf message has no samples for label set");
  }
}

template <class Timeseries, class ProtobufReader, class Callback>
  requires std::is_invocable<Callback, const Timeseries&>::value
void read_many_timeseries(ProtobufReader& pb, Callback func) {
  Timeseries timeseries;

  try {
    while (pb.next(1)) {
      auto pb_timeseries = pb.get_message();
      read_timeseries(pb_timeseries, timeseries);
      func(timeseries);
      timeseries.clear();
    }
  } catch (protozero::exception& e) {
    throw BareBones::Exception(0xf5386714f93eb11f, "Protobuf parsing timeseries exception: %s", e.what());
  }
}

// TODO: maybe delete it?
template <class ProtobufReader, class Timeseries>
PROMPP(inline) void read_timeseries_without_samples(ProtobufReader&& pb_timeseries, Timeseries& timeseries, const PbLabelSetMemoryLimits& limits) {
  size_t current_message_n = 0;
  while (pb_timeseries.next(1)) {
    if (limits.max_label_names_per_timeseries && current_message_n >= limits.max_label_names_per_timeseries) {
      throw BareBones::Exception(0xf666cea4f74038c7, "Max Label Names count per Timeseries limit exceeded");
    }

    auto pb_label = pb_timeseries.get_message();
    typename Timeseries::label_set_type::label_type label;
    read_label(pb_label, label);
    if (size_t label_name_sz = std::size(std::get<0>(label)); limits.max_label_name_length && label_name_sz > limits.max_label_name_length) {
      throw BareBones::Exception(0x01102a3321345745, "Label name size (%zd) exceeds the maximum name size limit", label_name_sz);
    }
    if (size_t label_value_sz = std::size(std::get<1>(label)); limits.max_label_value_length && label_value_sz > limits.max_label_value_length) {
      throw BareBones::Exception(0x32b5ff9563758da8, "Label value size (%zd) exceeds the maximum value size limit", label_value_sz);
    }
    timeseries.label_set().add(label);

    current_message_n++;
  }

  if (__builtin_expect(!timeseries.label_set().size(), false)) {
    throw BareBones::Exception(0x68997b7d2e49de1e, "Protobuf message has an empty label set, can't read timeseries");
  }
}

struct LabelSetReadResult {
  uint32_t samples_count{};
  bool has_duplicate_label_name{};
};

// read_timeseries_label_set reads the labels of one series into labels, sorted by name and without empty values.
// A series with a repeated label name is reported in the result and labels are left unspecified: the caller skips
// such a series. A repeated name counts even if one of the values is empty, as in Prometheus Remote Write.
PROMPP(inline) LabelSetReadResult read_timeseries_label_set(protozero::pbf_reader pb_timeseries,
                                                                     BareBones::Vector<Primitives::LabelView>& labels,
                                                                     const PbLabelSetMemoryLimits& limits) {
  assert(labels.empty());
  LabelSetReadResult result;
  bool has_empty_values = false;
  bool is_strictly_ascending = true;
  while (pb_timeseries.next()) {
    switch (pb_timeseries.tag()) {
      case 1: {  // label
        if (limits.max_label_names_per_timeseries && labels.size() >= limits.max_label_names_per_timeseries) {
          throw BareBones::Exception(0xf666cea4f74038c7, "Max Label Names count per Timeseries limit exceeded");
        }

        auto pb_label = pb_timeseries.get_message();
        Primitives::LabelView label;
        read_label(pb_label, label);
        const auto& [name, value] = label;
        if (size_t label_name_sz = name.size(); limits.max_label_name_length && label_name_sz > limits.max_label_name_length) {
          throw BareBones::Exception(0x01102a3321345745, "Label name size (%zd) exceeds the maximum name size limit", label_name_sz);
        }
        if (size_t label_value_sz = value.size(); limits.max_label_value_length && label_value_sz > limits.max_label_value_length) {
          throw BareBones::Exception(0x32b5ff9563758da8, "Label value size (%zd) exceeds the maximum value size limit", label_value_sz);
        }
        is_strictly_ascending &= labels.empty() || labels.back().first < name;
        labels.push_back(label);

        has_empty_values |= value.empty();
      } break;

      case 2:  // sample
        ++result.samples_count;
        pb_timeseries.skip();
        break;

      default:
        pb_timeseries.skip();
    }
  }

  // Senders sort labels by name, so the sort and the duplicate search run only for unusual input.
  if (!is_strictly_ascending) [[unlikely]] {
    std::ranges::sort(labels, {}, &Primitives::LabelView::first);
    if (std::ranges::adjacent_find(labels, std::ranges::equal_to{}, &Primitives::LabelView::first) != labels.end()) {
      result.has_duplicate_label_name = true;
      return result;
    }
  }

  if (has_empty_values) [[unlikely]] {
    const auto empty_tail = std::ranges::remove_if(labels, [](const auto& label) { return label.second.empty(); });
    labels.erase(empty_tail.begin(), empty_tail.end());
  }
  if (labels.empty()) [[unlikely]] {
    throw BareBones::Exception(0x68997b7d2e49de1e, "Protobuf message has an empty label set, can't read timeseries");
  }

  return result;
}

template <class Timeseries, class Hashdex, class ProtobufReader>
  requires std::is_same<typename Hashdex::value_type, TimeseriesProtobufHashdexRecord>::value
void read_many_timeseries_in_hashdex(ProtobufReader& pb, Hashdex& hdx, const PbLabelSetMemoryLimits& limits) {
  Timeseries timeseries;
  size_t current_timeseries_n = 0;
  try {
    while (pb.next(1)) {
      if (limits.max_timeseries_count && current_timeseries_n >= limits.max_timeseries_count) {
        throw BareBones::Exception(0xdedb5b24d946cc4d, "Max Timeseries count limit exceeded");
        break;
      }
      auto pb_view = pb.get_view();
      read_timeseries_without_samples(protozero::pbf_reader{pb_view}, timeseries, limits);
      hdx.emplace_back(hash_value(timeseries.label_set()), pb_view);
      timeseries.clear();
      current_timeseries_n++;
    }
  } catch (protozero::exception& e) {
    throw BareBones::Exception(0xbe40bda82f01b869, "Protobuf parsing timeseries exception: %s", e.what());
  }
}

}  // namespace RemoteWrite
}  // namespace Prometheus
}  // namespace PromPP
