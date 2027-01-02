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
 * @brief Create a label-only snapshot without building the global sort index.
 * @param args pointer to the source LSS handle
 * @param res destination snapshot handle, for unsorted reads only
 */
void prompp_create_unsorted_snapshot_lss(void* args, void* res);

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
