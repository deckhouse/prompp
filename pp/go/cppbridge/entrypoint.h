#define Sizeof_SizeT sizeof(size_t)
#define Sizeof_StdVector 24
#define Sizeof_BareBonesVector 16
#define Sizeof_RoaringBitset 40
#define Sizeof_TimeInterval 16
#define Sizeof_InnerSeries (Sizeof_SizeT + Sizeof_BareBonesVector + Sizeof_RoaringBitset + Sizeof_TimeInterval)
#define Sizeof_GoLabels 16

#define Sizeof_SerializedDataSamplesIterator 152
#define Sizeof_SerializedDataAggregationIterator 208
#define Sizeof_MultiSeriesDecodeIterator 48

#define Sizeof_MetricsIterator 24

#define Sizeof_SegmentSamplesStorage 80
#define Sizeof_RemoteWriteMessageEncoder 32
#define Sizeof_SegmentSamplesStorageListIterator 56
#pragma once

#ifndef __cplusplus
#  include <stdbool.h>
#endif

typedef struct {
  bool scraper_validate_utf_per_token;
  bool skip_no_samples_series;
} PromppFeatures;
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Create a aggregation iterator for corresponding chunk_ref.
 *
 * @param args {
 *     serializedData uintptr // pointer to serialized data.
 *     chunk_ref uint32 // inner chunk id.
 * }
 *
 */
void prompp_series_data_serialization_serialized_data_aggregation_iterator_ctor(void* args);

/**
 * @brief Advance aggregation iterator.
 *
 * @param iterator uintptr // pointer to aggregation iterator
 *
 */
void prompp_series_data_serialization_serialized_data_aggregation_iterator_next(void* iterator);

/**
 * @brief Reset a aggregation iterator for corresponding chunk_ref.
 *
 * @param args {
 *     serializedData uintptr // pointer to serialized data.
 *     iterator uintptr // pointer to aggregation iterator
 *     chunkRef uint32 // inner chunk id.
 * }
 *
 */
void prompp_series_data_serialization_serialized_data_aggregation_iterator_reset(void* args);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Free memory allocated for response as []byte
 *
 * @param args *[]byte
 */
void prompp_free_bytes(void* args);

/**
 * @brief Return information about using memory by core
 *
 * @param res {
 *   in_use uint64 // bytes in use
 * }
 */
void prompp_mem_info(void* res);

/**
 * @brief Dump jemalloc memory profile to file
 *
 * @param args {
 *     filename string
 * }
 * @param res {
 *     int error
 * }
 */
void prompp_dump_memory_profile(void* args, void* res);

#ifdef __cplusplus
}
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Initialize C++ feature flags
 *
 * @param args {
 *     features PromppFeatures
 * }
 */
void prompp_feature_flags_initialize(void* args);

#ifdef __cplusplus
}
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Return head status
 *
 * @param args {
 *     status struct {...} // status returned by prompp_get_head_status
 * }
 *
 */
void prompp_free_head_status(void* args);

/**
 * @brief Return head status from lss.
 *
 * @param args {
 *     lss         uintptr      // pointer to constructed lss
 *     limit       int          // statistics limit
 * }
 *
 * @param res {
 *     status struct {          // head status
 *          label_value_count_by_label_name []struct {
 *              name string
 *              count uint32
 *          }
 *          series_count_by_metric_name []struct {
 *              name string
 *              count uint32
 *          }
 *          memory_in_bytes_by_label_name []struct {
 *              name string
 *              size uint32
 *          }
 *          series_count_by_label_value_pair [] struct {
 *              name string
 *              value string
 *              count uint32
 *          }
 *          num_series      uint32
 *          num_label_pairs uint32
 *     }
 * }
 */
void prompp_get_head_status_lss(void* args, void* res);

/**
 * @brief Return head status from lss.
 *
 * @param args {
 *     dataStorage uintptr      // pointer to constructed data storage
 * }
 *
 * @param res {
 *     status struct {          // head status
 *          time_interval struct {
 *              min int64
 *              max int64
 *          }
 *          chunk_count     uint32
 *     }
 * }
 */
void prompp_get_head_status_data_storage(void* args, void* res);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

#include <stdint.h>

/**
 * @brief Construct a new Head WAL encoder
 *
 * @param args {
 *     shardID            uint16  // shard number
 *     logShards          uint8   // logarithm to the base 2 of total shards count
 *.    lss                uintptr // pointer to lss
 * }
 * @param res {
 *     encoder uintptr // pointer to constructed encoder
 * }
 */
void prompp_head_wal_encoder_ctor(void* args, void* res);

/**
 * @brief Create encoder from decoder
 *
 * @param args {
 *     decoder uintptr // pointer to decoder
 * }
 * @param res {
 *     encoder uintptr // pointer to constructed encoder
 * }
 */
void prompp_head_wal_encoder_ctor_from_decoder(void* args, void* res);

/**
 * @brief Destroy Encoder
 *
 * @param args {
 *     encoder uintptr // pointer to constructed encoder
 * }
 */
void prompp_head_wal_encoder_dtor(void* args);

/**
 * @brief Add inner series to current segment
 *
 * @param args {
 *     incomingInnerSeries []InnerSeries // go slice with inner series;
 *     encoder  uintptr                  // pointer to constructed encoder;
 * }
 * @param res {
 *     error               []byte         // error string if thrown
 *     samples             uint32         // number of samples in segment
 * }
 */
void prompp_head_wal_encoder_add_inner_series(void* args, void* res);

/**
 * @brief Flush segment
 *
 * @param args {
 *     encoder uintptr // pointer to constructed encoder
 * }
 * @param res {
 *     segment            []byte  // segment content
 *     error              []byte  // error string if thrown
 *     samples            uint32  // number of samples in segment
 * }
 */
void prompp_head_wal_encoder_finalize(void* args, void* res);

/**
 * @brief Flush segment. Same as prompp_head_wal_encoder_finalize, but intended for long-running finalization
 * (e.g. the first segment of a new head right after all added series were copied into its LSS).
 *
 * @param encoder_ptr pointer to constructed encoder;
 * @param res pointer to result struct {
 *     segment            []byte  // segment content
 *     error              []byte  // error string if thrown
 *     samples            uint32  // number of samples in segment
 * }
 *
 * @attention This binding used as a CGO call!!!
 *
 */
void prompp_head_wal_encoder_long_finalize(uint64_t encoder_ptr, uint64_t res);

/**
 * @brief Series id sentinel written to WAL.
 *
 * @param args {
 *     encoder uintptr // pointer to constructed encoder
 * }
 * @param res {
 *     written_series_id_sentinel uint32
 * }
 */
void prompp_head_wal_encoder_written_series_id_sentinel(void* args, void* res);

/**
 * @brief Construct a new Head WAL Decoder
 *
 * @param args {
 *     lss             uintptr // pointer to lss
 *     encoder_version uint8_t // basic encoder version
 * }
 *
 * @param res {
 *     decoder uintptr // pointer to constructed decoder
 * }
 */
void prompp_head_wal_decoder_ctor(void* args, void* res);

/**
 * @brief Destroy decoder
 *
 * @param args {
 *     decoder uintptr // pointer to constructed decoder
 * }
 */
void prompp_head_wal_decoder_dtor(void* args);

/**
 * @brief Decode WAL-segment into protobuf message
 *
 * @param args {
 *     decoder uintptr // pointer to constructed decoder
 *     segment []byte  // segment content
 *    inner_series *InnerSeries // decoded content
 * }
 * @param res {
 *     created_at int64  // timestamp in ns when data was start writed to encoder
 *     encoded_at int64  // timestamp in ns when segment was encoded
 *     samples    uint32 // number of samples in segment
 *     series     uint32 // number of series in segment
 *     segment_id uint32 // processed segment id
 *     earliest_block_sample int64 // min timestamp in block
 *     latest_block_sample int64 // max timestamp in block
 *     error      []byte // error string if thrown
 * }
 */
void prompp_head_wal_decoder_decode(void* args, void* res);

/**
 * @brief Decode WAL-segment into DataStorage
 *
 * @param args {
 *     decoder uintptr // pointer to constructed decoder
 *     segment []byte  // segment content
 *     encoder uintptr // pointer to constructed data_storage encoder
 * }
 * @param res {
 *     createTimestamp int64 // timestamp of earliest sample in wal
 *     encodeTimestamp int64   // timestamp of latest sample in wal
 *     error      []byte // error string if thrown
 * }
 */
void prompp_head_wal_decoder_decode_to_data_storage(void* args, void* res);

#ifdef __cplusplus
}  // extern "C"
#endif
#pragma once

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Construct index writer
 *
 * The writer owns an internal output buffer that every write_* method resets
 * and fills, so the buffer is never threaded through the cgo boundary. Besides
 * the writer pointer the constructor returns a stable pointer to that buffer
 * (a Go []byte header: {data, len, cap}); Go reads the produced bytes from it
 * after each call. The buffer is released together with the writer in the
 * destructor.
 *
 * @param args {
 *     lss         uintptr      // pointer to constructed lss
 * }
 * @param res {
 *     writer            uintptr // pointer to constructed index writer
 *     buffer            uintptr // pointer to the writer's internal output buffer ([]byte header)
 *     has_more_postings uintptr // pointer to a uint8 set by write_postings (1 = more batches remain)
 * }
 */
void prompp_index_writer_ctor(void* args, void* res);

/**
 * @brief Destroy index writer
 *
 * @param args {
 *     writer    uintptr
 * }
 */
void prompp_index_writer_dtor(void* args);

/**
 * @brief Write header
 *
 * Writes into the writer's internal buffer; read the result from the buffer
 * pointer returned by the constructor.
 *
 * @param writer uintptr // pointer to constructed index writer
 */
void prompp_index_writer_write_header(void* writer);

/**
 * @brief Write symbols
 *
 * Long-running single call: invoked as a regular cgo call (not fastcgo) so the
 * goroutine parks in _Gsyscall and frees its P for the duration. The writer
 * pointer is a stable prompp-arena address passed by value, so C runs on its
 * own stack frame and never dereferences a goroutine stack address that a
 * concurrent GC stack move could invalidate. The result is written into the
 * writer's internal buffer.
 *
 * @param writer uintptr // pointer to constructed index writer
 */
void prompp_index_writer_write_symbols(void* writer);

