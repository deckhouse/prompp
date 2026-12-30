#include <gtest/gtest.h>

#include "series_data/decoder.h"
#include "series_data/encoder.h"
#include "series_data/outdated_chunk_merger.h"

namespace {

using BareBones::BitSequenceReader;
using BareBones::Encoding::Gorilla::STALE_NAN;
using DataStorage = series_data::DataStorage<>;
using series_data::Decoder;
using series_data::Encoder;
using series_data::OutdatedChunkMerger;
using series_data::chunk::DataChunk;
using FinalizedChunkList = DataStorage::FinalizedChunkList;
using series_data::encoder::BitSequenceWithItemsCount;
using series_data::encoder::Sample;
using series_data::encoder::SampleList;
using series_data::encoder::timestamp::TimestampDecoder;

template <uint8_t kSamplesPerChunkValue>
class OutdatedChunkMergerTrait {
 protected:
  struct EncodeSample {
    uint32_t ls_id{};
    Sample sample;
  };

  using ExpectedSampleList = BareBones::Vector<Sample>;
  using ExpectedListOfSampleList = BareBones::Vector<ExpectedSampleList>;

  DataStorage storage_;
  Encoder<DataStorage, kSamplesPerChunkValue> encoder_{storage_};
  OutdatedChunkMerger<decltype(encoder_)> merger_{encoder_};

  [[nodiscard]] const DataChunk& get_open_chunk(uint32_t ls_id) { return storage_.open_chunks[ls_id]; }

  [[nodiscard]] const FinalizedChunkList* get_finalized_chunks(uint32_t ls_id) const noexcept {
    if (const auto it = storage_.finalized_chunks.find(ls_id); it != storage_.finalized_chunks.end()) {
      return &it->second;
    }

    return nullptr;
  }

  void encode(std::initializer_list<EncodeSample> samples) {
    for (auto& sample : samples) {
      encoder_.encode(sample.ls_id, sample.sample.timestamp, sample.sample.value);
    }
  }

  PROMPP(inline) void encode_outdated(std::initializer_list<EncodeSample> samples) { encode(samples); }
};

class OutdatedBufferGrowthFixture : public OutdatedChunkMergerTrait<series_data::kSamplesPerChunkDefault>, public testing::Test {
 protected:
  static double value(int64_t timestamp) {
    // Alternate the sign and the lowest mantissa bit so every XOR spans 64 bits.
    return timestamp % 2 == 0 ? 1.0 : -0x1.0000000000001p+0;
  }

  static void append(Encoder<DataStorage>& encoder, int64_t first, int64_t last) {
    for (auto timestamp = first; timestamp >= last; --timestamp) {
      encoder.encode(0, timestamp, value(timestamp));
    }
  }

  static auto samples(int64_t first, int64_t last) {
    return std::views::iota(first, last + 1) |
           std::views::transform([](int64_t timestamp) { return Sample{.timestamp = timestamp, .value = value(timestamp)}; });
  }

