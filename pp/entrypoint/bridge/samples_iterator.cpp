#include "samples_iterator.h"

#include "entrypoint/types/serialization.h"

extern "C" void prompp_series_data_serialization_serialized_data_samples_iterator_ctor(void* args) {
  struct Arguments {
    entrypoint::types::SamplesIterator* iterator;
    entrypoint::types::SerializedDataPtr serialized_data;
    uint32_t chunk_ref;
  };

  const auto in = static_cast<Arguments*>(args);
  std::visit([in](auto& serialized_data) { std::construct_at(in->iterator, serialized_data.samples_iterator(in->chunk_ref)); }, *in->serialized_data);
}

extern "C" void prompp_series_data_serialization_serialized_data_samples_iterator_next(void* iterator) {
  using series_data::decoder::DecodeIteratorSentinel;

  ++(*static_cast<entrypoint::types::SamplesIterator*>(iterator));
}

extern "C" void prompp_series_data_serialization_serialized_data_samples_iterator_seek(void* args) {
  using series_data::decoder::DecodeIteratorSentinel;

  struct Arguments {
    entrypoint::types::SamplesIterator* iterator;
    int64_t target_timestamp;
  };

  const Arguments* in = static_cast<Arguments*>(args);
  in->iterator->seek_to(in->target_timestamp);
}

extern "C" void prompp_series_data_serialization_serialized_data_samples_iterator_reset(void* args) {
  struct Arguments {
    entrypoint::types::SamplesIterator* iterator;
    entrypoint::types::SerializedDataPtr serialized_data;
    uint32_t chunk_ref;
  };

  const Arguments* in = static_cast<Arguments*>(args);
  std::visit([in](auto& serialized_data) { *in->iterator = serialized_data.samples_iterator(in->chunk_ref); }, *in->serialized_data);
}

// A sequential range scan paid one bridge call per point. Fill only the
// caller's bounded, pointer-free scratch. Never retain a Go address. Leave
// the iterator at its last returned point so At and the next call agree.
extern "C" void prompp_series_data_serialization_serialized_data_samples_iterator_read_floats(void* args) {
  // Mirror seriesDataSerializedRead in pp/go/cppbridge/entrypoint.go.
  // The caller supplies a zero count and caps each call at 64 points.
  // Capacity counts Point objects, not bytes. Copy the original doubles
  // so the downstream PromQL code can still distinguish stale NaNs.
  struct Point {
    int64_t timestamp;
    double value;
  };
  struct Request {
    entrypoint::types::SamplesIterator* iterator;
    Point* dst;
    int64_t maxt;
    uint32_t capacity;
    uint32_t count;
  };
  static_assert(sizeof(Point) == 16 && offsetof(Point, value) == 8);
  static_assert(sizeof(Request) == 32 && offsetof(Request, count) == 28);
  auto& r = *static_cast<Request*>(args);
  auto& it = *r.iterator;
  using series_data::decoder::DecodeIteratorSentinel;
  // ChunkIterator.PromPPReadFloats calls Next before each batch, including
  // the first. Incrementing here after filling the last slot would skip
  // the first sample of the next batch. Only a short read can stop at the
  // sentinel or beyond the inclusive maxt, and Go treats it as terminal.
  while (it != DecodeIteratorSentinel{} && it->timestamp <= r.maxt && r.count < r.capacity) {
    r.dst[r.count++] = {it->timestamp, it->value};
    if (r.count == r.capacity) {
      break;
    }
    ++it;
  }
}
