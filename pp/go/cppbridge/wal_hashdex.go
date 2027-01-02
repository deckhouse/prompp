package cppbridge

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"github.com/prometheus/prometheus/pp/go/model"
)

// ShardedData - array of structures with (*LabelSet, timestamp, value, LSHash).
type ShardedData interface {
	Cluster() string
	Replica() string

	RangeMetadata(f func(metadata WALScraperHashdexMetadata) bool)
}

// WALProtobufHashdex - Presharding data, GO wrapper for WALProtobufHashdex, init from GO and filling from C/C++.
type WALProtobufHashdex struct {
	hashdex       uintptr
	cluster       string
	replica       string
	skippedSeries uint32
}

// WALHashdexLimits - memory limits for Hashdex.
type WALHashdexLimits struct {
	MaxLabelNameLength         uint32 `validate:"required"`
	MaxLabelValueLength        uint32 `validate:"required"`
	MaxLabelNamesPerTimeseries uint32 `validate:"required"`
	MaxTimeseriesCount         uint64
}

const (
	defaultMaxLabelNameLength         = 4096
	defaultMaxLabelValueLength        = 65536
	defaultMaxLabelNamesPerTimeseries = 320
)

// DefaultWALHashdexLimits - Default memory limits for Hashdex.
func DefaultWALHashdexLimits() WALHashdexLimits {
	return WALHashdexLimits{
		MaxLabelNameLength:         defaultMaxLabelNameLength,
		MaxLabelValueLength:        defaultMaxLabelValueLength,
		MaxLabelNamesPerTimeseries: defaultMaxLabelNamesPerTimeseries,
		MaxTimeseriesCount:         0,
	}
}

// MarshalBinary - encoding to byte.
func (l *WALHashdexLimits) MarshalBinary() ([]byte, error) {
	//revive:disable-next-line:add-constant sum 2+3+2+4
	buf := make([]byte, 0, 11)

	buf = binary.AppendUvarint(buf, uint64(l.MaxLabelNameLength))
	buf = binary.AppendUvarint(buf, uint64(l.MaxLabelValueLength))
	buf = binary.AppendUvarint(buf, uint64(l.MaxLabelNamesPerTimeseries))
	buf = binary.AppendUvarint(buf, l.MaxTimeseriesCount)
	return buf, nil
}

// UnmarshalBinary - decoding from byte.
func (l *WALHashdexLimits) UnmarshalBinary(data []byte) error {
	var offset int

	maxLabelNameLength, n := binary.Uvarint(data[offset:])
	l.MaxLabelNameLength = uint32(maxLabelNameLength) // #nosec G115 // no overflow
	offset += n

	maxLabelValueLength, n := binary.Uvarint(data[offset:])
	l.MaxLabelValueLength = uint32(maxLabelValueLength) // #nosec G115 // no overflow
	offset += n

	maxLabelNamesPerTimeseries, n := binary.Uvarint(data[offset:])
	l.MaxLabelNamesPerTimeseries = uint32(maxLabelNamesPerTimeseries) // #nosec G115 // no overflow
	offset += n

	maxTimeseriesCount, _ := binary.Uvarint(data[offset:])
	l.MaxTimeseriesCount = maxTimeseriesCount

	return nil
}

// NewWALSnappyProtobufHashdex init new WALProtobufHashdex with limits from compressed via snappy protobuf.
func NewWALSnappyProtobufHashdex(compressedProtobuf []byte, limits WALHashdexLimits) (ShardedData, error) {
	// cluster and replica are views into the native protobuf buffer.
	h := &WALProtobufHashdex{
		hashdex: walProtobufHashdexCtor(limits),
	}
	runtime.SetFinalizer(h, func(h *WALProtobufHashdex) {
		walHashdexDtor(h.hashdex)
	})
	var exception []byte
	h.cluster, h.replica, h.skippedSeries, exception = walProtobufHashdexSnappyPresharding(h.hashdex, compressedProtobuf)
	return h, handleException(exception)
}