  SampleList decode_series() const {
    SampleList result;
    Decoder::decode_series(storage_, 0, [&result](const Sample& sample) { result.emplace_back(sample); });
    return result;
  }
};

TEST_F(OutdatedBufferGrowthFixture, PreservesBothBatchesThroughMerge) {
  // Arrange
  encoder_.encode(0, 2049, value(2049));
  append(encoder_, 2048, 1089);
  ASSERT_EQ(8192U, storage_.outdated_chunks.at(0).allocated_memory());
  ASSERT_FALSE(encoder_.crossed_out_of_order_buffer_threshold());

  // Act
  append(encoder_, 1088, 1025);
  const auto first_size = storage_.outdated_chunks.at(0).allocated_memory();
  Encoder<DataStorage> no_growth_batch{storage_};
  append(no_growth_batch, 1024, 1024);
  const auto unchanged_size = storage_.outdated_chunks.at(0).allocated_memory();
  Encoder<DataStorage> second_batch{storage_};
  append(second_batch, 1023, 1);
  const auto& outdated = storage_.outdated_chunks.at(0);
  const auto second_size = outdated.allocated_memory();
  const auto decoded = Decoder::decode_outdated_chunk(outdated);
  merger_.merge();

  // Assert
  EXPECT_GT(first_size, 8192U);
  EXPECT_EQ(first_size, unchanged_size);
  EXPECT_GT(second_size, first_size);
  EXPECT_TRUE(encoder_.crossed_out_of_order_buffer_threshold());
  EXPECT_FALSE(no_growth_batch.crossed_out_of_order_buffer_threshold());
  EXPECT_FALSE(second_batch.crossed_out_of_order_buffer_threshold());
  EXPECT_TRUE(std::ranges::equal(samples(1, 2048) | std::views::reverse, decoded));
  EXPECT_TRUE(storage_.outdated_chunks.empty());
  EXPECT_TRUE(std::ranges::equal(samples(1, 2049), decode_series()));
}

TEST_F(OutdatedBufferGrowthFixture, NewBufferCrossesThresholdAgainAfterMerge) {
  // Arrange
  encoder_.encode(0, 2049, value(2049));
  append(encoder_, 2048, 1025);
  ASSERT_TRUE(encoder_.crossed_out_of_order_buffer_threshold());
  merger_.merge();

  // Act
  Encoder<DataStorage> next_batch{storage_};
  append(next_batch, 1024, 1);

  // Assert
  EXPECT_TRUE(next_batch.crossed_out_of_order_buffer_threshold());
}

TEST_F(OutdatedBufferGrowthFixture, InOrderChunksDoNotCrossOutOfOrderBufferThreshold) {
  // Arrange
  const auto expected = samples(1, series_data::kSamplesPerChunkDefault + 1);

  // Act
  for (const auto& sample : expected) {
    encoder_.encode(0, sample.timestamp, sample.value);
  }

  // Assert
  EXPECT_FALSE(encoder_.crossed_out_of_order_buffer_threshold());
  EXPECT_EQ(1U, storage_.chunks().finalized_chunk_count());
  EXPECT_TRUE(std::ranges::equal(expected, decode_series()));
}

class OutdatedChunkMergerInOpenConstantChunkFixture : public OutdatedChunkMergerTrait<series_data::kSamplesPerChunkDefault>,
                                                      public testing::TestWithParam<double> {};

TEST_P(OutdatedChunkMergerInOpenConstantChunkFixture, Test) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = GetParam()}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = GetParam()}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 0, .value = GetParam()},
          {.timestamp = 1, .value = GetParam()},
          {.timestamp = 2, .value = GetParam()},
          {.timestamp = 3, .value = GetParam()},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

INSTANTIATE_TEST_SUITE_P(Uint32ConstantChunk, OutdatedChunkMergerInOpenConstantChunkFixture, testing::Values(1.0));
INSTANTIATE_TEST_SUITE_P(DoubleConstantChunk, OutdatedChunkMergerInOpenConstantChunkFixture, testing::Values(1.1));
INSTANTIATE_TEST_SUITE_P(Float32ConstantChunk, OutdatedChunkMergerInOpenConstantChunkFixture, testing::Values(-1.0));

class OutdatedChunkMergerInOpenChunkFixture : public OutdatedChunkMergerTrait<series_data::kSamplesPerChunkDefault>, public testing::Test {};

TEST_F(OutdatedChunkMergerInOpenChunkFixture, MergeInTwoDoubleConstantsChunk) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 1.1}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 1.1}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 1.0}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 0, .value = 1.0},
          {.timestamp = 1, .value = 1.0},
          {.timestamp = 2, .value = 1.1},
          {.timestamp = 3, .value = 1.1},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

TEST_F(OutdatedChunkMergerInOpenChunkFixture, MergeInAscIntegerChunk) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 2.0}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 3.0}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 0, .value = 0.0},
          {.timestamp = 1, .value = 1.0},
          {.timestamp = 2, .value = 2.0},
          {.timestamp = 3, .value = 3.0},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

TEST_F(OutdatedChunkMergerInOpenChunkFixture, MergeInAscIntegerThenValueGorillaChunk) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 2.0}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 3.0}},
      {.ls_id = 0, .sample = {.timestamp = 4, .value = 4.1}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 0, .value = 0.0},
          {.timestamp = 1, .value = 1.0},
          {.timestamp = 2, .value = 2.0},
          {.timestamp = 3, .value = 3.0},
          {.timestamp = 4, .value = 4.1},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

TEST_F(OutdatedChunkMergerInOpenChunkFixture, MergeInValuesGorillaChunk) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.1}},
      {.ls_id = 1, .sample = {.timestamp = 1, .value = 1.1}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 2.1}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 3.1}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 0, .value = 0.0},
          {.timestamp = 1, .value = 1.1},
          {.timestamp = 2, .value = 2.1},
          {.timestamp = 3, .value = 3.1},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

TEST_F(OutdatedChunkMergerInOpenChunkFixture, MergeInGorillaChunk) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.1}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 2.1}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 3.1}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 0, .value = 0.0},
          {.timestamp = 1, .value = 1.1},
          {.timestamp = 2, .value = 2.1},
          {.timestamp = 3, .value = 3.1},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

class OutdatedChunkMergerInFinalizedConstantChunkFixture : public OutdatedChunkMergerTrait<4>, public testing::TestWithParam<double> {};

