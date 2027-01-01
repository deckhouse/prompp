#include "head_status.h"

#include <new>

#include "entrypoint/types/data_storage.h"
#include "entrypoint/types/lss.h"
#include "head/status.h"
#include "primitives/go_slice.h"

using entrypoint::types::DataStoragePtr;
using entrypoint::types::LssVariantPtr;

using LSSStatus = head::LSSStatus<PromPP::Primitives::Go::String, PromPP::Primitives::Go::Slice>;

extern "C" void prompp_get_head_series_counts(void* args, void* res) {
  struct Arguments {
    LssVariantPtr lss;
  };

  const auto in = static_cast<const Arguments*>(args);
  const auto& lss = std::get<entrypoint::types::QueryableEncodingBimap>(*in->lss);
  new (res) head::SeriesCounts(head::get_series_counts(lss));
}

extern "C" void prompp_get_head_lss_status(void* args, void* res) {
  struct Arguments {
    LssVariantPtr lss;
    size_t limit;
  };

  const auto in = static_cast<const Arguments*>(args);
  const auto& lss = std::get<entrypoint::types::QueryableEncodingBimap>(*in->lss);

  auto* out = new (res) LSSStatus();
  head::LSSStatusGetter<entrypoint::types::QueryableEncodingBimap, LSSStatus>{lss, in->limit}.get(*out);
}

extern "C" void prompp_get_head_data_storage_status(void* args, void* res) {
  struct Arguments {
    DataStoragePtr data_storage;
  };

  const auto in = static_cast<const Arguments*>(args);
  std::visit([res](const auto& data_storage) { new (res) head::DataStorageStatus(head::get_data_storage_status(data_storage)); }, *in->data_storage);
}

extern "C" void prompp_free_head_lss_status(void* args) { static_cast<LSSStatus*>(args)->~LSSStatus(); }
