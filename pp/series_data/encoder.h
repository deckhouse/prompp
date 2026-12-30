#pragma once

#include <cassert>

#include "bare_bones/gorilla.h"
#include "bare_bones/preprocess.h"
#include "chunk_finalizer.h"
#include "common.h"
#include "concepts.h"
#include "data_storage.h"
#include "encoder/encoder_variant.h"
#include "series_data/encoder/timestamp/state.h"

namespace series_data {

template <class Storage = DataStorage<>, uint8_t kSamplesPerChunk = kSamplesPerChunkDefault>
class Encoder {
 public:
  using DataStorage = Storage;
  using Reallocator = DataStorage::Reallocator;

  explicit Encoder(DataStorage& storage) : storage_(storage) {}

  DataStorage& storage() noexcept { return storage_; }
  [[nodiscard]] bool needs_out_of_order_merge() const noexcept { return needs_out_of_order_merge_; }

  PROMPP(inline) void encode(uint32_t ls_id, int64_t timestamp, double value) {
    if (storage_.open_chunks.size() <= ls_id) [[unlikely]] {
      storage_.open_chunks.resize(ls_id + 1);

      if (storage_.pinned_series_bitmap.size() <= ls_id) {
        storage_.pinned_series_bitmap.resize(ls_id + 1);
      }
    }

    encode(ls_id, timestamp, value, storage_.open_chunks[ls_id]);
  }

  PROMPP(inline) void encode(uint32_t ls_id, int64_t timestamp, double value, chunk::DataChunk& chunk) { encode_impl(ls_id, timestamp, value, chunk); }

 private:
  DataStorage& storage_;
  bool needs_out_of_order_merge_{};

  void encode_impl(uint32_t ls_id, int64_t timestamp, double value, chunk::DataChunk& chunk) {
    if (should_skip_stalenan(value, chunk)) [[unlikely]] {
      return;
    }

    if (!handle_timestamp_update(ls_id, timestamp, value, chunk)) {
      return;
    }

    encode_value(ls_id, chunk, value);
    append_timestamp(chunk, timestamp);
  }

  [[nodiscard]] static PROMPP(inline) bool should_skip_stalenan(double value, const chunk::DataChunk& chunk) {
    return BareBones::Encoding::Gorilla::isstalenan(value) && chunk.encoding_state.has_last_stalenan;
  }

  bool handle_timestamp_update(uint32_t ls_id, int64_t timestamp, double value, chunk::DataChunk& chunk) {
    if (chunk.timestamp_id != encoder::timestamp::kInvalidSequenceId) {
      return process_value_timestamp_encoding(ls_id, timestamp, value, chunk);
    }

    return true;
  }

  PROMPP(inline) bool process_value_timestamp_encoding(uint32_t ls_id, int64_t timestamp, double value, chunk::DataChunk& chunk) {
    const auto& timestamp_store = storage_.timestamp_store;
    const auto last_timestamp = timestamp_store.last_timestamp(chunk.timestamp_id);

    if (timestamp > last_timestamp) [[likely]] {
      if (timestamp_store.count(chunk.timestamp_id) >= kSamplesPerChunk) [[unlikely]] {
        ChunkFinalizer::finalize(storage_, ls_id, chunk);
      }
      return true;
    }

    handle_outdated_sample(ls_id, timestamp, value, last_timestamp);
    return false;
  }

  PROMPP(inline) void handle_outdated_sample(uint32_t ls_id, int64_t timestamp, double value, int64_t last_timestamp) {
    if (BareBones::Encoding::Gorilla::isstalenan(value)) [[unlikely]] {
      return;
    }
    if (timestamp < last_timestamp) {
      storage_.metrics->outdated_samples().inc();

      if (const auto it = storage_.outdated_chunks.try_emplace(ls_id, timestamp, value); !it.second) {
        auto& chunk = it.first->second;
        const auto old_extended_size = chunk.stream().has_extended_capacity() ? chunk.allocated_memory() : 0;
        chunk.encode(timestamp, value);
        needs_out_of_order_merge_ |= chunk.stream().has_extended_capacity() && chunk.allocated_memory() > old_extended_size;
      } else {
        storage_.metrics->outdated_chunks().inc();
      }
    }
  }

  PROMPP(inline) void append_timestamp(chunk::DataChunk& chunk, int64_t timestamp) const {
    chunk.timestamp_id = storage_.timestamp_store.append(chunk.timestamp_id, timestamp);
  }

  void encode_value(uint32_t ls_id, chunk::DataChunk& chunk, double value) const {
    switch (chunk.encoding_state.encoding_type) {
      case EncodingType::kUnknown: {
        return init_encoder(chunk, value);
      }
      case EncodingType::kUint32Constant: {
        return handle_inplace_constant_encoder(chunk, chunk.encoder.uint32_constant, value);
      }
      case EncodingType::kFloat32Constant: {
        return handle_inplace_constant_encoder(chunk, chunk.encoder.float32_constant, value);
      }
      case EncodingType::kDoubleConstant: {
        return handle_double_constant_encoder(chunk, value);
      }
      case EncodingType::kTwoDoubleConstant: {
        return handle_two_double_constant_encoder(ls_id, chunk, value);
      }
      case EncodingType::kAscInteger: {
        return handle_asc_integer_encoder(chunk, value);
      }
      case EncodingType::kAscIntegerThenValuesGorilla: {
        return handle_asc_integer_then_values_gorilla_encoder(chunk, value);
      }
      case EncodingType::kValuesGorilla: {
        return handle_values_gorilla_encoder(chunk, value);
      }
      default: {
        assert(chunk.encoding_state.encoding_type != EncodingType::kUint32Constant);
      }
    }
  }