TEST_P(OutdatedChunkMergerInFinalizedConstantChunkFixture, Test) {
  // Arrange
  encode({{.ls_id = 0, .sample = {.timestamp = 1, .value = GetParam()}},
          {.ls_id = 0, .sample = {.timestamp = 3, .value = GetParam()}},
          {.ls_id = 0, .sample = {.timestamp = 5, .value = GetParam()}},
          {.ls_id = 0, .sample = {.timestamp = 7, .value = GetParam()}},
          {.ls_id = 0, .sample = {.timestamp = 9, .value = GetParam()}},
          {.ls_id = 0, .sample = {.timestamp = 11, .value = GetParam()}},
          {.ls_id = 0, .sample = {.timestamp = 13, .value = GetParam()}},
          {.ls_id = 0, .sample = {.timestamp = 15, .value = GetParam()}},
          {.ls_id = 0, .sample = {.timestamp = 17, .value = GetParam()}}});
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 8, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 5, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 9, .value = GetParam()}},
  });

  // Act
  merger_.merge();

  // Assert
  const auto finalized = get_finalized_chunks(0);
  ASSERT_NE(nullptr, finalized);
  EXPECT_TRUE(std::ranges::equal(
      ExpectedListOfSampleList{
          {
              {.timestamp = 0, .value = GetParam()},
              {.timestamp = 1, .value = GetParam()},
              {.timestamp = 3, .value = GetParam()},
              {.timestamp = 5, .value = GetParam()},
          },
          {
              {.timestamp = 7, .value = GetParam()},
              {.timestamp = 8, .value = GetParam()},
          },
          {
              {.timestamp = 9, .value = GetParam()},
              {.timestamp = 11, .value = GetParam()},
              {.timestamp = 13, .value = GetParam()},
              {.timestamp = 15, .value = GetParam()},
          },
          {
              {.timestamp = 17, .value = GetParam()},
          },
      },
      Decoder::decode_chunks(storage_, *finalized, get_open_chunk(0))));
}

INSTANTIATE_TEST_SUITE_P(Uint32ConstantChunk, OutdatedChunkMergerInFinalizedConstantChunkFixture, testing::Values(1.0));
INSTANTIATE_TEST_SUITE_P(DoubleConstantChunk, OutdatedChunkMergerInFinalizedConstantChunkFixture, testing::Values(1.1));
INSTANTIATE_TEST_SUITE_P(Float32ConstantChunk, OutdatedChunkMergerInFinalizedConstantChunkFixture, testing::Values(-1.0));

class OutdatedChunkMergerWithFinalizationFixture : public OutdatedChunkMergerTrait<4>, public testing::Test {};

TEST_F(OutdatedChunkMergerWithFinalizationFixture, UseFinlizedTimestampStreamAfterMerge) {
  // Arrange
  encode({{.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},

          {.ls_id = 1, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 1, .sample = {.timestamp = 2, .value = 1.0}},

          {.ls_id = 2, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 2, .sample = {.timestamp = 2, .value = 1.0}},
          {.ls_id = 2, .sample = {.timestamp = 3, .value = 1.0}},

          {.ls_id = 3, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 3, .sample = {.timestamp = 2, .value = 1.0}},
          {.ls_id = 3, .sample = {.timestamp = 3, .value = 1.0}},
          {.ls_id = 3, .sample = {.timestamp = 4, .value = 1.0}},

          {.ls_id = 4, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 4, .sample = {.timestamp = 2, .value = 1.0}},
          {.ls_id = 4, .sample = {.timestamp = 3, .value = 1.0}},
          {.ls_id = 4, .sample = {.timestamp = 4, .value = 1.0}},
          {.ls_id = 4, .sample = {.timestamp = 5, .value = 1.0}},

          {.ls_id = 5, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 5, .sample = {.timestamp = 2, .value = 1.0}},
          {.ls_id = 5, .sample = {.timestamp = 3, .value = 1.0}},
          {.ls_id = 5, .sample = {.timestamp = 4, .value = 1.0}}});
  encode_outdated({
      {.ls_id = 5, .sample = {.timestamp = 3, .value = 1.0}},
  });

  // Act
  merger_.merge();
  encode({
      {.ls_id = 5, .sample = {.timestamp = 5, .value = 1.0}},
  });

  // Assert
  const auto finalized = get_finalized_chunks(5);
  ASSERT_NE(nullptr, finalized);
  EXPECT_TRUE(std::ranges::equal(
      ExpectedListOfSampleList{
          {
              {.timestamp = 1, .value = 1.0},
              {.timestamp = 2, .value = 1.0},
              {.timestamp = 3, .value = 1.0},
              {.timestamp = 4, .value = 1.0},
          },
          {
              {.timestamp = 5, .value = 1.0},
          },
      },
      Decoder::decode_chunks(storage_, *finalized, get_open_chunk(5))));
}

