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
 *     limit       int          // statistics limit; 0 returns only the series counts
 * }
 *
 * @param res {
 *     status struct {          // head status
 *          time_interval struct {
 *              min int64
 *              max int64
 *          }                   // filled by prompp_get_head_status_data_storage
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
 *          num_series        uint32 // total records in the LSS
 *          chunk_count       uint32 // filled by prompp_get_head_status_data_storage
 *          num_label_pairs   uint32
 *          active_num_series uint32 // marked series in the LSS, filled only when limit == 0
 *     }
 * }
 */
void prompp_get_head_status_lss(void* args, void* res);

/**
 * @brief Fill time_interval and chunk_count in the status struct from data storage.
 *
 * @param args {
 *     dataStorage uintptr      // pointer to constructed data storage
 * }
 *
 * @param res {
 *     status struct {...}      // same layout as prompp_get_head_status_lss
 * }
 */
void prompp_get_head_status_data_storage(void* args, void* res);

#ifdef __cplusplus
}  // extern "C"
#endif
