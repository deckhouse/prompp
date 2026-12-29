package catalog

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/pp/go/logger"
	"github.com/prometheus/prometheus/pp/go/util"
)

//go:generate -command moq go run github.com/matryer/moq --rm --skip-ensure --pkg catalog_test --out

const (
	// DefaultMaxLogFileSize default size of log file.
	DefaultMaxLogFileSize = 4 << 20

	// uuidVersion7 identifies UUIDs with an embedded Unix timestamp in milliseconds.
	uuidVersion7 = 7

	// compactErr format string for compact error.
	compactErr = "compact: %w"
	// logWriteErr format string for log write error.
	logWriteErr = "log write: %w"
	// notFoundErr format string for not found id error.
	notFoundErr = "not found: %s"
)

const (
	// metadataRestored keeps the head available after successful directory inspection.
	metadataRestored metadataRecoveryOutcome = iota
	// metadataDeferred preserves the head for recovery at the next startup.
	metadataDeferred
	// metadataForgotten removes the head whose directory no longer exists.
	metadataForgotten
)

// metadataRecoveryOutcome determines whether a head stays available, awaits recovery, or is removed.
type metadataRecoveryOutcome uint8

//
// Log
//

// Log head-log file, contains [Record]s of heads.
//
//go:generate moq catalog_moq_test.go . Log
type Log interface {
	// NeedsRewrite reports whether loading must finish with a format conversion.
	NeedsRewrite() bool

	// ReWrite rewrite [FileLog] with [SerializedRecord]s.
	ReWrite(srecords ...*SerializedRecord) error

	// Read [SerializedRecord] from [FileLog].
	Read(sr *SerializedRecord) error

	// Size return current size of [FileHandler].
	Size() int

	// StrictRead reports whether errors other than [io.EOF] and [CorruptedRecordError] must abort loading.
	StrictRead() bool

	// Write [Record] to [FileLog].
	Write(srecord *SerializedRecord) error
}

//
// IDGenerator
//

// IDGenerator generator UUID.
type IDGenerator interface {
	// Generate UUID.
	Generate() uuid.UUID
}

// DefaultIDGenerator default generator UUID.
type DefaultIDGenerator struct{}

// Generate UUID.
func (DefaultIDGenerator) Generate() uuid.UUID {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.New()
	}

	return id
}

//
// Catalog
//

// Catalog tracks heads and retains unavailable metadata for recovery at the next startup.
// Heads awaiting recovery are hidden from [Catalog.Get] and [Catalog.List].
type Catalog struct {
	mtx                 sync.Mutex
	clock               clockwork.Clock
	log                 Log
	idGenerator         IDGenerator
	records             map[string]*Record
	maxLogFileSize      int
	corruptedHead       prometheus.Counter
	activeHeadCreatedAt prometheus.Gauge
	inspector           HeadDirInspector
	corruptedRecords    prometheus.Counter
	journalFull         prometheus.Counter
	compactions         prometheus.Counter
	logRecords          int
	tombstones          int

	// pendingRecords retains heads with unavailable metadata for recovery on the next startup.
	pendingRecords map[string]*Record
}

// New init new [Catalog].
func New(
	clock clockwork.Clock,
	log Log,
	idGenerator IDGenerator,
	maxLogFileSize int,
	registerer prometheus.Registerer,
	options ...Option,
) (*Catalog, error) {
	factory := util.NewUnconflictRegisterer(registerer)
	catalog := &Catalog{
		compactions: factory.NewCounter(prometheus.CounterOpts{
			Name: "prompp_head_catalog_compactions_total",
			Help: "Total number of successful catalog log compactions.",
		}),
		corruptedRecords: factory.NewCounter(prometheus.CounterOpts{
			Name: "prompp_head_catalog_corrupted_records_total",
			Help: "Total number of damaged catalog records encountered during loading.",
		}),
		journalFull: factory.NewCounter(prometheus.CounterOpts{
			Name: "prompp_head_catalog_journal_full_total",
			Help: "Total number of compacted snapshots exceeding the journal capacity.",
		}),
		clock:          clock,
		log:            log,
		idGenerator:    idGenerator,
		records:        make(map[string]*Record),
		pendingRecords: make(map[string]*Record),
		maxLogFileSize: maxLogFileSize,
		corruptedHead: factory.NewCounter(
			prometheus.CounterOpts{
				Name: "prompp_head_catalog_corrupted_head_total",
				Help: "Total number of corrupted heads.",
			},
		),
		activeHeadCreatedAt: factory.NewGauge(
			prometheus.GaugeOpts{
				Name: "prompp_head_catalog_active_head_created_at",
				Help: "The time when the active head was created.",
			},
		),
	}

	for _, option := range options {
		option(catalog)
	}

	if err := catalog.sync(); err != nil {
		return nil, fmt.Errorf("failed to sync catalog: %w", err)
	}

	return catalog, nil
}