// A series that holds data always keeps an initialized open chunk; the rationale is on
// OpenChunkContractTestFixture in encoder_tests.cpp. This covers the merge paths, which replace an open
// chunk (replace_open_chunk) and finalize a merged one.
class OutdatedChunkMergerOpenChunkContractFixture : public OutdatedChunkMergerWithFinalizationFixture {
 protected:
  void expect_open_chunk_initialized_for_every_finalized_series() const {
    for (const auto& [ls_id, _] : storage_.finalized_chunks) {
      EXPECT_FALSE(storage_.open_chunks[ls_id].is_empty()) << "ls_id " << ls_id << " has finalized chunks but no open chunk";
    }
  }
};

TEST_F(OutdatedChunkMergerOpenChunkContractFixture, MergingIntoAFinalizedChunkLeavesTheSeriesWithAnOpenChunk) {
  // Arrange
  encode({{.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 0, .sample = {.timestamp = 3, .value = 1.1}},
          {.ls_id = 0, .sample = {.timestamp = 5, .value = 1.1}},
          {.ls_id = 0, .sample = {.timestamp = 7, .value = 1.1}},
          {.ls_id = 0, .sample = {.timestamp = 9, .value = 1.1}},
          {.ls_id = 0, .sample = {.timestamp = 11, .value = 1.2}}});
  encode_outdated({{.ls_id = 0, .sample = {.timestamp = 0, .value = 1.0}}});

  // Act
  merger_.merge();

  // Assert
  ASSERT_NE(nullptr, get_finalized_chunks(0));
  expect_open_chunk_initialized_for_every_finalized_series();
  EXPECT_EQ((PromPP::Primitives::TimeInterval{.min = 0, .max = 11}), Decoder::get_time_interval(storage_));
}

TEST_F(OutdatedChunkMergerOpenChunkContractFixture, MergingIntoAnOpenChunkLeavesTheSeriesWithAnOpenChunk) {
  // Arrange
  encode({{.ls_id = 0, .sample = {.timestamp = 3, .value = 1.0}}, {.ls_id = 0, .sample = {.timestamp = 5, .value = 1.1}}});
  encode_outdated({{.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}}});

  // Act
  merger_.merge();

  // Assert
  EXPECT_EQ(nullptr, get_finalized_chunks(0));
  EXPECT_FALSE(get_open_chunk(0).is_empty());
  EXPECT_EQ((PromPP::Primitives::TimeInterval{.min = 1, .max = 5}), Decoder::get_time_interval(storage_));
}

class OutdatedChunkMergerInFinalizedChunkFixture : public OutdatedChunkMergerWithFinalizationFixture {};

TEST_F(OutdatedChunkMergerInFinalizedChunkFixture, MergeInTwoDoubleConstantsChunk) {
  // Arrange
  encode({{.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 0, .sample = {.timestamp = 3, .value = 1.1}},
          {.ls_id = 0, .sample = {.timestamp = 5, .value = 1.1}},
          {.ls_id = 0, .sample = {.timestamp = 7, .value = 1.1}},
          {.ls_id = 0, .sample = {.timestamp = 9, .value = 1.1}},
          {.ls_id = 0, .sample = {.timestamp = 11, .value = 1.2}}});
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 8, .value = 1.1}},
      {.ls_id = 0, .sample = {.timestamp = 5, .value = 1.1}},
      {.ls_id = 0, .sample = {.timestamp = 9, .value = 1.2}},
  });

  // Act
  merger_.merge();

  // Assert
  const auto finalized = get_finalized_chunks(0);
  ASSERT_NE(nullptr, finalized);
  EXPECT_TRUE(std::ranges::equal(
      ExpectedListOfSampleList{
          {
              {.timestamp = 0, .value = 1.0},
              {.timestamp = 1, .value = 1.0},
              {.timestamp = 3, .value = 1.1},
              {.timestamp = 5, .value = 1.1},
          },
          {
              {.timestamp = 7, .value = 1.1},
              {.timestamp = 8, .value = 1.1},
          },
          {
              {.timestamp = 9, .value = 1.2},
              {.timestamp = 11, .value = 1.2},
          },
      },
      Decoder::decode_chunks(storage_, *finalized, get_open_chunk(0))));
}