/**
 * @brief Write next series batch
 *
 * Writes into the writer's internal buffer; read the result from the buffer
 * pointer returned by the constructor.
 *
 * @param args {
 *     writer      uintptr
 *     chunks_meta []struct{ // chunks metadata slice
 *         min_t     int64
 *         max_t     int64
 *         reference uint64
 *     }
 *     ls_id       uint32
 * }
 */
void prompp_index_writer_write_next_series_batch(void* args);

/**
 * @brief Write label indices
 *
 * Long-running single call: it walks the whole name/value trie index, so like
 * write_symbols/write_postings it is invoked as a regular cgo call (not fastcgo)
 * to park the goroutine in _Gsyscall and free its P for the duration. The writer
 * pointer is a stable prompp-arena address passed by value. The result is
 * written into the writer's internal buffer.
 *
 * @param writer uintptr // pointer to constructed index writer
 */
void prompp_index_writer_write_label_indices(void* writer);

/**
 * @brief Write one batch of postings
 *
 * Writes postings into the writer's internal buffer until the bytes produced in
 * this call reach max_batch_size, then returns; call repeatedly while the
 * has_more_postings flag (returned by the constructor) is non-zero to drain the
 * whole section. Batching bounds the transient buffer size: a single unbatched
 * call buffers the entire postings section (tens of MiB), so Go flushes each
 * batch and reuses the buffer instead. The byte bound is checked only between
 * whole postings, so the all-series posting and hot label values can overshoot
 * it. Each batch is a regular cgo call (not fastcgo) so the goroutine parks in
 * _Gsyscall and frees its P for the duration; the writer pointer is a stable
 * prompp-arena address passed by value, so no goroutine stack pointer is handed
 * to C.
 *
 * @param writer         uintptr // pointer to constructed index writer
 * @param max_batch_size uint64  // soft upper bound on bytes emitted per call
 */
void prompp_index_writer_write_postings(void* writer, uint64_t max_batch_size);

/**
 * @brief Write label indeces table
 *
 * Writes into the writer's internal buffer; read the result from the buffer
 * pointer returned by the constructor.
 *
 * @param writer uintptr // pointer to constructed index writer
 */
void prompp_index_writer_write_label_indices_table(void* writer);

/**
 * @brief Write postings offset table
 *
 * Writes into the writer's internal buffer; read the result from the buffer
 * pointer returned by the constructor.
 *
 * @param writer uintptr // pointer to constructed index writer
 */
void prompp_index_writer_write_postings_table_offsets(void* writer);

/**
 * @brief Write table of contents
 *
 * Writes into the writer's internal buffer; read the result from the buffer
 * pointer returned by the constructor.
 *
 * @param writer uintptr // pointer to constructed index writer
 */
void prompp_index_writer_write_table_of_contents(void* writer);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief get label set by series id
 *
 * @param args {
 *     snapshot  uintptr                      // pointer to constructed snapshot;
 *     ls_id     uint32                       // series id
 * }
 *
 * @param res {
 *     label_set []struct{key, value String}  // label sets
 * }
 */
void prompp_label_set_serialize_from_snapshot(void* args, void* res);

/**
 * @brief free label set returned by prompp_label_set_serialize_from_snapshot
 *
 * @param args {
 *     label_set []struct{key, value String} // label set
 * }
 */
void prompp_label_set_free(void* args);

/**
 * @brief get size in bytes needed for Bytes method
 *
 * @param args {
 *     lss       uintptr   // pointer to constructed lss;
 *     ls_id     uint32    // series id
 * }
 *
 * @param res {
 *     size uint32
 * }
 */
void prompp_label_set_bytes_size(void* args, void* res);

/**
 * @brief implementation of Bytes method
 *
 * @param args {
 *     lss       uintptr   // pointer to constructed lss;
 *     ls_id     uint32    // series id
 * }
 *
 * @param res {
 *     bytes []byte
 * }
 */
void prompp_label_set_bytes(void* args, void* res);

/**
 * @brief implementation of BytesWithLabels method
 *
 * @param args {
 *     lss       uintptr   // pointer to constructed lss;
 *     ls_id     uint32    // series id
 *     names     []string  // names slice
 * }
 *
 * @param res {
 *     bytes []byte
 * }
 */
void prompp_label_set_bytes_with_labels(void* args, void* res);

/**
 * @brief implementation of BytesWithoutLabels method
 *
 * @param args {
 *     lss       uintptr   // pointer to constructed lss;
 *     ls_id     uint32    // series id
 *     names     []string  // names slice
 * }
 *
 * @param res {
 *     bytes []byte
 * }
 */
void prompp_label_set_bytes_without_labels(void* args, void* res);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Register cpp metrics
 */
void prompp_metrics_register();

/**
 * @brief Initialize metrics iterator
 *
 * @param args *MetricIterator
 */
void prompp_metrics_iterator_ctor(void* args);

/**
 * @brief Serialize metric into protobuf and advance iterator to next metric
 *
 * @param args {
 *   iterator *MetricIterator // Pointer to constructed iterator
 * }
 *
 * @param res {
 *   metric *cppbridge.CppMetric // Pointer to go metric
 * }
 */
void prompp_metrics_iterator_next(void* args, void* res);

/**
 * @brief Create metrics page for test
 *
 * @param args {
 *   labels []cppbridge.Label  // metric page label set
 *   counterName string        // label name for uint64 counter
 *   counterValue uint64       // value for for uint64 counter
 * }
 *
 * @param res {
 *   page uintptr // Pointer to constructed page
 * }
 */
void prompp_metrics_page_for_test_ctor(void* args, void* res);

/**
 * @brief Detach metrics page from storage
 *
 * @param args {
 *   page uintptr // Pointer to constructed page
 * }
 */
void prompp_metrics_page_for_test_detach(void* args);

#ifdef __cplusplus
}
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Construct a multi-series decode iterator over the given series ids.
 *
 * @param args {
 *     iterator uintptr // pointer to storage of size Sizeof_MultiSeriesDecodeIterator (placement new).
 *     serializedData uintptr // pointer to serialized data.
 *     seriesIDs []uint32 // slice view of series ids to use in iterator.
 * }
 */
void prompp_series_data_serialization_serialized_data_multi_series_iterator_ctor(void* args);

/**
 * @brief Reset a multi-series decode iterator into the given series ids.
 *
 * @param args {
 *     iterator uintptr // pointer to a constructed MultiSeriesDecodeIterator.
 *     serializedData uintptr // pointer to serialized data.
 *     seriesIDs []uint32 // slice view of series ids to use in iterator.
 * }
 */
void prompp_series_data_serialization_serialized_data_multi_series_iterator_reset(void* args);

/**
 * @brief Advance multi-series decode iterator.
 *
 * @param iterator uintptr // pointer to multi-series decode iterator
 */
void prompp_series_data_serialization_serialized_data_multi_series_iterator_next(void* iterator);

/**
 * @brief Destroy multi-series decode iterator (call before reusing).
 *
 * @param iterator uintptr // pointer to multi-series decode iterator
 */
void prompp_series_data_serialization_serialized_data_multi_series_iterator_dtor(void* iterator);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

#include <stdint.h>

/**
 * @brief Construct a new Primitives label sets.
 *
 * @param args {
 *     lss_type uint32 // type of lss;
 * }
 *
 * @param res {
 *     lss uintptr     // pointer to constructed label sets;
 * }
 */
void prompp_primitives_lss_ctor(void* args, void* res);

/**
 * @brief Destroy Primitives label sets.
 *
 * @param args {
 *     lss uintptr // pointer of label sets;
 * }
 */
void prompp_primitives_lss_dtor(void* args);

/**
 * @brief return size of allocated memory for label sets.
 *
 * @param args {
 *     lss uintptr             // pointer to constructed label sets;
 * }
 *
 * @param res {
 *     allocated_memory uint64 // size of allocated memory for label sets;
 * }
 */
void prompp_primitives_lss_allocated_memory(void* args, void* res);

/**
 * @brief insert label set into lss
 *
 * @param args {
 *     lss uintptr              // pointer to constructed lss;
 *     label_set model.LabelSet // label set
 * }
 *
 * @param res {
 *     ls_id uint32                  // inserted (or found) label set id
 *     bool  lss_has_reallocations   // true if lss has reallocations
 * }
 */
void prompp_primitives_lss_find_or_emplace(void* args, void* res);

/**
 * @brief insert label set builder into lss
 *
 * @param args {
 *     lss uintptr                    // pointer to constructed lss;
 *     builder struct {
 *        snapshot     uintptr        // pointer to constructed snapshot lss;
 *        ls_id        uint32         // series id
 *        sorted_add   []model.Label  // slice of sorted by name labels
 *        sorted_del   []string       // slice of sorted label names
 *     }
 * }
 *
 * @param res {
 *     ls_id uint32                   // inserted (or found) label set id
 *     bool  lss_has_reallocations    // true if lss has reallocations
 * }
 */
void prompp_primitives_lss_find_or_emplace_builder(void* args, void* res);

/**
 * @brief query selector from lss for label matchers
 *
 * @param args {
 *     lss uintptr                         // pointer to constructed queryable lss;
 *     label_matchers []model.LabelMatcher // label matchers
 * }
 *
 * @param res {
 *     selector uintptr // constructed selector
 *     status   uint32  // query status
 * }
 */
void prompp_primitives_lss_query_selector(void* args, void* res);

/**
 * @brief query a snapshot, consuming the selector
 *
 * @param args {
 *     snapshot    uintptr // pointer to snapshot
 *     selector    uintptr // pointer to constructed selector
 *     sort_series bool    // sort IDs by label sets
 * }
 *
 * @param res {
 *     matches []uint32 // matched series ids
 *     status  uint32   // query status
 * }
 */
void prompp_primitives_snapshot_query(void* args, void* res);

/**
 * @brief serialize matched label sets into caller-owned buffers in id order
 *
 * @param args {
 *     snapshot uintptr  // snapshot used to calculate the serialized size
 *     ids      []uint32 // matched series ids in query order
 *     data     []byte   // exact serialized size for ids
 *     offsets  []uint64 // len(ids) + 1 byte offsets; last offset is len(data)
 * }
 * @param res bool // true if both buffers match the required sizes
 */
void prompp_primitives_snapshot_serialize_label_sets(void* args, void* res);

