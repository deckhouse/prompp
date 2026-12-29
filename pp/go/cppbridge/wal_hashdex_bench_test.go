package cppbridge_test

import (
	"fmt"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
)

func BenchmarkNewGoHeadHashdex(b *testing.B) {
	const seriesCount = 128
	for _, samplesPerSeries := range []int{1, 512} {
		b.Run(fmt.Sprintf("samples_per_series=%d", samplesPerSeries), func(b *testing.B) {
			lss := cppbridge.NewQueryableLssStorage()
			storage := cppbridge.NewDataStorage(false, false)
			for seriesID := range uint32(seriesCount) {
				lss.FindOrEmplace(model.LabelSetFromPairs(labels.MetricName, fmt.Sprintf("rule_%d", seriesID)))
				for timestamp := range samplesPerSeries {
					storage.Encode(seriesID, int64(timestamp), 1)
				}
			}

			b.ReportAllocs()
			for b.Loop() {
				cppbridge.NewGoHeadHashdex(lss, storage)
			}
		})
	}
}
