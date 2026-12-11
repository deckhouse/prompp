//go:build !slicelabels && !dedupelabels

package cppbridge_test

import (
	"runtime"
	"strings"
	"testing"

	commonmodel "github.com/prometheus/common/model"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
)

// serializationMetricName is the metric selected by the batch serialization tests.
const serializationMetricName = "metric"

// LabelSetSnapshotSerializeSuite checks native batches against the Prometheus label encoder.
type LabelSetSnapshotSerializeSuite struct {
	suite.Suite
	lss *cppbridge.LabelSetStorage
}

func TestLabelSetSnapshotSerializeSuite(t *testing.T) {
	suite.Run(t, new(LabelSetSnapshotSerializeSuite))
}

func (s *LabelSetSnapshotSerializeSuite) SetupTest() {
	s.lss = cppbridge.NewQueryableLssStorage()
}

func (s *LabelSetSnapshotSerializeSuite) TestNoMatches() {
	// Arrange
	s.lss.FindOrEmplace(model.LabelSetFromMap(map[string]string{labels.MetricName: serializationMetricName}))
	s.lss.FindOrEmplace(model.LabelSetFromMap(map[string]string{commonmodel.JobLabel: "other"}))
	selector, status := s.lss.QuerySelector([]model.LabelMatcher{
		{Name: labels.MetricName, Value: serializationMetricName, MatcherType: model.MatcherTypeExactMatch},
		{Name: commonmodel.JobLabel, Value: "other", MatcherType: model.MatcherTypeExactMatch},
	})
	s.Require().Equal(cppbridge.LSSQueryStatusMatch, status)
	snapshot := s.lss.CreateLabelSetSnapshot()

	// Act
	result := snapshot.Query(selector, false)
	defer result.Close()

	batch, err := snapshot.SerializeLabelSetsPrefix(result.IDs(), 0)
	s.Require().NoError(err)

	// Assert
	s.Equal(cppbridge.LSSQueryStatusNoMatch, result.Status())
	s.Zero(batch.Len())
}

func (s *LabelSetSnapshotSerializeSuite) TestSeriesOrder() {
	// Arrange
	labelSets := []map[string]string{
		{labels.MetricName: serializationMetricName, commonmodel.InstanceLabel: "z"},
		{labels.MetricName: serializationMetricName, commonmodel.InstanceLabel: "a", "value": strings.Repeat("x", 1<<16)},
		{labels.MetricName: serializationMetricName, commonmodel.InstanceLabel: "m", "value": strings.Repeat("y", 200)},
	}
	ids := make([]uint32, len(labelSets))
	expected := make(map[uint32]string, len(labelSets))
	var size uint64

	for i, labelSet := range labelSets {
		id := s.lss.FindOrEmplace(model.LabelSetFromMap(labelSet)).LabelSetID
		ids[i] = id
		expected[id] = string(labels.FromMap(labelSet).Bytes(nil))
		size += uint64(len(expected[id]))
	}

	snapshot := s.lss.CreateLabelSetSnapshot()

	for _, tc := range []struct {
		name        string
		sortSeries  bool
		expectedIDs []uint32
	}{
		{name: "series id order", expectedIDs: ids},
		{name: "label order", sortSeries: true, expectedIDs: []uint32{ids[1], ids[2], ids[0]}},
	} {
		s.Run(tc.name, func() {
			// Arrange
			selector, status := s.lss.QuerySelector([]model.LabelMatcher{
				{Name: labels.MetricName, Value: serializationMetricName, MatcherType: model.MatcherTypeExactMatch},
			})
			s.Require().Equal(cppbridge.LSSQueryStatusMatch, status)

			// Act
			result := snapshot.Query(selector, tc.sortSeries)
			defer result.Close()

			batch, err := snapshot.SerializeLabelSetsPrefix(result.IDs(), size)
			s.Require().NoError(err)

			// Assert
			s.Require().Equal(cppbridge.LSSQueryStatusMatch, result.Status())
			s.Require().Equal(tc.expectedIDs, result.IDs())
			s.Require().Equal(len(tc.expectedIDs), batch.Len())

			for i, id := range tc.expectedIDs {
				s.Equal(expected[id], batch.At(i))
			}
		})
	}
}

func (s *LabelSetSnapshotSerializeSuite) TestSingleMatchSurvivesQueryClose() {
	// Arrange
	labelSet := map[string]string{
		labels.MetricName:         serializationMetricName,
		commonmodel.InstanceLabel: "東京",
		commonmodel.JobLabel:      "",
	}
	s.lss.FindOrEmplace(model.LabelSetFromMap(labelSet))
	selector, status := s.lss.QuerySelector([]model.LabelMatcher{
		{Name: labels.MetricName, Value: serializationMetricName, MatcherType: model.MatcherTypeExactMatch},
	})
	s.Require().Equal(cppbridge.LSSQueryStatusMatch, status)
	snapshot := s.lss.CreateLabelSetSnapshot()

	// Act
	expected := string(labels.FromMap(labelSet).Bytes(nil))
	result := snapshot.Query(selector, false)
	batch, err := snapshot.SerializeLabelSetsPrefix(result.IDs(), uint64(len(expected)))
	result.Close()
	s.Require().NoError(err)
	s.Require().Equal(1, batch.Len())
	got := batch.At(0)
	runtime.GC()

	// Assert
	s.Equal(expected, got)
}