// Compact catalog.
func (c *Catalog) Compact() error {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.compactLog()
}

// Create writes a new [StatusNew] record to the journal and adds it to the catalog.
func (c *Catalog) Create(numberOfShards uint16) (*Record, error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	if err := c.compactIfNeeded(); err != nil {
		return nil, fmt.Errorf(compactErr, err)
	}

	r, id, err := c.prepareRecord(numberOfShards)
	if err != nil {
		return nil, err
	}

	return r, c.writeNewRecord(r, id)
}

// Delete record by ID.
func (c *Catalog) Delete(id string) error {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	if err := c.compactIfNeeded(); err != nil {
		return fmt.Errorf(compactErr, err)
	}

	r, ok := c.records[id]
	if !ok || r.deletedAt > 0 {
		return nil
	}

	changed := r.SerializedRecord
	changed.deletedAt = c.clock.Now().UnixMilli()
	changed.updatedAt = changed.deletedAt

	if err := c.persistRecordChanges(r, &changed); err != nil {
		return err
	}

	c.tombstones++
	delete(c.records, r.id.String())

	return nil
}

// Get returns [Record] if exist.
func (c *Catalog) Get(id string) (*Record, error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	r, ok := c.records[id]
	if !ok {
		return nil, fmt.Errorf(notFoundErr, id)
	}

	return r, nil
}

// HasHeadRecord reports whether id is cataloged, including heads awaiting metadata recovery.
func (c *Catalog) HasHeadRecord(id string) bool {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	return c.records[id] != nil || c.pendingRecords[id] != nil
}

// List returns slice of records with filter and sort.
func (c *Catalog) List(filterFn func(record *Record) bool, sortLess func(lhs, rhs *Record) bool) []*Record {
	records := c.listWithFilter(filterFn)

	if sortLess != nil {
		sort.Slice(records, func(i, j int) bool {
			return sortLess(records[i], records[j])
		})
	}

	return records
}

// OnDiskSize size of [Log] file on disk.
func (c *Catalog) OnDiskSize() int64 {
	return int64(c.log.Size())
}

// PersistenceBacklog counts cataloged heads other than activeHeadID that are not yet persisted.
// Deferred records are included until their persistence status can be confirmed.
func (c *Catalog) PersistenceBacklog(activeHeadID string) int {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	backlog := 0
	for _, records := range []map[string]*Record{c.records, c.pendingRecords} {
		for id, record := range records {
			if id != activeHeadID && record.deletedAt == 0 && record.status != StatusPersisted {
				backlog++
			}
		}
	}

	return backlog
}

// Prepare creates a detached [StatusNew] record for a head that is not yet ready to publish.
// The record is not visible in the catalog or the journal until [Catalog.Register] succeeds.
func (c *Catalog) Prepare(numberOfShards uint16) (*Record, error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	r, _, err := c.prepareRecord(numberOfShards)

	return r, err
}

// Register persists a detached record created by [Catalog.Prepare] on this catalog.
// The caller must not use the head before registration or register the record again after success.
func (c *Catalog) Register(r *Record) error {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	id := r.ID()
	if err := c.checkNewID(id); err != nil {
		return err
	}

	if err := c.compactIfNeeded(); err != nil {
		return fmt.Errorf(compactErr, err)
	}

	return c.writeNewRecord(r, id)
}

