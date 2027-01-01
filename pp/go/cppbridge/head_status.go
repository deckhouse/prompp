package cppbridge

// HeadLSSStatus holds label statistics and total series cardinality for one shard's LSS.
// The native result owns the slices, but their strings borrow LSS memory.
type HeadLSSStatus struct {
	LabelValueCountByLabelName []struct {
		Name  string
		Count uint32
	}
	SeriesCountByMetricName []struct {
		Name  string
		Count uint32
	}
	MemoryInBytesByLabelName []struct {
		Name string
		Size uint32
	}
	SeriesCountByLabelValuePair []struct {
		Name  string
		Value string
		Count uint32
	}
	// NumSeries counts all LSS records, including unmarked series.
	NumSeries     uint32
	NumLabelPairs uint32
}

// HeadSeriesCounts holds the total and marked series counts for one shard's LSS.
type HeadSeriesCounts struct {
	NumSeries       uint32
	ActiveNumSeries uint32
}

// HeadDataStorageStatus holds the sample time range and chunk count for one shard.
type HeadDataStorageStatus struct {
	TimeInterval TimeInterval
	ChunkCount   uint32
}