TEST_F(OutdatedChunkMergerInFinalizedChunkFixture, MergeInAscIntegerChunk) {
  // Arrange
  encode({{.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 0, .sample = {.timestamp = 3, .value = 3.0}},
          {.ls_id = 0, .sample = {.timestamp = 5, .value = 5.0}},
          {.ls_id = 0, .sample = {.timestamp = 7, .value = 7.0}},
          {.ls_id = 0, .sample = {.timestamp = 9, .value = 9.0}},
          {.ls_id = 0, .sample = {.timestamp = 11, .value = 11.0}}});
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
      {.ls_id = 0, .sample = {.timestamp = 8, .value = 8.0}},
      {.ls_id = 0, .sample = {.timestamp = 5, .value = 5.0}},
      {.ls_id = 0, .sample = {.timestamp = 9, .value = 9.0}},
  });

  // Act
  merger_.merge();

  // Assert
  const auto finalized = get_finalized_chunks(0);
  ASSERT_NE(nullptr, finalized);
  EXPECT_TRUE(std::ranges::equal(
      ExpectedListOfSampleList{
          {
              {.timestamp = 0, .value = 0.0},
              {.timestamp = 1, .value = 1.0},
              {.timestamp = 3, .value = 3.0},
              {.timestamp = 5, .value = 5.0},
          },
          {
              {.timestamp = 7, .value = 7.0},
              {.timestamp = 8, .value = 8.0},
          },
          {
              {.timestamp = 9, .value = 9.0},
              {.timestamp = 11, .value = 11.0},
          },
      },
      Decoder::decode_chunks(storage_, *finalized, get_open_chunk(0))));
}

TEST_F(OutdatedChunkMergerInFinalizedChunkFixture, MergeInAscIntegerThenValuesGorillaChunk) {
  // Arrange
  encode({{.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 0, .sample = {.timestamp = 3, .value = 3.0}},
          {.ls_id = 0, .sample = {.timestamp = 5, .value = 5.0}},
          {.ls_id = 0, .sample = {.timestamp = 7, .value = 7.1}},
          {.ls_id = 0, .sample = {.timestamp = 9, .value = 9.0}},
          {.ls_id = 0, .sample = {.timestamp = 11, .value = 11.0}}});
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
      {.ls_id = 0, .sample = {.timestamp = 8, .value = 8.0}},
      {.ls_id = 0, .sample = {.timestamp = 5, .value = 5.0}},
      {.ls_id = 0, .sample = {.timestamp = 9, .value = 9.0}},
  });

  // Act
  merger_.merge();

  // Assert
  const auto finalized = get_finalized_chunks(0);
  ASSERT_NE(nullptr, finalized);
  EXPECT_TRUE(std::ranges::equal(
      ExpectedListOfSampleList{
          {
              {.timestamp = 0, .value = 0.0},
              {.timestamp = 1, .value = 1.0},
              {.timestamp = 3, .value = 3.0},
              {.timestamp = 5, .value = 5.0},
          },
          {
              {.timestamp = 7, .value = 7.1},
              {.timestamp = 8, .value = 8.0},
          },
          {
              {.timestamp = 9, .value = 9.0},
              {.timestamp = 11, .value = 11.0},
          },
      },
      Decoder::decode_chunks(storage_, *finalized, get_open_chunk(0))));
}

TEST_F(OutdatedChunkMergerInFinalizedChunkFixture, MergeInValuesGorillaChunk) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.1}},
      {.ls_id = 1, .sample = {.timestamp = 1, .value = 1.1}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 2.1}},
      {.ls_id = 1, .sample = {.timestamp = 2, .value = 2.1}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 3.1}},
      {.ls_id = 1, .sample = {.timestamp = 3, .value = 3.1}},
      {.ls_id = 0, .sample = {.timestamp = 4, .value = 4.1}},
      {.ls_id = 1, .sample = {.timestamp = 4, .value = 4.1}},
      {.ls_id = 0, .sample = {.timestamp = 5, .value = 5.1}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
  });

  // Act
  merger_.merge();

  // Assert
  const auto finalized = get_finalized_chunks(0);
  ASSERT_NE(nullptr, finalized);
  EXPECT_TRUE(std::ranges::equal(
      ExpectedListOfSampleList{
          {
              {.timestamp = 0, .value = 0.0},
              {.timestamp = 1, .value = 1.1},
              {.timestamp = 2, .value = 2.1},
              {.timestamp = 3, .value = 3.1},
          },
          {
              {.timestamp = 4, .value = 4.1},
          },
          {
              {.timestamp = 5, .value = 5.1},
          },
      },
      Decoder::decode_chunks(storage_, *finalized, get_open_chunk(0))));
}

