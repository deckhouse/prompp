package querier

import (
	"context"
	"errors"
	"math"
	"runtime"
	"sort"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/logger"
	"github.com/prometheus/prometheus/pp/go/util/locker"
)

const (
	// dsHeadStatus name of task.
	dsHeadStatus = "data_storage_head_status"

	// lssHeadStatus name of task.
	lssHeadStatus = "lss_head_status"
)

// HeadSeriesCounts holds the total and marked series counts across the head's main label set storages.
type HeadSeriesCounts struct {
	numSeries       uint64
	activeNumSeries uint64
}

// HeadStatus holds the sample and label cardinality statistics returned by the head status API.
type HeadStatus struct {
	HeadStats                   HeadStats  `json:"headStats"`
	SeriesCountByMetricName     []HeadStat `json:"seriesCountByMetricName"`
	LabelValueCountByLabelName  []HeadStat `json:"labelValueCountByLabelName"`
	MemoryInBytesByLabelName    []HeadStat `json:"memoryInBytesByLabelName"`
	SeriesCountByLabelValuePair []HeadStat `json:"seriesCountByLabelValuePair"`
}

// HeadStat holds the information about individual cardinality.
type HeadStat struct {
	Name  string `json:"name"`
	Value uint64 `json:"value"`
}

// HeadStats has information about the head.
type HeadStats struct {
	// NumSeries counts all records in the main label set storages.
	NumSeries     uint64 `json:"numSeries"`
	NumLabelPairs int    `json:"numLabelPairs"`
	ChunkCount    int64  `json:"chunkCount"`
	MinTime       int64  `json:"minTime"`
	MaxTime       int64  `json:"maxTime"`
}

// ActiveNumSeries returns the number of marked series.
func (c HeadSeriesCounts) ActiveNumSeries() uint64 {
	return c.activeNumSeries
}

// NumSeries returns the number of entries in the main label set storages, including unmarked series.
func (c HeadSeriesCounts) NumSeries() uint64 {
	return c.numSeries
}

// QueryHeadSeriesCounts counts total and marked series without querying sample storage or label cardinalities.
func QueryHeadSeriesCounts[
	TTask Task,
	TDataStorage DataStorage,
	TLSS LSS,
	TShard Shard[TDataStorage, TLSS],
	THead Head[TTask, TDataStorage, TLSS, TShard],
](
	ctx context.Context,
	head THead,
) (HeadSeriesCounts, error) {
	release, err := acquireHeadStatusQuery(ctx, head.AcquireQuery)
	if err != nil {
		return HeadSeriesCounts{}, err
	}
	defer release()

	shardCounts := make([]cppbridge.HeadSeriesCounts, head.NumberOfShards())
	countsTask := head.CreateTask(
		lssHeadStatus,
		func(shard TShard) error {
			return shard.LSS().WithRLock(func(target, _ *cppbridge.LabelSetStorage) error {
				shardCounts[shard.ShardID()] = target.HeadSeriesCounts()

				return nil
			})
		},
	)
	head.Enqueue(countsTask)

	_ = countsTask.Wait() // The shard callback cannot fail.
	head.PutTask(countsTask)

	var counts HeadSeriesCounts
	for _, shardCount := range shardCounts {
		counts.numSeries += uint64(shardCount.NumSeries)
		counts.activeNumSeries += uint64(shardCount.ActiveNumSeries)
	}

	return counts, nil
}