// Close releases the native protobuf buffer and index. The owner must wait
// for all users, including shard tasks and metadata callbacks, to finish.
// Repeated calls are safe, but Close must not race with other operations.
func (h *WALProtobufHashdex) Close() {
	if h == nil || h.hashdex == 0 {
		return
	}
	runtime.SetFinalizer(h, nil)
	walHashdexDtor(h.hashdex)
	*h = WALProtobufHashdex{}
}

// cptr - pointer to underlying c++ object.
func (h *WALProtobufHashdex) cptr() uintptr {
	return h.hashdex
}

// Cluster returns a copy that the HA tracker can retain after Close.
func (h *WALProtobufHashdex) Cluster() string {
	cluster := strings.Clone(h.cluster)
	runtime.KeepAlive(h)
	return cluster
}

// Replica returns a copy that the HA tracker can retain after Close.
func (h *WALProtobufHashdex) Replica() string {
	replica := strings.Clone(h.replica)
	runtime.KeepAlive(h)
	return replica
}

// SkippedSeriesWithDuplicateLabelName returns the number of series that the hashdex skipped,
// because they have a repeated label name. Prometheus skips such series in Remote Write too.
func (h *WALProtobufHashdex) SkippedSeriesWithDuplicateLabelName() uint32 {
	return h.skippedSeries
}

// RangeMetadata calls f sequentially for each metadata present in the hashdex.
// Metadata strings are borrowed. Copy them before retaining them outside f.
// If f returns false, range stops the iteration.
func (h *WALProtobufHashdex) RangeMetadata(f func(metadata WALScraperHashdexMetadata) bool) {
	mds := walProtobufHashdexGetMetadata(h.hashdex)

	for i := range mds {
		if !f(mds[i]) {
			break
		}
	}
	runtime.KeepAlive(h)

	freeBytes(*(*[]byte)(unsafe.Pointer(&mds)))
}

// WALGoModelHashdex - Go wrapper for PromPP::WAL::GoModelHashdex..
type WALGoModelHashdex struct {
	hashdex uintptr
	data    []model.TimeSeries
	cluster string
	replica string
}

func (h *WALGoModelHashdex) RangeMetadata(f func(metadata WALScraperHashdexMetadata) bool) {
	// TODO implement me
	panic("implement me")
}

// cptr - pointer to underlying c++ object.
func (h *WALGoModelHashdex) cptr() uintptr {
	return h.hashdex
}

// Cluster - get Cluster name.
func (h *WALGoModelHashdex) Cluster() string {
	return strings.Clone(h.cluster)
}

// Replica - get Replica name.
func (h *WALGoModelHashdex) Replica() string {
	return strings.Clone(h.replica)
}

// NewWALGoModelHashdex - init new GoModelHashdex with limits.
func NewWALGoModelHashdex(limits WALHashdexLimits, data []model.TimeSeries) (ShardedData, error) {
	h := &WALGoModelHashdex{
		hashdex: walGoModelHashdexCtor(limits),
		data:    data,
	}
	runtime.SetFinalizer(h, func(h *WALGoModelHashdex) {
		runtime.KeepAlive(h.data)
		walHashdexDtor(h.hashdex)
	})
	var exception []byte
	h.cluster, h.replica, exception = walGoModelHashdexPresharding(h.hashdex, data)
	return h, handleException(exception)
}

// HashdexFactory - hashdex factory.
type HashdexFactory struct{}

// SnappyProtobuf - constructs compressed vis snappy Prometheus Remote Write based hashdex.
func (HashdexFactory) SnappyProtobuf(data []byte, limits WALHashdexLimits) (ShardedData, error) {
	return NewWALSnappyProtobufHashdex(data, limits)
}

// GoModel - constructs model.TimeSeries based hashdex.
func (HashdexFactory) GoModel(data []model.TimeSeries, limits WALHashdexLimits) (ShardedData, error) {
	return NewWALGoModelHashdex(limits, data)
}

// MetaInjection metedata for injection metrics.
type MetaInjection struct {
	Now       int64
	SentAt    int64
	AgentUUID string
	Hostname  string
}

// WALBasicDecoderHashdex Go wrapper for PromPP::WAL::WALBasicDecoderHashdex.
type WALBasicDecoderHashdex struct {
	decoder  *WALDecoder
	hashdex  uintptr
	metadata *MetaInjection
	cluster  string
	replica  string
}