TEST_F(OutdatedChunkMergerInFinalizedChunkFixture, MergeInGorillaChunk) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.1}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 2.1}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 3.1}},
      {.ls_id = 0, .sample = {.timestamp = 4, .value = 4.1}},
      {.ls_id = 0, .sample = {.timestamp = 5, .value = 5.1}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
  });

  // Act
  merger_.merge();

  // Assert
  const auto finalized = get_finalized_chunks(0);
  ASSERT_NE(nullptr, finalized);
  EXPECT_TRUE(std::ranges::equal(
      ExpectedListOfSampleList{
          {
              {.timestamp = 0, .value = 0.0},
              {.timestamp = 1, .value = 1.1},
              {.timestamp = 2, .value = 2.1},
              {.timestamp = 3, .value = 3.1},
          },
          {
              {.timestamp = 4, .value = 4.1},
          },
          {
              {.timestamp = 5, .value = 5.1},
          },
      },
      Decoder::decode_chunks(storage_, *finalized, get_open_chunk(0))));
}

TEST_F(OutdatedChunkMergerInFinalizedChunkFixture, MergeInChunkWithFinalizedTimestampStream) {
  // Arrange
  encode({{.ls_id = 2, .sample = {.timestamp = 3, .value = 1.0}},

          {.ls_id = 0, .sample = {.timestamp = 2, .value = 1.0}},
          {.ls_id = 1, .sample = {.timestamp = 2, .value = 1.0}},

          {.ls_id = 1, .sample = {.timestamp = 1, .value = 1.0}},

          {.ls_id = 0, .sample = {.timestamp = 3, .value = 1.0}},
          {.ls_id = 1, .sample = {.timestamp = 3, .value = 1.0}},

          {.ls_id = 0, .sample = {.timestamp = 4, .value = 1.0}},
          {.ls_id = 1, .sample = {.timestamp = 4, .value = 1.0}},

          {.ls_id = 0, .sample = {.timestamp = 5, .value = 1.0}},
          {.ls_id = 1, .sample = {.timestamp = 5, .value = 1.0}},

          {.ls_id = 0, .sample = {.timestamp = 6, .value = 1.0}}});

  // Act
  merger_.merge();
  encode({{.ls_id = 1, .sample = {.timestamp = 6, .value = 1.0}}});

  // Assert
  const auto finalized = get_finalized_chunks(1);
  ASSERT_NE(nullptr, finalized);
  EXPECT_TRUE(std::ranges::equal(
      ExpectedListOfSampleList{
          {
              {.timestamp = 1, .value = 1.0},
              {.timestamp = 2, .value = 1.0},
              {.timestamp = 3, .value = 1.0},
              {.timestamp = 4, .value = 1.0},
          },
          {
              {.timestamp = 5, .value = 1.0},
              {.timestamp = 6, .value = 1.0},
          },
      },
      Decoder::decode_chunks(storage_, *finalized, get_open_chunk(1))));
}

TEST_F(OutdatedChunkMergerInFinalizedChunkFixture, UseFinlizedTimestampStreamAfterMerge) {
  // Arrange
  encode({{.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},

          {.ls_id = 1, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 1, .sample = {.timestamp = 2, .value = 1.0}},

          {.ls_id = 2, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 2, .sample = {.timestamp = 2, .value = 1.0}},
          {.ls_id = 2, .sample = {.timestamp = 3, .value = 1.0}},

          {.ls_id = 3, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 3, .sample = {.timestamp = 2, .value = 1.0}},
          {.ls_id = 3, .sample = {.timestamp = 3, .value = 1.0}},
          {.ls_id = 3, .sample = {.timestamp = 4, .value = 1.0}},

          {.ls_id = 4, .sample = {.timestamp = 1, .value = 1.0}},
          {.ls_id = 4, .sample = {.timestamp = 2, .value = 1.0}},
          {.ls_id = 4, .sample = {.timestamp = 3, .value = 1.0}},
          {.ls_id = 4, .sample = {.timestamp = 4, .value = 1.0}},
          {.ls_id = 4, .sample = {.timestamp = 5, .value = 1.0}}});
  encode_outdated({
      {.ls_id = 4, .sample = {.timestamp = 4, .value = 1.0}},
  });

  // Act
  merger_.merge();

  // Assert
  const auto finalized = get_finalized_chunks(4);
  ASSERT_NE(nullptr, finalized);
  EXPECT_TRUE(std::ranges::equal(
      ExpectedListOfSampleList{
          {
              {.timestamp = 1, .value = 1.0},
              {.timestamp = 2, .value = 1.0},
              {.timestamp = 3, .value = 1.0},
              {.timestamp = 4, .value = 1.0},
          },
          {
              {.timestamp = 5, .value = 1.0},
          },
      },
      Decoder::decode_chunks(storage_, *finalized, get_open_chunk(4))));
}

class OutdatedChunkMergerFixture : public OutdatedChunkMergerTrait<series_data::kSamplesPerChunkDefault>, public testing::Test {};