// SetCorrupted set corrupted flag for ID and returns [Record] if exist.
func (c *Catalog) SetCorrupted(id string) (_ *Record, err error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	if err = c.compactIfNeeded(); err != nil {
		return nil, fmt.Errorf(compactErr, err)
	}

	r, ok := c.records[id]
	if !ok {
		return nil, fmt.Errorf(notFoundErr, id)
	}

	if r.corrupted {
		return r, nil
	}

	changed := r.SerializedRecord
	changed.corrupted = true
	changed.updatedAt = c.clock.Now().UnixMilli()

	if err = c.persistRecordChanges(r, &changed); err != nil {
		return r, err
	}

	c.corruptedHead.Inc()

	return r, nil
}

// SetStatus set status for ID and returns [Record] if exist.
func (c *Catalog) SetStatus(id string, status Status) (_ *Record, err error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	if err = c.compactIfNeeded(); err != nil {
		return nil, fmt.Errorf(compactErr, err)
	}

	r, ok := c.records[id]
	if !ok {
		return nil, fmt.Errorf(notFoundErr, id)
	}

	return c.persistStatusWithTimeBounds(r, status, r.mint, r.maxt)
}

// SetStatusWithTimeBounds set status and time bounds of the [Head] data for ID and returns [Record] if exist.
func (c *Catalog) SetStatusWithTimeBounds(id string, status Status, mint, maxt int64) (_ *Record, err error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	if err = c.compactIfNeeded(); err != nil {
		return nil, fmt.Errorf(compactErr, err)
	}

	r, ok := c.records[id]
	if !ok {
		return nil, fmt.Errorf(notFoundErr, id)
	}

	return c.persistStatusWithTimeBounds(r, status, mint, maxt)
}

// SetTimeBounds set time bounds of the [Head] data for ID and returns [Record] if exist.
func (c *Catalog) SetTimeBounds(id string, mint, maxt int64) (_ *Record, err error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	if err = c.compactIfNeeded(); err != nil {
		return nil, fmt.Errorf(compactErr, err)
	}

	r, ok := c.records[id]
	if !ok {
		return nil, fmt.Errorf(notFoundErr, id)
	}

	return c.persistStatusWithTimeBounds(r, r.status, mint, maxt)
}

// applyLoadedRecord merges a [SerializedRecord] and tracks its earliest update time for recovery.
// Deletion records remove heads even when no earlier record for the UUID was loaded.
func (c *Catalog) applyLoadedRecord(sr *SerializedRecord, minUpdated map[uuid.UUID]int64) {
	c.logRecords++
	earliest, seenUpdate := minUpdated[sr.id]
	if sr.fields.has(fieldUpdatedAt) && (!seenUpdate || sr.updatedAt < earliest) {
		minUpdated[sr.id] = sr.updatedAt
	}

	if sr.fields.has(fieldDeletedAt) && sr.deletedAt != 0 {
		c.tombstones++
		delete(c.records, sr.id.String())

		return
	}

	current, ok := c.records[sr.id.String()]
	if !ok {
		current = NewEmptyRecord()
		current.id = sr.id
		c.records[sr.id.String()] = current
	}

	applyRecordChanges(&current.SerializedRecord, sr, sr.fields)
	current.fields |= sr.fields
}

// checkNewID rejects collisions with both visible records and records awaiting startup recovery.
func (c *Catalog) checkNewID(id string) error {
	if c.records[id] != nil || c.pendingRecords[id] != nil {
		return fmt.Errorf("head %s already exists", id)
	}

	return nil
}

// compactIfNeeded compact [Catalog] if necessary.
func (c *Catalog) compactIfNeeded() error {
	if fl, ok := c.log.(*FileLog); ok {
		if !fl.needsCompaction(c.maxLogFileSize) {
			return nil
		}

		return c.compactLog()
	}

	if c.log.Size() < c.maxLogFileSize {
		return nil
	}

	return c.compactLog()
}