// QueryHeadStatus gathers sample and label cardinality statistics from all shards for the head status API.
func QueryHeadStatus[
	TTask Task,
	TDataStorage DataStorage,
	TLSS LSS,
	TShard Shard[TDataStorage, TLSS],
	THead Head[TTask, TDataStorage, TLSS, TShard],
](
	ctx context.Context,
	head THead,
	limit int,
) (*HeadStatus, error) {
	release, err := acquireHeadStatusQuery(ctx, head.AcquireQuery)
	if err != nil {
		return nil, err
	}
	defer release()

	numShards := head.NumberOfShards()
	lssStatuses := make([]*cppbridge.HeadLSSStatus, numShards)
	lssTask := head.CreateTask(
		lssHeadStatus,
		func(shard TShard) error {
			return shard.LSS().WithRLock(func(target, _ *cppbridge.LabelSetStorage) error {
				lssStatuses[shard.ShardID()] = target.HeadStatus(limit)

				return nil
			})
		},
	)
	head.Enqueue(lssTask)

	dataStorageStatuses := make([]cppbridge.HeadDataStorageStatus, numShards)
	dataStorageTask := head.CreateTask(
		dsHeadStatus,
		func(shard TShard) error {
			return shard.DataStorage().WithRLock(func(ds *cppbridge.DataStorage) error {
				dataStorageStatuses[shard.ShardID()] = ds.HeadStatus()

				return nil
			})
		},
	)
	head.Enqueue(dataStorageTask)

	// The shard callbacks cannot fail; wait for both tasks before returning them to the pool.
	_ = lssTask.Wait()
	_ = dataStorageTask.Wait()
	head.PutTask(lssTask)
	head.PutTask(dataStorageTask)

	return sumStatuses(lssStatuses, dataStorageStatuses, limit), nil
}

// acquireHeadStatusQuery acquires a head query slot and returns its release function.
// It logs acquisition errors other than [locker.ErrSemaphoreClosed].
func acquireHeadStatusQuery(
	ctx context.Context,
	acquire func(context.Context) (func(), error),
) (func(), error) {
	release, err := acquire(ctx)
	if err != nil && !errors.Is(err, locker.ErrSemaphoreClosed) {
		logger.Warnf("[HeadStatusQuerier]: query status failed on the capture of the read lock query: %s", err)
	}

	return release, err
}

// getSortedStats returns sorted statistics for the [Head].
func getSortedStats(stats map[string]uint64, limit int) []HeadStat {
	result := make([]HeadStat, 0, len(stats))
	for k, v := range stats {
		result = append(result, HeadStat{
			Name:  k,
			Value: v,
		})
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].Value > result[j].Value
	})

	if len(result) > limit {
		return result[:limit]
	}

	return result
}

// sumStatuses combines shard-level LSS and sample statistics into one [HeadStatus].
// It applies limit to each ranked list after aggregating counts across shards.
func sumStatuses(
	lssStatuses []*cppbridge.HeadLSSStatus,
	dataStorageStatuses []cppbridge.HeadDataStorageStatus,
	limit int,
) *HeadStatus {
	seriesStats := make(map[string]uint64)
	labelsStats := make(map[string]uint64)
	memoryStats := make(map[string]uint64)
	countStats := make(map[string]uint64)

	headStatus := &HeadStatus{HeadStats: HeadStats{MinTime: math.MaxInt64, MaxTime: math.MinInt64}}

	for _, status := range dataStorageStatuses {
		headStatus.HeadStats.ChunkCount += int64(status.ChunkCount)
		headStatus.HeadStats.MinTime = min(headStatus.HeadStats.MinTime, status.TimeInterval.MinT)
		headStatus.HeadStats.MaxTime = max(headStatus.HeadStats.MaxTime, status.TimeInterval.MaxT)
	}

	for _, status := range lssStatuses {
		headStatus.HeadStats.NumSeries += uint64(status.NumSeries)
		headStatus.HeadStats.NumLabelPairs += int(status.NumLabelPairs)

		for _, stat := range status.SeriesCountByMetricName {
			seriesStats[stat.Name] += uint64(stat.Count)
		}

		for _, stat := range status.LabelValueCountByLabelName {
			labelsStats[stat.Name] += uint64(stat.Count)
		}

		for _, stat := range status.MemoryInBytesByLabelName {
			memoryStats[stat.Name] += uint64(stat.Size)
		}

		for _, stat := range status.SeriesCountByLabelValuePair {
			countStats[stat.Name+"="+stat.Value] += uint64(stat.Count)
		}
	}
	// Keep the owners of the native slices alive until all statistics have been read.
	runtime.KeepAlive(lssStatuses)

	headStatus.SeriesCountByMetricName = getSortedStats(seriesStats, limit)
	headStatus.LabelValueCountByLabelName = getSortedStats(labelsStats, limit)
	headStatus.MemoryInBytesByLabelName = getSortedStats(memoryStats, limit)
	headStatus.SeriesCountByLabelValuePair = getSortedStats(countStats, limit)

	return headStatus
}
