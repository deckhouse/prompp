#include "series_data_encoder.h"

#include "entrypoint/types/data_storage.h"
#include "prometheus/relabeler.h"
#include "series_data/encoder.h"
#include "series_data/outdated_chunk_merger.h"

extern "C" void prompp_series_data_encoder_encode(void* args) {
  struct Arguments {
    entrypoint::types::DataStoragePtr data_storage;
    uint32_t series_id;
    int64_t timestamp;
    double value;
  };

  const auto* in = static_cast<Arguments*>(args);
  std::visit(
      [in](auto& storage) {
        [[maybe_unused]] const auto arena_guard = storage.thread_arena_guard();
        series_data::Encoder{storage}.encode(in->series_id, in->timestamp, in->value);
      },
      *in->data_storage);
}

extern "C" void prompp_series_data_encoder_encode_inner_series_slice(void* args) {
  struct Arguments {
    entrypoint::types::DataStoragePtr data_storage;
    PromPP::Primitives::Go::SliceView<PromPP::Prometheus::Relabel::InnerSeries> inner_series_slice;
    bool crossed_threshold;
  };

  auto* inout = static_cast<Arguments*>(args);
  inout->crossed_threshold = std::visit(
      [inout](auto& storage) {
        [[maybe_unused]] const auto arena_guard = storage.thread_arena_guard();
        series_data::Encoder encoder{storage};

        std::ranges::for_each(inout->inner_series_slice, [&](const PromPP::Prometheus::Relabel::InnerSeries& inner_series) {
          if (inner_series.size() == 0) {
            return;
          }

          std::ranges::for_each(inner_series.data(), [&](const PromPP::Prometheus::Relabel::InnerSerie& inner_serie) {
            encoder.encode(inner_serie.ls_id, inner_serie.sample.timestamp(), inner_serie.sample.value());
          });
        });
        return encoder.crossed_out_of_order_buffer_threshold();
      },
      *inout->data_storage);
}

extern "C" void prompp_series_data_encoder_merge_out_of_order_chunks(void* args) {
  struct Arguments {
    entrypoint::types::DataStoragePtr data_storage;
  };

  const auto in = static_cast<Arguments*>(args);
  std::visit(
      [](auto& storage) {
        [[maybe_unused]] const auto arena_guard = storage.thread_arena_guard();
        series_data::Encoder encoder{storage};
        series_data::OutdatedChunkMerger{encoder}.merge();
      },
      *in->data_storage);
}
