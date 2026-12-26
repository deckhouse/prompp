#pragma once

#include <cstddef>
#include <cstdint>
#include <memory>
#include <mutex>
#include <span>
#include <type_traits>
#include <variant>

#include "bare_bones/preprocess.h"
#include "entrypoint/types/data_storage.h"
#include "series_data/querier/querier.h"
#include "series_data/serialization/serialized_data.h"

namespace entrypoint::types {

struct SeriesRef {
  uint32_t series_id;
  uint32_t chunk_ref;
};

static_assert(std::is_trivial_v<SeriesRef> && std::is_standard_layout_v<SeriesRef>);
static_assert(sizeof(SeriesRef) == 2 * sizeof(uint32_t) && alignof(SeriesRef) == alignof(uint32_t));
static_assert(offsetof(SeriesRef, series_id) == 0 && offsetof(SeriesRef, chunk_ref) == sizeof(uint32_t));

template <class DataStorage>
class SerializedDataGo {
  using Reallocator = DataStorage::Reallocator;
  using SerializedData = series_data::serialization::SerializedData<Reallocator>;

 public:
  explicit SerializedDataGo(const DataStorage& storage, const series_data::querier::QueriedChunkList& queried_chunks)
      : data_{series_data::serialization::DataSerializer<DataStorage>{storage}.serialize(queried_chunks)} {}

  [[nodiscard]] PROMPP(inline) auto get_buffer_view() const noexcept { return data_view_.get_buffer_view(); }
  [[nodiscard]] PROMPP(inline) auto get_chunks_view() const noexcept { return data_view_.get_chunks_view(); }

  [[nodiscard]] std::span<const SeriesRef> series_refs() noexcept {
    if (data_view_.get_chunks_view().empty()) {
      return {};
    }

    // Go slices alias this array. Publish it once so concurrent callers cannot invalidate an earlier slice.
    std::call_once(series_refs_once_, [this] {
      std::size_t count = 0;
      data_view_.enumerate_series([&count](const auto&, auto) { ++count; });

      auto refs = std::make_unique_for_overwrite<SeriesRef[]>(count);
      std::size_t index = 0;
      data_view_.enumerate_series(
          [&](const auto& chunk, auto chunk_index) { refs[index++] = {.series_id = chunk.label_set_id, .chunk_ref = static_cast<uint32_t>(chunk_index)}; });
      series_refs_size_ = count;
      series_refs_ = std::move(refs);
    });

    return {series_refs_.get(), series_refs_size_};
  }

  [[nodiscard]] PROMPP(inline) auto iterator(uint32_t chunk_id) const noexcept { return data_view_.create_series_iterator(chunk_id); }

 private:
  SerializedData data_;
  series_data::serialization::SerializedDataView data_view_{data_};
  std::once_flag series_refs_once_;
  std::unique_ptr<SeriesRef[]> series_refs_;
  std::size_t series_refs_size_{};
};

using SerializedDataVariant = std::variant<SerializedDataGo<DataStorageWithArenas>, SerializedDataGo<DataStorageWithoutArenas>>;
using SerializedDataPtr = std::unique_ptr<SerializedDataVariant>;
using SerializedDataIterator = series_data::serialization::SerializedDataView::SeriesIterator;

static_assert(sizeof(SerializedDataPtr) == sizeof(void*));

}  // namespace entrypoint::types