// compactLog rewrite [Log] with current in-memory [Record]s.
func (c *Catalog) compactLog() error {
	srecords := make([]*SerializedRecord, 0, len(c.records)+len(c.pendingRecords))
	for _, records := range []map[string]*Record{c.records, c.pendingRecords} {
		for _, record := range records {
			snapshot := record.SerializedRecord
			snapshot.fields = fullFields(&snapshot)
			srecords = append(srecords, &snapshot)
		}
	}

	sort.Slice(srecords, func(i, j int) bool {
		return srecords[i].createdAt < srecords[j].createdAt
	})

	err := c.log.ReWrite(srecords...)
	if errors.Is(err, ErrJournalFull) {
		c.journalFull.Inc()
		var buffer [maxRecordSizeV3]byte
		total := 0
		for _, record := range srecords {
			frame, encodeErr := appendFrameV3(buffer[:0], record)
			if encodeErr != nil {
				err = errors.Join(err, fmt.Errorf("calculate snapshot size for head %s: %w", record.id, encodeErr))
				logger.Errorf("catalog journal cannot hold %d live heads: %v", len(srecords), err)

				return err
			}

			total += len(frame)
		}

		logger.Errorf("catalog journal cannot hold %d live heads (%d bytes): %v", len(srecords), total, err)
	}

	if err == nil {
		c.compactions.Inc()
		logger.Infof(
			"catalog compacted: live=%d droppedTombstones=%d droppedDeltas=%d",
			len(srecords), c.tombstones, max(0, c.logRecords-c.tombstones-len(srecords)),
		)
		c.logRecords = len(srecords)
		c.tombstones = 0
	}

	return err
}

// listWithFilter returns slice of filtered records.
func (c *Catalog) listWithFilter(filterFn func(record *Record) bool) []*Record {
	c.mtx.Lock()
	defer c.mtx.Unlock()

	records := make([]*Record, 0, len(c.records))
	for _, record := range c.records {
		if filterFn != nil && !filterFn(record) {
			continue
		}
		records = append(records, record)
	}

	return records
}

// persistRecordChanges writes a delta to [Log] before applying it to [Record].
// The journal includes the copied segment count; memory excludes it because the WAL writer
// may have advanced it since the copy was taken, independently of the catalog mutex.
// See .wiki/openspec/changes/catalog-v3/design.md, the delta presence-mask decision.
func (c *Catalog) persistRecordChanges(r *Record, changed *SerializedRecord) error {
	changed.fields = diffFields(&r.SerializedRecord, changed) | fieldUpdatedAt | fieldSegmentsCount

	if err := c.log.Write(changed); err != nil {
		return fmt.Errorf(logWriteErr, err)
	}

	c.logRecords++
	applyRecordChanges(&r.SerializedRecord, changed, changed.fields&^fieldSegmentsCount)

	return nil
}

// persistStatusWithTimeBounds writes status and time bound changes to [Log] before updating [Record].
func (c *Catalog) persistStatusWithTimeBounds(r *Record, status Status, mint, maxt int64) (_ *Record, err error) {
	if r.status == status && r.mint == mint && r.maxt == maxt {
		if status == StatusActive {
			c.activeHeadCreatedAt.Set(float64(r.createdAt))
		}

		return r, nil
	}

	changed := r.SerializedRecord
	changed.status = status
	changed.mint = mint
	changed.maxt = maxt
	changed.updatedAt = c.clock.Now().UnixMilli()

	if err = c.persistRecordChanges(r, &changed); err != nil {
		return r, err
	}

	if status == StatusActive {
		c.activeHeadCreatedAt.Set(float64(r.createdAt))
	}

	return r, nil
}

// prepareRecord creates a detached record with a new ID while the catalog lock is held.
func (c *Catalog) prepareRecord(numberOfShards uint16) (*Record, string, error) {
	recordID := c.idGenerator.Generate()
	id := recordID.String()

	if err := c.checkNewID(id); err != nil {
		return nil, "", err
	}

	now := c.clock.Now().UnixMilli()

	return NewRecordWithData(
		recordID,
		numberOfShards,
		now,
		now,
		0,
		false,
		0,
		StatusNew,
		nil,
	), id, nil
}

