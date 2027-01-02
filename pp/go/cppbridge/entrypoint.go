package cppbridge

// #cgo CFLAGS: -I.
// #cgo asan CFLAGS: -fsanitize=address
// #cgo LDFLAGS: -L${SRCDIR}
// #cgo asan LDFLAGS: -fsanitize=address
// #cgo arm64,!asan,!dbg LDFLAGS: ${SRCDIR}/arm64_entrypoint_init_aio_opt.a
// #cgo arm64,!asan,!dbg LDFLAGS: ${SRCDIR}/arm64_armv8_a_entrypoint_aio_prefixed_opt.a
// #cgo arm64,!asan,!dbg LDFLAGS: ${SRCDIR}/arm64_armv8_a_crc_entrypoint_aio_prefixed_opt.a
// #cgo arm64,!asan,dbg LDFLAGS: ${SRCDIR}/arm64_entrypoint_init_aio_dbg.a
// #cgo arm64,!asan,dbg LDFLAGS: ${SRCDIR}/arm64_armv8_a_entrypoint_aio_prefixed_dbg.a
// #cgo arm64,!asan,dbg LDFLAGS: ${SRCDIR}/arm64_armv8_a_crc_entrypoint_aio_prefixed_dbg.a
// #cgo arm64,asan,!dbg LDFLAGS: ${SRCDIR}/arm64_entrypoint_init_aio_opt_asan.a
// #cgo arm64,asan,!dbg LDFLAGS: ${SRCDIR}/arm64_armv8_a_entrypoint_aio_prefixed_opt_asan.a
// #cgo arm64,asan,!dbg LDFLAGS: ${SRCDIR}/arm64_armv8_a_crc_entrypoint_aio_prefixed_opt_asan.a
// #cgo arm64,asan,dbg LDFLAGS: ${SRCDIR}/arm64_entrypoint_init_aio_dbg_asan.a
// #cgo arm64,asan,dbg LDFLAGS: ${SRCDIR}/arm64_armv8_a_entrypoint_aio_prefixed_dbg_asan.a
// #cgo arm64,asan,dbg LDFLAGS: ${SRCDIR}/arm64_armv8_a_crc_entrypoint_aio_prefixed_dbg_asan.a
// #cgo amd64,!asan,!dbg LDFLAGS: ${SRCDIR}/amd64_entrypoint_init_aio_opt.a
// #cgo amd64,!asan,!dbg LDFLAGS: ${SRCDIR}/amd64_k8_entrypoint_aio_prefixed_opt.a
// #cgo amd64,!asan,!dbg LDFLAGS: ${SRCDIR}/amd64_nehalem_entrypoint_aio_prefixed_opt.a
// #cgo amd64,!asan,!dbg LDFLAGS: ${SRCDIR}/amd64_haswell_entrypoint_aio_prefixed_opt.a
// #cgo amd64,!asan,dbg LDFLAGS: ${SRCDIR}/amd64_entrypoint_init_aio_dbg.a
// #cgo amd64,!asan,dbg LDFLAGS: ${SRCDIR}/amd64_k8_entrypoint_aio_prefixed_dbg.a
// #cgo amd64,!asan,dbg LDFLAGS: ${SRCDIR}/amd64_nehalem_entrypoint_aio_prefixed_dbg.a
// #cgo amd64,!asan,dbg LDFLAGS: ${SRCDIR}/amd64_haswell_entrypoint_aio_prefixed_dbg.a
// #cgo amd64,asan,!dbg LDFLAGS: ${SRCDIR}/amd64_entrypoint_init_aio_opt_asan.a
// #cgo amd64,asan,!dbg LDFLAGS: ${SRCDIR}/amd64_k8_entrypoint_aio_prefixed_opt_asan.a
// #cgo amd64,asan,!dbg LDFLAGS: ${SRCDIR}/amd64_nehalem_entrypoint_aio_prefixed_opt_asan.a
// #cgo amd64,asan,!dbg LDFLAGS: ${SRCDIR}/amd64_haswell_entrypoint_aio_prefixed_opt_asan.a
// #cgo amd64,asan,dbg LDFLAGS: ${SRCDIR}/amd64_entrypoint_init_aio_dbg_asan.a
// #cgo amd64,asan,dbg LDFLAGS: ${SRCDIR}/amd64_k8_entrypoint_aio_prefixed_dbg_asan.a
// #cgo amd64,asan,dbg LDFLAGS: ${SRCDIR}/amd64_nehalem_entrypoint_aio_prefixed_dbg_asan.a
// #cgo amd64,asan,dbg LDFLAGS: ${SRCDIR}/amd64_haswell_entrypoint_aio_prefixed_dbg_asan.a
// #cgo !static LDFLAGS: -lstdc++ -lm -lgcc_eh -Wl,--push-state -Wl,-Bstatic -lunwind
// #cgo !static LDFLAGS: -Wl,--pop-state -llzma -lstdc++exp
// #cgo static LDFLAGS: -static -static-libgcc -static-libstdc++
// #cgo static LDFLAGS: -lstdc++ -lm -lgcc_eh -lunwind -llzma -lstdc++exp
// #include "entrypoint.h"
import "C" //nolint:gocritic // because otherwise it won't work

import (
	"runtime"
	"time"
	"unsafe" //nolint:gocritic // because otherwise it won't work

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/prometheus/pp/go/cppbridge/fastcgo"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/util"
)

type (
	CppStdVector                         = [C.Sizeof_StdVector]byte
	CppBareBonesVector                   = [C.Sizeof_BareBonesVector]byte
	CppRoaringBitset                     = [C.Sizeof_RoaringBitset]byte
	CppSerializedDataSamplesIterator     = [C.Sizeof_SerializedDataSamplesIterator]byte
	CppSerializedDataAggregationIterator = [C.Sizeof_SerializedDataAggregationIterator]byte
	CppSerializedDataMultiSeriesIterator = [C.Sizeof_MultiSeriesDecodeIterator]byte
	CppMetricsIterator                   = [C.Sizeof_MetricsIterator]byte
	CppSegmentSamplesStorage             = [C.Sizeof_SegmentSamplesStorage]byte
	CppRemoteWriteMessageEncoder         = [C.Sizeof_RemoteWriteMessageEncoder]byte
	CppSegmentSamplesStorageListIterator = [C.Sizeof_SegmentSamplesStorageListIterator]byte
)

const (
	GoLabelsSize = C.Sizeof_GoLabels
)

// Keep the [SeriesRef] layout in sync with the C++ ABI assertions.
var (
	_ [8]byte = [unsafe.Sizeof(SeriesRef{})]byte{}
	_ [4]byte = [unsafe.Offsetof(SeriesRef{}.ChunkRef)]byte{}
)

var (
	// per_goroutine_relabeler input_relabeling
	perGoroutineRelabelerInputRelabelingSum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "per_goroutine_relabeler", "method": "input_relabeling"},
		},
	)
	perGoroutineRelabelerInputRelabelingCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "per_goroutine_relabeler", "method": "input_relabeling"},
		},
	)

	// per_goroutine_relabeler input_relabeling_from_cache
	perGoroutineRelabelerInputRelabelingFromCacheSum = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help: "The time duration cpp call.",
			ConstLabels: prometheus.Labels{
				"object": "per_goroutine_relabeler",
				"method": "input_relabeling_from_cache",
			},
		},
	)
	perGoroutineRelabelerInputRelabelingFromCacheCount = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help: "The time duration cpp call.",
			ConstLabels: prometheus.Labels{
				"object": "per_goroutine_relabeler",
				"method": "input_relabeling_from_cache",
			},
		},
	)

	// per_goroutine_relabeler relabeling_with_stalenans
	perGoroutineRelabelerInputRelabelingWithStalenansSum = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help: "The time duration cpp call.",
			ConstLabels: prometheus.Labels{
				"object": "per_goroutine_relabeler",
				"method": "relabeling_with_stalenans",
			},
		},
	)
	perGoroutineRelabelerInputRelabelingWithStalenansCount = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help: "The time duration cpp call.",
			ConstLabels: prometheus.Labels{
				"object": "per_goroutine_relabeler",
				"method": "relabeling_with_stalenans",
			},
		},
	)

	// per_goroutine_relabeler relabeling_with_stalenans_from_cache
	perGoroutineRelabelerInputRelabelingWithStalenansFromCacheSum = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help: "The time duration cpp call.",
			ConstLabels: prometheus.Labels{
				"object": "per_goroutine_relabeler",
				"method": "relabeling_with_stalenans_from_cache",
			},
		},
	)
	perGoroutineRelabelerInputRelabelingWithStalenansFromCacheCount = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help: "The time duration cpp call.",
			ConstLabels: prometheus.Labels{
				"object": "per_goroutine_relabeler",
				"method": "relabeling_with_stalenans_from_cache",
			},
		},
	)

	// per_goroutine_relabeler input_transition_relabeling
	perGoroutineRelabelerInputTransitionRelabelingSum = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help: "The time duration cpp call.",
			ConstLabels: prometheus.Labels{
				"object": "per_goroutine_relabeler",
				"method": "input_transition_relabeling",
			},
		},
	)
	perGoroutineRelabelerInputTransitionRelabelingCount = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help: "The time duration cpp call.",
			ConstLabels: prometheus.Labels{
				"object": "per_goroutine_relabeler",
				"method": "input_transition_relabeling",
			},
		},
	)

	// per_goroutine_relabeler input_transition_relabeling_only_read
	perGoroutineRelabelerInputTransitionRelabelingOnlyReadSum = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help: "The time duration cpp call.",
			ConstLabels: prometheus.Labels{
				"object": "per_goroutine_relabeler",
				"method": "input_transition_relabeling_only_read",
			},
		},
	)
	perGoroutineRelabelerInputTransitionRelabelingOnlyReadCount = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help: "The time duration cpp call.",
			ConstLabels: prometheus.Labels{
				"object": "per_goroutine_relabeler",
				"method": "input_transition_relabeling_only_read",
			},
		},
	)

	// per_goroutine_relabeler append_relabeler_series
	perGoroutineRelabelerAppendRelabelerSeriesSum = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "per_goroutine_relabeler", "method": "append_relabeler_series"},
		},
	)
	perGoroutineRelabelerAppendRelabelerSeriesCount = util.NewUnconflictRegisterer(
		prometheus.DefaultRegisterer,
	).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "per_goroutine_relabeler", "method": "append_relabeler_series"},
		},
	)

	// input_relabeler update_relabeler_state
	inputRelabelerUpdateRelabelerStateSum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "input_relabeler", "method": "update_relabeler_state"},
		},
	)
	inputRelabelerUpdateRelabelerStateCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "input_relabeler", "method": "update_relabeler_state"},
		},
	)

	// head_data_storage allocated_memory
	headDataStorageAllocatedMemorySum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_data_storage", "method": "allocated_memory"},
		},
	)
	headDataStorageAllocatedMemoryCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_data_storage", "method": "allocated_memory"},
		},
	)

	// head_data_storage query
	headDataStorageQuerySum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_data_storage", "method": "query"},
		},
	)
	headDataStorageQueryCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_data_storage", "method": "query"},
		},
	)

	// head_data_storage query final
	headDataStorageQueryFinalSum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_data_storage", "method": "query_final"},
		},
	)
	headDataStorageQueryFinalCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_data_storage", "method": "query_final"},
		},
	)

	// head_data_storage encode_inner_series_slice
	headDataStorageEncodeInnerSeriesSliceSum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_data_storage", "method": "encode_inner_series_slice"},
		},
	)
	headDataStorageEncodeInnerSeriesSliceCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_data_storage", "method": "encode_inner_series_slice"},
		},
	)

	// head_data_storage merge_out_of_order_chunks
	headDataStorageMergeOutOfOrderChunksSum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_data_storage", "method": "merge_out_of_order_chunks"},
		},
	)
	headDataStorageMergeOutOfOrderChunksCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_data_storage", "method": "merge_out_of_order_chunks"},
		},
	)

	// prometheus_hashdex parse
	prometheusHashdexParseSum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "prometheus_hashdex", "method": "parse"},
		},
	)
	prometheusHashdexParseCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "prometheus_hashdex", "method": "parse"},
		},
	)

	// open_metrics_hashdex parse
	openMetricsHashdexParseSum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "open_metrics_hashdex", "method": "parse"},
		},
	)
	openMetricsHashdexParseCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "open_metrics_hashdex", "method": "parse"},
		},
	)

	// head_wal_encoder add_inner_series
	headWalEncoderAddInnerSeriesSum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_wal_encoder", "method": "add_inner_series"},
		},
	)
	headWalEncoderAddInnerSeriesCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_wal_encoder", "method": "add_inner_series"},
		},
	)

	// head_wal_encoder finalize
	headWalEncoderFinalizeSum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_wal_encoder", "method": "finalize"},
		},
	)
	headWalEncoderFinalizeCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "head_wal_encoder", "method": "finalize"},
		},
	)

	// chunk_recoder recode_next_chunk
	chunkRecoderRecodeNextChunkSum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "chunk_recoder", "method": "recode_next_chunk"},
		},
	)
	chunkRecoderRecodeNextChunkCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "chunk_recoder", "method": "recode_next_chunk"},
		},
	)

	// lss allocated_memory
	lssAllocatedMemorySum = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_sum",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "lss", "method": "allocated_memory"},
		},
	)
	lssAllocatedMemoryCount = util.NewUnconflictRegisterer(prometheus.DefaultRegisterer).NewCounter(
		prometheus.CounterOpts{
			Name:        "prompp_cppbridge_unsafecall_nanoseconds_count",
			Help:        "The time duration cpp call.",
			ConstLabels: prometheus.Labels{"object": "lss", "method": "allocated_memory"},
		},
	)
)

