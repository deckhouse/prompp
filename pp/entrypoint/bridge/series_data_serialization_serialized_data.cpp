#include "series_data_serialization_serialized_data.h"

#include <cstddef>
#include <variant>

#include "entrypoint/types/serialized_data.h"

extern "C" void prompp_series_data_serialization_serialized_data_series_refs(void* args, void* res) {
  struct Arguments {
    entrypoint::types::SerializedDataPtr serialized_data;
  };

  struct Result {
    const entrypoint::types::SeriesRef* refs;
    std::size_t size;
  };
  static_assert(sizeof(Result) == 2 * sizeof(void*) && alignof(Result) == alignof(void*));
  static_assert(offsetof(Result, refs) == 0 && offsetof(Result, size) == sizeof(void*));

  const auto in = static_cast<const Arguments*>(args);
  const auto refs = std::visit([](auto& data) { return data.series_refs(); }, *in->serialized_data);
  new (res) Result{.refs = refs.data(), .size = refs.size()};
}

extern "C" void prompp_series_data_serialization_serialized_data_iterator_ctor(void* args) {
  struct Arguments {
    entrypoint::types::SerializedDataIterator* iterator;
    entrypoint::types::SerializedDataPtr serialized_data;
    uint32_t chunk_ref;
  };

  const auto in = static_cast<Arguments*>(args);
  std::visit([in](const auto& serialized_data) { new (in->iterator) entrypoint::types::SerializedDataIterator(serialized_data.iterator(in->chunk_ref)); },
             *in->serialized_data);
}

extern "C" void prompp_series_data_serialization_serialized_data_iterator_next(void* iterator) {
  using series_data::decoder::DecodeIteratorSentinel;

  ++(*static_cast<entrypoint::types::SerializedDataIterator*>(iterator));
}

extern "C" void prompp_series_data_serialization_serialized_data_iterator_seek(void* args) {
  using series_data::decoder::DecodeIteratorSentinel;

  struct Arguments {
    entrypoint::types::SerializedDataIterator* iterator;
    int64_t target_timestamp;
  };

  const Arguments* in = static_cast<Arguments*>(args);
  in->iterator->seek_to(in->target_timestamp);
}

extern "C" void prompp_series_data_serialization_serialized_data_iterator_reset(void* args) {
  struct Arguments {
    entrypoint::types::SerializedDataIterator* iterator;
    entrypoint::types::SerializedDataPtr serialized_data;
    uint32_t chunk_ref;
  };

  const Arguments* in = static_cast<Arguments*>(args);
  std::visit([in](const auto& serialized_data) { in->iterator->reset(serialized_data.get_buffer_view(), serialized_data.get_chunks_view(), in->chunk_ref); },
             *in->serialized_data);
}

extern "C" void prompp_series_data_serialization_serialized_data_dtor(void* args) {
  struct Arguments {
    entrypoint::types::SerializedDataPtr serialized_data;
  };

  static_cast<Arguments*>(args)->~Arguments();
}