/**
 * @brief Size a prefix of the caller-limited IDs without exceeding the packed byte budget.
 *
 * @param args {
 *     snapshot uintptr
 *     ids      []uint32 // series ids, nonempty
 *     maxBytes uint64
 * }
 * @param cursor [12]uint64 // initialized only when count is zero; borrows the snapshot
 * @param res {
 *     count uintptr // count of complete rows
 *     bytes uint64  // exact prefix size, or partial first row size if count is zero
 * }
 */
void prompp_primitives_snapshot_label_sets_prefix_size(void* args, void* cursor, void* res);

/**
 * @brief Add the size of the next bounded group of labels in the oversized row.
 *
 * @param cursor [12]uint64 // in/out cursor initialized by prefix sizing
 * @param res {
 *     bytes   uint64 // encoded bytes for the visited labels
 *     hasMore bool   // true if sizing is not yet complete
 * }
 */
void prompp_primitives_snapshot_label_set_size_step(void* cursor, void* res);

/**
 * @brief Fill one fragment of a single oversized row's exact buffer.
 *
 * @param args {
 *     snapshot uintptr // nonzero for the first fragment; keep the snapshot alive through the last fragment
 *     data     []byte  // exact destination for this fragment, not retained
 *     id       uint32  // used only for the first fragment
 *     isLast   bool
 * }
 * @param cursor [12]uint64 // in/out cursor, reinitialized on the first fragment
 * @param res bool // true if all bytes were written and row end agrees with isLast
 */
void prompp_primitives_snapshot_write_label_set_step(void* args, void* cursor, void* res);

/**
 * @brief group series by label name ids
 *
 * @param args {
 *     snapshot       uintptr  // pointer to snapshot
 *     series_ids     []uint32 // series_ids for grouping
 *     label_name_ids []uint32 // label names ids for grouping
 * }
 *
 * @param res {
 *     groups [][]uint32 // grouped series
 * }
 */
void prompp_primitives_group_series_by_label_names(void* args, void* res);

/**
 * @brief free groups returned by prompp_primitives_group_series_by_label_names
 *
 * @param args {
 *     groups [][]uint32 // grouped series (same layout as Result.groups)
 * }
 */
void prompp_primitives_group_series_by_label_names_result_free(void* args);

/**
 * @brief free label set matches returned by prompp_primitives_snapshot_query
 *
 * @param args {
 *     matches []uint32 // matched series ids
 *     status  uint32   // query status
 * }
 */
void prompp_primitives_lss_query_result_free(void* args);

/**
 * @brief get label sets by series id
 *
 * @param args {
 *     lss uintptr    // pointer to constructed lss;
 *     ls_id []uint32 // series ids
 * }
 *
 * @param res {
 *     label_sets [][]struct {key, value String} // label sets
 * }
 */
void prompp_primitives_lss_get_label_sets(void* args, void* res);

/**
 * @brief free label sets returned by prompp_primitives_lss_get_label_sets
 *
 * @param args {
 *     label_sets [][]struct {key, value String} // label set
 * }
 */
void prompp_primitives_lss_free_label_sets(void* args);

/**
 * @brief return size of allocated memory for label sets.
 *
 * @param args {
 *     lss uintptr                         // pointer to constructed queryable lss;
 *     label_matchers []model.LabelMatcher // label matchers
 * }
 *
 * @param res {
 *     status uint32   // query status
 *     names  []string // Slice of string freed by freeBytes in GO pointed to lss memory, so it may be invalid after mutating lss state
 * }
 */
void prompp_primitives_lss_query_label_names(void* args, void* res);

/**
 * @brief return size of allocated memory for label sets.
 *
 * @param args {
 *     lss uintptr                         // pointer to constructed queryable lss;
 *     label_name string                   // label name
 *     label_matchers []model.LabelMatcher // label matchers
 * }
 *
 * @param res {
 *     status uint32   // query status
 *     values []string // Slice of string freed by freeBytes in GO pointed to lss memory, so it may be invalid after mutating lss state
 * }
 */
void prompp_primitives_lss_query_label_values(void* args, void* res);

/**
 * @brief Resolve label name strings to ids for a queryable LSS.
 *
 * @param args {
 *     lss    uintptr    // pointer to constructed queryable lss
 *     names  []string   // label names
 * }
 *
 * @param res {
 *     ids []uint32  // snapshot of lss
 * }
 */
void prompp_primitives_lss_get_label_name_ids(void* args, void* res);

/**
 * @brief return size of allocated memory for label sets.
 *
 * @param args {
 *     lss uintptr                 // pointer to constructed queryable lss;
 * }
 *
 * @param res {
 *     snapshot          uintptr  // snapshot of lss
 * }
 */
void prompp_create_snapshot_lss(void* args, void* res);

/**
 * @brief Destroy Primitives snapshot LSS.
 *
 * @param args {
 *     snapshot uintptr // pointer of snapshot;
 * }
 */
void prompp_primitives_snapshot_dtor(void* args);

/**
 * @brief returns a copy of the bitset of added series from the lss.
 *
 * @param args {
 *    lss              uintptr  // pointer to constructed queryable lss;
 * }
 *
 * @param res {
 *     bitset          uintptr  // bitset of added series;
 * }
 */
void prompp_primitives_lss_bitset_series(void* args, void* res);

/**
 * @brief destroy bitset of added series.
 *
 * @param args {
 *     bitset          uintptr  // bitset of added series;
 * }
 *
 */
void prompp_primitives_lss_bitset_dtor(void* args);

/**
 * @brief Copy the label sets from the source lss to the destination lss that were added source lss.
 *
 * @param source_snapshot pointer to source snapshot;
 * @param source_bitset pointer to source bitset;
 * @param destination_lss pointer to destination label sets;
 * @param ids_mapping pointer to uintptr
 *
 * @attention This binding used as a CGO call!!!
 *
 */
void prompp_primitives_snapshot_lss_copy_added_series(uint64_t source_snapshot, uint64_t source_bitset, uint64_t destination_lss, uint64_t ids_mapping);

/**
 * @brief Set pending shrink boundary on LSS (switch to "fixed" state before snapshot and copy).
 *
 * @param lss_ptr Address of an entrypoint::types::LssVariant containing QueryableEncodingBimap.
 * @param shrink_boundary Pending shrink boundary (uint32_t value passed as uint64_t).
 *
 * @attention This binding is called through cgo.
 */
void prompp_primitives_lss_set_pending_shrink_boundary(uint64_t lss_ptr, uint64_t shrink_boundary);

/**
 * @brief Shrink current lss to checkpoint and set post-shrink mapping and copy pointers.
 *
 * @param args {
 *     lss                uintptr  // pointer to source queryable lss;
 *     resolve_snapshot   uintptr  // pointer to snapshot lss for resolving ids with mapping;
 *     new_to_old_mapping uintptr  // pointer to ls id `new (copy) -> old (source)` mapping from copier
 * }
 */
void prompp_primitives_lss_finalize_copy_and_shrink(void* args);

/**
 * @brief destroy ls ids mapping
 *
 * @param args {
 *     ls_ids_mapping uintptr
 * }
 *
 */
void prompp_primitives_free_ls_ids_mapping(void* args);

/**
 * @brief Release the label set -> ls id hash set of queryable lss.
 *
 * @param args {
 *     lss                uintptr  // pointer to queryable lss;
 * }
 *
 * @attention After release lss can't find or add label sets, so it's allowed only for read-only lss.
 */
void prompp_primitives_lss_release_hash_set(void* args);

/**
 * @brief Release the sorted ls id set and the label set -> ls id hash set of queryable lss, sorting index is built beforehand.
 *
 * @param args {
 *     lss                uintptr  // pointer to queryable lss;
 * }
 *
 * @attention After release lss can't find or add label sets and ls id set is empty, so it's allowed only for read-only lss
 * after chunk recoding and data loading are done.
 */
void prompp_primitives_lss_release_ls_id_set(void* args);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

//
// StatelessRelabeler
//

/**
 * @brief Construct a new StatelessRelabeler.
 *
 * @param args {
 *     cfgs                []*Config // go slice with pointer RelabelConfig;
 * }
 *
 * @param res {
 *     stateless_relabeler uintptr   // pointer to constructed StatelessRelabeler;
 *     error               []byte    // error string if thrown;
 * }
 */
void prompp_prometheus_stateless_relabeler_ctor(void* args, void* res);

/**
 * @brief Destroy StatelessRelabeler
 *
 * @param args {
 *     stateless_relabeler uintptr // pointer of StatelessRelabeler;
 * }
 */
void prompp_prometheus_stateless_relabeler_dtor(void* args);

/**
 * @brief reset_to reset configs and replace on new converting go-config.
 *
 * @param args {
 *     stateless_relabeler uintptr   // pointer to constructed StatelessRelabeler;
 *     cfgs                []*Config // go slice with pointer RelabelConfig;
 * }
 *
 * @param res {
 *     error               []byte    // error string if thrown;
 * }
 */
void prompp_prometheus_stateless_relabeler_reset_to(void* args, void* res);

//
// InnerSeries
//

/**
 * @brief initialize slice of InnerSeries
 *
 * @param args {
 *     innerSeries []InnerSeries
 * }
 */
void prompp_prometheus_inner_series_ctor(void* args);

/**
 * @brief Destroy slice of InnerSeries
 *
 * @param args {
 *      innerSeries []InnerSeries
 * }
 */
void prompp_prometheus_inner_series_dtor(void* args);

/**
 * @brief Reset slice of InnerSeries
 *
 * @param args {
 *      innerSeries []InnerSeries
 * }
 */
void prompp_prometheus_inner_series_reset(void* args);

//
// RelabeledSeries
//

/**
 * @brief initialize slice of RelabeledSeries
 *
 * @param args {
 *     relabeledSeries []RelabeledSeries
 * }
 */
void prompp_prometheus_relabeled_series_ctor(void* args);

/**
 * @brief Destroy slice of RelabeledSeries
 *
 * @param args {
 *      relabeledSeries []RelabeledSeries
 * }
 */
void prompp_prometheus_relabeled_series_dtor(void* args);

/**
 * @brief Reset slice of RelabeledSeries
 *
 * @param args {
 *      relabeledSeries []RelabeledSeries
 * }
 */
void prompp_prometheus_relabeled_series_reset(void* args);

//
// RelabelerStateUpdate
//

/**
 * @brief Initialize slice of RelabelerStateUpdate.
 *
 * @param args {
 *     relabeler_state_update []RelabelerStateUpdate
 * }
 */