TEST_F(OutdatedChunkMergerFixture, UseLastValueForSameTimestampInOutdatedChunk) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.1}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 2.1}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 3.1}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.1}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.2}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 0.0}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 0, .value = 0.1},
          {.timestamp = 1, .value = 1.1},
          {.timestamp = 2, .value = 2.1},
          {.timestamp = 3, .value = 3.1},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

// The merge rewrites the chunks of a series, so the Unloader must not apply a snapshot taken before it.
TEST_F(OutdatedChunkMergerFixture, PinsOnlyMergedSeries) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 1.0}},
      {.ls_id = 1, .sample = {.timestamp = 1, .value = 1.0}},
      {.ls_id = 1, .sample = {.timestamp = 3, .value = 1.0}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 1.0}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(storage_.pinned_series_bitmap.is_set(0));
  EXPECT_FALSE(storage_.pinned_series_bitmap.is_set(1));
}

// The Loader merges the outdated samples of an unloaded series when it loads the series back.
TEST_F(OutdatedChunkMergerFixture, SkipsUnloadedSeries) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 1.0}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 1.0}},
  });
  storage_.unloaded_series_bitmap.set(0);

  // Act
  merger_.merge();

  // Assert
  EXPECT_FALSE(storage_.pinned_series_bitmap.is_set(0));
  EXPECT_TRUE(storage_.outdated_chunks.contains(0));
}

class OutdatedChunkMergerInOpenConstantChunkWithStalenanFixture : public OutdatedChunkMergerTrait<series_data::kSamplesPerChunkDefault>,
                                                                  public testing::TestWithParam<double> {};

TEST_P(OutdatedChunkMergerInOpenConstantChunkWithStalenanFixture, Test) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = STALE_NAN}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = GetParam()}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 0, .value = GetParam()},
          {.timestamp = 1, .value = GetParam()},
          {.timestamp = 2, .value = GetParam()},
          {.timestamp = 3, .value = STALE_NAN},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

INSTANTIATE_TEST_SUITE_P(Uint32ConstantChunk, OutdatedChunkMergerInOpenConstantChunkWithStalenanFixture, testing::Values(1.0));
INSTANTIATE_TEST_SUITE_P(DoubleConstantChunk, OutdatedChunkMergerInOpenConstantChunkWithStalenanFixture, testing::Values(1.1));
INSTANTIATE_TEST_SUITE_P(Float32ConstantChunk, OutdatedChunkMergerInOpenConstantChunkWithStalenanFixture, testing::Values(-1.0));

class OutdatedChunkMergerInOpenChunkWithStalenanFixture : public OutdatedChunkMergerTrait<series_data::kSamplesPerChunkDefault>, public testing::Test {};

TEST_F(OutdatedChunkMergerInOpenChunkWithStalenanFixture, MergeInTwoDoubleConstantsChunk) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 1.1}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 1.1}},
      {.ls_id = 0, .sample = {.timestamp = 4, .value = STALE_NAN}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 0, .value = 1.0}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 0, .value = 1.0},
          {.timestamp = 1, .value = 1.0},
          {.timestamp = 2, .value = 1.1},
          {.timestamp = 3, .value = 1.1},
          {.timestamp = 4, .value = STALE_NAN},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

class OutdatedChunkMergerInOpenConstantChunkWithOutdatedStalenanFixture : public OutdatedChunkMergerInOpenConstantChunkWithStalenanFixture {};

TEST_P(OutdatedChunkMergerInOpenConstantChunkWithOutdatedStalenanFixture, Test) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 5, .value = GetParam()}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 3, .value = STALE_NAN}},
      {.ls_id = 0, .sample = {.timestamp = 4, .value = STALE_NAN}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 1, .value = GetParam()},
          {.timestamp = 2, .value = GetParam()},
          {.timestamp = 5, .value = GetParam()},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

INSTANTIATE_TEST_SUITE_P(Uint32ConstantChunk, OutdatedChunkMergerInOpenConstantChunkWithOutdatedStalenanFixture, testing::Values(1.0));
INSTANTIATE_TEST_SUITE_P(DoubleConstantChunk, OutdatedChunkMergerInOpenConstantChunkWithOutdatedStalenanFixture, testing::Values(1.1));
INSTANTIATE_TEST_SUITE_P(Float32ConstantChunk, OutdatedChunkMergerInOpenConstantChunkWithOutdatedStalenanFixture, testing::Values(-1.0));

class OutdatedChunkMergerInOpenConstantChunkWithDuplicatedStalenanFixture : public OutdatedChunkMergerInOpenConstantChunkWithStalenanFixture {};

