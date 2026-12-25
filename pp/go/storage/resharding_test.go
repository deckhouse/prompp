package storage_test

import (
	"slices"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	promstorage "github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

func (s *ReshardingSuite) TestOddShardRotationPreservesSamples() {
	// Given
	state, baselineState := s.newState(), s.newState()
	s.rotate(1)

	// When
	for i, shards := range []uint16{1, 2, 3, 5, 6, 4, 2, 1} {
		s.rotate(shards)
		data := []model.TimeSeries{{
			LabelSet:  model.LabelSetFromPairs("__name__", "e0_kept", "instance", "target"),
			Timestamp: uint64(i + 1),
			Value:     float64(i + 1),
		}}
		state.SetDefTimestamp(int64(i + 1))
		baselineState.SetDefTimestamp(int64(i + 1))
		s.appendData(s.proxy.Get(), state, data)
		s.appendData(s.baseline, baselineState, data)
	}

	// Then
	s.Equal(s.query(s.baseline), s.query(append(s.proxy.Heads(), s.proxy.Get())...))
}

func (s *ReshardingSuite) TestQuerySnapshotSurvivesRotation() {
	// Given
	old := s.proxy.Get()
	s.appendData(old, s.newState(), []model.TimeSeries{{
		LabelSet: model.LabelSetFromPairs("__name__", "e0_snapshot"), Timestamp: 100, Value: 9,
	}})
	q := querier.NewQuerier(old, querier.NewNoOpShardedDeduplicator, 1, 1000, 1, 0, nil)
	defer func() { s.NoError(q.Close()) }()
	set := q.Select(s.ctx, true, &promstorage.SelectHints{Start: 1, End: 1000, Step: 1},
		labels.MustNewMatcher(labels.MatchEqual, "__name__", "e0_snapshot"))
	s.Require().True(set.Next())
	series := set.At()
	it := series.Iterator(nil)

	// When
	s.rotate(2)

	// Then
	s.True(old.IsReadOnly())
	s.Equal(labels.FromStrings("__name__", "e0_snapshot"), series.Labels())
	s.Require().Equal(chunkenc.ValFloat, it.Next())
	ts, sampleValue := it.At()
	s.Equal(int64(100), ts)
	s.Equal(float64(9), sampleValue)
	s.Equal(chunkenc.ValNone, it.Next())
	s.Require().NoError(it.Err())
	s.False(set.Next())
	s.Require().NoError(set.Err())
}

func (s *ReshardingSuite) TestSameFiveShardRotationPreservesStaleness() {
	s.rotate(5)
	s.checkScrapeStaleness(5)
}

func (s *ReshardingSuite) TestSameThreeShardRotationPreservesStaleness() {
	s.checkScrapeStaleness(3)
}

func (s *ReshardingSuite) TestScrapeStalenessResetsAcrossDownscale() {
	s.checkScrapeStalenessReset(2)
}

func (s *ReshardingSuite) TestScrapeStalenessResetsAcrossUpscale() {
	s.checkScrapeStalenessReset(5)
}

func (s *ReshardingSuite) TestTransitionStateAcrossPublication() {
	// Given
	state := cppbridge.NewTransitionStateV2WithoutLock()
	data := []model.TimeSeries{{
		LabelSet: model.LabelSetFromPairs("__name__", "e0_transaction"), Timestamp: 100, Value: 7,
	}}
	state.SetDefTimestamp(100)
	s.Require().NoError(s.proxy.With(s.ctx, func(h *storage.Head) error {
		s.appendData(h, state, data)

		return nil
	}))

	// When
	s.rotate(2)
	data[0].Timestamp = 200
	data[0].Value = 8
	state.SetDefTimestamp(200)
	s.Require().NoError(s.proxy.With(s.ctx, func(h *storage.Head) error {
		s.appendData(h, state, data)

		return nil
	}))

	// Then
	normalState := s.newState()
	s.appendData(s.baseline, normalState, []model.TimeSeries{
		{LabelSet: data[0].LabelSet, Timestamp: 100, Value: 7},
		data[0],
	})
	s.Equal(s.query(s.baseline), s.query(append(s.proxy.Heads(), s.proxy.Get())...))
	s.True(state.IsTransition())
	s.False(state.TrackStaleness())
}

func (s *ReshardingSuite) checkScrapeStaleness(shards uint16) {
	expected, actual := s.scrapeAcrossRotation(shards)
	s.Equal(expected, actual)
}

func (s *ReshardingSuite) checkScrapeStalenessReset(shards uint16) {
	expected, actual := s.scrapeAcrossRotation(shards)
	key := labels.FromStrings("__name__", "e0_gone").String()
	marker := reshardingSample{timestamp: 200, valueBits: value.StaleNaN}
	s.Require().Contains(expected[key], marker)
	s.Require().NotContains(actual[key], marker)
	expected[key] = slices.DeleteFunc(expected[key], func(sample reshardingSample) bool {
		return sample == marker
	})
	s.Equal(expected, actual)
}

func (s *ReshardingSuite) scrapeAcrossRotation(shards uint16) (
	expected map[string][]reshardingSample,
	actual map[string][]reshardingSample,
) {
	// Given
	state, baselineState := s.newState(), s.newState()
	first := []model.TimeSeries{
		{LabelSet: model.LabelSetFromPairs("__name__", "e0_kept"), Timestamp: 90, Value: 1},
		{LabelSet: model.LabelSetFromPairs("__name__", "e0_gone"), Timestamp: 80, Value: 2},
		{LabelSet: model.LabelSetFromPairs("__name__", "e0_gone_before_rotation"), Timestamp: 70, Value: 6},
	}
	state.SetDefTimestamp(100)
	baselineState.SetDefTimestamp(100)
	s.appendData(s.proxy.Get(), state, first)
	s.appendData(s.baseline, baselineState, first)
	state.SetDefTimestamp(150)
	baselineState.SetDefTimestamp(150)
	beforeRotation := []model.TimeSeries{
		{LabelSet: first[0].LabelSet, Timestamp: 140, Value: 1},
		{LabelSet: first[1].LabelSet, Timestamp: 130, Value: 2},
	}
	s.appendData(s.proxy.Get(), state, beforeRotation)
	s.appendData(s.baseline, baselineState, beforeRotation)

	// When
	s.rotate(shards)
	state.SetDefTimestamp(200)
	baselineState.SetDefTimestamp(200)
	next := []model.TimeSeries{{LabelSet: first[0].LabelSet, Timestamp: 180, Value: 3}}
	s.appendData(s.proxy.Get(), state, next)
	s.appendData(s.baseline, baselineState, next)
	state.SetDefTimestamp(300)
	baselineState.SetDefTimestamp(300)
	returned := []model.TimeSeries{
		{LabelSet: first[0].LabelSet, Timestamp: 290, Value: 4},
		{LabelSet: first[1].LabelSet, Timestamp: 280, Value: 5},
	}
	s.appendData(s.proxy.Get(), state, returned)
	s.appendData(s.baseline, baselineState, returned)

	// Then
	expected = s.query(s.baseline)
	key := labels.FromStrings("__name__", "e0_gone").String()
	s.Require().Contains(expected[key], reshardingSample{timestamp: 200, valueBits: value.StaleNaN})
	priorKey := labels.FromStrings("__name__", "e0_gone_before_rotation").String()
	s.Require().Contains(expected[priorKey], reshardingSample{timestamp: 150, valueBits: value.StaleNaN})

	return expected, s.query(append(s.proxy.Heads(), s.proxy.Get())...)
}