void prompp_prometheus_relabeler_state_update_ctor(void* args);

/**
 * @brief Destroy slice of RelabelerStateUpdate.
 *
 * @param args {
 *      relabeledSeries []RelabeledSeries
 * }
 */
void prompp_prometheus_relabeler_state_update_dtor(void* args);

/**
 * @brief Reset slice of RelabelerStateUpdate.
 *
 * @param args {
 *      relabeledSeries []RelabeledSeries
 * }
 */
void prompp_prometheus_relabeler_state_update_reset(void* args);

//
// PerShardRelabeler
//

/**
 * @brief Construct a new PerShardRelabeler.
 *
 * @param args {
 *     external_labels     []Label // slice with external labels;
 *     stateless_relabeler uintptr // pointer to constructed stateless relabeler;
 *     shard_id            uint16  // current shard id;
 *     log_shards          uint8   // logarithm to the base 2 of total shards count;
 * }
 *
 * @param res {
 *     per_shard_relabeler uintptr // pointer to constructed PerShardRelabeler;
 *     error               []byte  // error string if thrown;
 * }
 */
void prompp_prometheus_per_shard_relabeler_ctor(void* args, void* res);

/**
 * @brief Destroy PerShardRelabeler.
 *
 * @param args {
 *     per_shard_relabeler uintptr // pointer of PerShardRelabeler;
 * }
 */
void prompp_prometheus_per_shard_relabeler_dtor(void* args);

/**
 * @brief Create StaleNaNsState.
 *
 * @param res {
 *     state uintptr // pointer to constructed StaleNaNsState;
 * }
 */
void prompp_prometheus_relabel_stale_nans_state_ctor(void* res);

/**
 * @brief Destroy StaleNaNsState.
 *
 * @param args {
 *      state uintptr // pointer to StaleNaNsState;
 * }
 */
void prompp_prometheus_relabel_stale_nans_state_dtor(void* args);

/**
 * @brief add to cache relabled data(third stage).
 *
 * @param args {
 *     relabeler_state_update *RelabelerStateUpdate // pointer to RelabelerStateUpdate;
 *     per_shard_relabeler    uintptr               // pointer to constructed per shard relabeler;
 *     cache                  uintptr               // pointer to constructed Cache;
 *     relabeled_shard_id     uint16                // relabeled shard id;
 * }
 *
 * @param res {
 *     error                  []byte  // error string if thrown;
 * }
 */
void prompp_prometheus_per_shard_single_relabeler_update_relabeler_state(void* args, void* res);

/**
 * @brief relabeling output series(fourth stage).
 *
 * @param args {
 *     incoming_inner_series     []InnerSeries     // go slice with incoming InnerSeries;
 *     encoders_inner_series     []InnerSeries     // go slice with output InnerSeries;
 *     shards_relabeled_series   []*RelabeledSeries // go slice with output RelabeledSeries;
 *     per_shard_relabeler       uintptr            // pointer to constructed per shard relabeler;
 *     lss                       uintptr            // pointer to constructed label sets;
 *     cache                     uintptr            // pointer to constructed Cache;
 * }
 *
 * @param res {
 *     error                   []byte             // error string if thrown;
 * }
 */
void prompp_prometheus_per_shard_relabeler_output_relabeling(void* args, void* res);

/**
 * @brief reset set new number_of_shards and external_labels.
 *
 * @param args {
 *     external_labels     []Label // slice with external lables(pair string);
 *     per_shard_relabeler uintptr // pointer to constructed per shard relabeler;
 *     number_of_shards    uint16  // total shards count;
 * }
 */
void prompp_prometheus_per_shard_relabeler_reset_to(void* args);

//
// Relabeler cache
//

/**
 * @brief Construct a new Cache.
 *
 * @param res {
 *     cache               uintptr // pointer to constructed Cache;
 * }
 */
void prompp_prometheus_cache_ctor(void* res);

/**
 * @brief Destroy Cache.
 *
 * @param args {
 *     cache               uintptr // pointer to constructed Cache;
 * }
 */
void prompp_prometheus_cache_dtor(void* args);

/**
 * @brief return size of allocated memory for caches.
 *
 * @param args {
 *     cache               uintptr // pointer to constructed Cache;
 * }
 *
 * @param res {
 *     allocated_memory    uint64  // size of allocated memory for label sets;
 * }
 */
void prompp_prometheus_cache_allocated_memory(void* args, void* res);

/**
 * @brief add to cache relabled data(third stage).
 *
 * @param args {
 *     shards_relabeler_state_update []*RelabelerStateUpdate // pointer to RelabelerStateUpdate per source shard;
 *     cache                         uintptr                 // pointer to constructed Cache;
 *     relabeled_shard_id            uint16                  // relabeled shard id;
 * }
 *
 * @param res {
 *     error                         []byte                  // error string if thrown;
 * }
 */
void prompp_prometheus_cache_update(void* args, void* res);

//
// PerGoroutineRelabeler
//

/**
 * @brief Construct a new PerGoroutineRelabeler.
 *
 * @param args {
 *     number_of_shards        uint16  // total shards count;
 *     shard_id                uint16  // current shard id;
 * }
 *
 * @param res {
 *     per_goroutine_relabeler uintptr // pointer to constructed PerGoroutineRelabeler;
 * }
 */
void prompp_prometheus_per_goroutine_relabeler_ctor(void* args, void* res);

/**
 * @brief Destroy PerGoroutineRelabeler.
 *
 * @param args {
 *     per_goroutine_relabeler uintptr // pointer of PerGoroutineRelabeler;
 * }
 */
void prompp_prometheus_per_goroutine_relabeler_dtor(void* args);

/**
 * @brief relabeling incomig hashdex(first stage).
 *
 * @param args {
 *     shards_inner_series          []InnerSeries     // go slice with InnerSeries;
 *     shards_relabeled_series      []RelabeledSeries // go slice with RelabeledSeries;
 *     options                      RelabelerOptions   // object RelabelerOptions;
 *     per_goroutine_relabeler      uintptr            // pointer to constructed per goroutine relabeler;
 *     stateless_relabeler          uintptr            // pointer to constructed stateless relabeler;
 *     hashdex                      uintptr            // pointer to filled hashdex;
 *     cache                        uintptr            // pointer to constructed Cache;
 *     input_lss                    uintptr            // pointer to constructed input label sets;
 *     target_lss                   uintptr            // pointer to constructed target label sets;
 * }
 *
 * @param res {
 *     samples_added                uint32             // number of added samples;
 *     series_added                 uint32             // number of added series;
 *     series_drop                  uint32             // number of dropped series;
 *     series_accepted              uint32             // kept or relabeled input entries, including empty entries and cache hits;
 *     error                        []byte             // error string if thrown;
 *     target_lss_has_reallocations bool               // true if target lss has reallocations
 * }
 */
void prompp_prometheus_per_goroutine_relabeler_input_relabeling(void* args, void* res);

/**
 * @brief relabeling incoming hashdex(first stage) from cache.
 *
 * @param args {
 *     shards_inner_series     []InnerSeries   // go slice with InnerSeries;
 *     options                 RelabelerOptions // object RelabelerOptions;
 *     per_goroutine_relabeler uintptr          // pointer to constructed per goroutine relabeler;
 *     hashdex                 uintptr          // pointer to filled hashdex;
 *     cache                   uintptr          // pointer to constructed Cache;
 *     input_lss               uintptr          // pointer to constructed input label sets;
 *     target_lss              uintptr          // pointer to constructed target label sets;
 * }
 *
 * @param res {
 *     samples_added       uint32               // number of added samples;
 *     series_added        uint32               // number of added series;
 *     series_drop         uint32               // number of dropped series;
 *     series_accepted     uint32               // kept or relabeled input entries, including empty entries and cache hits;
 *     ok                  bool                 // true if all label set find in cache;
 *     error               []byte               // error string if thrown;
 * }
 */
void prompp_prometheus_per_goroutine_relabeler_input_relabeling_from_cache(void* args, void* res);

/**
 * @brief relabeling incoming hashdex(first stage) with state stalenans.
 *
 * @param args {
 *     shards_inner_series          []InnerSeries     // go slice with InnerSeries;
 *     shards_relabeled_series      []RelabeledSeries // go slice with RelabeledSeries;
 *     options                      RelabelerOptions   // object RelabelerOptions;
 *     per_goroutine_relabeler      uintptr            // pointer to constructed per goroutine relabeler;
 *     stateless_relabeler          uintptr            // pointer to constructed stateless relabeler;
 *     hashdex                      uintptr            // pointer to filled hashdex;
 *     cache                        uintptr            // pointer to constructed Cache;
 *     input_lss                    uintptr            // pointer to constructed input label sets;
 *     target_lss                   uintptr            // pointer to constructed target label sets;
 *     def_timestamp                int64              // timestamp for metrics and StaleNaNs
 * }
 *
 * @param res {
 *     samples_added                uint32             // number of added samples;
 *     series_added                 uint32             // number of added series;
 *     series_drop                  uint32             // number of dropped series;
 *     series_accepted              uint32             // kept or relabeled input entries, including empty entries and cache hits;
 *     error                        []byte             // error string if thrown;
 *     target_lss_has_reallocations bool               // true if target lss has reallocations
 * }
 */
void prompp_prometheus_per_goroutine_relabeler_input_relabeling_with_stalenans(void* args, void* res);

/**
 * @brief relabeling incomig hashdex(first stage) from cache with state stalenans.
 *
 * @param args {
 *     shards_inner_series     []InnerSeries   // go slice with InnerSeries;
 *     options                 RelabelerOptions // object RelabelerOptions;
 *     per_goroutine_relabeler uintptr          // pointer to constructed per goroutine relabeler;
 *     hashdex                 uintptr          // pointer to filled hashdex;
 *     cache                   uintptr          // pointer to constructed Cache;
 *     input_lss               uintptr          // pointer to constructed input label sets;
 *     target_lss              uintptr          // pointer to constructed target label sets;
 *     def_timestamp           int64            // timestamp for metrics and StaleNaNs
 * }
 *
 * @param res {
 *     samples_added           uint32           // number of added samples;
 *     series_added            uint32           // number of added series;
 *     series_drop             uint32           // number of dropped series;
 *     series_accepted         uint32           // kept or relabeled input entries, including empty entries and cache hits;
 *     ok                      bool             // true if all label set find in cache;
 *     error                   []byte           // error string if thrown;
 * }
 */
