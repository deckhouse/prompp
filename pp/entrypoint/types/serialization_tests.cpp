#include <gtest/gtest.h>

#include <barrier>
#include <iterator>
#include <span>
#include <thread>

#include "entrypoint/types/serialization.h"
#include "series_data/chunk_finalizer.h"
#include "series_data/decoder/traits.h"
#include "series_data/encoder.h"
#include "series_data/encoder/sample.h"
#include "series_data/querier/querier.h"

namespace {

using series_data::ChunkFinalizer;
using DataStorage = series_data::DataStorage<>;
using series_data::Encoder;
using series_data::decoder::DecodeIteratorSentinel;
using series_data::encoder::Sample;
using series_data::encoder::SampleList;
using series_data::querier::Querier;
using Query = series_data::querier::Query<BareBones::Vector<PromPP::Primitives::LabelSetID>>;

class SerializedDataGoFixture : public testing::Test {
 protected:
  DataStorage storage_;
  Encoder<> encoder_{storage_};
  Querier<> querier_{storage_};

  template <class Storage>
  [[nodiscard]] static SampleList decode_chunk(const entrypoint::types::SerializedDataGo<Storage>& data, uint32_t chunk_id) {
    SampleList decoded;
    std::ranges::copy(data.samples_iterator(chunk_id), DecodeIteratorSentinel{}, std::back_inserter(decoded));
    return decoded;
  }
};

TEST_F(SerializedDataGoFixture, EmptyQueriedChunkListProducesNoChunks) {
  // Arrange

  // Act
  entrypoint::types::SerializedDataGo data{storage_, {}, {}, {}};
  const auto refs = data.series_refs();

  // Assert
  EXPECT_EQ(0U, data.get_chunks_view().size());
  EXPECT_TRUE(refs.empty());
  EXPECT_EQ(nullptr, refs.data());
}

TEST_F(SerializedDataGoFixture, RoundTripsQueriedOpenChunk) {
  // Arrange
  encoder_.encode(0, 1, 1.0);
  encoder_.encode(0, 2, 2.0);
  encoder_.encode(0, 3, 3.0);
  encoder_.encode(0, 4, 4.0);
  encoder_.encode(0, 5, 5.0);

  const auto& queried_chunks = querier_.query(Query{.time_interval{.min = 1, .max = 5}, .label_set_ids = {0}});

  // Act
  entrypoint::types::SerializedDataGo data{storage_, queried_chunks, {}, {}};
  const auto refs = data.series_refs();
  const auto decoded = decode_chunk(data, 0);

  // Assert
  ASSERT_EQ(1U, data.get_chunks_view().size());
  ASSERT_EQ(1U, refs.size());
  EXPECT_EQ(0U, refs[0].series_id);
  EXPECT_EQ(0U, refs[0].chunk_ref);
  EXPECT_EQ((SampleList{{1, 1.0}, {2, 2.0}, {3, 3.0}, {4, 4.0}, {5, 5.0}}), decoded);
}

TEST_F(SerializedDataGoFixture, RoundTripsQueriedFinalizedChunk) {
  // Arrange
  encoder_.encode(0, 1, 1.0);
  encoder_.encode(0, 2, 2.0);
  encoder_.encode(0, 3, 3.0);
  encoder_.encode(0, 4, 4.0);
  encoder_.encode(0, 5, 5.0);
  ChunkFinalizer::finalize(storage_, 0, storage_.open_chunks[0]);

  encoder_.encode(0, 10, 10.0);

  const auto& queried_chunks = querier_.query(Query{.time_interval{.min = 1, .max = 5}, .label_set_ids = {0}});

  // Act
  entrypoint::types::SerializedDataGo data{storage_, queried_chunks, {}, {}};
  const auto refs = data.series_refs();
  const auto decoded = decode_chunk(data, 0);

  // Assert
  ASSERT_EQ(1U, data.get_chunks_view().size());
  ASSERT_EQ(1U, refs.size());
  EXPECT_EQ(0U, refs[0].series_id);
  EXPECT_EQ(0U, refs[0].chunk_ref);
  EXPECT_EQ((SampleList{{1, 1.0}, {2, 2.0}, {3, 3.0}, {4, 4.0}, {5, 5.0}}), decoded);
}

TEST_F(SerializedDataGoFixture, SeriesRefsPreserveOrderAndSkipEmptyChunks) {
  // Arrange
  encoder_.encode(2, 1, 21.0);
  ChunkFinalizer::finalize(storage_, 2, storage_.open_chunks[2]);
  encoder_.encode(2, 10, 22.0);

  encoder_.encode(0, 1, 1.0);

  series_data::querier::QueriedChunkList queried_chunks;
  queried_chunks.emplace_back(2, 0);
  queried_chunks.emplace_back(2);
  queried_chunks.emplace_back(1);  // The slot exists but has no data to serialize.
  queried_chunks.emplace_back(0);

  // Act
  entrypoint::types::SerializedDataGo data{storage_, queried_chunks, {}, {}};
  const auto refs = data.series_refs();
  const auto refs_again = data.series_refs();

  // Assert
  ASSERT_EQ(3U, data.get_chunks_view().size());
  ASSERT_EQ(2U, refs.size());
  EXPECT_EQ(refs.data(), refs_again.data());
  EXPECT_EQ(refs.size(), refs_again.size());
  EXPECT_EQ(2U, refs[0].series_id);
  ASSERT_EQ(0U, refs[0].chunk_ref);
  EXPECT_EQ(0U, refs[1].series_id);
  ASSERT_EQ(2U, refs[1].chunk_ref);
  EXPECT_EQ((SampleList{{1, 21.0}, {10, 22.0}}), decode_chunk(data, refs[0].chunk_ref));
  EXPECT_EQ((SampleList{{1, 1.0}}), decode_chunk(data, refs[1].chunk_ref));
}

TEST_F(SerializedDataGoFixture, ConcurrentReadersShareSeriesRefs) {
  // Arrange
  encoder_.encode(2, 1, 21.0);
  const auto& queried_chunks = querier_.query(Query{.time_interval{.min = 1, .max = 2}, .label_set_ids = {2}});
  entrypoint::types::SerializedDataGo data{storage_, queried_chunks, {}, {}};
  std::barrier start{2};
  std::span<const entrypoint::types::SeriesRef> worker_refs;

  // Act
  std::jthread reader([&] {
    start.arrive_and_wait();
    worker_refs = data.series_refs();
  });
  start.arrive_and_wait();
  const auto refs = data.series_refs();
  reader.join();

  // Assert
  ASSERT_EQ(1U, refs.size());
  ASSERT_EQ(refs.size(), worker_refs.size());
  EXPECT_EQ(refs.data(), worker_refs.data());
  EXPECT_EQ(2U, refs.front().series_id);
}

}  // namespace
