#ifdef __cplusplus
extern "C" {
#endif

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
void prompp_series_data_serialization_serialized_data_series_refs(void* args, void* res);

/**
 * @brief Create a decode iterator for corresponding chunk_ref.
 *
 * @param args {
 *     serializedData uintptr // pointer to serialized data.
 *     chunk_ref uint32 // inner chunk id.
 * }
 *
 */
void prompp_series_data_serialization_serialized_data_iterator_ctor(void* args);

/**
 * @brief Advance decode iterator.
 *
 * @param iterator uintptr // pointer to decode iterator
 *
 */
void prompp_series_data_serialization_serialized_data_iterator_next(void* iterator);

/**
 * @brief Advance decode iterator until referenced sample is gte targetTimestamp.
 *
 * @param args {
 *     iterator uintptr // pointer to decode iterator
 *     targetTimestamp int64 // target timestamp
 * }
 *
 */
void prompp_series_data_serialization_serialized_data_iterator_seek(void* args);

/**
 * @brief Reset a decode iterator for corresponding chunk_ref.
 *
 * @param args {
 *     serializedData uintptr // pointer to serialized data.
 *     iterator uintptr // pointer to decode iterator
 *     chunkRef uint32 // inner chunk id.
 * }
 *
 */
void prompp_series_data_serialization_serialized_data_iterator_reset(void* args);

/**
 * @brief Destroy serialized data object.
 *
 * @param args {
 *     serializedData uintptr // pointer to serialized data.
 * }
 *
 */
void prompp_series_data_serialization_serialized_data_dtor(void* args);

#ifdef __cplusplus
}  // extern "C"
#endif