void prompp_prometheus_per_goroutine_relabeler_input_relabeling_with_stalenans_from_cache(void* args, void* res);

/**
 * @brief transparent relabeling incoming hashdex(first stage).
 *
 * @param args {
 *     shards_inner_series          []InnerSeries     // go slice with InnerSeries;
 *     per_goroutine_relabeler      uintptr            // pointer to constructed per goroutine relabeler;
 *     hashdex                      uintptr            // pointer to filled hashdex;
 *     target_lss                   uintptr            // pointer to constructed target label sets;
 * }
 *
 * @param res {
 *     samples_added                uint32             // number of added samples;
 *     series_added                 uint32             // number of added series;
 *     series_drop                  uint32             // number of dropped series;
 *     series_accepted              uint32             // kept or relabeled input entries, including empty entries and cache hits;
 *     error                        []byte             // error string if thrown;
 *     target_lss_has_reallocations bool               // true if target lss has reallocations
 * }
 */
void prompp_prometheus_per_goroutine_relabeler_input_transition_relabeling(void* args, void* res);

/**
 * @brief transparent relabeling incomig hashdex(first stage) from cache.
 *
 * @param args {
 *     shards_inner_series     []InnerSeries   // go slice with InnerSeries;
 *     per_goroutine_relabeler uintptr          // pointer to constructed per goroutine relabeler;
 *     hashdex                 uintptr          // pointer to filled hashdex;
 *     target_lss              uintptr          // pointer to constructed target label sets;
 * }
 *
 * @param res {
 *     samples_added       uint32               // number of added samples;
 *     series_added        uint32               // number of added series;
 *     series_drop         uint32               // number of dropped series;
 *     series_accepted     uint32               // kept or relabeled input entries, including empty entries and cache hits;
 *     ok                  bool                 // true if all label set find in cache;
 *     error               []byte               // error string if thrown;
 * }
 */
void prompp_prometheus_per_goroutine_relabeler_input_transition_relabeling_only_read(void* args, void* res);

/**
 * @brief add relabeled ls to lss, add to result and add to cache update(second stage).
 *
 * @param args {
 *     shards_inner_series           []InnerSeries          // go InnerSeries per source shard;
 *     shards_relabeled_series       []RelabeledSeries      // go RelabeledSeries per source shard;
 *     shards_relabeler_state_update []*RelabelerStateUpdate // pointer to RelabelerStateUpdate per source shard;
 *     per_goroutine_relabeler       uintptr                 // pointer to constructed per goroutine relabeler;
 *     target_lss                    uintptr                 // pointer to constructed label sets;
 * }
 *
 * @param res {
 *     error                         []byte                  // error string if thrown
 *     target_lss_has_reallocations  bool                    // true if target lss has reallocations
 * }
 */
void prompp_prometheus_per_goroutine_relabeler_append_relabeler_series(void* args, void* res);

/**
 * @brief add stale nans to inner series if needed
 *
 * @param args {
 *     inner_series      []InnerSeries // InnerSeries
 *     stale_nan_state   uintptr        // pointer to source state
 *     default_timestamp int64          // timestamp for stale_nan samples
 * }
 */
void prompp_prometheus_per_goroutine_relabeler_track_stale_nans(void* args);

/**
 * @brief add stale nans to inner series if needed
 *
 * @param args {
 *     stale_nan_state uintptr  // pointer to source state
 *     ls_ids_mapping  uintptr  // pointer to dst_src_ls_ids_mapping
 * }
 */
void prompp_remap_stale_nans_state(void* args);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief destroy message list
 *
 * @param args {
 *     message_list []Message
 * }
 */
void prompp_remote_write_message_list_dtor(void* args);

/**
 * @brief create message encoders list
 *
 * @param args {
 *     encodersCount uint64
 * }
 *
 * @param res {
 *     encoders []MessageEncoder
 * }
 */
void prompp_remote_write_message_encoders_ctor(void* args, void* res);

/**
 * @brief destroy message encoders list
 *
 * @param args {
 *     encoders []MessageEncoder
 * }
 */
void prompp_remote_write_message_encoders_dtor(void* args);

/**
 * @brief encode remote write message
 *
 * @param args {
 *     encoder        *MessageEncoder
 *     lss_list       []uintptr
 *     messageIndex   uint64
 *     messagesCount  uint64
 *     messages       []Message
 * }
 *
 */
void prompp_remote_write_encode_message(void* args);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Create a samples iterator for corresponding chunk_ref.
 *
 * @param args {
 *     serializedData uintptr // pointer to serialized data.
 *     chunk_ref uint32 // inner chunk id.
 * }
 *
 */
void prompp_series_data_serialization_serialized_data_samples_iterator_ctor(void* args);

/**
 * @brief Advance samples iterator.
 *
 * @param iterator uintptr // pointer to samples iterator
 *
 */
void prompp_series_data_serialization_serialized_data_samples_iterator_next(void* iterator);

/**
 * @brief Advance samples iterator until referenced sample is gte targetTimestamp.
 *
 * @param args {
 *     iterator uintptr // pointer to samples iterator
 *     targetTimestamp int64 // target timestamp
 * }
 *
 */
void prompp_series_data_serialization_serialized_data_samples_iterator_seek(void* args);

/**
 * @brief Reset a samples iterator for corresponding chunk_ref.
 *
 * @param args {
 *     serializedData uintptr // pointer to serialized data.
 *     iterator uintptr // pointer to samples iterator
 *     chunkRef uint32 // inner chunk id.
 * }
 *
 */
void prompp_series_data_serialization_serialized_data_samples_iterator_reset(void* args);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Construct a new series data DataStorage
 *
 * @param args {
 *     collectMetrics bool // true if need collect metrics from DataStorage
 * }
 *
 * @param res {
 *     dataStorage uintptr // pointer to constructed data storage
 * }
 */
void prompp_series_data_data_storage_ctor(void* args, void* res);

/**
 * @brief Get min max timestamps in storage
 *
 * @param args {
 *     dataStorage uintptr // pointer to constructed data storage
 * }
 *
 * @param res {
 *     interval struct {
 *        min int64
 *        max int64
 *     }
 * }
 *
 */
void prompp_series_data_data_storage_time_interval(void* args, void* res);

/**
 * @brief Get the sorted start timestamps of the quantDuration-aligned quants that hold at least one sample
 *
 * @param args {
 *     dataStorage   uintptr // pointer to constructed data storage
 *     quantDuration int64   // quant duration in milliseconds
 * }
 *
 * @param res {
 *     quants []int64 // must be freed with prompp_free_bytes
 * }
 *
 */
void prompp_series_data_data_storage_non_empty_quants(void* args, void* res);

/**
 * @brief Get pinned series bitset memory size
 *
 * @param args {
 *     dataStorage uintptr // pointer to constructed data storage
 * }
 *
 * @param res {
 *     size uint32 // pinned series bitset memory size
 * }
 *
 */
void prompp_series_data_data_storage_pinned_series_bitset_size(void* args, void* res);

/**
 * @brief Get pinned series bitset memory
 *
 * @param args {
 *     dataStorage uintptr // pointer to constructed data storage
 * }
 *
 * @param res {
 *     pinnedSeries []byte // pinned series bitset (memory allocated in c++)
 * }
 *
 */
void prompp_series_data_data_storage_pinned_series_bitset(void* args, void* res);

/**
 * @brief Get pinned series bitset memory
 *
 * @param args {
 *     dataStorage uintptr // pointer to constructed data storage
 *     pinnedSeries []byte // pinned series bitset memory
 * }
 *
 * @param res {
 *     result bool // load result
 * }
 */
void prompp_series_data_data_storage_pinned_series_set_bitset(void* args, void* res);

/**
 * @brief Queries data storage and serializes result.
 *
 * @param args {
 *     dataStorage uintptr // pointer to constructed data storage
 * }
 *
 * @param res {
 *     allocated_memory uint64 // serialized data
 * }
 */
void prompp_series_data_data_storage_allocated_memory(void* args, void* res);

/**
 * @brief Get optimized promql functions list
 *
 * @param res {
 *     functions []struct {
 *        name string
 *        type uint8
 *     }  // serialized data
 * }
 */
void prompp_get_promql_optimized_functions(void* res);

/**
 * @brief Queries data storage and serializes result (new serialization model).
 * If args.downsamplingMs != 0 than DownsamplingIterator will be created regardless of the args.hints
 *
 * @param args {
 *     dataStorage    uintptr              // pointer to constructed data storage
 *     query          DataStorageQuery     // query
 *     downsamplingMs int64                // downsampling interval in milliseconds (0 - downsampling is disabled)
 *     hints          *storage.SelectHints // select hints
 * }
 *
 * @param res {
 *     querier uintptr        // pointer to constructed Querier if data loading is needed.
 *                            // Finalize after a successful load, or discard after a failed load.
 *     status  uint8          // status of a query (0 - Success, 1 - Data loading is needed)
 *     serializedData uintptr // pointer to serialized data
 * }
 */
void prompp_series_data_data_storage_query_v2(void* args, void* res);

/**
 * @brief Get the ordered references to the first serialized chunk of each series.
 *
 * @param args {
 *     serializedData uintptr // pointer to serialized data.
 * }
 *
 * @param res {
 *     refs *struct {
 *         series_id uint32
 *         chunk_ref uint32 // index of the first serialized chunk
 *     } // read-only native array, valid until serializedData is destroyed; nil if empty
 *     size uintptr // number of entries
 * }
 */
void prompp_series_data_serialized_data_series_refs(void* args, void* res);

/**
 * @brief Write packed labels in series reference order into caller-owned buffers.
 *
 * @param args {
 *     snapshot uintptr     // snapshot used to size the packed labels
 *     refs     []SeriesRef // references returned by the serialized data query
 *     data     []byte      // len(data) is the previously calculated byte size
 *     offsets  []uint64    // len(refs) + 1 offsets; last offset is len(data)
 * }
 * @param res bool // true if both buffers match the required sizes
 */
void prompp_series_data_serialize_series_ref_labels(void* args, void* res);