TEST_P(OutdatedChunkMergerInOpenConstantChunkWithDuplicatedStalenanFixture, Test) {
  // Arrange
  encode({
      {.ls_id = 0, .sample = {.timestamp = 1, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 2, .value = GetParam()}},
      {.ls_id = 0, .sample = {.timestamp = 3, .value = GetParam()}},
  });
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 3, .value = STALE_NAN}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 1, .value = GetParam()},
          {.timestamp = 2, .value = GetParam()},
          {.timestamp = 3, .value = GetParam()},
      },
      Decoder::decode_chunk<DataChunk::Type::kOpen>(storage_, get_open_chunk(0))));
}

INSTANTIATE_TEST_SUITE_P(Uint32ConstantChunk, OutdatedChunkMergerInOpenConstantChunkWithDuplicatedStalenanFixture, testing::Values(1.0));
INSTANTIATE_TEST_SUITE_P(DoubleConstantChunk, OutdatedChunkMergerInOpenConstantChunkWithDuplicatedStalenanFixture, testing::Values(1.1));
INSTANTIATE_TEST_SUITE_P(Float32ConstantChunk, OutdatedChunkMergerInOpenConstantChunkWithDuplicatedStalenanFixture, testing::Values(-1.0));

class OutdatedChunkMergerCornerCasesFixture : public OutdatedChunkMergerTrait<4>, public testing::Test {
 protected:
  [[nodiscard]] SampleList decode_series(uint32_t ls_id) {
    SampleList result;
    Decoder::decode_series(storage_, ls_id, [&result](const Sample& sample) { result.emplace_back(sample); });
    return result;
  }
};

// Regression: all outdated samples belong to an early finalized chunk, so the samples span
// becomes empty after merging into it while there are still finalized chunks left to iterate.
// merge_outdated_samples_in_finalized_chunks must stop instead of dereferencing samples.front()
// on the empty span (heap-buffer-overflow reported by ASan in production heads).
TEST_F(OutdatedChunkMergerCornerCasesFixture, DoesNotReadPastEndOfSamples) {
  // Arrange
  // 9 in-order samples produce 2 finalized chunks ({2,4,6,8}, {10,12,14,16})
  // plus an open chunk ({18}); kSamplesPerChunk == 4.
  encode({
      {.ls_id = 0, .sample = {.timestamp = 2, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 4, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 6, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 8, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 10, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 12, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 14, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 16, .value = 1.0}},
      {.ls_id = 0, .sample = {.timestamp = 18, .value = 1.0}},
  });
  // A single outdated sample that lands only in the first finalized chunk (timestamp < 10).
  encode_outdated({
      {.ls_id = 0, .sample = {.timestamp = 3, .value = 1.0}},
  });

  // Act
  merger_.merge();

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 2, .value = 1.0},
          {.timestamp = 3, .value = 1.0},
          {.timestamp = 4, .value = 1.0},
          {.timestamp = 6, .value = 1.0},
          {.timestamp = 8, .value = 1.0},
          {.timestamp = 10, .value = 1.0},
          {.timestamp = 12, .value = 1.0},
          {.timestamp = 14, .value = 1.0},
          {.timestamp = 16, .value = 1.0},
          {.timestamp = 18, .value = 1.0},
      },
      decode_series(0)));
}

TEST_F(OutdatedChunkMergerCornerCasesFixture, FinalizeSharedStateWithChildsAtMerge) {
  // Arrange
  encoder_.encode(0, 10, 1.0);
  encoder_.encode(1, 10, 1.0);
  encoder_.encode(0, 20, 1.0);

  encoder_.encode(2, 1, 1.0);
  encoder_.encode(2, 2, 1.0);
  encoder_.encode(2, 3, 1.0);
  encoder_.encode(2, 4, 1.0);
  encoder_.encode(2, 30, 1.0);
  encoder_.encode(2, 10, 1.0);

  merger_.merge();

  // Act
  encoder_.encode(1, 20, 1.0);
  encoder_.encode(0, 30, 1.0);
  encoder_.encode(1, 30, 1.0);

  // Assert
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 10, .value = 1.0},
          {.timestamp = 20, .value = 1.0},
          {.timestamp = 30, .value = 1.0},
      },
      decode_series(0)));
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 10, .value = 1.0},
          {.timestamp = 20, .value = 1.0},
          {.timestamp = 30, .value = 1.0},
      },
      decode_series(1)));
  EXPECT_TRUE(std::ranges::equal(
      ExpectedSampleList{
          {.timestamp = 1, .value = 1.0},
          {.timestamp = 2, .value = 1.0},
          {.timestamp = 3, .value = 1.0},
          {.timestamp = 4, .value = 1.0},
          {.timestamp = 10, .value = 1.0},
          {.timestamp = 30, .value = 1.0},
      },
      decode_series(2)));
}

}  // namespace