  void init_encoder(chunk::DataChunk& chunk, double value) const {
    if (encoder::value::Uint32ConstantEncoder::can_be_encoded(value)) [[likely]] {
      chunk.encoding_state.encoding_type = EncodingType::kUint32Constant;
      std::construct_at(&chunk.encoder.uint32_constant, encoder::value::Uint32ConstantEncoder(value));
      storage_.metrics->inc_chunk_count(EncodingType::kUint32Constant);
    } else if (encoder::value::Float32ConstantEncoder::can_be_encoded(value)) [[unlikely]] {
      chunk.encoding_state.encoding_type = EncodingType::kFloat32Constant;
      std::construct_at(&chunk.encoder.float32_constant, encoder::value::Float32ConstantEncoder(value));
      storage_.metrics->inc_chunk_count(EncodingType::kFloat32Constant);
    } else {
      switch_to_double_constant_encoder(chunk, value);
    }
  }

  template <typename EncoderType>
  PROMPP(inline) void handle_inplace_constant_encoder(chunk::DataChunk& chunk, EncoderType& encoder, double value) const {
    if (!encoder.encode(chunk.encoding_state, value)) {
      switch_from_constant(chunk, encoder.value(), value);
    }
  }

  PROMPP(inline) void handle_double_constant_encoder(chunk::DataChunk& chunk, double value) const {
    if (const auto& encoder = storage_.variant_encoders[chunk.encoder.external_index].double_constant; !encoder.encode(chunk.encoding_state, value)) {
      const auto encoder_id = chunk.encoder.external_index;

      const auto encoder_copy = storage_.variant_encoders[encoder_id].double_constant;
      storage_.variant_encoders.erase(encoder_id, EncodingType::kDoubleConstant);

      switch_from_constant(chunk, encoder_copy.value(), value);
    }
  }

  PROMPP(inline) void handle_two_double_constant_encoder(uint32_t ls_id, chunk::DataChunk& chunk, double value) const {
    if (const auto& encoder = storage_.variant_encoders[chunk.encoder.external_index].two_double_constant; !encoder.encode(chunk.encoding_state, value)) {
      const auto encoder_id = chunk.encoder.external_index;
      const bool was_last_stalenan = chunk.encoding_state.has_last_stalenan;

      const auto encoder_copy = storage_.variant_encoders[encoder_id].two_double_constant;
      storage_.variant_encoders.erase(encoder_id, EncodingType::kTwoDoubleConstant);

      switch_from_two_double_constant(chunk, encoder_copy.value1(), encoder_copy.value1_count(), encoder_copy.value2(), value);

      if (was_last_stalenan) [[unlikely]] {
        encode_value(ls_id, chunk, value);
      }
    }
  }

  PROMPP(inline) void handle_asc_integer_encoder(chunk::DataChunk& chunk, double value) const {
    if (!storage_.variant_encoders[chunk.encoder.external_index].asc_integer.encode(chunk.encoding_state, value)) {
      auto encoder = std::move(storage_.variant_encoders[chunk.encoder.external_index].asc_integer);
      storage_.variant_encoders.erase(chunk.encoder.external_index, EncodingType::kAscInteger);
      switch_to_asc_integer_then_values_gorilla(chunk, std::move(encoder), value);
    }
  }

  PROMPP(inline) void handle_values_gorilla_encoder(chunk::DataChunk& chunk, double value) const {
    storage_.variant_encoders[chunk.encoder.external_index].values_gorilla.encode(chunk.encoding_state, value);
  }

  PROMPP(inline) void handle_asc_integer_then_values_gorilla_encoder(chunk::DataChunk& chunk, double value) const {
    storage_.variant_encoders[chunk.encoder.external_index].asc_integer_then_values_gorilla.encode(chunk.encoding_state, value);
  }

  PROMPP(inline) void switch_from_constant(chunk::DataChunk& chunk, double const_value, double value) const {
    const uint8_t const_value_count = storage_.timestamp_store.count(chunk.timestamp_id) - chunk.encoding_state.has_last_stalenan;

    encoder::value::ConstantValue v1{.value = const_value, .count = const_value_count};
    encoder::value::ConstantValue v2{.value = value, .count = 1};
    encoder::value::ConstantValue v3{};

    if (v1.is_stalenan()) [[unlikely]] {
      ++v1.count;
    } else if (chunk.encoding_state.has_last_stalenan) [[unlikely]] {
      v3 = std::exchange(v2, encoder::value::ConstantValue{.value = BareBones::Encoding::Gorilla::STALE_NAN, .count = 1});
    }

    switch_from_constant_impl(chunk, v1, v2, v3);
  }