/**
 * @brief Size a prefix of the caller-limited references without exceeding the packed byte budget.
 *
 * @param args {
 *     snapshot uintptr
 *     refs     []SeriesRef // nonempty references owned by the serialized data query
 *     maxBytes uint64
 * }
 * @param cursor [12]uint64 // initialized only when count is zero; borrows the snapshot
 * @param res {
 *     count uintptr // count of complete rows
 *     bytes uint64  // exact prefix size, or partial first row size if count is zero
 * }
 */
void prompp_series_data_series_ref_labels_prefix_size(void* args, void* cursor, void* res);

/**
 * @brief Destroy serialized data object.
 *
 * @param args {
 *     serializedData uintptr // pointer to serialized data.
 * }
 *
 */
void prompp_series_data_serialized_data_dtor(void* args);

/**
 * @brief Query instant samples in input ID order.
 *
 * @param args {
 *        dataStorage uintptr      // pointer to constructed data storage
 *        labelSetIDs []uint32     // series ids
 *        timestamp   int64        // timestamp
 *        samples     uintptr      // pointer to samples data
 * }
 * @param res {
 *     InstantQuerier uintptr // pointer to constructed Querier if data loading is needed
 *     Status uint8           // status of a query (0 - Success, 1 - Data loading is needed)
 * }
 */
void prompp_series_data_data_storage_instant_query(void* args, void* res);

/**
 * @brief Fill stale NaN series in input ID order.
 *
 * @param args {
 *        dataStorage uintptr  // pointer to constructed data storage
 *        seriesIds   []uint32 // series ids
 *        series      uintptr  // pointer to []querier.StaleNaNSeries (same length as seriesIds);
 *                             // timestamp and seriesID fields are filled from storage
 * }
 */
void prompp_series_data_data_storage_query_stalenan_series(void* args);

/**
 * @brief finishes all Queriers after data load.
 *
 * @param args {
 *        queriers []uintptr    // slice of pointers to Queriers
 *        }
 */
void prompp_series_data_data_storage_query_final(void* args);

/**
 * @brief Destroys deferred queries without finalizing or writing to their output.
 *
 * @param args {
 *     queriers []uintptr // pointers to deferred queries, zeroed on return
 * }
 */
void prompp_series_data_data_storage_query_discard(void* args);

/**
 * @brief series data DataStorage destructor.
 *
 * @param args {
 *     dataStorage uintptr // pointer to constructed data storage
 * }
 */
void prompp_series_data_data_storage_dtor(void* args);

/**
 * @brief Construct a new ChunkRecoder object for recode all non-empty chunks in dataStorage
 *
 * @param args {
 *     lss uintptr            // pointer to constructed label sets
 *     lsIdBatchSize uint32   // size of ls batch for recoding
 *     dataStorage   uintptr  // pointer to constructed data storage
 *     timeInterval struct {  // closed interval [min, max]
 *        min int64
 *        max int64
 *     }
 *     downsamplingMs int64   // downsampling interval in milliseconds (0 - downsampling is disabled)
 * }
 * @param res {
 *     chunk_recoder uintptr // pointer to chunk recoder
 * }
 */
void prompp_series_data_chunk_recoder_ctor(void* args, void* res);

/**
 * @brief Construct a recoder for serialized chunks and return their ordered series references.
 *
 * @param args {
 *     serializedData uintptr // pointer to serialized data
 *     time_interval struct { // closed interval [min, max]
 *        min int64
 *        max int64
 *     }
 * }
 * @param res {
 *     chunk_recoder uintptr // pointer to chunk recoder
 *     refs          *SeriesRef // read-only native array owned by serializedData
 *     size          uintptr    // number of refs
 * }
 */
void prompp_series_data_serialized_chunk_recoder_ctor(void* args, void* res);

/**
 * @brief Get chunk encoded in prometheus format
 *
 * @param args {
 *     chunk_recoder uintptr // pointer to chunk recoder
 * }
 * @param res {
 *     interval struct {
 *        min int64
 *        max int64
 *     }
 *     series_id     uint32
 *     samples_count uint8
 *     has_more_data bool
 *     data          []byte // SliceView to recoded chunk data
 * }
 */
void prompp_series_data_chunk_recoder_recode_next_chunk(void* args, void* res);

/**
 * @brief Advance ChunkRecoder::ls_id_iterator to next batch
 *
 * @param args {
 *     chunk_recoder uintptr // pointer to chunk recoder
 * }
 *
 * @param res {
 *     hasMoreData bool  // true if chunk recoder has more
 * }
 */
void prompp_series_data_chunk_recoder_next_batch(void* args, void* res);

/**
 * @brief Destruct ChunkRecoder object
 *
 * @param args {
 *     chunk_recoder  uintptr  // pointer to chunk recoder
 * }
 */
void prompp_series_data_chunk_recoder_dtor(void* args);

/**
 * @brief Construct unloader
 *
 * @param args {
 *     dataStorage uintptr // pointer to constructed data storage
 * }
 *
 * @param res {
 *     unloader uintptr // pointer to constructed unloader
 * }
 */
void prompp_series_data_data_storage_unloader_ctor(void* args, void* res);

/**
 * @brief Destruct unloader
 *
 * @param args {
 *     unloader uintptr // pointer to constructed unloader
 * }
 *
 */
void prompp_series_data_data_storage_unloader_dtor(void* args);

/**
 * @brief Create data snapshot of unused series
 *
 * @param args {
 *     unloader uintptr // pointer to constructed unloader
 * }
 *
 * @param res {
 *     unloadedData []byte // encoded unload data
 * }
 */
void prompp_series_data_data_storage_unloader_create_snapshot(void* args, void* res);

/**
 * @brief Unload data from DataStorage
 *
 * @param args {
 *     unloader uintptr // pointer to constructed unloader
 * }
 *
 */
void prompp_series_data_data_storage_unloader_unload(void* args);

/**
 * @brief Construct Loader to load previously unloaded series
 *
 * @param args {
 *     dataStorage uintptr // pointer to constructed data storage
 *     labelSetIDs []uint32 // label sets from rejected query
 * }
 *
 *  @param res {
 *     loader uintptr // pointer to loader
 * }
 */
void prompp_series_data_data_storage_loader_ctor(void* args, void* res);

/**
 * @brief Construct RevertableLoader to load previously unloaded series
 *
 * @param args {
 *     lss uintptr            // pointer to constructed label sets
 *     lsIdBatchSize uint32   // size of ls batch for recoding
 *     dataStorage   uintptr  // pointer to constructed data storage
 * }
 *
 *  @param res {
 *     loader uintptr // pointer to loader
 * }
 */
void prompp_series_data_data_storage_revertable_loader_ctor(void* args, void* res);

/**
 * @brief Loads next previously unloaded snapshot of data
 *
 * @param args {
 *     loader uintptr // pointer to loader
 *     buffer []byte // SliceView to unloaded snapshot
 *     is_final bool // flag if this buffer corresponds to the last snapshot
 * }
 */
void prompp_series_data_data_storage_loader_load_next(void* args);

/**
 * @brief Advance RevertableLoader::iterator to next batch
 *
 * @param args {
 *     loader uintptr // pointer to loader
 * }
 *
 * @param res {
 *     hasMoreData bool  // true if chunk recoder has more
 * }
 */
void prompp_series_data_data_storage_revertable_loader_next_batch(void* args, void* res);

/**
 * @brief Destroy Loader object
 *
 * @param args {
 *     loader uintptr // pointer to loader
 * }
 */
void prompp_series_data_data_storage_loader_dtor(void* args);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief adds single series sample to data storage
 *
 * @param args {
 *     data_storage uintptr // pointer to constructed data storage
 *     seriesID uint32 // series id
 *     timestamp int64 // timestamp
 *     value float64   // value
 * }
 */
void prompp_series_data_encoder_encode(void* args);

/**
 * @brief adds slice of inner series to data storage
 *
 * @param args {
 *     data_storage uintptr // pointer to constructed data storage
 *     innerSeriesSlice []*InnerSeries // pointer to inner series slice.
 * }
 */
void prompp_series_data_encoder_encode_inner_series_slice(void* args);

/**
 * @brief merge outdated chunks
 *
 * @param args {
 *     data_storage uintptr // pointer to constructed data storage
 * }
 */
void prompp_series_data_encoder_merge_out_of_order_chunks(void* args);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Construct a new WAL Decoder
 *
 * @param args {
 *     encoder_version uint8_t // basic encoder version
 * }
 *
 * @param res {
 *     decoder uintptr // pointer to constructed decoder
 * }
 */
void prompp_wal_decoder_ctor(void* args, void* res);

/**
 * @brief Destroy decoder
 *
 * @param args {
 *     decoder uintptr // pointer to constructed decoder
 * }
 */
void prompp_wal_decoder_dtor(void* args);

/**
 * @brief Decode WAL-segment into protobuf message
 *
 * @param args {
 *     decoder uintptr // pointer to constructed decoder
 *     segment []byte  // segment content
 * }
 * @param res {
 *     created_at int64  // timestamp in ns when data was start writed to encoder
 *     encoded_at int64  // timestamp in ns when segment was encoded
 *     samples    uint32 // number of samples in segment
 *     series     uint32 // number of series in segment
 *     segment_id uint32 // processed segment id
 *     earliest_block_sample int64 // min timestamp in block
 *     latest_block_sample inte64 // max timestamp in block
 *     protobuf   []byte // decoded RemoteWrite protobuf content
 *     error      []byte // error string if thrown
 * }
 */
void prompp_wal_decoder_decode(void* args, void* res);

/**
 * @brief Decode WAL-segment into BasicDecoderHashdex
 *
 * @param args {
 *     decoder               uintptr // pointer to constructed decoder
 *     segment               []byte  // segment content
 * }
 * @param res {
 *     created_at            int64   // timestamp in ns when data was start writed to encoder
 *     encoded_at            int64   // timestamp in ns when segment was encoded
 *     samples               uint32  // number of samples in segment
 *     series                uint32  // number of series in segment
 *     segment_id            uint32  // processed segment id
 *     earliest_block_sample int64   // min timestamp in block
 *     latest_block_sample   inte64  // max timestamp in block
 *     hashdex               uintptr // pointer to filled hashdex
 *     cluster               string  // value of label cluster from first sample
 *     replica               string  // value of label __replica__ from first sample
 *     error                 []byte  // error string if thrown
 *     entries               uint32  // one entry per retained sample, even on a partial decode
 * }
 */
void prompp_wal_decoder_decode_to_hashdex(void* args, void* res);

