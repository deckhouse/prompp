package cppbridge

import (
	"runtime"
)

// HeadStatus holds statistics for a shard's label sets and sample data.
type HeadStatus struct {
	TimeInterval struct {
		Min int64
		Max int64
	}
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
	NumSeries uint32

	ChunkCount    uint32
	NumLabelPairs uint32

	// ActiveNumSeries counts marked series for [HeadStatus.FromLSS] with a zero limit.
	ActiveNumSeries uint32
}

// NewHeadStatus init new HeadStatus.
func NewHeadStatus() *HeadStatus {
	hs := &HeadStatus{}
	runtime.SetFinalizer(hs, func(status *HeadStatus) {
		freeHeadStatus(status)
	})

	return hs
}

// FromLSS fills label set statistics, or only the series counts if limit is zero.
func (s *HeadStatus) FromLSS(lss *LabelSetStorage, limit int) {
	getHeadStatusLSS(lss.pointer, s, limit)
	runtime.KeepAlive(lss)
}

// FromDataStorage get head status from data storage.
func (s *HeadStatus) FromDataStorage(dataStorage *DataStorage) {
	getHeadStatusDataStorage(dataStorage.dataStorage, s)
	runtime.KeepAlive(dataStorage)
}
