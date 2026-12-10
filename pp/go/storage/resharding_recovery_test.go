package storage_test

import (
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	prom_storage "github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

func TestReshardingRecoveryRecordedShardCounts(t *testing.T) {
	// Given
	dataDir, err := storagetest.CreateDataDirectory(t.TempDir())
	require.NoError(t, err)
	clock := clockwork.NewFakeClockAt(time.Unix(1700000000, 0))
	logPath := filepath.Join(dataDir, "catalog.log")
	openCatalog := func() (*catalog.Catalog, *catalog.FileLog) {
		log, openErr := catalog.NewFileLogV2(logPath)
		require.NoError(t, openErr)
		ctlg, catalogErr := catalog.New(
			clock, log, catalog.DefaultIDGenerator{}, catalog.DefaultMaxLogFileSize, prometheus.NewRegistry(),
		)
		require.NoError(t, catalogErr)

		return ctlg, log
	}
	ctlg, log := openCatalog()
	t.Cleanup(func() { require.NoError(t, log.Close()) })

	// sampleBits compares the published sample representation before and after recovery.
	type sampleBits struct {
		Timestamp int64
		Bits      uint64
	}
	// persistedHead records the independently expected durable layout and samples.
	type persistedHead struct {
		id       string
		shards   uint16
		expected map[string][]sampleBits
	}
	readSamples := func(t *testing.T, h *storage.Head) map[string][]sampleBits {
		q := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, 0, 2000, 1, 0, nil)
		defer func() { require.NoError(t, q.Close()) }()

		set := q.Select(t.Context(), false, &prom_storage.SelectHints{Start: 0, End: 2000, Step: 1},
			labels.MustNewMatcher(labels.MatchEqual, "__name__", "recovery_metric"))
		actual := make(map[string][]sampleBits)

		for set.Next() {
			series := set.At()
			key := series.Labels().String()
			require.NotContains(t, actual, key, "duplicate series")
			actual[key] = nil
			iterator := series.Iterator(nil)

			for kind := iterator.Next(); kind != chunkenc.ValNone; kind = iterator.Next() {
				require.Equal(t, chunkenc.ValFloat, kind)
				ts, v := iterator.At()
				actual[key] = append(actual[key], sampleBits{Timestamp: ts, Bits: math.Float64bits(v)})
			}

			require.NoError(t, iterator.Err())
		}

		require.NoError(t, set.Err())

		return actual
	}
	var heads []persistedHead
	// Adjacent heads include growth, shrinkage and unchanged shard counts.
	for headIndex, shardCount := range []uint16{1, 2, 3, 5, 6, 4, 4, 1} {
		h, buildErr := storage.NewBuilder(
			ctlg, dataDir, storagetest.MaxSegmentSize, prometheus.NewRegistry(), 0,
		).Build(0, shardCount)
		require.NoError(t, buildErr)
		persisted := persistedHead{
			id:       h.ID(),
			shards:   shardCount,
			expected: make(map[string][]sampleBits),
		}
		for seriesIndex := range 36 {
			ls := labels.FromStrings(
				"__name__", "recovery_metric", "instance", fmt.Sprintf("instance_%02d", seriesIndex), "job", "resharding",
			)
			base := int64(1000 + headIndex*100)
			samples := []cppbridge.Sample{
				{Timestamp: base, Value: math.Float64frombits(0x8000000000000000)},
				{Timestamp: base + 1, Value: math.Float64frombits(math.Float64bits(float64(headIndex*36+seriesIndex+1)) + 1)},
				{Timestamp: base + 2, Value: math.Float64frombits(value.StaleNaN)},
			}
			storagetest.MustAppendTimeSeries(
				t.Context(), require.New(t).NoError, h, []storagetest.TimeSeries{{Labels: ls, Samples: samples}},
			)
			for _, sample := range samples {
				persisted.expected[ls.String()] = append(persisted.expected[ls.String()], sampleBits{
					Timestamp: sample.Timestamp,
					Bits:      math.Float64bits(sample.Value),
				})
			}
		}
		before := readSamples(t, h)
		require.Len(t, before, len(persisted.expected))

		for key, expected := range persisted.expected {
			require.Contains(t, before, key)
			actual := before[key]
			require.Len(t, actual, len(expected))
			require.Equal(t, expected[1:], actual[1:])
			require.Equal(t, expected[0].Timestamp, actual[0].Timestamp)
			// Numeric ingestion may canonicalize signed zero; recovery must preserve its published bits.
			require.Zero(t, math.Float64frombits(actual[0].Bits))
		}

		key := labels.FromStrings(
			"__name__", "recovery_metric", "instance", "instance_00", "job", "resharding",
		).String()
		t.Logf("S=%d pre-restart zero bits: 0x%016x", shardCount, before[key][0].Bits)
		persisted.expected = before
		_, err = ctlg.SetStatus(h.ID(), catalog.StatusRotated)
		require.NoError(t, err)
		require.NoError(t, h.Close())
		heads = append(heads, persisted)
	}

	// When: restart twice to include the files previously opened by the loader.
	for restart := range 2 {
		require.NoError(t, log.Close())
		ctlg, log = openCatalog()
		require.Len(t, ctlg.List(nil, nil), len(heads))
		for i := len(heads) - 1; i >= 0; i-- {
			persisted := heads[i]
			t.Run(fmt.Sprintf("restart_%d/head_%d_shards_%d", restart, i, persisted.shards), func(t *testing.T) {
				record, getErr := ctlg.Get(persisted.id)
				require.NoError(t, getErr)
				require.Equal(t, persisted.shards, record.NumberOfShards())
				h, loadErr := storage.NewLoader(
					dataDir, storagetest.MaxSegmentSize, prometheus.NewRegistry(), 0,
				).Load(record, 0)
				require.NoError(t, loadErr)
				t.Cleanup(func() { require.NoError(t, h.Close()) })
				require.Equal(t, persisted.shards, h.NumberOfShards())

				// Then
				require.Equal(t, persisted.expected, readSamples(t, h))
			})
		}
	}
}