func (h *WALBasicDecoderHashdex) RangeMetadata(f func(metadata WALScraperHashdexMetadata) bool) {
	// TODO implement me
	panic("implement me")
}

// NewWALBasicDecoderHashdex init new WALBasicDecoderHashdex with c-pointer PromPP::WAL::WALBasicDecoderHashdex.
func NewWALBasicDecoderHashdex(decoder *WALDecoder, hashdex uintptr, meta *MetaInjection, cluster, replica string) *WALBasicDecoderHashdex {
	h := &WALBasicDecoderHashdex{
		decoder:  decoder,
		hashdex:  hashdex,
		metadata: meta,
		cluster:  cluster,
		replica:  replica,
	}
	runtime.SetFinalizer(h, func(h *WALBasicDecoderHashdex) {
		runtime.KeepAlive(h.metadata)
		if h.hashdex == 0 {
			return
		}
		walHashdexDtor(h.hashdex)
	})
	return h
}

// Cluster get Cluster name.
func (h *WALBasicDecoderHashdex) Cluster() string {
	return strings.Clone(h.cluster)
}

// Replica get Replica name.
func (h *WALBasicDecoderHashdex) Replica() string {
	return strings.Clone(h.replica)
}

// cptr pointer to underlying c++ object.
func (h *WALBasicDecoderHashdex) cptr() uintptr {
	return h.hashdex
}

const (
	// Error codes from parsing.
	scraperParseNoError uint32 = iota
	scraperParseUnexpectedToken
	scraperParseNoMetricName
	scraperInvalidUtf8
	scraperParseInvalidValue
	scraperParseInvalidTimestamp
	scraperMarkupBufferOverflow
	scraperDuplicateLabelName
)

var (
	// ErrScraperHashdexClosed prevents passing a released native owner to Parse.
	ErrScraperHashdexClosed = errors.New("scraper hashdex is closed")
	// ErrScraperParseUnexpectedToken error when parse unexpected token.
	ErrScraperParseUnexpectedToken = errors.New("scraper parse unexpected token")
	// ErrScraperParseNoMetricName error when parse no metric name.
	ErrScraperParseNoMetricName = errors.New("scraper parse no metric name")
	// ErrScraperInvalidUtf8 error when parse invalid utf8.
	ErrScraperInvalidUtf8 = errors.New("scraper parse invalid utf8")
	// ErrScraperParseInvalidValue error when parse invalid value.
	ErrScraperParseInvalidValue = errors.New("scraper parse invalid value")
	// ErrScraperParseInvalidTimestamp error when parse invalid timestamp.
	ErrScraperParseInvalidTimestamp = errors.New("scraper parse invalid timestamp")
	// ErrScraperMarkupBufferOverflow error when the scrape markup buffer exceeds 4 GiB.
	ErrScraperMarkupBufferOverflow = errors.New("scraper markup buffer size exceeds 4 GiB")
	// ErrScraperDuplicateLabelName indicates a repeated label name in a series.
	ErrScraperDuplicateLabelName = errors.New("scraper parse duplicate label name")

	codeToError = map[uint32]error{
		scraperParseNoError:          nil,
		scraperParseUnexpectedToken:  ErrScraperParseUnexpectedToken,
		scraperParseNoMetricName:     ErrScraperParseNoMetricName,
		scraperInvalidUtf8:           ErrScraperInvalidUtf8,
		scraperParseInvalidValue:     ErrScraperParseInvalidValue,
		scraperParseInvalidTimestamp: ErrScraperParseInvalidTimestamp,
		scraperMarkupBufferOverflow:  ErrScraperMarkupBufferOverflow,
		scraperDuplicateLabelName:    ErrScraperDuplicateLabelName,
	}
)

func errorFromCode(code uint32) error {
	if code == scraperParseNoError {
		return nil
	}

	if err, ok := codeToError[code]; ok {
		return err
	}

	return fmt.Errorf("scraper parse unknown code error: %d", code)
}

const (
	// HashdexMetadataHelp type of metadata "Help" from hashdex metadata.
	HashdexMetadataHelp uint32 = iota
	// HashdexMetadataType type of metadata "Type" from hashdex metadata.
	HashdexMetadataType
	// HashdexMetadataUnit type of metadata "Unit" from hashdex metadata.
	HashdexMetadataUnit
)

