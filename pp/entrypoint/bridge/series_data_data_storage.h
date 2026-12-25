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
