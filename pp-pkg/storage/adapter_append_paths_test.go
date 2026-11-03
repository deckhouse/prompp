package storage

import (
	"github.com/golang/snappy"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	pp_model "github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage/appender/observations"
	"github.com/prometheus/prometheus/prompb"
)

func (s *AdapterAppendSuite) TestAdmittedEngineErrorIsNotCompletion() {
	batch := s.batch(3)

	_, err := s.adapter.AppendTimeSeries(s.ctx, batch, nil, false)

	s.Require().Error(err)
	s.Equal(1, batch.destroyed)
	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 1, Samples: 3}, Admitted: observations.LoadCount{Calls: 1, Samples: 3},
		Failed: observations.LoadCount{Calls: 1, Samples: 3},
		HeadID: s.proxy.Get().ID(), HeadEpoch: 1,
	}, s.adapter.AppendLoad())
}

func (s *AdapterAppendSuite) TestFilteredInputIsServicedWithoutAcceptedOutput() {
	relabeler, err := cppbridge.NewStatelessRelabeler([]*cppbridge.RelabelConfig{{
		SourceLabels: []string{labels.MetricName}, Regex: ".*", Action: cppbridge.Drop,
	}})
	s.Require().NoError(err)
	state := cppbridge.NewStateV2()
	state.SetStatelessRelabeler(relabeler)
	state.SetDefTimestamp(1000)

	stats, err := s.adapter.AppendTimeSeries(s.ctx, s.batch(1), state, false)

	s.Require().NoError(err)
	s.Zero(stats.SamplesAdded)
	s.Equal(observations.LoadCount{Calls: 1, Samples: 1}, s.adapter.AppendLoad().Offered)
	s.Equal(observations.LoadCount{Calls: 1, Samples: 1}, s.adapter.AppendLoad().Completed)
	s.Zero(s.adapter.AppendLoad().AcceptedSamples)
}

func (s *AdapterAppendSuite) TestGoInputCompletionAndOwnership() {
	batch := s.batch(3)

	stats, err := s.adapter.AppendTimeSeries(s.ctx, batch, s.state, false)

	s.Require().NoError(err)
	s.Equal(uint32(3), stats.SamplesAdded)
	s.Equal(1, batch.destroyed)
	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 1, Samples: 3}, Admitted: observations.LoadCount{Calls: 1, Samples: 3},
		Completed: observations.LoadCount{Calls: 1, Samples: 3}, AcceptedSamples: 3,
		HeadID: s.proxy.Get().ID(), HeadEpoch: 1,
	}, s.adapter.AppendLoad())
}

func (s *AdapterAppendSuite) TestHADropIsRejectedRatherThanCompleted() {
	s.Require().False(s.adapter.haTracker.IsDrop("cluster", "primary"))
	batch := s.batch(1)
	batch.timeSeries[0].LabelSet = pp_model.LabelSetFromPairs(
		labels.MetricName, "append_observation", "cluster", "cluster", "__replica__", "secondary",
	)
	hashdex, err := cppbridge.NewWALGoModelHashdex(cppbridge.DefaultWALHashdexLimits(), batch.timeSeries)
	s.Require().NoError(err)

	_, err = s.adapter.AppendHashdex(s.ctx, hashdex, s.state, false)

	s.Require().NoError(err)
	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 1, Samples: 1}, Rejected: observations.LoadCount{Calls: 1, Samples: 1},
	}, s.adapter.AppendLoad())
}

func (s *AdapterAppendSuite) TestInvalidGoInputRetainsKnownOfferedSamples() {
	batch := s.batch(2)
	limits := cppbridge.DefaultWALHashdexLimits()
	limits.MaxTimeseriesCount = 1
	s.adapter.hashdexLimits.Store(limits)

	_, err := s.adapter.AppendTimeSeries(s.ctx, batch, s.state, false)

	s.Require().Error(err)
	s.Equal(1, batch.destroyed)
	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 1, Samples: 2}, Rejected: observations.LoadCount{Calls: 1, Samples: 2},
	}, s.adapter.AppendLoad())
}

func (s *AdapterAppendSuite) TestInvalidRemoteWriteInputIsUnknownRatherThanZeroLoad() {
	payload := &appendProtobuf{data: snappy.Encode(nil, []byte{0x0a, 0xff})}

	err := s.adapter.AppendSnappyProtobuf(s.ctx, payload, s.state, false)

	s.Require().Error(err)
	s.Equal(1, payload.destroyed)
	s.Equal(observations.LoadSnapshot{
		Offered: observations.LoadCount{Calls: 1}, Rejected: observations.LoadCount{Calls: 1}, UnknownSamples: 1,
	}, s.adapter.AppendLoad())
}

func (s *AdapterAppendSuite) TestRemoteWriteCountsSamplesRatherThanSeries() {
	request := prompb.WriteRequest{Timeseries: []prompb.TimeSeries{{
		Labels:  []prompb.Label{{Name: labels.MetricName, Value: "append_observation"}},
		Samples: []prompb.Sample{{Timestamp: 1, Value: 1}, {Timestamp: 2, Value: 2}, {Timestamp: 3, Value: 3}},
	}}}
	raw, err := request.Marshal()
	s.Require().NoError(err)
	payload := &appendProtobuf{data: snappy.Encode(nil, raw)}

	err = s.adapter.AppendSnappyProtobuf(s.ctx, payload, s.state, false)

	s.Require().NoError(err)
	s.Equal(1, payload.destroyed)
	s.Equal(observations.LoadCount{Calls: 1, Samples: 3}, s.adapter.AppendLoad().Offered)
	s.Equal(observations.LoadCount{Calls: 1, Samples: 3}, s.adapter.AppendLoad().Completed)
}

func (s *AdapterAppendSuite) TestRuleTransactionIsCountedOnlyAtActiveHeadCommit() {
	bs := s.adapter.BatchStorage().(*BatchStorage)
	_, err := bs.AppendTimeSeries(s.ctx, s.batch(3), s.state, false)
	s.Require().NoError(err)
	s.Equal(observations.LoadSnapshot{}, s.adapter.AppendLoad())

	s.Require().NoError(bs.Commit(s.ctx))

	s.Equal(observations.LoadCount{Calls: 1, Samples: 3}, s.adapter.AppendLoad().Offered)
	s.Equal(observations.LoadCount{Calls: 1, Samples: 3}, s.adapter.AppendLoad().Completed)
}

func (s *AdapterAppendSuite) TestScrapeHashdexCompletion() {
	hashdex := cppbridge.NewPrometheusScraperHashdex()
	samples, err := hashdex.Parse([]byte("append_observation 1\nappend_observation 2\n"), 1)
	s.Require().NoError(err)
	s.Require().Equal(uint32(2), samples)

	_, err = s.adapter.AppendHashdex(s.ctx, hashdex, s.state, false)

	s.Require().NoError(err)
	s.Equal(observations.LoadCount{Calls: 1, Samples: 2}, s.adapter.AppendLoad().Offered)
	s.Equal(observations.LoadCount{Calls: 1, Samples: 2}, s.adapter.AppendLoad().Completed)
}