// WALScraperHashdexMetadata metadata from hashdex.
type WALScraperHashdexMetadata struct {
	MetricName string
	Text       string
	Type       uint32
}

// WALPrometheusScraperHashdex hashdex for sraped incoming data.
type WALPrometheusScraperHashdex struct {
	// The C++ token stream points into the body through the final append.
	// Keep this pin even after a parse error until reparse or destruction.
	bodyPin *runtime.Pinner
	hashdex uintptr
	buffer  []byte
}

var _ ShardedData = (*WALPrometheusScraperHashdex)(nil)

// NewPrometheusScraperHashdex init new *WALScraperHashdex.
func NewPrometheusScraperHashdex() *WALPrometheusScraperHashdex {
	h := &WALPrometheusScraperHashdex{
		hashdex: walPrometheusScraperHashdexCtor(),
		buffer:  nil,
	}
	runtime.SetFinalizer(h, func(h *WALPrometheusScraperHashdex) {
		h.destroy()
	})
	return h
}

// Close releases the native parser and its borrowed response buffer. The
// constructor's finalizer is a fallback for callers without explicit ownership.
// The owner must not copy this handle, race Close with a reader, or submit
// a closed handle for appending. Metadata views expire on reparse or Close.
func (h *WALPrometheusScraperHashdex) Close() {
	if h == nil || h.hashdex == 0 {
		return
	}
	runtime.SetFinalizer(h, nil)
	h.destroy()
}

func (h *WALPrometheusScraperHashdex) destroy() {
	walHashdexDtor(h.hashdex)
	if h.bodyPin != nil {
		h.bodyPin.Unpin()
	}
	*h = WALPrometheusScraperHashdex{}
}

// Parse loads a Prometheus text response, applying the default timestamp where needed.
func (h *WALPrometheusScraperHashdex) Parse(buffer []byte, default_timestamp int64) (uint32, error) {
	if h.hashdex == 0 {
		return 0, ErrScraperHashdexClosed
	}
	return h.parseWithGate(buffer, default_timestamp, scrapeParseGate())
}

// The parse slot and the response have different lifetimes. Return
// the slot as soon as parsing finishes so a slow shard cannot tie up
// a parser worker. The caller must still keep the bytes unchanged
// through all metadata and shard reads. Pinning prevents relocation,
// but cannot protect against another scrape reusing the same buffer.
func (h *WALPrometheusScraperHashdex) parseWithGate(buffer []byte, ts int64, gate *parseGate) (uint32, error) {
	var next *runtime.Pinner
	if len(buffer) >= scheduledParseThreshold && gate.acquire() {
		defer gate.release()
		next = new(runtime.Pinner)
		next.Pin(&buffer[0])
	}
	// Before replacing the body a reparse must clear all old C++ views,
	// including the parser's invalid-UTF-8 path. Keep the previous pin and
	// h.buffer until then. The native call never escapes the Go args struct.
	scraped, errorCode := walPrometheusScraperHashdexParse(h.hashdex, buffer, ts, next != nil)
	runtime.KeepAlive(h.buffer)
	if h.bodyPin != nil {
		h.bodyPin.Unpin()
	}
	h.bodyPin, h.buffer = next, buffer
	runtime.KeepAlive(h)
	return scraped, errorFromCode(errorCode)
}

// RangeMetadata calls f sequentially for each metadata present in the hashdex.
// If f returns false, range stops the iteration.
func (h *WALPrometheusScraperHashdex) RangeMetadata(f func(metadata WALScraperHashdexMetadata) bool) {
	if h.hashdex == 0 {
		return
	}
	mds := walPrometheusScraperHashdexGetMetadata(h.hashdex)

	for i := range mds {
		if !f(mds[i]) {
			break
		}
	}
	runtime.KeepAlive(h)

	freeBytes(*(*[]byte)(unsafe.Pointer(&mds)))
}

// Cluster get Cluster name.
func (*WALPrometheusScraperHashdex) Cluster() string {
	return ""
}

// Replica get Replica name.
func (*WALPrometheusScraperHashdex) Replica() string {
	return ""
}