func freeBytes(b []byte) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_free_bytes,
		uintptr(unsafe.Pointer(&b)),
	)
	runtime.KeepAlive(b)
}

// FeatureFlags configures C++ entrypoint behavior.
type FeatureFlags struct {
	features C.PromppFeatures
}

// DisableScraperFullUTF8 selects legacy per-token UTF-8 validation.
func (f *FeatureFlags) DisableScraperFullUTF8() {
	f.features.scraper_validate_utf_per_token = true
}

// SkipNoSamplesSeries hashdex skip no samples series.
func (f *FeatureFlags) SkipNoSamplesSeries() {
	f.features.skip_no_samples_series = true
}

// InitializeFeatureFlags configures C++ features once at startup.
// Passing zero FeatureFlags freezes the default configuration.
func InitializeFeatureFlags(features FeatureFlags) {
	initializeFeatureFlags(features)
}

func initializeFeatureFlags(features FeatureFlags) {
	args := struct {
		features C.PromppFeatures
	}{
		features: features.features,
	}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_feature_flags_initialize,
		uintptr(unsafe.Pointer(&args)),
	)
}

// GetFlavor returns recognized architecture flavor
//
//revive:disable:confusing-naming // wrapper
func getFlavor() string {
	var res struct {
		flavor string
	}
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_get_flavor,
		uintptr(unsafe.Pointer(&res)),
	)
	return res.flavor
}

func memInfo() (res MemInfo) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_mem_info,
		uintptr(unsafe.Pointer(&res)),
	)
	return res
}

func dumpMemoryProfile(filename string) int {
	// prof.dump synchronously walks the heap and writes the whole profile to the file before
	// returning, which can take a long time for large heaps. Unlike the other short entrypoint
	// calls this is therefore a regular cgo call (not fastcgo): the goroutine parks in _Gsyscall
	// and frees its P for the duration instead of blocking the scheduler with a busy P.
	//
	// A regular cgo call is subject to the cgo pointer checker, so the filename cannot be passed
	// as a Go string header (a Go pointer to Go memory). We copy it into a byte slice, pin that
	// slice for the duration of the call, and hand C a {data, size} pair matching Go::String.
	nameBytes := append([]byte(filename), 0)

	var pinner runtime.Pinner
	pinner.Pin(&nameBytes[0])
	defer pinner.Unpin()

	args := struct {
		data *byte
		size uintptr
	}{&nameBytes[0], uintptr(len(filename))}

	res := struct {
		error int
	}{0}

	testGC()
	C.prompp_dump_memory_profile(unsafe.Pointer(&args), unsafe.Pointer(&res))
	return res.error
}

//
// ProtobufHashdex
//