  void switch_from_two_double_constant(chunk::DataChunk& chunk, double value1, uint8_t value1_count, double value2, double value) const {
    const uint8_t value2_count = storage_.timestamp_store.count(chunk.timestamp_id) - value1_count - chunk.encoding_state.has_last_stalenan;

    const encoder::value::ConstantValue v1{.value = value1, .count = value1_count};
    const encoder::value::ConstantValue v2{.value = value2, .count = value2_count};
    encoder::value::ConstantValue v3{.value = BareBones::Encoding::Gorilla::STALE_NAN, .count = 1};

    if (!chunk.encoding_state.has_last_stalenan) [[likely]] {
      v3.value = value;
    }

    switch_from_constant_impl(chunk, v1, v2, v3);
  }

  void switch_from_constant_impl(chunk::DataChunk& chunk,
                                 const encoder::value::ConstantValue& v1,
                                 const encoder::value::ConstantValue& v2,
                                 const encoder::value::ConstantValue& v3) const {
    if (!v3.has_value()) [[likely]] {
      switch_to_two_constant_encoder(chunk, v1, v2.value);
    } else if (encoder::value::AscIntegerEncoder<Reallocator>::can_be_encoded(v1.value, v1.count, v2.value, v3.value)) {
      switch_to_asc_integer(chunk, v1, v2, v3);
    } else {
      switch_to_values_gorilla(chunk, v1, v2, v3);
    }
  }

  PROMPP(inline) void switch_to_double_constant_encoder(chunk::DataChunk& chunk, double value) const {
    chunk.encoding_state.encoding_type = EncodingType::kDoubleConstant;
    chunk.encoding_state.has_last_stalenan = BareBones::Encoding::Gorilla::isstalenan(value);
    auto& encoder = storage_.variant_encoders.emplace_back();
    encoder.template construct<EncodingType::kDoubleConstant>(value);
    chunk.encoder.external_index = storage_.variant_encoders.index_of(encoder);

    storage_.metrics->inc_chunk_count(EncodingType::kDoubleConstant);
  }

  PROMPP(inline) void switch_to_two_constant_encoder(chunk::DataChunk& chunk, const encoder::value::ConstantValue& v1, double value2) const {
    storage_.metrics->change_chunk_count(chunk.encoding_state.encoding_type, EncodingType::kTwoDoubleConstant);

    auto& encoder = storage_.variant_encoders.emplace_back();
    encoder.template construct<EncodingType::kTwoDoubleConstant>(v1.value, value2, v1.count);
    chunk.encoding_state = EncodingState{.encoding_type = EncodingType::kTwoDoubleConstant, .has_last_stalenan = false};
    chunk.encoder.external_index = storage_.variant_encoders.index_of(encoder);
  }

  PROMPP(inline) void switch_to_asc_integer(chunk::DataChunk& chunk,
                                                     const encoder::value::ConstantValue& v1,
                                                     const encoder::value::ConstantValue& v2,
                                                     const encoder::value::ConstantValue& v3) const {
    storage_.metrics->change_chunk_count(chunk.encoding_state.encoding_type, EncodingType::kAscInteger);

    auto& encoder = storage_.variant_encoders.emplace_back();
    encoder.template construct<EncodingType::kAscInteger>(v1, v2, v3);
    chunk.encoding_state = EncodingState{.encoding_type = EncodingType::kAscInteger, .has_last_stalenan = false};
    chunk.encoder.external_index = storage_.variant_encoders.index_of(encoder);
  }

  PROMPP(inline) void switch_to_values_gorilla(chunk::DataChunk& chunk,
                                                        const encoder::value::ConstantValue& v1,
                                                        const encoder::value::ConstantValue& v2,
                                                        const encoder::value::ConstantValue& v3) const {
    storage_.metrics->change_chunk_count(chunk.encoding_state.encoding_type, EncodingType::kValuesGorilla);

    auto& encoder = storage_.variant_encoders.emplace_back();
    encoder.template construct<EncodingType::kValuesGorilla>(v1, v2, v3);
    chunk.encoding_state = EncodingState{.encoding_type = EncodingType::kValuesGorilla, .has_last_stalenan = false};
    chunk.encoder.external_index = storage_.variant_encoders.index_of(encoder);
  }

  PROMPP(inline) void switch_to_asc_integer_then_values_gorilla(chunk::DataChunk& chunk,
                                                                         encoder::value::AscIntegerEncoder<Reallocator>&& asc_int_encoder,
                                                                         double value) const {
    storage_.metrics->change_chunk_count(EncodingType::kAscInteger, EncodingType::kAscIntegerThenValuesGorilla);

    auto& encoder = storage_.variant_encoders.emplace_back();
    encoder.template construct<EncodingType::kAscIntegerThenValuesGorilla>(std::move(asc_int_encoder), value);
    chunk.encoding_state = EncodingState{.encoding_type = EncodingType::kAscIntegerThenValuesGorilla, .has_last_stalenan = false};
    chunk.encoder.external_index = storage_.variant_encoders.index_of(encoder);
  }
};

}  // namespace series_data