// recoveredCreationTime prefers the immutable UUID timestamp, then filesystem birth time.
func (c *Catalog) recoveredCreationTime(id uuid.UUID, fallback int64) int64 {
	if id.Version() == uuidVersion7 {
		seconds, nanos := id.Time().UnixTime()

		return time.Unix(seconds, nanos).UnixMilli()
	}

	if c.inspector != nil {
		if birth, err := c.inspector.BirthTime(id.String()); err == nil && !birth.IsZero() {
			return birth.UnixMilli()
		}
	}

	return fallback
}

// repairRecords reconstructs missing creation metadata and rotates heads affected by damaged frames.
func (c *Catalog) repairRecords(suspect map[uuid.UUID]struct{}, minUpdated map[uuid.UUID]int64) bool {
	changed := false
	for id, record := range c.records {
		_, damaged := suspect[record.id]
		if record.numberOfShards == 0 {
			outcome, err := c.restoreRecordMetadata(record, minUpdated[record.id])
			changed = true

			switch outcome {
			case metadataRestored:
				damaged = true
			case metadataDeferred:
				logger.Warnf("deferring head metadata recovery until next startup: id=%s err=%v", id, err)
				c.pendingRecords[id] = record
				delete(c.records, id)

				continue
			case metadataForgotten:
				delete(c.records, id)

				continue
			}
		}

		if damaged && (record.status == StatusActive || record.status == StatusNew) {
			record.status = StatusRotated
			changed = true
		}
	}

	return changed
}

// restoreRecordMetadata fills missing shard and creation metadata for a head.
// Heads without WAL shards are marked [StatusPersisted] for garbage collection.
// Deferred recovery returns an error describing why inspection is unavailable.
func (c *Catalog) restoreRecordMetadata(record *Record, fallback int64) (metadataRecoveryOutcome, error) {
	id := record.id.String()
	if !record.fields.has(fieldCreatedAt) {
		record.createdAt = c.recoveredCreationTime(record.id, fallback)
	}

	if c.inspector == nil {
		return metadataDeferred, fmt.Errorf("restore head %s: directory inspector is unavailable", id)
	}

	shards, err := c.inspector.NumberOfShards(id)
	if errors.Is(err, os.ErrNotExist) {
		return metadataForgotten, nil
	}

	if err != nil {
		return metadataDeferred, fmt.Errorf("inspect head %s: %w", id, err)
	}

	record.numberOfShards = shards
	if shards == 0 {
		record.status = StatusPersisted
	}

	return metadataRestored, nil
}

// sync catalog with [Log].
func (c *Catalog) sync() error {
	suspect := make(map[uuid.UUID]struct{})
	minUpdated := make(map[uuid.UUID]int64)
	rewrite := c.log.NeedsRewrite()
	for {
		r := NewEmptyRecord()
		if err := c.log.Read(&r.SerializedRecord); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}

			if damaged, ok := errors.AsType[*CorruptedRecordError](err); ok {
				logger.Errorf(
					"catalog record is corrupted: id=%s offset=%d err=%v",
					damaged.ID, damaged.Offset, damaged.Err,
				)
				c.corruptedRecords.Inc()
				suspect[damaged.ID] = struct{}{}
				rewrite = true

				continue
			}

			if c.log.StrictRead() {
				return err
			}

			logger.Errorf("catalog is corrupted: %v", err)
			rewrite = true

			break
		}

		c.applyLoadedRecord(&r.SerializedRecord, minUpdated)
	}

	if c.repairRecords(suspect, minUpdated) {
		rewrite = true
	}

	if rewrite {
		return c.compactLog()
	}

	return nil
}

// writeNewRecord persists the record before exposing it in the catalog; the caller holds the catalog lock.
func (c *Catalog) writeNewRecord(r *Record, id string) error {
	if err := c.log.Write(&r.SerializedRecord); err != nil {
		return fmt.Errorf(logWriteErr, err)
	}

	c.logRecords++
	c.records[id] = r

	return nil
}
