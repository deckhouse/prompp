#ifdef __cplusplus
extern "C" {
#endif

/**
 * @brief Return the total and marked series counts from LSS without collecting label statistics.
 *
 * @param args {
 *     lss uintptr // pointer to constructed queryable LSS
 * }
 *
 * @param res {
 *     num_series        uint32 // total records in the LSS
 *     active_num_series uint32 // marked series in the LSS
 * }
 */
void prompp_get_head_series_counts(void* args, void* res);

/**
 * @brief Return label statistics from LSS without counting marked series.
 *
 * Free the slice arrays with prompp_free_head_lss_status. Strings borrow LSS memory.
 *
 * @param args {
 *     lss   uintptr // pointer to constructed queryable LSS
 *     limit int     // maximum entries per top list; 0 returns only num_series
 * }
 *
 * @param res {
 *     label_value_count_by_label_name []struct {
 *         name string
 *         count uint32
 *     }
 *     series_count_by_metric_name []struct {
 *         name string
 *         count uint32
 *     }
 *     memory_in_bytes_by_label_name []struct {
 *         name string
 *         size uint32
 *     }
 *     series_count_by_label_value_pair []struct {
 *         name string
 *         value string
 *         count uint32
 *     }
 *     num_series      uint32 // total records in the LSS
 *     num_label_pairs uint32
 * }
 */
void prompp_get_head_lss_status(void* args, void* res);

/**
 * @brief Destroy the LSS status and free its slice arrays, but not the borrowed strings.
 *
 * @param args {
 *     status struct {...} // result of prompp_get_head_lss_status
 * }
 */
void prompp_free_head_lss_status(void* args);

/**
 * @brief Return the sample time interval and non-empty chunk count from data storage.
 *
 * @param args {
 *     data_storage uintptr // pointer to constructed data storage
 * }
 *
 * @param res {
 *     time_interval struct {
 *         min int64
 *         max int64
 *     }
 *     chunk_count uint32
 * }
 */
void prompp_get_head_data_storage_status(void* args, void* res);

#ifdef __cplusplus
}  // extern "C"
#endif