/**
 * @brief Decode WAL-segment into BasicDecoderHashdex with metadata for injection metrics.
 *
 * @param args {
 *     decoder               uintptr        // pointer to constructed decoder
 *     meta                  *MetaInjection // pointer to metadata for injection metrics.
 *     segment               []byte         // segment content
 * }
 * @param res {
 *     created_at            int64          // timestamp in ns when data was start writed to encoder
 *     encoded_at            int64          // timestamp in ns when segment was encoded
 *     samples               uint32         // number of samples in segment
 *     series                uint32         // number of series in segment
 *     segment_id            uint32         // processed segment id
 *     earliest_block_sample int64          // min timestamp in block
 *     latest_block_sample   inte64         // max timestamp in block
 *     hashdex               uintptr        // pointer to filled hashdex
 *     cluster               string         // value of label cluster from first sample
 *     replica               string         // value of label __replica__ from first sample
 *     error                 []byte         // error string if thrown
 *     entries               uint32         // one entry per retained sample, including injection
 * }
 */
void prompp_wal_decoder_decode_to_hashdex_with_metric_injection(void* args, void* res);

/**
 * @brief Decode WAL-segment and drop decoded data
 *
 * @param args {
 *     decoder uintptr // pointer to constructed decoder
 *     segment []byte  // segment content
 * }
 * @param res {
 *     segment_id uint32  // last decoded segment id
 *     error   []byte     // error string if thrown
 * }
 */
void prompp_wal_decoder_decode_dry(void* args, void* res);

/**
 * @brief Decode all segments from given stream dump
 *
 * @param args {
 *     decoder    uintptr // pointer to constructed decoder
 *     stream     []byte  // stream dump
 *     segment_id uint32  // id of last segment to decode
 * }
 * @param res {
 *     offset     uint64 // number of read bytes from dump
 *     segment_id uint32 // last decoded segment id
 *     error      []byte // error string if thrown
 * }
 */
void prompp_wal_decoder_restore_from_stream(void* args, void* res);

/**
 * @brief Construct a segment samples storage list
 *
 * @param args {
 *     count       uint64 // storages count
 *     storageList *SegmentSamplesStorageList
 * }
 *
 */
void prompp_wal_segment_samples_storage_list_ctor(void* args);

/**
 * @brief Add sample to sample storage list
 *
 * @param args {
 *     samplesStorage *SegmentSamplesStorage // pointer to constructed SegmentSamplesStorage
 *     lsId           uint32 // label set id
 *     int64          timestamp // sample timestamp
 *     value          float64   // sample value
 * }
 */
void prompp_wal_segment_samples_storage_add(void* args);

/**
 * @brief Clear sample storage list
 *
 * @param args {
 *     samplesStorage *SegmentSamplesStorage // pointer to constructed SegmentSamplesStorage
 * }
 */
void prompp_wal_segment_samples_storage_clear(void* args);

/**
 * @brief Destroy segment samples storage list
 *
 * @param args {
 *     storageList *SegmentSamplesStorageList
 * }
 */
void prompp_wal_segment_samples_storage_list_dtor(void* args);

/**
 * @brief Split storage list into messages by samples per message
 *
 * @param args {
 *     storageList                *SegmentSamplesStorageList
 *     message_samples_threshold  uint32
 *     messages                   []GoMessage
 * }
 */
void prompp_wal_segment_samples_storage_list_split_messages(void* args);

//
// OutputDecoder
//

/**
 * @brief Construct a new WAL Output Decoder
 *
 * @param args {
 *     external_labels     []Label // slice with external labels;
 *     stateless_relabeler uintptr // pointer to constructed stateless relabeler;
 *     output_lss          uintptr // pointer to constructed output label sets;
 *     encoder_version     uint8_t // basic encoder version
 * }
 *
 * @param res {
 *     decoder uintptr // pointer to constructed output decoder
 * }
 */
void prompp_wal_output_decoder_ctor(void* args, void* res);

/**
 * @brief Destroy output decoder
 *
 * @param args {
 *     decoder             uintptr // pointer to constructed output decoder
 * }
 */
void prompp_wal_output_decoder_dtor(void* args);

/**
 * @brief Dump output decoder state(output_lss and cache) to slice byte.
 *
 * @param args {
 *     decoder             uintptr // pointer to constructed output decoder
 * }
 *
 * @param res {
 *     dump                []byte  // stream dump
 *     error               []byte  // error string if thrown
 * }
 */
void prompp_wal_output_decoder_dump_to(void* args, void* res);

/**
 * @brief Load from dump(slice byte) output decoder state(output_lss and cache).
 *
 * @param args {
 *     dump                []byte  // stream dump
 *     decoder             uintptr // pointer to constructed output decoder
 * }
 *
 * @param res {
 *     error               []byte  // error string if thrown
 * }
 */
void prompp_wal_output_decoder_load_from(void* args, void* res);

/**
 * @brief decode segment to slice RefSample.
 *
 * @param args {
 *     segment               []byte                 // segment content
 *     decoder               uintptr                // pointer to constructed output decoder
 *     samplesStorage        *SegmentSamplesStorage // pointer to constructed SegmentSamplesStorage
 *     lower_limit_timestamp int64                  // lower limit timestamp
 * }
 *
 * @param res {
 *     max_timestamp         int64       // max timestamp in slice RefSample
 *     outdated_sample_count uint32      // count of dropped samples on outdated
 *     dropped_sample_count  uint32      // count of dropped samples on relabeling rules
 *     add_series_count      uint32      // count of add series on relabeling rules
 *     dropped_series_count  uint32      // count of dropped series on relabeling rules
 *     sample_count         uint32       // count of samples added to samplesStorage
 *     error                 []byte      // error string if thrown
 * }
 */
void prompp_wal_output_decoder_decode(void* args, void* res);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Basic encoder version
 *
 * @param res {
 *     encoders_version uint8_t // basic encoders version
 * }
 */
void prompp_wal_encoders_version(void* res);

/**
 * @brief Construct a new WAL Encoder
 *
 * @param args {
 *     shard_id   uint16 // shard number
 *     log_shards uint8  // logarithm to the base 2 of total shards count
 * }
 * @param res {
 *     encoder uintptr // pointer to constructed encoder
 * }
 */
void prompp_wal_encoder_ctor(void* args, void* res);

/**
 * @brief Destroy encoder
 *
 * @param args {
 *     encoder uintptr // pointer to constructed encoder
 * }
 */
void prompp_wal_encoder_dtor(void* args);

/**
 * @brief Add data to current segment
 *
 * @param args {
 *     encoder uintptr      // pointer to constructed encoder
 *     hashdex uintptr      // pointer to filled hashdex
 * }
 * @param res {
 *     samples            uint32  // number of samples in segment
 *     series             uint32  // number of series in segment
 *     earliest_timestamp int64   // minimal sample timestamp in segment
 *     latest_timestamp   int64   // maximal sample timestamp in segment
 *     remainder_size     uint32  // rest of internal buffers capacity
 *     error              []byte  // error string if thrown
 * }
 */
void prompp_wal_encoder_add(void* args, void* res);

/**
 * @brief Add inner series to current segment
 *
 * @param args {
 *     incoming_inner_series []InnerSeries // go slice with incoming InnerSeries;
 *     encoder               uintptr        // pointer to constructed encoder;
 * }
 * @param res {
 *     samples            uint32  // number of samples in segment
 *     series             uint32  // number of series in segment
 *     earliest_timestamp int64   // minimal sample timestamp in segment
 *     latest_timestamp   int64   // maximal sample timestamp in segment
 *     remainder_size     uint32  // rest of internal buffers capacity
 *     error              []byte  // error string if thrown
 * }
 */
void prompp_wal_encoder_add_inner_series(void* args, void* res);

/**
 * @brief Add relabeled series to current segment
 *
 * @param args {
 *     incoming_relabeled_series []*RelabeledSeries // go slice with incoming RelabeledSeries;
 *     encoder                   uintptr            // pointer to constructed encoder
 *     relabeler_state_update    uintptr            // pointer to constructed RelabelerStateUpdate;
 * }
 * @param res {
 *     earliest_timestamp int64   // minimal sample timestamp in segment
 *     latest_timestamp   int64   // maximal sample timestamp in segment
 *     allocated_memory   uint64  // size of allocated memory for label sets;
 *     samples            uint32  // number of samples in segment
 *     series             uint32  // number of series in segment
 *     remainder_size     uint32  // rest of internal buffers capacity
 *     error              []byte  // error string if thrown
 * }
 */
void prompp_wal_encoder_add_relabeled_series(void* args, void* res);

/**
 * @brief Add data to current segment and mark as stale obsolete series
 *
 * @param args {
 *     encoder      uintptr // pointer to constructed encoder
 *     hashdex      uintptr // pointer to filled hashdex
 *     hashdex_type uint8   // type of hashdex
 *     stale_ts     int64   // timestamp for StaleNaNs
 *     source_state uintptr // pointer to source state (null on first call)
 * }
 * @param res {
 *     samples            uint32  // number of samples in segment
 *     series             uint32  // number of series in segment
 *     earliest_timestamp int64   // minimal sample timestamp in segment
 *     latest_timestamp   int64   // maximal sample timestamp in segment
 *     remainder_size     uint32  // rest of internal buffers capacity
 *     source_state       uintptr // pointer to internal source state
 *     error              []byte  // error string if thrown
 * }
 */
void prompp_wal_encoder_add_with_stale_nans(void* args, void* res);

/**
 * @brief Destroy source state and mark all series as stale
 *
 * @param args {
 *     encoder      uintptr // pointer to constructed encoder
 *     stale_ts     int64   // timestamp for StaleNaNs
 *     source_state uintptr // pointer to source state (null on first call)
 * }
 * @param res {
 *     samples            uint32  // number of samples in segment
 *     series             uint32  // number of series in segment
 *     earliest_timestamp int64   // minimal sample timestamp in segment
 *     latest_timestamp   int64   // maximal sample timestamp in segment
 *     remainder_size     uint32  // rest of internal buffers capacity
 *     error              []byte  // error string if thrown
 * }
 */
void prompp_wal_encoder_collect_source(void* args, void* res);