func walProtobufHashdexCtor(limits WALHashdexLimits) uintptr {
	var res struct {
		hashdex uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_protobuf_hashdex_ctor,
		uintptr(unsafe.Pointer(&limits)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.hashdex
}

func walHashdexDtor(hashdex uintptr) {
	args := struct {
		hashdex uintptr
	}{hashdex}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_hashdex_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func walProtobufHashdexSnappyPresharding(
	hashdex uintptr,
	compressedProtobuf []byte,
) (cluster, replica string, skippedSeries uint32, err []byte) {
	args := struct {
		hashdex            uintptr
		compressedProtobuf []byte
	}{hashdex, compressedProtobuf}
	var res struct {
		cluster   string
		replica   string
		exception []byte
		// skippedSeries is the number of series with a repeated label name.
		skippedSeries uint32
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_protobuf_hashdex_snappy_presharding,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.cluster, res.replica, res.skippedSeries, res.exception
}

func walProtobufHashdexGetMetadata(hashdex uintptr) []WALScraperHashdexMetadata {
	args := struct {
		hashdex uintptr
	}{hashdex}
	var res struct {
		metadata []WALScraperHashdexMetadata
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_protobuf_hashdex_get_metadata,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.metadata
}

//
// GoModelHashdex
//

func walGoModelHashdexCtor(limits WALHashdexLimits) uintptr {
	var res struct {
		hashdex uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_go_model_hashdex_ctor,
		uintptr(unsafe.Pointer(&limits)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.hashdex
}

func walGoModelHashdexPresharding(hashdex uintptr, data []model.TimeSeries) (cluster, replica string, err []byte) {
	args := struct {
		hashdex uintptr
		data    []model.TimeSeries
	}{hashdex, data}
	var res struct {
		cluster   string
		replica   string
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_go_model_hashdex_presharding,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.cluster, res.replica, res.exception
}

//
// Encoder
//

// walEncodersVersion - return current encoders version.
func walEncodersVersion() uint8 {
	var res struct {
		encoders_version uint8
	}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_encoders_version,
		uintptr(unsafe.Pointer(&res)),
	)

	return res.encoders_version
}

// walEncoderCtor - wrapper for constructor C-Encoder.
func walEncoderCtor(shardID uint16, logShards uint8) uintptr {
	args := struct {
		shardID   uint16
		logShards uint8
	}{shardID, logShards}
	var res struct {
		encoder uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.encoder
}

// walEncoderAdd - add to encode incoming data(ShardedData) through C++ encoder.
func walEncoderAdd(encoder, hashdex uintptr) (stats WALEncoderStats, exception []byte) {
	args := struct {
		encoder uintptr
		hashdex uintptr
	}{encoder, hashdex}
	var res struct {
		WALEncoderStats
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_add,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.WALEncoderStats, res.exception
}

func walEncoderAddInnerSeries(encoder uintptr, innerSeries []InnerSeries) (stats WALEncoderStats, exception []byte) {
	args := struct {
		innerSeries []InnerSeries
		encoder     uintptr
	}{innerSeries, encoder}
	var res struct {
		WALEncoderStats
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_add_inner_series,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.WALEncoderStats, res.exception
}

func walEncoderAddRelabeledSeries(
	encoder uintptr,
	relabeledSeries *RelabeledSeries,
	relabelerStateUpdate *RelabelerStateUpdate,
) (stats WALEncoderStats, exception []byte) {
	args := struct {
		relabelerStateUpdate *RelabelerStateUpdate
		relabeledSeries      *RelabeledSeries
		encoder              uintptr
	}{relabelerStateUpdate, relabeledSeries, encoder}
	var res struct {
		WALEncoderStats
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_add_relabeled_series,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.WALEncoderStats, res.exception
}

// walEncoderFinalize - finalize the encoded data in the C++ encoder to Segment.
func walEncoderFinalize(encoder uintptr) (stats WALEncoderStats, segment, exception []byte) {
	args := struct {
		encoder uintptr
	}{encoder}
	var res struct {
		WALEncoderStats
		segment   []byte
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_finalize,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.WALEncoderStats, res.segment, res.exception
}

// walEncoderAddWithStaleNans - add to encode incoming data(ShardedData)
// to current segment and mark as stale obsolete series through C++ encoder.
func walEncoderAddWithStaleNans(
	encoder, hashdex, sourceState uintptr,
	staleTS int64,
) (stats WALEncoderStats, state uintptr, exception []byte) {
	args := struct {
		encoder     uintptr
		hashdex     uintptr
		staleTS     int64
		sourceState uintptr
	}{encoder, hashdex, staleTS, sourceState}
	var res struct {
		WALEncoderStats
		sourceState uintptr
		exception   []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_add_with_stale_nans,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.WALEncoderStats, res.sourceState, res.exception
}

// walEncoderCollectSource - destroy source state and mark all series as stale.
func walEncoderCollectSource(encoder, sourceState uintptr, staleTS int64) (stats WALEncoderStats, exception []byte) {
	args := struct {
		encoder     uintptr
		staleTS     int64
		sourceState uintptr
	}{encoder, staleTS, sourceState}
	var res struct {
		WALEncoderStats
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_collect_source,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.WALEncoderStats, res.exception
}

// walEncoderDtor - wrapper for destructor C-Encoder.
func walEncoderDtor(encoder uintptr) {
	args := struct {
		encoder uintptr
	}{encoder}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_encoder_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

//
// EncoderLightweight
//

// walEncoderLightweightCtor - wrapper for constructor C-EncoderLightweight.
func walEncoderLightweightCtor(shardID uint16, logShards uint8) uintptr {
	args := struct {
		shardID   uint16
		logShards uint8
	}{shardID, logShards}
	var res struct {
		encoder uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_lightweight_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.encoder
}

// walEncoderLightweightAdd - add to encode incoming data(ShardedData) through C++ EncoderLightweight.
func walEncoderLightweightAdd(encoder, hashdex uintptr) (stats WALEncoderStats, exception []byte) {
	args := struct {
		encoder uintptr
		hashdex uintptr
	}{encoder, hashdex}
	var res struct {
		WALEncoderStats
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_lightweight_add,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.WALEncoderStats, res.exception
}

// walEncoderLightweightAddInnerSeries - add inner series to current segment.
func walEncoderLightweightAddInnerSeries(
	encoder uintptr,
	innerSeries []InnerSeries,
) (stats WALEncoderStats, exception []byte) {
	args := struct {
		innerSeries []InnerSeries
		encoder     uintptr
	}{innerSeries, encoder}
	var res struct {
		WALEncoderStats
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_lightweight_add_inner_series,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.WALEncoderStats, res.exception
}

// walEncoderLightweightAddRelabeledSeries - add relabeled series to current segment.
func walEncoderLightweightAddRelabeledSeries(
	encoder uintptr,
	relabeledSeries *RelabeledSeries,
	relabelerStateUpdate *RelabelerStateUpdate,
) (stats WALEncoderStats, exception []byte) {
	args := struct {
		relabelerStateUpdate *RelabelerStateUpdate
		relabeledSeries      *RelabeledSeries
		encoder              uintptr
	}{relabelerStateUpdate, relabeledSeries, encoder}
	var res struct {
		WALEncoderStats
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_lightweight_add_relabeled_series,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.WALEncoderStats, res.exception
}

// walEncoderLightweightFinalize - finalize the encoded data in the C++ EncoderLightweight to Segment.
func walEncoderLightweightFinalize(encoder uintptr) (stats WALEncoderStats, segment, exception []byte) {
	args := struct {
		encoder uintptr
	}{encoder}
	var res struct {
		WALEncoderStats
		segment   []byte
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_encoder_lightweight_finalize,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.WALEncoderStats, res.segment, res.exception
}

// walEncoderLightweightDtor - wrapper for destructor C-EncoderLightweight.
func walEncoderLightweightDtor(encoder uintptr) {
	args := struct {
		encoder uintptr
	}{encoder}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_encoder_lightweight_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

//
// Decoder
//

// walDecoderCtor - wrapper for constructor C-Decoder.
func walDecoderCtor(encodersVersion uint8) uintptr {
	args := struct {
		encoder_version uint8
	}{encodersVersion}
	var res struct {
		decoder uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_decoder_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.decoder
}

// walDecoderDecode - decode WAL-segment into protobuf message through C++ decoder.
func walDecoderDecode(decoder uintptr, segment []byte) (stats DecodedSegmentStats, protobuf, err []byte) {
	args := struct {
		decoder uintptr
		segment []byte
	}{decoder, segment}
	var res struct {
		DecodedSegmentStats
		protobuf []byte
		error    []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_decoder_decode,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.DecodedSegmentStats, res.protobuf, res.error
}

// walDecoderDecodeToHashdex decode WAL-segment into BasicDecoderHashdex through C++ decoder.
func walDecoderDecodeToHashdex(
	decoder uintptr,
	segment []byte,
) (
	stats DecodedSegmentStats,
	hashdex uintptr,
	cluster, replica string,
	err []byte,
) {
	args := struct {
		decoder uintptr
		segment []byte
	}{decoder, segment}
	var res struct {
		DecodedSegmentStats
		hashdex uintptr
		cluster string
		replica string
		error   []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_decoder_decode_to_hashdex,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.DecodedSegmentStats, res.hashdex, res.cluster, res.replica, res.error
}

// walDecoderDecodeToHashdexWithMetricInjection decode WAL-segment into BasicDecoderHashdex through C++ decoder
// with metadata for injection metrics.
func walDecoderDecodeToHashdexWithMetricInjection(
	decoder uintptr,
	meta *MetaInjection,
	segment []byte,
) (
	stats DecodedSegmentStats,
	hashdex uintptr,
	cluster, replica string,
	err []byte,
) {
	args := struct {
		decoder uintptr
		meta    *MetaInjection
		segment []byte
	}{decoder, meta, segment}
	var res struct {
		DecodedSegmentStats
		hashdex uintptr
		cluster string
		replica string
		error   []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_decoder_decode_to_hashdex_with_metric_injection,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.DecodedSegmentStats, res.hashdex, res.cluster, res.replica, res.error
}

// decoderDecode - decode WAL-segment and drop decoded data through C++ decoder.
func walDecoderDecodeDry(decoder uintptr, segment []byte) (segmentID uint32, err []byte) {
	args := struct {
		decoder uintptr
		segment []byte
	}{decoder, segment}
	var res struct {
		segmentID uint32
		error     []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_decoder_decode_dry,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.segmentID, res.error
}

// decoderDecode - decode all segments from given stream dump through C++ decoder.
func walDecoderRestoreFromStream(
	decoder uintptr,
	segment []byte,
	segmentID uint32,
) (offset uint64, rSegmentID uint32, err []byte) {
	args := struct {
		decoder   uintptr
		segment   []byte
		segmentID uint32
	}{decoder, segment, segmentID}
	var res struct {
		offset    uint64
		segmentID uint32
		error     []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_decoder_restore_from_stream,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.offset, res.segmentID, res.error
}

// walDecoderDtor - wrapper for destructor C-Decoder.
func walDecoderDtor(decoder uintptr) {
	args := struct {
		decoder uintptr
	}{decoder}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_decoder_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func walSegmentSamplesStorageListCtor(count uint64, storages *SegmentSamplesStorageList) {
	args := struct {
		count    uint64
		storages uintptr
	}{count, uintptr(unsafe.Pointer(storages))}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_segment_samples_storage_list_ctor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func walSegmentSamplesStorageAdd(
	samplesStorage *CppSegmentSamplesStorage,
	labelSetId uint32,
	timestamp int64,
	value float64,
) {
	args := struct {
		samplesStorage *CppSegmentSamplesStorage
		labelSetId     uint32
		timestamp      int64
		value          float64
	}{samplesStorage, labelSetId, timestamp, value}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_segment_samples_storage_add,
		uintptr(unsafe.Pointer(&args)),
	)
}

func walSegmentSamplesStorageClear(samplesStorage *CppSegmentSamplesStorage) {
	args := struct {
		samplesStorage *CppSegmentSamplesStorage
	}{samplesStorage}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_segment_samples_storage_clear,
		uintptr(unsafe.Pointer(&args)),
	)
}

func walSegmentSamplesStorageListDtor(s *SegmentSamplesStorageList) {
	args := struct {
		storages uintptr
	}{uintptr(unsafe.Pointer(s))}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_segment_samples_storage_list_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func walSegmentSamplesStorageListSplitMessages(
	s *SegmentSamplesStorageList,
	messageSamplesThreshold uint32,
) []RWMessage {
	args := struct {
		storageList             uintptr
		messageSamplesThreshold uint32
		messages                []RWMessage
	}{uintptr(unsafe.Pointer(s)), messageSamplesThreshold, nil}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_segment_samples_storage_list_split_messages,
		uintptr(unsafe.Pointer(&args)),
	)
	runtime.KeepAlive(s)

	return args.messages
}

//
// OutputDecoder
//

// walOutputDecoderCtor - wrapper for constructor C-WalOutputDecoder.
func walOutputDecoderCtor(
	externalLabels []Label,
	statelessRelabeler, outputLss uintptr,
	encodersVersion uint8,
) uintptr {
	args := struct {
		externalLabels     []Label
		statelessRelabeler uintptr
		outputLss          uintptr
		encodersVersion    uint8
	}{externalLabels, statelessRelabeler, outputLss, encodersVersion}
	var res struct {
		decoder uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_output_decoder_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.decoder
}

// walOutputDecoderDtor - wrapper for destructor C-WalOutputDecoder.
func walOutputDecoderDtor(decoder uintptr) {
	args := struct {
		decoder uintptr
	}{decoder}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_output_decoder_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// walOutputDecoderDumpTo dump output decoder state(output_lss and cache) to slice byte.
func walOutputDecoderDumpTo(decoder uintptr) (dump, err []byte) {
	args := struct {
		decoder uintptr
	}{decoder}
	var res struct {
		dump  []byte
		error []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_output_decoder_dump_to,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.dump, res.error
}

// walOutputDecoderLoadFrom load from dump(slice byte) output decoder state(output_lss and cache).
func walOutputDecoderLoadFrom(decoder uintptr, dump []byte) []byte {
	args := struct {
		dump    []byte
		decoder uintptr
	}{dump, decoder}
	var res struct {
		error []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_output_decoder_load_from,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.error
}

// walOutputDecoderDecode decode segment to slice RefSample.
func walOutputDecoderDecode(
	segment []byte,
	decoder uintptr,
	samplesStorage *CppSegmentSamplesStorage,
	lowerLimitTimestamp int64,
) (stats OutputDecoderStats, err []byte) {
	args := struct {
		segment             []byte
		decoder             uintptr
		samplesStorage      uintptr
		lowerLimitTimestamp int64
	}{segment, decoder, uintptr(unsafe.Pointer(samplesStorage)), lowerLimitTimestamp}
	var res struct {
		OutputDecoderStats
		error []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_output_decoder_decode,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.OutputDecoderStats, res.error
}

//
// ProtobufEncoder
//

func walRemoteWriteDestroyMessages(messages []RWMessage) {
	args := struct {
		messages []RWMessage
	}{messages}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_remote_write_message_list_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func walRemoteWriteCreateMessageEncoders(encoderCount uint64) []CppRemoteWriteMessageEncoder {
	args := struct {
		encoderCount uint64
	}{encoderCount}
	var res struct {
		encoders []CppRemoteWriteMessageEncoder
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_remote_write_message_encoders_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.encoders
}

func walRemoteWriteDestroyMessageEncoders(encoders []CppRemoteWriteMessageEncoder) {
	args := struct {
		encoders []CppRemoteWriteMessageEncoder
	}{encoders}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_remote_write_message_encoders_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func walRemoteWriteEncodeMessage(
	encoder *CppRemoteWriteMessageEncoder,
	lssList []uintptr,
	messageIndex, messagesCount uint64,
	messages []RWMessage,
) {
	args := struct {
		encoder       uintptr
		lssList       []uintptr
		messageIndex  uint64
		messagesCount uint64
		messages      []RWMessage
	}{uintptr(unsafe.Pointer(encoder)), lssList, messageIndex, messagesCount, messages}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_remote_write_encode_message,
		uintptr(unsafe.Pointer(&args)),
	)

	runtime.KeepAlive(messages)
	runtime.KeepAlive(encoder)
}

//
// LabelSetStorage EncodingBimap
//

// primitivesLSSCtor - wrapper for constructor C-Lss.
func primitivesLSSCtor(lss_type, expectedSeries uint32) uintptr {
	// The bridge reads the original type byte first. Bit 7 opts into the
	// extended layout, where the second uint32 starts at byte offset 4.
	// Ordinary callers keep passing the original, unflagged type.
	if expectedSeries != 0 {
		lss_type |= 0x80
	}
	args := struct {
		lss_type       uint32
		expectedSeries uint32
	}{lss_type, expectedSeries}
	var res struct {
		lss uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_lss_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.lss
}

// primitivesLSSDtor - wrapper for destructor C-EncodingBimap.
func primitivesLSSDtor(lss uintptr) {
	args := struct {
		lss uintptr
	}{lss}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_primitives_lss_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// primitivesLSSAllocatedMemory -  return size of allocated memory for label sets in C++.
func primitivesLSSAllocatedMemory(lss uintptr) uint64 {
	args := struct {
		lss uintptr
	}{lss}
	var res struct {
		allocatedMemory uint64
	}

	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_lss_allocated_memory,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	lssAllocatedMemorySum.Add(float64(time.Since(start).Nanoseconds()))
	lssAllocatedMemoryCount.Inc()

	return res.allocatedMemory
}

type FindOrEmplaceResult struct {
	LabelSetID          uint32
	LssHasReallocations bool
}

func primitivesLSSFindOrEmplace(lss uintptr, labelSet model.LabelSet) FindOrEmplaceResult {
	args := struct {
		lss      uintptr
		labelSet model.LabelSet
	}{lss, labelSet}
	var res FindOrEmplaceResult

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_lss_find_or_emplace,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res
}

func primitivesLSSFindOrEmplaceBuilder(lss uintptr, builder CppLabelSetBuilder) FindOrEmplaceResult {
	args := struct {
		lss     uintptr
		builder CppLabelSetBuilder
	}{lss, builder}
	var res FindOrEmplaceResult

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_lss_find_or_emplace_builder,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res
}

func primitivesLSSQuerySelector(lss uintptr, matchers []model.LabelMatcher) (
	selector uintptr,
	status uint32,
) {
	args := struct {
		lss      uintptr
		matchers []model.LabelMatcher
	}{lss, matchers}

	var res struct {
		selector uintptr
		status   uint32
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_lss_query_selector,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.selector, res.status
}

// primitivesLSSReleaseHashSet releases label set -> ls id hash set of lss.
// Attention: works only with QueryableEncodingBimap type of LSS. After release lss can't find or add label sets,
// so it's allowed only for read-only lss.
func primitivesLSSReleaseHashSet(lss uintptr) {
	args := struct {
		lss uintptr
	}{lss}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_primitives_lss_release_hash_set,
		uintptr(unsafe.Pointer(&args)),
	)
}

// primitivesLSSReleaseLSIDSet releases sorted ls id set and label set -> ls id hash set of lss,
// sorting index is built beforehand.
// Attention: works only with QueryableEncodingBimap type of LSS. After release lss can't find or add label sets and
// ls id set is empty, so it's allowed only for read-only lss after chunk recoding and data loading are done.
func primitivesLSSReleaseLSIDSet(lss uintptr) {
	args := struct {
		lss uintptr
	}{lss}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_primitives_lss_release_ls_id_set,
		uintptr(unsafe.Pointer(&args)),
	)
}

// primitivesSnapshotQuery consumes the selector and returns the C-owned series IDs and query status.
func primitivesSnapshotQuery(snapshot uintptr, selector uintptr, sortSeries bool) (matches []uint32, status uint32) {
	args := struct {
		snapshot   uintptr
		selector   uintptr
		sortSeries bool
	}{snapshot: snapshot, selector: selector, sortSeries: sortSeries}
	var res LSSQueryResult

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_snapshot_query,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.matches, res.status
}

func primitivesSnapshotSerializeLabelSets(snapshot uintptr, ids []uint32, data []byte, offsets []uint64) bool {
	args := struct {
		snapshot uintptr
		ids      []uint32
		data     []byte
		offsets  []uint64
	}{
		snapshot: snapshot,
		ids:      ids,
		data:     data,
		offsets:  offsets,
	}
	var written bool

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_snapshot_serialize_label_sets,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&written)),
	)

	return written
}

// primitivesSnapshotLabelSetsPrefixSize sizes the longest prefix of IDs within the byte budget.
// If the first set does not fit, it returns the partial size and positions the cursor at the first uncounted label.
func primitivesSnapshotLabelSetsPrefixSize(
	snapshot uintptr,
	ids []uint32,
	maxBytes uint64,
	cursor *serializedLabelSetCursor,
) serializedLabelSetPrefixSize {
	args := struct {
		snapshot uintptr
		ids      []uint32
		maxBytes uint64
	}{snapshot: snapshot, ids: ids, maxBytes: maxBytes}
	var result serializedLabelSetPrefixSize

	testGC()
	fastcgo.UnsafeCall3(
		C.prompp_primitives_snapshot_label_sets_prefix_size,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(cursor)),
		uintptr(unsafe.Pointer(&result)),
	)

	return result
}

// primitivesSnapshotLabelSetSizeStep counts a bounded number of labels from the cursor and advances it.
// It returns the number of encoded bytes added and whether more labels remain.
func primitivesSnapshotLabelSetSizeStep(cursor *serializedLabelSetCursor) (uint64, bool) {
	var result struct {
		bytes   uint64
		hasMore bool
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_snapshot_label_set_size_step,
		uintptr(unsafe.Pointer(cursor)),
		uintptr(unsafe.Pointer(&result)),
	)

	return result.bytes, result.hasMore
}

// primitivesSnapshotWriteLabelSetStep fills one fragment, resetting the cursor if step supplies a snapshot.
// It reports whether the fragment was filled and the end of the row agrees with the final-step flag.
func primitivesSnapshotWriteLabelSetStep(step serializedLabelSetWriteStep, cursor *serializedLabelSetCursor) bool {
	var written bool

	testGC()
	fastcgo.UnsafeCall3(
		C.prompp_primitives_snapshot_write_label_set_step,
		uintptr(unsafe.Pointer(&step)),
		uintptr(unsafe.Pointer(cursor)),
		uintptr(unsafe.Pointer(&written)),
	)

	return written
}

func primitivesGroupSeriesByLabelNames(snapshot uintptr, seriesIDs []uint32, labelNameIDs []uint32) [][]uint32 {
	args := struct {
		snapshot     uintptr
		seriesIDs    []uint32
		labelNameIDs []uint32
	}{snapshot, seriesIDs, labelNameIDs}

	var res struct {
		groups [][]uint32
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_group_series_by_label_names,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.groups
}

func primitivesGroupSeriesByLabelNamesFree(res [][]uint32) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_primitives_group_series_by_label_names_result_free,
		uintptr(unsafe.Pointer(&res)),
	)
}

func primitivesLabelSetMatchesFree(result *LSSQueryResult) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_primitives_lss_query_result_free,
		uintptr(unsafe.Pointer(result)),
	)
}

func primitivesLSSGetLabelSets(lss uintptr, labelSetIDs []uint32) []Labels {
	args := struct {
		lss         uintptr
		labelSetIDs []uint32
	}{lss, labelSetIDs}
	var res struct {
		labelSets []Labels
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_lss_get_label_sets,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.labelSets
}

func primitivesLSSFreeLabelSets(labelSets []Labels) {
	args := struct {
		labelSets []Labels
	}{labelSets}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_primitives_lss_free_label_sets,
		uintptr(unsafe.Pointer(&args)),
	)
}

func primitivesLSSQueryLabelNames(lss uintptr, matchers []model.LabelMatcher) (status uint32, names []string) {
	args := struct {
		lss      uintptr
		matchers []model.LabelMatcher
	}{lss, matchers}
	var res struct {
		status uint32
		names  []string
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_lss_query_label_names,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.status, res.names
}

func primitivesLSSQueryLabelValues(
	lss uintptr, label_name string, matchers []model.LabelMatcher,
) (status uint32, values []string) {
	args := struct {
		lss        uintptr
		label_name string
		matchers   []model.LabelMatcher
	}{lss, label_name, matchers}
	var res struct {
		status uint32
		values []string
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_lss_query_label_values,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.status, res.values
}

func primitivesLSSGetLabelNameIDs(lss uintptr, names []string, nameIDs []uint32) {
	args := struct {
		lss   uintptr
		names []string
	}{lss, names}

	res := struct {
		outIDs []uint32
	}{nameIDs}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_lss_get_label_name_ids,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
}

func primitivesLSSCreateSnapshotLSS(lss uintptr) uintptr {
	args := struct {
		lss uintptr
	}{lss}
	var res struct {
		snapshot uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_create_snapshot_lss,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.snapshot
}

// primitivesSnapshotDtor - wrapper for destructor C-SnapshotLSS.
func primitivesSnapshotDtor(snapshot uintptr) {
	args := struct {
		snapshot uintptr
	}{snapshot}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_primitives_snapshot_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// primitivesLSSBitsetSeries returns a copy of the bitset of added series from the lss.
func primitivesLSSBitsetSeries(lss uintptr) uintptr {
	args := struct {
		lss uintptr
	}{lss}
	var res struct {
		bitset uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_primitives_lss_bitset_series,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.bitset
}

// primitivesLSSFinalizeCopyAndShrink shrink current lss to checkpoint and set post-shrink mapping and copy pointers.
func primitivesLSSFinalizeCopyAndShrink(lss, resolveSnapshot, newToOldMapping uintptr) {
	args := struct {
		lss             uintptr
		resolveSnapshot uintptr
		newToOldMapping uintptr
	}{lss, resolveSnapshot, newToOldMapping}

	testGC()
	start := time.Now()
	fastcgo.UnsafeCall1(
		C.prompp_primitives_lss_finalize_copy_and_shrink,
		uintptr(unsafe.Pointer(&args)),
	)
	lssFinalizeCopyAndShrinkDurationMax.set(float64(time.Since(start).Nanoseconds()))
}

// primitivesLSSBitsetDtor destroy bitset of added series.
func primitivesLSSBitsetDtor(bitset uintptr) {
	args := struct {
		bitset uintptr
	}{bitset}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_primitives_lss_bitset_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// primitivesSnapshotLSSCopyAddedSeries copy the label sets from the source lss to the destination lss
// that were added source lss.
func primitivesSnapshotLSSCopyAddedSeries(source, sourceBitset, destination uintptr) uintptr {
	var dstSrcLsIdsMapping uintptr

	start := time.Now()
	C.prompp_primitives_snapshot_lss_copy_added_series(
		C.uint64_t(source),
		C.uint64_t(sourceBitset),
		C.uint64_t(destination),
		C.uint64_t(uintptr(unsafe.Pointer(&dstSrcLsIdsMapping))),
	)
	snapshotLSSCopyAddedSeriesDurationMax.set(float64(time.Since(start).Nanoseconds()))

	return dstSrcLsIdsMapping
}

func primitivesFreeLsIdsMapping(lsIdsMapping uintptr) {
	args := struct {
		lsIdsMapping uintptr
	}{lsIdsMapping}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_primitives_free_ls_ids_mapping,
		uintptr(unsafe.Pointer(&args)),
	)
}

// primitivesLSSSetPendingShrinkBoundary uses cgo to set the pending shrink boundary
// on LSS (switch to "fixed" state before snapshot and copy).
// Attention: works only with QueryableEncodingBimap type of LSS.
func primitivesLSSSetPendingShrinkBoundary(lss uintptr, shrinkBoundary uint32) {
	// Removing hidden series and rebuilding indexes can take hundreds of milliseconds.
	// fastcgo would hold the P on the system stack and delay GC stop-the-world coordination.
	// A regular cgo call lets the runtime reuse the P and coordinate GC without waiting for C++ to return.
	// Only the stable C++-allocated LSS address and the scalar boundary cross the call;
	// no Go memory is passed, so [runtime.Pinner] is unnecessary.
	testGC()
	start := time.Now()
	C.prompp_primitives_lss_set_pending_shrink_boundary(C.uint64_t(lss), C.uint64_t(shrinkBoundary))
	lssSetPendingShrinkBoundaryDurationMax.set(float64(time.Since(start).Nanoseconds()))
}

//
// StatelessRelabeler
//

// prometheusStatelessRelabelerCtor - wrapper for constructor C-StatelessRelabeler.
func prometheusStatelessRelabelerCtor(cfgs []*RelabelConfig) (statelessRelabeler uintptr, exception []byte) {
	args := struct {
		cfgs []*RelabelConfig
	}{cfgs}
	var res struct {
		statelessRelabeler uintptr
		exception          []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_stateless_relabeler_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.statelessRelabeler, res.exception
}

// prometheusStatelessRelabelerDtor - wrapper for destructor C-StatelessRelabeler.
func prometheusStatelessRelabelerDtor(statelessRelabeler uintptr) {
	args := struct {
		statelessRelabeler uintptr
	}{statelessRelabeler}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_stateless_relabeler_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// prometheusStatelessRelabelerResetTo reset configs and replace on new converting go-config..
func prometheusStatelessRelabelerResetTo(statelessRelabeler uintptr, cfgs []*RelabelConfig) (exception []byte) {
	args := struct {
		statelessRelabeler uintptr
		cfgs               []*RelabelConfig
	}{statelessRelabeler, cfgs}
	var res struct {
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_stateless_relabeler_reset_to,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.exception
}

//
// InnerSeries
//

// prometheusInnerSeriesCtor - wrapper for constructor C-InnerSeries(vector).
func prometheusInnerSeriesCtor(innerSeries []InnerSeries) {
	args := struct {
		innerSeries []InnerSeries
	}{innerSeries}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_inner_series_ctor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// prometheusInnerSeriesDtor - wrapper for destructor C-InnerSeries(vector).
func prometheusInnerSeriesDtor(innerSeries []InnerSeries) {
	args := struct {
		innerSeries []InnerSeries
	}{innerSeries}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_inner_series_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// prometheusInnerSeriesReset - wrapper for reset C-InnerSeries(vector).
func prometheusInnerSeriesReset(innerSeries []InnerSeries) {
	args := struct {
		innerSeries []InnerSeries
	}{innerSeries}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_inner_series_reset,
		uintptr(unsafe.Pointer(&args)),
	)
}

//
// RelabeledSeries
//

// prometheusRelabeledSeriesCtor - wrapper for constructor C-RelabeledSeries(vector).
func prometheusRelabeledSeriesCtor(relabeledSeries []RelabeledSeries) {
	args := struct {
		relabeledSeries []RelabeledSeries
	}{relabeledSeries}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_relabeled_series_ctor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// prometheusRelabeledSeriesDtor - wrapper for destructor C-RelabeledSeries(vector).
func prometheusRelabeledSeriesDtor(relabeledSeries []RelabeledSeries) {
	args := struct {
		relabeledSeries []RelabeledSeries
	}{relabeledSeries}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_relabeled_series_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// prometheusRelabeledSeriesReset - wrapper for reset C-RelabeledSeries(vector).
func prometheusRelabeledSeriesReset(relabeledSeries []RelabeledSeries) {
	args := struct {
		relabeledSeries []RelabeledSeries
	}{relabeledSeries}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_relabeled_series_reset,
		uintptr(unsafe.Pointer(&args)),
	)
}

//
// RelabelerStateUpdate
//

// prometheusRelabelerStateUpdateCtor - wrapper for constructor C-RelabelerStateUpdate(vector), filling in c++.
func prometheusRelabelerStateUpdateCtor(relabelerStateUpdate []RelabelerStateUpdate) {
	args := struct {
		relabelerStateUpdate []RelabelerStateUpdate
	}{relabelerStateUpdate}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_relabeler_state_update_ctor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// prometheusRelabelerStateUpdateDtor - wrapper for destructor C-RelabelerStateUpdate(vector).
func prometheusRelabelerStateUpdateDtor(relabelerStateUpdate []RelabelerStateUpdate) {
	args := struct {
		relabelerStateUpdate []RelabelerStateUpdate
	}{relabelerStateUpdate}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_relabeler_state_update_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// prometheusRelabelerStateUpdateReset - wrapper for reset C-RelabelerStateUpdate(vector).
func prometheusRelabelerStateUpdateReset(relabelerStateUpdate []RelabelerStateUpdate) {
	args := struct {
		relabelerStateUpdate []RelabelerStateUpdate
	}{relabelerStateUpdate}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_relabeler_state_update_reset,
		uintptr(unsafe.Pointer(&args)),
	)
}

//
// StaleNansState
//

func prometheusRelabelStaleNansStateCtor() uintptr {
	var res struct {
		state uintptr
	}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_relabel_stale_nans_state_ctor,
		uintptr(unsafe.Pointer(&res)),
	)

	return res.state
}

func prometheusRelabelStaleNansStateDtor(state uintptr) {
	args := struct {
		state uintptr
	}{state}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_relabel_stale_nans_state_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

//
// PerShardRelabeler
//

// prometheusPerShardRelabelerCtor - wrapper for constructor C-PerShardRelabeler.
func prometheusPerShardRelabelerCtor(
	externalLabels []Label,
	statelessRelabeler uintptr,
	numberOfShards, shardID uint16,
) (perShardRelabeler uintptr, exception []byte) {
	args := struct {
		externalLabels     []Label
		statelessRelabeler uintptr
		numberOfShards     uint16
		shardID            uint16
	}{externalLabels, statelessRelabeler, numberOfShards, shardID}
	var res struct {
		perShardRelabeler uintptr
		exception         []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_shard_relabeler_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.perShardRelabeler, res.exception
}

// prometheusPerShardRelabelerDtor - wrapper for destructor C-PerShardRelabeler.
func prometheusPerShardRelabelerDtor(perShardRelabeler uintptr) {
	args := struct {
		perShardRelabeler uintptr
	}{perShardRelabeler}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_per_shard_relabeler_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// prometheusPerShardSingleRelabelerUpdateRelabelerState - wrapper for add to cache relabled data(third stage).
func prometheusPerShardSingleRelabelerUpdateRelabelerState(
	relabelerStateUpdate *RelabelerStateUpdate,
	perShardRelabeler, cache uintptr,
	relabeledShardID uint16,
) []byte {
	args := struct {
		relabelerStateUpdate *RelabelerStateUpdate
		perShardRelabeler    uintptr
		cache                uintptr
		relabeledShardID     uint16
	}{relabelerStateUpdate, perShardRelabeler, cache, relabeledShardID}
	var res struct {
		exception []byte
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_shard_single_relabeler_update_relabeler_state,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	inputRelabelerUpdateRelabelerStateSum.Add(float64(time.Since(start).Nanoseconds()))
	inputRelabelerUpdateRelabelerStateCount.Inc()

	return res.exception
}

// prometheusPerShardRelabelerOutputRelabeling - wrapper for relabeling output series(fourth stage).
func prometheusPerShardRelabelerOutputRelabeling(
	perShardRelabeler, lss, cache uintptr,
	incomingInnerSeries, encodersInnerSeries []InnerSeries,
	relabeledSeries *RelabeledSeries,
) []byte {
	args := struct {
		relabeledSeries     *RelabeledSeries
		incomingInnerSeries []InnerSeries
		encodersInnerSeries []InnerSeries
		perShardRelabeler   uintptr
		lss                 uintptr
		cache               uintptr
	}{relabeledSeries, incomingInnerSeries, encodersInnerSeries, perShardRelabeler, lss, cache}
	var res struct {
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_shard_relabeler_output_relabeling,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.exception
}

// prometheusPerShardRelabelerResetTo - reset set new number_of_shards and external_labels.
func prometheusPerShardRelabelerResetTo(
	externalLabels []Label,
	perShardRelabeler uintptr,
	numberOfShards uint16,
) {
	args := struct {
		externalLabels    []Label
		perShardRelabeler uintptr
		numberOfShards    uint16
	}{externalLabels, perShardRelabeler, numberOfShards}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_per_shard_relabeler_reset_to,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataDataStorageCtor(collectMetrics, useArenas bool) uintptr {
	args := struct {
		collectMetrics bool
		useArenas      bool
	}{collectMetrics, useArenas}
	var res struct {
		dataStorage uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.dataStorage
}

func seriesDataDataStorageAllocatedMemory(dataStorage uintptr) uint64 {
	args := struct {
		dataStorage uintptr
	}{dataStorage}
	var res struct {
		allocatedMemory uint64
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_allocated_memory,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	headDataStorageAllocatedMemorySum.Add(float64(time.Since(start).Nanoseconds()))
	headDataStorageAllocatedMemoryCount.Inc()

	return res.allocatedMemory
}

// DataStorageQueryResult carries the native result and any pending load.
// When Querier is nonzero, it borrows the output until finalized or discarded.
type DataStorageQueryResult struct {
	Querier        uintptr
	Status         uint8
	SerializedData *DataStorageSerializedData
}

// InstantQueryResult mirrors the native result of [DataStorage.InstantQuery].
type InstantQueryResult struct {
	Querier uintptr
	Status  uint8
}

type PromqlCppFunctionType uint8

type PromqlCppFunction struct {
	Name string
	Type PromqlCppFunctionType
}

func getPromqlCppFunctions() []PromqlCppFunction {
	res := struct {
		functions []PromqlCppFunction
	}{nil}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_get_promql_optimized_functions,
		uintptr(unsafe.Pointer(&res)),
	)

	return res.functions
}

func seriesDataDataStorageQueryV2(
	dataStorage uintptr,
	query DataStorageQuery,
	serializedData *DataStorageSerializedData,
	downsamplingMs int64,
	selectHints unsafe.Pointer,
) (querier uintptr, status uint8) {
	args := struct {
		dataStorage    uintptr
		query          DataStorageQuery
		downsamplingMs int64
		selectHints    uintptr
	}{dataStorage, query, downsamplingMs, uintptr(selectHints)}

	res := struct {
		Querier        uintptr
		Status         uint8
		SerializedData *uintptr
	}{
		SerializedData: &serializedData.serializedData,
	}

	testGC()
	start := time.Now()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_query_v2,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	runtime.KeepAlive(query.LabelSetIDs)
	runtime.KeepAlive(selectHints)
	runtime.KeepAlive(serializedData)
	headDataStorageQuerySum.Add(float64(time.Since(start).Nanoseconds()))
	headDataStorageQueryCount.Inc()

	return res.Querier, res.Status
}

func seriesDataDataStorageInstantQuery(
	dataStorage uintptr,
	labelSetIDs []uint32,
	timestamp int64,
	samples uintptr,
) InstantQueryResult {
	args := struct {
		dataStorage uintptr
		labelSetIDs []uint32
		timestamp   int64
		samples     uintptr
	}{dataStorage: dataStorage, labelSetIDs: labelSetIDs, timestamp: timestamp, samples: samples}
	var res InstantQueryResult

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_instant_query,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	runtime.KeepAlive(labelSetIDs)

	return res
}

func seriesDataDataStorageQueryStaleNaNSeries(dataStorage uintptr, seriesIDs []uint32, series uintptr) {
	args := struct {
		dataStorage uintptr
		seriesIDs   []uint32
		series      uintptr
	}{dataStorage: dataStorage, seriesIDs: seriesIDs, series: series}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_data_storage_query_stalenan_series,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataDataStorageQueryFinal(queriers []uintptr) {
	args := struct {
		queriers []uintptr
	}{queriers}

	testGC()
	start := time.Now()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_data_storage_query_final,
		uintptr(unsafe.Pointer(&args)),
	)
	headDataStorageQueryFinalSum.Add(float64(time.Since(start).Nanoseconds()))
	headDataStorageQueryFinalCount.Inc()
}

func seriesDataDataStorageQueryDiscard(queriers []uintptr) {
	args := struct {
		queriers []uintptr
	}{queriers}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_data_storage_query_discard,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataSerializedDataDtor(serializedData uintptr) {
	args := struct {
		serializedData uintptr
	}{serializedData}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialized_data_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataSerializedDataSamplesIteratorCtor(
	iterator *DataStorageSerializedDataSamplesIterator,
	serializedData uintptr,
	chunkRef uint32,
) {
	args := struct {
		iterator       *DataStorageSerializedDataSamplesIterator
		serializedData uintptr
		chunkRef       uint32
	}{iterator, serializedData, chunkRef}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_samples_iterator_ctor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataSerializedDataSamplesIteratorNext(iterator *DataStorageSerializedDataSamplesIterator) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_samples_iterator_next,
		uintptr(unsafe.Pointer(iterator)),
	)
}

func seriesDataSerializedDataSamplesIteratorSeek(
	iterator *DataStorageSerializedDataSamplesIterator,
	targetTimestamp int64,
) {
	args := struct {
		iterator        *DataStorageSerializedDataSamplesIterator
		targetTimestamp int64
	}{iterator, targetTimestamp}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_samples_iterator_seek,
		uintptr(unsafe.Pointer(&args)),
	)
}

// Match the Request layout in samples_iterator.cpp. The iterator and
// pointer-free scratch are borrowed synchronously for this call only.
func seriesDataSerializedRead(it *DataStorageSerializedDataSamplesIterator, dst []struct {
	T int64
	F float64
}, maxt int64) int {
	args := struct {
		it              *DataStorageSerializedDataSamplesIterator
		ptr             unsafe.Pointer
		maxt            int64
		capacity, count uint32
	}{it, unsafe.Pointer(&dst[0]), maxt, uint32(len(dst)), 0}
	testGC()
	fastcgo.UnsafeCall1(C.prompp_series_data_serialization_serialized_data_samples_iterator_read_floats, uintptr(unsafe.Pointer(&args)))
	return int(args.count)
}

func seriesDataSerializedDataSamplesIteratorReset(
	iterator *DataStorageSerializedDataSamplesIterator,
	serializedData uintptr,
	chunkRef uint32,
) {
	args := struct {
		iterator       *DataStorageSerializedDataSamplesIterator
		serializedData uintptr
		chunkRef       uint32
	}{iterator, serializedData, chunkRef}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_samples_iterator_reset,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataSerializedDataAggregationIteratorCtor(
	iterator *DataStorageSerializedDataAggregationIterator,
	serializedData uintptr,
	chunkRef uint32,
) {
	args := struct {
		iterator       *DataStorageSerializedDataAggregationIterator
		serializedData uintptr
		chunkRef       uint32
	}{iterator, serializedData, chunkRef}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_aggregation_iterator_ctor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataSerializedDataAggregationIteratorNext(iterator *DataStorageSerializedDataAggregationIterator) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_aggregation_iterator_next,
		uintptr(unsafe.Pointer(iterator)),
	)
}

func seriesDataSerializedDataAggregationIteratorReset(
	iterator *DataStorageSerializedDataAggregationIterator,
	serializedData uintptr,
	chunkRef uint32,
) {
	args := struct {
		iterator       *DataStorageSerializedDataAggregationIterator
		serializedData uintptr
		chunkRef       uint32
	}{iterator, serializedData, chunkRef}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_aggregation_iterator_reset,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataSerializedDataMultiSeriesIteratorCtor(
	iterator *DataStorageSerializedDataMultiSeriesIterator,
	serializedData uintptr,
	seriesIDs []uint32,
) {
	args := struct {
		iterator       *DataStorageSerializedDataMultiSeriesIterator
		serializedData uintptr
		seriesIDs      []uint32
	}{iterator, serializedData, seriesIDs}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_multi_series_iterator_ctor,
		uintptr(unsafe.Pointer(&args)),
	)
	runtime.KeepAlive(seriesIDs)
}

func seriesDataSerializedDataMultiSeriesIteratorReset(
	iterator *DataStorageSerializedDataMultiSeriesIterator,
	serializedData uintptr,
	seriesIDs []uint32,
) {
	args := struct {
		iterator       *DataStorageSerializedDataMultiSeriesIterator
		serializedData uintptr
		seriesIDs      []uint32
	}{iterator, serializedData, seriesIDs}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_multi_series_iterator_reset,
		uintptr(unsafe.Pointer(&args)),
	)
	runtime.KeepAlive(seriesIDs)
}

func seriesDataSerializedDataMultiSeriesIteratorNext(iterator *DataStorageSerializedDataMultiSeriesIterator) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_multi_series_iterator_next,
		uintptr(unsafe.Pointer(iterator)),
	)
}

func seriesDataSerializedDataMultiSeriesIteratorDtor(iterator *DataStorageSerializedDataMultiSeriesIterator) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_serialization_serialized_data_multi_series_iterator_dtor,
		uintptr(unsafe.Pointer(iterator)),
	)
}

// seriesDataSerializedDataSeriesRefs borrows the ordered refs until the serialized data is destroyed.
func seriesDataSerializedDataSeriesRefs(serializedData uintptr) []SeriesRef {
	args := struct {
		serializedData uintptr
	}{serializedData: serializedData}
	var res struct {
		refs *SeriesRef
		size uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_serialized_data_series_refs,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return unsafe.Slice(res.refs, res.size) // #nosec G103 -- serialized data owns the native slice.
}

func seriesDataSerializeSeriesRefLabels(snapshot uintptr, refs []SeriesRef, data []byte, offsets []uint64) bool {
	args := struct {
		snapshot uintptr
		refs     []SeriesRef
		data     []byte
		offsets  []uint64
	}{snapshot: snapshot, refs: refs, data: data, offsets: offsets}
	var written bool

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_serialize_series_ref_labels,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&written)),
	)

	return written
}

// seriesDataSeriesRefLabelsPrefixSize sizes the longest prefix of [SeriesRef] values within the byte budget.
// If the first set does not fit, it returns the partial size and positions the cursor at the first uncounted label.
func seriesDataSeriesRefLabelsPrefixSize(
	snapshot uintptr,
	refs []SeriesRef,
	maxBytes uint64,
	cursor *serializedLabelSetCursor,
) serializedLabelSetPrefixSize {
	args := struct {
		snapshot uintptr
		refs     []SeriesRef
		maxBytes uint64
	}{snapshot: snapshot, refs: refs, maxBytes: maxBytes}
	var result serializedLabelSetPrefixSize

	testGC()
	fastcgo.UnsafeCall3(
		C.prompp_series_data_series_ref_labels_prefix_size,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(cursor)),
		uintptr(unsafe.Pointer(&result)),
	)

	return result
}

func seriesDataDataStorageTimeInterval(dataStorage uintptr) TimeInterval {
	args := struct {
		dataStorage uintptr
	}{dataStorage}
	res := struct {
		interval TimeInterval
	}{}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_time_interval,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.interval
}

func seriesDataDataStorageNonEmptyQuants(dataStorage uintptr, quantDuration int64) []int64 {
	args := struct {
		dataStorage   uintptr
		quantDuration int64
	}{dataStorage, quantDuration}
	res := struct {
		quants []int64
	}{}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_non_empty_quants,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.quants
}

func seriesDataDataStoragePinnedSeriesBitsetSize(dataStorage uintptr) uint32 {
	args := struct {
		dataStorage uintptr
	}{dataStorage}
	res := struct {
		size uint32
	}{}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_pinned_series_bitset_size,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.size
}

func seriesDataDataStoragePinnedSeriesBitset(dataStorage uintptr, pinnedSeriesBitset []byte) []byte {
	args := struct {
		dataStorage uintptr
	}{dataStorage}
	res := struct {
		pinnedSeriesBitset []byte
	}{pinnedSeriesBitset}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_pinned_series_bitset,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.pinnedSeriesBitset
}

func seriesDataDataStoragePinnedSeriesSetBitset(dataStorage uintptr, pinnedSeriesBitset []byte) bool {
	args := struct {
		dataStorage        uintptr
		pinnedSeriesBitset []byte
	}{dataStorage, pinnedSeriesBitset}
	res := struct {
		result bool
	}{}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_pinned_series_set_bitset,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.result
}

func seriesDataDataStorageDtor(dataStorage uintptr) {
	args := struct {
		dataStorage uintptr
	}{dataStorage}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_data_storage_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataEncoderEncode(dataStorage uintptr, seriesID uint32, timestamp int64, value float64) {
	args := struct {
		dataStorage uintptr
		seriesID    uint32
		timestamp   int64
		value       float64
	}{dataStorage, seriesID, timestamp, value}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_encoder_encode,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataEncoderEncodeInnerSeriesSlice(dataStorage uintptr, innerSeriesSlice []InnerSeries) {
	args := struct {
		dataStorage      uintptr
		innerSeriesSlice []InnerSeries
	}{dataStorage, innerSeriesSlice}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_encoder_encode_inner_series_slice,
		uintptr(unsafe.Pointer(&args)),
	)
	headDataStorageEncodeInnerSeriesSliceSum.Add(float64(time.Since(start).Nanoseconds()))
	headDataStorageEncodeInnerSeriesSliceCount.Inc()
}

func seriesDataEncoderMergeOutOfOrderChunks(dataStorage uintptr) {
	args := struct {
		dataStorage uintptr
	}{dataStorage}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_encoder_merge_out_of_order_chunks,
		uintptr(unsafe.Pointer(&args)),
	)
	headDataStorageMergeOutOfOrderChunksSum.Add(float64(time.Since(start).Nanoseconds()))
	headDataStorageMergeOutOfOrderChunksCount.Inc()
}

func seriesDataChunkRecoderCtor(lss uintptr, lsIdBatchSize uint32, dataStorage uintptr, timeInterval TimeInterval, downsamplingMs int64) uintptr {
	args := struct {
		lss           uintptr
		lsIdBatchSize uint32
		dataStorage   uintptr
		TimeInterval
		downsamplingMs int64
	}{lss, lsIdBatchSize, dataStorage, timeInterval, downsamplingMs}
	var res struct {
		chunkRecoder uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_chunk_recoder_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.chunkRecoder
}

// seriesDataSerializedChunkRecoderCtor creates a recoder and borrows the refs from its serialized data.
func seriesDataSerializedChunkRecoderCtor(
	serializedData uintptr,
	timeInterval TimeInterval,
) (recoder uintptr, refs []SeriesRef) {
	args := struct {
		serializedData uintptr
		timeInterval   TimeInterval
	}{serializedData: serializedData, timeInterval: timeInterval}
	var res struct {
		chunkRecoder uintptr
		refs         *SeriesRef
		size         uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_serialized_chunk_recoder_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.chunkRecoder, unsafe.Slice(res.refs, res.size) // #nosec G103 -- serialized data owns the native slice.
}

func seriesDataChunkRecoderRecodeNextChunk(chunkRecoder uintptr, recodedChunk *RecodedChunk) {
	args := struct {
		chunkRecoder uintptr
	}{chunkRecoder}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_chunk_recoder_recode_next_chunk,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(recodedChunk)),
	)
	chunkRecoderRecodeNextChunkSum.Add(float64(time.Since(start).Nanoseconds()))
	chunkRecoderRecodeNextChunkCount.Inc()
}

func seriesDataChunkRecoderNextBatch(chunkRecoder uintptr) bool {
	args := struct {
		chunkRecoder uintptr
	}{chunkRecoder}
	var res struct {
		hasMoreData bool
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_chunk_recoder_next_batch,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.hasMoreData
}

func seriesDataChunkRecoderDtor(chunkRecoder uintptr) {
	args := struct {
		chunkRecoder uintptr
	}{chunkRecoder}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_chunk_recoder_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataUnusedSeriesDataUnloaderCtor(dataStorage uintptr) uintptr {
	args := struct {
		dataStorage uintptr
	}{dataStorage}
	var res struct {
		unloader uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_unloader_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.unloader
}

func seriesDataUnusedSeriesDataUnloaderDtor(unloader uintptr) {
	args := struct {
		unloader uintptr
	}{unloader}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_data_storage_unloader_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataUnusedSeriesDataUnloaderCreateSnapshot(unloader uintptr) []byte {
	args := struct {
		unloader uintptr
	}{unloader}
	var res struct {
		snapshot []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_unloader_create_snapshot,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.snapshot
}

func seriesDataUnusedSeriesDataUnloaderUnload(unloader uintptr) {
	args := struct {
		unloader uintptr
	}{unloader}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_data_storage_unloader_unload,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataUnloadedDataLoaderCtor(dataStorage uintptr, queriers []uintptr) uintptr {
	args := struct {
		dataStorage uintptr
		queriers    []uintptr
	}{dataStorage, queriers}
	var res struct {
		loader uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_loader_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.loader
}

func seriesDataUnloadedDataRevertableLoaderCtor(lss uintptr, lsIdBatchSize uint32, dataStorage uintptr) uintptr {
	args := struct {
		lss           uintptr
		lsIdBatchSize uint32
		dataStorage   uintptr
	}{lss, lsIdBatchSize, dataStorage}
	var res struct {
		loader uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_revertable_loader_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.loader
}

func seriesDataUnloadedDataLoaderLoad(loader uintptr, snapshot []byte, isLast bool) {
	args := struct {
		loader   uintptr
		snapshot []byte
		isLast   bool
	}{loader, snapshot, isLast}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_data_storage_loader_load_next,
		uintptr(unsafe.Pointer(&args)),
	)
}

func seriesDataUnloadedDataRevertableLoaderNextBatch(loader uintptr) bool {
	args := struct {
		loader uintptr
	}{loader}
	var res struct {
		hasMoreData bool
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_series_data_data_storage_revertable_loader_next_batch,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.hasMoreData
}

func seriesDataUnloadedDataLoaderDtor(loader uintptr) {
	args := struct {
		loader uintptr
	}{loader}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_series_data_data_storage_loader_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// indexWriterCtor constructs the writer and returns both the writer pointer and a stable pointer
// to its internal output buffer (a Go []byte header). Every write_* call fills that buffer in
// place; the result is read back from this pointer, so no buffer is threaded through cgo.
func indexWriterCtor(lss uintptr) (writer, buffer, hasMorePostings unsafe.Pointer) {
	args := struct {
		lss uintptr
	}{lss}

	var res struct {
		writer          unsafe.Pointer
		buffer          unsafe.Pointer
		hasMorePostings unsafe.Pointer
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_index_writer_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.writer, res.buffer, res.hasMorePostings
}

func indexWriterDtor(writer unsafe.Pointer) {
	args := struct {
		writer unsafe.Pointer
	}{writer}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_index_writer_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func indexWriterWriteHeader(writer unsafe.Pointer) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_index_writer_write_header,
		uintptr(writer),
	)
}

func indexWriterWriteSymbols(writer unsafe.Pointer) {
	// write_symbols is the longest single C call on the index-writing path (multiple ms,
	// tens of ms in the shrunk state). fastcgo runs on the system stack without releasing
	// the P, which stalls the Go scheduler and GC for the whole duration; a regular cgo
	// call parks the goroutine in _Gsyscall and frees the P, and its ~tens-of-ns overhead
	// is negligible here. Only the writer pointer crosses the boundary, by value: it is a
	// stable prompp-arena address, so no goroutine stack pointer is handed to C and a
	// concurrent GC stack move during the call is harmless. The result is read from the
	// writer's internal buffer.
	testGC()
	C.prompp_index_writer_write_symbols(writer)
}

func indexWriterWriteNextSeriesBatch(writer unsafe.Pointer, ls_id uint32, chunks_meta []ChunkMetadata) {
	args := struct {
		writer      unsafe.Pointer
		chunks_meta []ChunkMetadata
		ls_id       uint32
	}{writer, chunks_meta, ls_id}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_index_writer_write_next_series_batch,
		uintptr(unsafe.Pointer(&args)),
	)
}

func indexWriterWriteLabelIndices(writer unsafe.Pointer) {
	// write_label_indices walks the whole name/value trie index (a few ms), long enough that
	// fastcgo blocking the P would stall the scheduler. Like write_symbols/write_postings it
	// uses a regular cgo call so the goroutine parks in _Gsyscall and frees the P; only the
	// writer pointer (a stable prompp-arena address) crosses the boundary by value.
	testGC()
	C.prompp_index_writer_write_label_indices(writer)
}

func indexWriterWritePostings(writer unsafe.Pointer, maxBatchSize uint32) {
	// write_postings emits one batch (up to maxBatchSize bytes) per call; the caller loops
	// while the has_more_postings flag stays set. Each batch can still be a multi-ms call (the
	// all-series posting and hot label values are atomic), so it uses a regular cgo call: the
	// goroutine parks in _Gsyscall and frees the P for the duration instead of fastcgo blocking
	// the scheduler. Only the writer pointer (a stable prompp-arena address) and the scalar
	// batch size cross the boundary by value, so no goroutine stack pointer is handed to C and a
	// concurrent GC stack move during the call is harmless. The result is read from the writer's
	// internal buffer.
	testGC()
	C.prompp_index_writer_write_postings(writer, C.uint64_t(maxBatchSize))
}

func indexWriterWriteLabelIndicesTable(writer unsafe.Pointer) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_index_writer_write_label_indices_table,
		uintptr(writer),
	)
}

func indexWriterWritePostingsTableOffsets(writer unsafe.Pointer) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_index_writer_write_postings_table_offsets,
		uintptr(writer),
	)
}

func indexWriterWriteTableOfContents(writer unsafe.Pointer) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_index_writer_write_table_of_contents,
		uintptr(writer),
	)
}

func freeHeadStatus(status *HeadStatus) {
	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_free_head_status,
		uintptr(unsafe.Pointer(status)),
	)
}

func getHeadStatusLSS(lss uintptr, status *HeadStatus, limit int) {
	args := struct {
		lss   uintptr
		limit int
	}{lss, limit}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_get_head_status_lss,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(status)),
	)
}

func getHeadStatusDataStorage(dataStorage uintptr, status *HeadStatus) {
	args := struct {
		dataStorage uintptr
	}{dataStorage}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_get_head_status_data_storage,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(status)),
	)
}

//
// Prometheus Scraper
//

func walPrometheusScraperHashdexCtor() uintptr {
	var res struct {
		hashdex uintptr
	}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_prometheus_scraper_hashdex_ctor,
		uintptr(unsafe.Pointer(&res)),
	)

	return res.hashdex
}

func walPrometheusScraperHashdexParse(hashdex uintptr, buffer []byte, default_timestamp int64, scheduled bool) (uint32, uint32) {
	// Match the native SliceView<char> layout. The scheduled call borrows
	// the pointer to the already pinned payload, never a Go slice descriptor.
	args := struct {
		hashdex           uintptr
		data              *byte
		length, capacity  int
		default_timestamp int64
	}{hashdex, unsafe.SliceData(buffer), len(buffer), cap(buffer), default_timestamp}
	var res struct {
		error   uint32
		scraped uint32
	}
	start := time.Now()
	testGC()
	if scheduled {
		// Large inputs may occupy the system stack long enough to stall
		// runnable query goroutines and the GC rendezvous. Use an ordinary
		// cgo transition only under the bounded admission in Parse.
		// The argument struct and result are borrowed for this call only.
		// Only the payload can outlive the parse, until Close or reparse.
		C.prompp_wal_prometheus_scraper_hashdex_parse(unsafe.Pointer(&args), unsafe.Pointer(&res))
	} else {
		fastcgo.UnsafeCall2(
			C.prompp_wal_prometheus_scraper_hashdex_parse,
			uintptr(unsafe.Pointer(&args)),
			uintptr(unsafe.Pointer(&res)),
		)
	}
	prometheusHashdexParseSum.Add(float64(time.Since(start).Nanoseconds()))
	prometheusHashdexParseCount.Inc()

	return res.scraped, res.error
}

func walPrometheusScraperHashdexGetMetadata(hashdex uintptr) []WALScraperHashdexMetadata {
	args := struct {
		hashdex uintptr
	}{hashdex}
	var res struct {
		metadata []WALScraperHashdexMetadata
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_prometheus_scraper_hashdex_get_metadata,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.metadata
}

//
// OpenMetrics scraper
//

func walOpenMetricsScraperHashdexCtor() uintptr {
	var res struct {
		hashdex uintptr
	}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_open_metrics_scraper_hashdex_ctor,
		uintptr(unsafe.Pointer(&res)),
	)

	return res.hashdex
}

func walOpenMetricsScraperHashdexParse(hashdex uintptr, buffer []byte, default_timestamp int64) (uint32, uint32) {
	args := struct {
		hashdex           uintptr
		buffer            []byte
		default_timestamp int64
	}{hashdex, buffer, default_timestamp}
	var res struct {
		error   uint32
		scraped uint32
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_open_metrics_scraper_hashdex_parse,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	openMetricsHashdexParseSum.Add(float64(time.Since(start).Nanoseconds()))
	openMetricsHashdexParseCount.Inc()

	return res.scraped, res.error
}

func walOpenMetricsScraperHashdexGetMetadata(hashdex uintptr) []WALScraperHashdexMetadata {
	args := struct {
		hashdex uintptr
	}{hashdex}
	var res struct {
		metadata []WALScraperHashdexMetadata
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_wal_open_metrics_scraper_hashdex_get_metadata,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.metadata
}

//
// GoHeadHashdex
//

func walGoHeadHashdexCtor() uintptr {
	var res struct {
		hashdex uintptr
	}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_go_head_hashdex_ctor,
		uintptr(unsafe.Pointer(&res)),
	)

	return res.hashdex
}

func walGoHeadPresharding(hashdex uintptr, lss uintptr, dataStorage uintptr) {
	args := struct {
		hashdex     uintptr
		lss         uintptr
		dataStorage uintptr
	}{hashdex, lss, dataStorage}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_wal_go_head_hashdex_presharding,
		uintptr(unsafe.Pointer(&args)),
	)
}

//
// Relabeler cache
//

// prometheusCacheCtor wrapper for constructor C-Cache.
func prometheusCacheCtor() uintptr {
	var res struct {
		cache uintptr
	}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_cache_ctor,
		uintptr(unsafe.Pointer(&res)),
	)

	return res.cache
}

// prometheusCacheDtor wrapper for destructor C-Cache.
func prometheusCacheDtor(cache uintptr) {
	args := struct {
		cache uintptr
	}{cache}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_cache_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// prometheusCacheAllocatedMemory return size of allocated memory for caches.
func prometheusCacheAllocatedMemory(cache uintptr) uint64 {
	args := struct {
		cache uintptr
	}{cache}
	var res struct {
		cacheAllocatedMemory uint64
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_cache_allocated_memory,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.cacheAllocatedMemory
}

// prometheusCacheUpdate add to cache relabled data(third stage).
func prometheusCacheUpdate(
	shardsRelabelerStateUpdate []RelabelerStateUpdate,
	cache uintptr,
) []byte {
	args := struct {
		relabelerStateUpdates []RelabelerStateUpdate
		cache                 uintptr
	}{shardsRelabelerStateUpdate, cache}
	var res struct {
		exception []byte
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_cache_update,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	inputRelabelerUpdateRelabelerStateSum.Add(float64(time.Since(start).Nanoseconds()))
	inputRelabelerUpdateRelabelerStateCount.Inc()

	return res.exception
}

func headWalEncoderCtor(shardID uint16, logShards uint8, lss uintptr) uintptr {
	args := struct {
		shardID   uint16
		logShards uint8
		lss       uintptr
	}{shardID, logShards, lss}

	res := struct {
		encoder uintptr
	}{}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_head_wal_encoder_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.encoder
}

func headWalEncoderAddInnerSeries(encoder uintptr, innerSeries []InnerSeries) (samples uint32, err error) {
	args := struct {
		innerSeries []InnerSeries
		encoder     uintptr
	}{innerSeries, encoder}
	var res struct {
		exception []byte
		samples   uint32
	}

	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_head_wal_encoder_add_inner_series,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	headWalEncoderAddInnerSeriesSum.Add(float64(time.Since(start).Nanoseconds()))
	headWalEncoderAddInnerSeriesCount.Inc()

	return res.samples, handleException(res.exception)
}

// headWalEncoderFinalize - finalize the encoded data in the C++ encoder to Segment.
func headWalEncoderFinalize(encoder uintptr) (samples uint32, segment []byte, err error) {
	args := struct {
		encoder uintptr
	}{encoder}
	var res struct {
		segment   []byte
		exception []byte
		samples   uint32
	}

	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_head_wal_encoder_finalize,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	headWalEncoderFinalizeSum.Add(float64(time.Since(start).Nanoseconds()))
	headWalEncoderFinalizeCount.Inc()

	return res.samples, res.segment, handleException(res.exception)
}

// headWalEncoderLongFinalize - finalize the encoded data in the C++ encoder to Segment.
// Unlike [headWalEncoderFinalize] it uses a regular CGO call instead of fastcgo, so a long-running
// finalization (e.g. after copying all added series into a new head) does not block the Go scheduler and GC.
func headWalEncoderLongFinalize(encoder uintptr) (samples uint32, segment []byte, err error) {
	res := &struct {
		segment   []byte
		exception []byte
		samples   uint32
	}{}

	// res is passed as an integer: its []byte fields make go vet (cgocall) reject unsafe.Pointer,
	// although they are nil at call time and C++ fills them with C-allocated memory only.
	// An address hidden in an integer is not adjusted if the goroutine stack is moved before
	// the call enters C (e.g. a stack shrink on preemption in the _Cfunc_ wrapper prologue),
	// so res is pinned: this moves it to the heap and keeps its address stable.
	var pinner runtime.Pinner
	pinner.Pin(res)
	defer pinner.Unpin()

	start := time.Now()
	testGC()
	C.prompp_head_wal_encoder_long_finalize(C.uint64_t(encoder), C.uint64_t(uintptr(unsafe.Pointer(res))))
	headWalEncoderLongFinalizeDurationMax.set(float64(time.Since(start).Nanoseconds()))

	return res.samples, res.segment, handleException(res.exception)
}

// headWalEncoderWrittenSeriesIDSentinel returns max item index written to WAL.
func headWalEncoderWrittenSeriesIDSentinel(encoder uintptr) uint32 {
	args := struct {
		encoder uintptr
	}{encoder}
	var res struct {
		maxWrittenItemIndex uint32
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_head_wal_encoder_written_series_id_sentinel,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.maxWrittenItemIndex
}

func headWalEncoderDtor(encoder uintptr) {
	args := struct {
		encoder uintptr
	}{encoder}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_head_wal_encoder_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

func headWalDecoderCtor(lss uintptr, encoderVersion uint8) uintptr {
	args := struct {
		lss            uintptr
		encoderVersion uint8
	}{lss, encoderVersion}

	res := struct {
		decoder uintptr
	}{}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_head_wal_decoder_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.decoder
}

func headWalDecoderDecode(decoder uintptr, segment []byte, innerSeries *InnerSeries) error {
	args := struct {
		decoder     uintptr
		segment     []byte
		innerSeries *InnerSeries
	}{decoder, segment, innerSeries}
	var res struct {
		DecodedSegmentStats
		exception []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_head_wal_decoder_decode,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return handleException(res.exception)
}

func headWalDecoderDecodeToDataStorage(decoder uintptr, segment []byte, dataStorage uintptr) (int64, int64, error) {
	args := struct {
		decoder     uintptr
		segment     []byte
		dataStorage uintptr
	}{decoder, segment, dataStorage}
	var res struct {
		createTimestamp int64
		encodeTimestamp int64
		exception       []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_head_wal_decoder_decode_to_data_storage,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.createTimestamp, res.encodeTimestamp, handleException(res.exception)
}

func headWalDecoderCreateEncoder(decoder uintptr) (uintptr, error) {
	args := struct {
		decoder uintptr
	}{decoder}
	var res struct {
		encoder uintptr
		error   []byte
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_head_wal_encoder_ctor_from_decoder,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.encoder, handleException(res.error)
}

func headWalDecoderDtor(decoder uintptr) {
	args := struct {
		decoder uintptr
	}{decoder}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_head_wal_decoder_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

//
// label_sets
//

func labelSetSerializeFromSnapshot(snapshot uintptr, labelSetID uint32) []Label {
	args := struct {
		snapshot   uintptr
		labelSetID uint32
	}{snapshot, labelSetID}
	var res struct {
		labelSet []Label
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_label_set_serialize_from_snapshot,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.labelSet
}

func labelSetFree(labelSet []Label) {
	if labelSet == nil {
		return
	}

	args := struct {
		labelSet []Label
	}{labelSet}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_label_set_free,
		uintptr(unsafe.Pointer(&args)),
	)
}

func allocateSliceForLabelBytes(lss uintptr, labelSetID uint32, bytes []byte) []byte {
	args := struct {
		lss        uintptr
		labelSetID uint32
	}{lss, labelSetID}
	var sizeResult struct {
		size uint32
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_label_set_bytes_size,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&sizeResult)),
	)

	if int(sizeResult.size) > cap(bytes) {
		return make([]byte, sizeResult.size)
	} else {
		return bytes[:sizeResult.size]
	}
}

func LabelSetBytes(lss uintptr, labelSetID uint32, bytes []byte) []byte {
	result := struct {
		bytes []byte
	}{allocateSliceForLabelBytes(lss, labelSetID, bytes)}

	args := struct {
		lss        uintptr
		labelSetID uint32
	}{lss, labelSetID}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_label_set_bytes,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&result)),
	)

	return result.bytes
}

func labelSetBytesWithFilteredNames(cFunction unsafe.Pointer, lss uintptr, labelSetID uint32, bytes []byte, names ...string) []byte {
	result := struct {
		bytes []byte
	}{allocateSliceForLabelBytes(lss, labelSetID, bytes)}

	args := struct {
		lss        uintptr
		labelSetID uint32
		names      []string
	}{lss, labelSetID, names}

	testGC()
	fastcgo.UnsafeCall2(
		cFunction,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&result)),
	)

	return result.bytes
}

func LabelSetBytesWithLabels(lss uintptr, labelSetID uint32, bytes []byte, names ...string) []byte {
	return labelSetBytesWithFilteredNames(C.prompp_label_set_bytes_with_labels, lss, labelSetID, bytes, names...)
}

func LabelSetBytesWithoutLabels(lss uintptr, labelSetID uint32, bytes []byte, names ...string) []byte {
	return labelSetBytesWithFilteredNames(C.prompp_label_set_bytes_without_labels, lss, labelSetID, bytes, names...)
}

//
// PerGoroutineRelabeler
//

// prometheusPerGoroutineRelabelerCtor wrapper for constructor C-PerGoroutineRelabeler.
func prometheusPerGoroutineRelabelerCtor(
	numberOfShards, shardID uint16,
) uintptr {
	args := struct {
		numberOfShards uint16
		shardID        uint16
	}{numberOfShards, shardID}
	var res struct {
		perGoroutineRelabeler uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_goroutine_relabeler_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.perGoroutineRelabeler
}

// prometheusPerGoroutineRelabelerDtor wrapper for destructor C-PerGoroutineRelabeler.
func prometheusPerGoroutineRelabelerDtor(perGoroutineRelabeler uintptr) {
	args := struct {
		perGoroutineRelabeler uintptr
	}{perGoroutineRelabeler}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_per_goroutine_relabeler_dtor,
		uintptr(unsafe.Pointer(&args)),
	)
}

// prometheusPerGoroutineRelabelerInputRelabeling wrapper for relabeling incoming hashdex(first stage).
func prometheusPerGoroutineRelabelerInputRelabeling(
	perGoroutineRelabeler, statelessRelabeler, inputLss, targetLss, cache, hashdex uintptr,
	options RelabelerOptions,
	shardsInnerSeries []InnerSeries,
	shardsRelabeledSeries []RelabeledSeries,
) (stats RelabelerStats, exception []byte, targetLssHasReallocations bool) {
	args := struct {
		shardsInnerSeries     []InnerSeries
		shardsRelabeledSeries []RelabeledSeries
		options               RelabelerOptions
		perGoroutineRelabeler uintptr
		statelessRelabeler    uintptr
		hashdex               uintptr
		cache                 uintptr
		inputLss              uintptr
		targetLss             uintptr
	}{
		shardsInnerSeries,
		shardsRelabeledSeries,
		options,
		perGoroutineRelabeler,
		statelessRelabeler,
		hashdex,
		cache,
		inputLss,
		targetLss,
	}
	var res struct {
		RelabelerStats
		exception                 []byte
		targetLssHasReallocations bool
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_goroutine_relabeler_input_relabeling,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	perGoroutineRelabelerInputRelabelingSum.Add(float64(time.Since(start).Nanoseconds()))
	perGoroutineRelabelerInputRelabelingCount.Inc()

	return res.RelabelerStats, res.exception, res.targetLssHasReallocations
}

// prometheusPerGoroutineRelabelerInputRelabelingFromCache wrapper for relabeling
// incoming hashdex(first stage) from cache.
func prometheusPerGoroutineRelabelerInputRelabelingFromCache(
	perGoroutineRelabeler, inputLss, targetLss, cache, hashdex uintptr,
	options RelabelerOptions,
	shardsInnerSeries []InnerSeries,
) (stats RelabelerStats, exception []byte, ok bool) {
	args := struct {
		shardsInnerSeries     []InnerSeries
		options               RelabelerOptions
		perGoroutineRelabeler uintptr
		hashdex               uintptr
		cache                 uintptr
		inputLss              uintptr
		targetLss             uintptr
	}{shardsInnerSeries, options, perGoroutineRelabeler, hashdex, cache, inputLss, targetLss}
	var res struct {
		RelabelerStats
		ok        bool
		exception []byte
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_goroutine_relabeler_input_relabeling_from_cache,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	perGoroutineRelabelerInputRelabelingFromCacheSum.Add(float64(time.Since(start).Nanoseconds()))
	perGoroutineRelabelerInputRelabelingFromCacheCount.Inc()

	return res.RelabelerStats, res.exception, res.ok
}

// prometheusPerGoroutineRelabelerInputRelabelingWithStalenans wrapper for relabeling incoming
// hashdex(first stage) with state stalenans.
func prometheusPerGoroutineRelabelerInputRelabelingWithStalenans(
	perGoroutineRelabeler, statelessRelabeler, inputLss, targetLss, cache, hashdex uintptr,
	defTimestamp int64,
	options RelabelerOptions,
	shardsInnerSeries []InnerSeries,
	shardsRelabeledSeries []RelabeledSeries,
) (stats RelabelerStats, exception []byte, targetLssHasReallocations bool) {
	args := struct {
		shardsInnerSeries     []InnerSeries
		shardsRelabeledSeries []RelabeledSeries
		options               RelabelerOptions
		perGoroutineRelabeler uintptr
		statelessRelabeler    uintptr
		hashdex               uintptr
		cache                 uintptr
		inputLss              uintptr
		targetLss             uintptr
		defTimestamp          int64
	}{
		shardsInnerSeries,
		shardsRelabeledSeries,
		options,
		perGoroutineRelabeler,
		statelessRelabeler,
		hashdex,
		cache,
		inputLss,
		targetLss,
		defTimestamp,
	}
	var res struct {
		RelabelerStats
		exception                 []byte
		targetLssHasReallocations bool
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_goroutine_relabeler_input_relabeling_with_stalenans,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	perGoroutineRelabelerInputRelabelingWithStalenansSum.Add(float64(time.Since(start).Nanoseconds()))
	perGoroutineRelabelerInputRelabelingWithStalenansCount.Inc()

	return res.RelabelerStats, res.exception, res.targetLssHasReallocations
}

// prometheusPerGoroutineRelabelerInputRelabelingWithStalenansFromCache wrapper for relabeling incoming from cache
// hashdex(first stage) with state stalenans.
func prometheusPerGoroutineRelabelerInputRelabelingWithStalenansFromCache(
	perGoroutineRelabeler, inputLss, targetLss, cache, hashdex uintptr,
	defTimestamp int64,
	options RelabelerOptions,
	shardsInnerSeries []InnerSeries,
) (stats RelabelerStats, exception []byte, targetLssHasReallocations bool) {
	args := struct {
		shardsInnerSeries     []InnerSeries
		options               RelabelerOptions
		perGoroutineRelabeler uintptr
		hashdex               uintptr
		cache                 uintptr
		inputLss              uintptr
		targetLss             uintptr
		defTimestamp          int64
	}{
		shardsInnerSeries,
		options,
		perGoroutineRelabeler,
		hashdex,
		cache,
		inputLss,
		targetLss,
		defTimestamp,
	}
	var res struct {
		RelabelerStats
		ok        bool
		exception []byte
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_goroutine_relabeler_input_relabeling_with_stalenans_from_cache,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	perGoroutineRelabelerInputRelabelingWithStalenansFromCacheSum.Add(float64(time.Since(start).Nanoseconds()))
	perGoroutineRelabelerInputRelabelingWithStalenansFromCacheCount.Inc()

	return res.RelabelerStats, res.exception, res.ok
}

// prometheusPerGoroutineRelabelerInputTransitionRelabeling wrapper for
// transparent relabeling incoming hashdex(first stage).
func prometheusPerGoroutineRelabelerInputTransitionRelabeling(
	perGoroutineRelabeler, targetLss, hashdex uintptr,
	shardsInnerSeries []InnerSeries,
) (stats RelabelerStats, exception []byte, targetLssHasReallocations bool) {
	args := struct {
		shardsInnerSeries     []InnerSeries
		perGoroutineRelabeler uintptr
		hashdex               uintptr
		targetLss             uintptr
	}{
		shardsInnerSeries,
		perGoroutineRelabeler,
		hashdex,
		targetLss,
	}
	var res struct {
		RelabelerStats
		exception                 []byte
		targetLssHasReallocations bool
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_goroutine_relabeler_input_transition_relabeling,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	perGoroutineRelabelerInputTransitionRelabelingSum.Add(float64(time.Since(start).Nanoseconds()))
	perGoroutineRelabelerInputTransitionRelabelingCount.Inc()

	return res.RelabelerStats, res.exception, res.targetLssHasReallocations
}

// prometheusPerGoroutineRelabelerInputRelabelingOnlyRead wrapper for transparent relabeling
// incoming hashdex(first stage) from cache.
func prometheusPerGoroutineRelabelerInputRelabelingOnlyRead(
	perGoroutineRelabeler, targetLss, hashdex uintptr,
	shardsInnerSeries []InnerSeries,
) (stats RelabelerStats, exception []byte, ok bool) {
	args := struct {
		shardsInnerSeries     []InnerSeries
		perGoroutineRelabeler uintptr
		hashdex               uintptr
		targetLss             uintptr
	}{shardsInnerSeries, perGoroutineRelabeler, hashdex, targetLss}
	var res struct {
		RelabelerStats
		ok        bool
		exception []byte
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_goroutine_relabeler_input_transition_relabeling_only_read,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	perGoroutineRelabelerInputTransitionRelabelingOnlyReadSum.Add(float64(time.Since(start).Nanoseconds()))
	perGoroutineRelabelerInputTransitionRelabelingOnlyReadCount.Inc()

	return res.RelabelerStats, res.exception, res.ok
}

// prometheusPerGoroutineRelabelerAppendRelabelerSeries wrapper for add relabeled ls to lss,
// add to result and add to cache update(second stage).
func prometheusPerGoroutineRelabelerAppendRelabelerSeries(
	perGoroutineRelabeler, targetLss uintptr,
	shardsInnerSeries []InnerSeries,
	shardsRelabeledSeries []RelabeledSeries,
	shardsRelabelerStateUpdate []RelabelerStateUpdate,
) (exception []byte, targetLssHasReallocations bool) {
	args := struct {
		shardsInnerSeries          []InnerSeries
		shardsRelabeledSeries      []RelabeledSeries
		shardsRelabelerStateUpdate []RelabelerStateUpdate
		perGoroutineRelabeler      uintptr
		targetLss                  uintptr
	}{shardsInnerSeries, shardsRelabeledSeries, shardsRelabelerStateUpdate, perGoroutineRelabeler, targetLss}
	var res struct {
		exception                 []byte
		targetLssHasReallocations bool
	}
	start := time.Now()
	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_prometheus_per_goroutine_relabeler_append_relabeler_series,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)
	perGoroutineRelabelerAppendRelabelerSeriesSum.Add(float64(time.Since(start).Nanoseconds()))
	perGoroutineRelabelerAppendRelabelerSeriesCount.Inc()

	return res.exception, res.targetLssHasReallocations
}

func prometheusPerGoroutineRelabelerTrackStaleNans(
	innerSeries []InnerSeries,
	staleNansState uintptr,
	defaultTimestamp int64,
) {
	args := struct {
		innerSeries      []InnerSeries
		staleNansState   uintptr
		defaultTimestamp int64
	}{innerSeries, staleNansState, defaultTimestamp}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_prometheus_per_goroutine_relabeler_track_stale_nans,
		uintptr(unsafe.Pointer(&args)),
	)
}

func prometheusRemapStaleNansState(staleNansState, lsIdsMapping uintptr) {
	args := struct {
		staleNansState uintptr
		lsIdsMapping   uintptr
	}{staleNansState, lsIdsMapping}

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_remap_stale_nans_state,
		uintptr(unsafe.Pointer(&args)),
	)
}

func prometheusMetricsRegister() {
	fastcgo.UnsafeCall0(
		C.prompp_metrics_register,
	)
}

func prometheusMetricsIteratorCtor() CppMetricsIterator {
	var iterator CppMetricsIterator

	testGC()
	fastcgo.UnsafeCall1(
		C.prompp_metrics_iterator_ctor,
		uintptr(unsafe.Pointer(&iterator)),
	)

	return iterator
}

func prometheusMetricsIteratorNext(iterator *CppMetricsIterator) *CppMetric {
	args := struct {
		iterator uintptr
	}{uintptr(unsafe.Pointer(iterator))}

	var res struct {
		metric *CppMetric
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_metrics_iterator_next,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.metric
}

func prometheusMetricsPageForTestCtor(labels Labels, counterName string, counterValue uint64) uintptr {
	args := struct {
		labels       Labels
		counterName  string
		counterValue uint64
	}{labels, counterName, counterValue}

	var res struct {
		page uintptr
	}

	testGC()
	fastcgo.UnsafeCall2(
		C.prompp_metrics_page_for_test_ctor,
		uintptr(unsafe.Pointer(&args)),
		uintptr(unsafe.Pointer(&res)),
	)

	return res.page
}

func prometheusMetricsPageForTestDetach(page uintptr) {
	args := struct {
		page uintptr
	}{page}

	fastcgo.UnsafeCall1(
		C.prompp_metrics_page_for_test_detach,
		uintptr(unsafe.Pointer(&args)),
	)
}