// cptr pointer to underlying c++ object.
func (h *WALPrometheusScraperHashdex) cptr() uintptr {
	return h.hashdex
}

// WALOpenMetricsScraperHashdex hashdex for sraped incoming data.
type WALOpenMetricsScraperHashdex struct {
	hashdex uintptr
	buffer  []byte
}

var _ ShardedData = (*WALOpenMetricsScraperHashdex)(nil)

// NewOpenMetricsScraperHashdex init new *WALScraperHashdex.
func NewOpenMetricsScraperHashdex() *WALOpenMetricsScraperHashdex {
	h := &WALOpenMetricsScraperHashdex{
		hashdex: walOpenMetricsScraperHashdexCtor(),
		buffer:  nil,
	}
	runtime.SetFinalizer(h, func(h *WALOpenMetricsScraperHashdex) {
		walHashdexDtor(h.hashdex)
	})
	return h
}

// Close releases the native parser and its borrowed response buffer. The
// constructor's finalizer is a fallback for callers without explicit ownership.
// The owner must not copy this handle, race Close with a reader, or submit
// a closed handle for appending. Metadata views expire on reparse or Close.
func (h *WALOpenMetricsScraperHashdex) Close() {
	if h == nil || h.hashdex == 0 {
		return
	}
	runtime.SetFinalizer(h, nil)
	walHashdexDtor(h.hashdex)
	*h = WALOpenMetricsScraperHashdex{}
}

// Parse parsing incoming slice byte with default timestamp to hashdex.
func (h *WALOpenMetricsScraperHashdex) Parse(buffer []byte, default_timestamp int64) (uint32, error) {
	if h.hashdex == 0 {
		return 0, ErrScraperHashdexClosed
	}
	h.buffer = buffer
	scraped, errorCode := walOpenMetricsScraperHashdexParse(h.hashdex, h.buffer, default_timestamp)
	runtime.KeepAlive(h)
	return scraped, errorFromCode(errorCode)
}

// RangeMetadata calls f sequentially for each metadata present in the hashdex.
// If f returns false, range stops the iteration.
func (h *WALOpenMetricsScraperHashdex) RangeMetadata(f func(metadata WALScraperHashdexMetadata) bool) {
	if h.hashdex == 0 {
		return
	}
	mds := walOpenMetricsScraperHashdexGetMetadata(h.hashdex)

	for i := range mds {
		if !f(mds[i]) {
			break
		}
	}
	runtime.KeepAlive(h)

	freeBytes(*(*[]byte)(unsafe.Pointer(&mds)))
}

// Cluster get Cluster name.
func (*WALOpenMetricsScraperHashdex) Cluster() string {
	return ""
}

// Replica get Replica name.
func (*WALOpenMetricsScraperHashdex) Replica() string {
	return ""
}

// cptr pointer to underlying c++ object.
func (h *WALOpenMetricsScraperHashdex) cptr() uintptr {
	return h.hashdex
}

type WALGoHeadHashdex struct {
	hashdex     uintptr
	lss         *LabelSetStorage
	dataStorage *DataStorage
}

// Cluster get Cluster name.
func (*WALGoHeadHashdex) Cluster() string {
	return ""
}

// Replica get Replica name.
func (*WALGoHeadHashdex) Replica() string {
	return ""
}

// cptr pointer to underlying c++ object.
func (h *WALGoHeadHashdex) cptr() uintptr {
	return h.hashdex
}

func (h *WALGoHeadHashdex) RangeMetadata(func(metadata WALScraperHashdexMetadata) bool) {
}

func NewGoHeadHashdex(lss *LabelSetStorage, dataStorage *DataStorage) *WALGoHeadHashdex {
	hashdex := &WALGoHeadHashdex{
		hashdex:     walGoHeadHashdexCtor(),
		lss:         lss,
		dataStorage: dataStorage,
	}
	runtime.SetFinalizer(hashdex, func(hashdex *WALGoHeadHashdex) {
		walHashdexDtor(hashdex.hashdex)
	})

	walGoHeadPresharding(hashdex.hashdex, lss.pointer, dataStorage.dataStorage)
	return hashdex
}