/**
 * @brief Flush segment
 *
 * @param args {
 *     encoder uintptr // pointer to constructed encoder
 * }
 * @param res {
 *     samples            uint32  // number of samples in segment
 *     series             uint32  // number of series in segment
 *     earliest_timestamp int64   // minimal sample timestamp in segment
 *     latest_timestamp   int64   // maximal sample timestamp in segment
 *     remainder_size     uint32  // rest of internal buffers capacity
 *     segment            []byte  // segment content
 *     error              []byte  // error string if thrown
 * }
 */
void prompp_wal_encoder_finalize(void* args, void* res);

//
// EncoderLightweight
//

/**
 * @brief Construct a new WAL EncoderLightweight
 *
 * @param args {
 *     shardID            uint16  // shard number
 *     logShards          uint8   // logarithm to the base 2 of total shards count
 * }
 * @param res {
 *     encoderLightweight uintptr // pointer to constructed encoder
 * }
 */
void prompp_wal_encoder_lightweight_ctor(void* args, void* res);

/**
 * @brief Destroy EncoderLightweight
 *
 * @param args {
 *     encoderLightweight uintptr // pointer to constructed encoder
 * }
 */
void prompp_wal_encoder_lightweight_dtor(void* args);

/**
 * @brief Add data to current segment
 *
 * @param args {
 *     encoderLightweight uintptr      // pointer to constructed encoder
 *     hashdex            uintptr      // pointer to filled hashdex
 * }
 * @param res {
 *     earliestTimestamp  int64        // minimal sample timestamp in segment
 *     latestTimestamp    int64        // maximal sample timestamp in segment
 *     allocatedMemory    uint64       // size of allocated memory for label sets;
 *     samples            uint32       // number of samples in segment
 *     series             uint32       // number of series in segment
 *     remainderSize      uint32       // rest of internal buffers capacity
 *     error              []byte       // error string if thrown
 * }
 */
void prompp_wal_encoder_lightweight_add(void* args, void* res);

/**
 * @brief Add inner series to current segment
 *
 * @param args {
 *     incomingInnerSeries []InnerSeries // go slice with incoming InnerSeries;
 *     encoderLightweight  uintptr        // pointer to constructed encoder;
 * }
 * @param res {
 *     earliestTimestamp   int64          // minimal sample timestamp in segment
 *     latestTimestamp     int64          // maximal sample timestamp in segment
 *     allocatedMemory     uint64         // size of allocated memory for label sets;
 *     samples             uint32         // number of samples in segment
 *     series              uint32         // number of series in segment
 *     remainderSize       uint32         // rest of internal buffers capacity
 *     error               []byte         // error string if thrown
 * }
 */
void prompp_wal_encoder_lightweight_add_inner_series(void* args, void* res);

/**
 * @brief Add relabeled series to current segment
 *
 * @param args {
 *     incomingRelabeledSeries []*RelabeledSeries // go slice with incoming RelabeledSeries;
 *     encoderLightweight      uintptr            // pointer to constructed encoder
 *     relabelerStateUpdate    uintptr            // pointer to constructed RelabelerStateUpdate;
 * }
 * @param res {
 *     earliestTimestamp       int64              // minimal sample timestamp in segment
 *     latestTimestamp         int64              // maximal sample timestamp in segment
 *     allocatedMemory         uint64             // size of allocated memory for label sets;
 *     samples                 uint32             // number of samples in segment
 *     series                  uint32             // number of series in segment
 *     remainderSize           uint32             // rest of internal buffers capacity
 *     error                   []byte             // error string if thrown
 * }
 */
void prompp_wal_encoder_lightweight_add_relabeled_series(void* args, void* res);

/**
 * @brief Flush segment
 *
 * @param args {
 *     encoderLightweight uintptr // pointer to constructed encoder
 * }
 * @param res {
 *     earliestTimestamp  int64   // minimal sample timestamp in segment
 *     latestTimestamp    int64   // maximal sample timestamp in segment
 *     allocatedMemory    uint64  // size of allocated memory for label sets;
 *     samples            uint32  // number of samples in segment
 *     series             uint32  // number of series in segment
 *     remainderSize      uint32  // rest of internal buffers capacity
 *     error              []byte  // error string if thrown
 * }
 */
void prompp_wal_encoder_lightweight_finalize(void* args, void* res);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Destroy hashdex
 *
 * @param args {
 *     hashdex uintptr // pointer to constructed hashdex
 * }
 */
void prompp_wal_hashdex_dtor(void* args);

/**
 * @brief Construct a new WAL Hashdex
 *
 * @param args { // limits for incoming data
 *     max_label_name_length          uint32
 *     max_label_value_length         uint32
 *     max_label_names_per_timeseries uint32
 *     max_timeseries_count           uint64 // native size_t on supported 64-bit targets
 * }
 * @param res {
 *     hashdex uintptr // pointer to constructed hashdex
 * }
 */
void prompp_wal_protobuf_hashdex_ctor(void* args, void* res);

/**
 * @brief Fill hashdex from compressed via snappy protobuf
 *
 * Hashdex only indexing protobuf and doesn't copy all data.
 * Caller should preserve original protobuf content at the same
 * memory address to use hashdex in next call.
 *
 * @param args {
 *     hashdex             uintptr // pointer to constructed hashdex
 *     compressed_protobuf []byte  // compressed via snappy RemoteWrite protobuf content
 * }
 * @param res {
 *     // this data is a view over protobuf memory and shouldn't be destroyed explicitely
 *     cluster string // value of label cluster from first sample
 *     replica string // value of label __replica__ from first sample
 *     error   []byte // error string if thrown
 *     skipped_series_with_duplicate_label_name uint32 // number of series skipped because of a repeated label name
 *     series uint32 // retained entries, including any parsed before an error
 *     samples uint32 // samples in the retained entries
 * }
 */
void prompp_wal_protobuf_hashdex_snappy_presharding(void* args, void* res);

/**
 * @brief Get parsed metadata
 *
 * @param args {
 *     hashdex uintptr
 * }
 * @param res {
 *     metadata []struct {
 *        metric_name string
 *        text string
 *        type uint32
 *     }
 * }
 */
void prompp_wal_protobuf_hashdex_get_metadata(void* args, void* res);

/**
 * @brief Construct a new WAL GoModelHashdex
 *
 * @param args { // limits for incoming data
 *     max_label_name_length          uint32
 *     max_label_value_length         uint32
 *     max_label_names_per_timeseries uint32
 *     max_timeseries_count           uint64 // native size_t on supported 64-bit targets
 * }
 * @param res {
 *     hashdex uintptr // pointer to constructed hashdex
 * }
 */
void prompp_wal_go_model_hashdex_ctor(void* args, void* res);

/**
 * @brief Fill hashdex from Go memory
 *
 * Hashdex only indexing go memory (model.TimeSeries) and doesn't copy all data.
 * Caller should preserve original protobuf content at the same
 * memory address to use hashdex in next call.
 *
 * @param args {
 *     hashdex  uintptr // pointer to constructed hashdex
 *     data     []model.TimeSeries  // Go content
 * }
 * @param res {
 *     // this data is a view over go memory and shouldn't be destroyed explicitely
 *     cluster string // value of label cluster from first sample
 *     replica string // value of label __replica__ from first sample
 *     error   []byte // error string if thrown
 *     entries uint32 // retained entries, including any parsed before an error
 * }
 */
void prompp_wal_go_model_hashdex_presharding(void* args, void* res);

/**
 * @brief Construct a new PromPP::WAL::hashdex::Scraper based on Prometheus parser
 *
 * @param res {
 *     hashdex uintptr // pointer to constructed hashdex
 * }
 */
void prompp_wal_prometheus_scraper_hashdex_ctor(void* res);

/**
 * @brief Parse scraped buffer
 *
 * @param args {
 *     hashdex           uintptr
 *     buffer            []byte // buffer will be modified by parser
 *     default_timestamp int64
 * }
 * @param res {
 *     error uint32 // value of PromPP::WAL::hashdex::Scraper::Error
 *     scraped uint32 // retained sample entries, including any parsed before an error
 * }
 */
void prompp_wal_prometheus_scraper_hashdex_parse(void* args, void* res);

/**
 * @brief Get scraped metadata
 *
 * @param args {
 *     hashdex uintptr
 * }
 * @param res {
 *     metadata []struct {
 *        metric_name string
 *        text string
 *        type uint32
 *     }
 * }
 */
void prompp_wal_prometheus_scraper_hashdex_get_metadata(void* args, void* res);

/**
 * @brief Construct a new PromPP::WAL::hashdex::Scraper based on OpenMetrics parser
 *
 * @param res {
 *     hashdex uintptr // pointer to constructed hashdex
 * }
 */
void prompp_wal_open_metrics_scraper_hashdex_ctor(void* res);

/**
 * @brief Parse scraped buffer
 *
 * @param args {
 *     hashdex           uintptr
 *     buffer            []byte // buffer will be modified by parser
 *     default_timestamp int64
 * }
 * @param res {
 *     error uint32 // value of PromPP::WAL::hashdex::Scraper::Error
 *     scraped uint32 // retained sample entries, including any parsed before an error
 * }
 */
void prompp_wal_open_metrics_scraper_hashdex_parse(void* args, void* res);

/**
 * @brief Get scraped metadata
 *
 * @param args {
 *     hashdex uintptr
 * }
 * @param res {
 *     metadata []struct {
 *        metric_name string
 *        text string
 *        type uint32
 *     }
 * }
 */
void prompp_wal_open_metrics_scraper_hashdex_get_metadata(void* args, void* res);

/**
 * @brief Construct a new PromPP::WAL::hashdex::GoHead hashdex
 *
 * @param res {
 *     hashdex uintptr // pointer to constructed hashdex
 * }
 */
void prompp_wal_go_head_hashdex_ctor(void* res);

/**
 * @brief Fill hashdex from Go Head
 *
 * @param args {
 *     hashdex  uintptr // pointer to constructed hashdex
 *     lss uintptr      // pointer to constructed lss
 *     dataStorage uintptr // pointer to constructed DataStorage
 * }
 * @param res {
 *     series uint32 // input label sets, including empty entries
 *     samples uint32 // samples in those entries
 * }
 */
void prompp_wal_go_head_hashdex_presharding(void* args, void* res);

#ifdef __cplusplus
}  // extern "C"
#endif
#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief return determined flavor
 *
 * @param res {
 *   flavor string
 * }
 */
void prompp_get_flavor(void* res);

#ifdef __cplusplus
}
#endif
