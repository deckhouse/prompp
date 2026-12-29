package cppbridge_test

import (
	"context"
	"math/rand"
	"testing"
	"time"

	"github.com/go-faker/faker/v4"
	"github.com/go-faker/faker/v4/pkg/options"
	"github.com/golang/snappy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/prompb"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/frames/framestest"
	"github.com/prometheus/prometheus/pp/go/model"
)

type HashdexSuite struct {
	suite.Suite
	baseCtx        context.Context
	startTimestamp int64
	step           int64
}

func TestHashdexSuite(t *testing.T) {
	suite.Run(t, new(HashdexSuite))
}

func (s *HashdexSuite) SetupTest() {
	s.baseCtx = context.Background()
	s.startTimestamp = 1654608420000
	s.step = 60000
}

func (s *HashdexSuite) makeData(i int64) []byte {
	wr := &prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{
						Name:  "__name__",
						Value: "test",
					},
					{
						Name:  "job",
						Value: "tester",
					},
					{
						Name:  "instance",
						Value: "blablabla",
					},
				},
				Samples: []prompb.Sample{
					{
						Timestamp: s.startTimestamp + (s.step * i),
						Value:     4444,
					},
					{
						Timestamp: s.startTimestamp + (s.step * i * 2),
						Value:     4445,
					},
				},
			},
		},
	}

	b, err := wr.Marshal()
	s.Require().NoError(err)
	return b
}

func (s *HashdexSuite) makeDataWithTwoTimeseries() []byte {
	wr := &prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{
						Name:  "__name__",
						Value: "test",
					},
					{
						Name:  "job",
						Value: "tester",
					},
					{
						Name:  "instance",
						Value: "blablabla",
					},
				},
				Samples: []prompb.Sample{
					{
						Timestamp: 1654608420000,
						Value:     4444,
					},
				},
			},
			{
				Labels: []prompb.Label{
					{
						Name:  "__name__",
						Value: "test",
					},
					{
						Name:  "job",
						Value: "tester",
					},
					{
						Name:  "instance",
						Value: "blablabla",
					},
				},
				Samples: []prompb.Sample{
					{
						Timestamp: 1654608420666,
						Value:     4666,
					},
				},
			},
		},
	}

	b, err := wr.Marshal()
	s.Require().NoError(err)
	return b
}

func (s *HashdexSuite) TestCppInvalidDataForHashdex() {
	invalidPbData := []byte("1111")
	hlimits := cppbridge.DefaultWALHashdexLimits()
	h, err := cppbridge.NewWALSnappyProtobufHashdex(snappy.Encode(nil, invalidPbData), hlimits)
	s.Require().Error(err)
	s.T().Logf("Got an error (it's OK): %s", err.Error())
	_ = h
}

func (s *HashdexSuite) TestSkipsSeriesWithDuplicateLabelNames() {
	request := &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{
		{
			Labels: []prompb.Label{
				{Name: "cluster", Value: "skipped"},
				{Name: "job", Value: "api"},
				{Name: "zone", Value: "east"},
				{Name: "job", Value: "worker"},
			},
			Samples: []prompb.Sample{{Timestamp: s.startTimestamp, Value: 1}},
		},
		{
			Labels:  []prompb.Label{{Name: "cluster", Value: "cluster-0"}, {Name: "job", Value: "api"}},
			Samples: []prompb.Sample{{Timestamp: s.startTimestamp, Value: 1}},
		},
	}}
	data, err := request.Marshal()
	s.Require().NoError(err)

	hx, skipped, err := cppbridge.DecodeWALSnappyProtobufHashdex(
		snappy.Encode(nil, data), cppbridge.DefaultWALHashdexLimits(),
	)

	s.Require().NoError(err)
	s.Equal("cluster-0", hx.Cluster())
	s.Equal(uint32(1), skipped)
	s.Equal(cppbridge.HashdexSize{Series: 1, Samples: 1}, hx.InputSize())
}

func (s *HashdexSuite) TestHashdexWithHardLimitsOnLabelNameLength() {
	limits := cppbridge.WALHashdexLimits{
		MaxLabelNameLength: 2,
	}
	data := s.makeData(1)
	h, err := cppbridge.NewWALSnappyProtobufHashdex(snappy.Encode(nil, data), limits)

	s.Require().Error(err)
	s.T().Logf("Got an error (it's OK): %s", err.Error())
	_ = h
}

func (s *HashdexSuite) TestHashdexWithHardLimitsOnLabelValueLength() {
	limits := cppbridge.WALHashdexLimits{
		MaxLabelValueLength: 2,
	}
	data := s.makeData(1)
	h, err := cppbridge.NewWALSnappyProtobufHashdex(snappy.Encode(nil, data), limits)

	s.Require().Error(err)
	s.T().Logf("Got an error (it's OK): %s", err.Error())
	_ = h
}

func (s *HashdexSuite) TestHashdexWithHardLimitsOnLabelsInTimeseries() {
	limits := cppbridge.WALHashdexLimits{
		MaxLabelNamesPerTimeseries: 1,
	}
	data := s.makeData(1)
	h, err := cppbridge.NewWALSnappyProtobufHashdex(snappy.Encode(nil, data), limits)

	s.Require().Error(err)
	s.T().Logf("Got an error (it's OK): %s", err.Error())
	_ = h
}

func (s *HashdexSuite) TestHashdexWithVeryHardLimitsOnTimeseries() {
	limits := cppbridge.WALHashdexLimits{
		MaxTimeseriesCount: 1,
	}
	data := s.makeDataWithTwoTimeseries()
	h, err := cppbridge.NewWALSnappyProtobufHashdex(snappy.Encode(nil, data), limits)

	s.Require().Error(err)
	s.T().Logf("Got an error (it's OK): %s", err.Error())
	s.Equal(cppbridge.HashdexSize{Series: 1, Samples: 1}, h.InputSize())
}

func (s *HashdexSuite) TestInputSize() {
	h, err := cppbridge.NewWALSnappyProtobufHashdex(
		snappy.Encode(nil, s.makeData(1)), cppbridge.DefaultWALHashdexLimits(),
	)
	s.Require().NoError(err)
	s.Equal(uint32(2), h.InputSize().Samples)
	s.Equal(uint32(2), h.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 1, Samples: 2}, h.InputSize())

	enc := cppbridge.NewWALEncoder(0, 0)
	_, segment, err := enc.Encode(s.baseCtx, h)
	s.Require().NoError(err)
	payload, err := framestest.ReadPayload(segment)
	s.Require().NoError(err)

	dec := cppbridge.NewWALDecoder(cppbridge.EncodersVersion())
	decoded, err := dec.DecodeToHashdex(s.baseCtx, payload)
	s.Require().NoError(err)
	s.Equal(uint32(1), decoded.Series(), "segment series count is separate from retained hashdex entries")
	s.Equal(uint32(2), decoded.ShardedData().InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 2, Samples: 2}, decoded.ShardedData().InputSize())

	decWithInjection := cppbridge.NewWALDecoder(cppbridge.EncodersVersion())
	decodedWithInjection, err := decWithInjection.DecodeToHashdexWithMetricInjection(
		s.baseCtx, payload, &cppbridge.MetaInjection{
			Now: 1000000000, SentAt: 1000000000, AgentUUID: "agent", Hostname: "host",
		},
	)
	s.Require().NoError(err)
	s.Equal(uint32(5), decodedWithInjection.Samples())
	s.Equal(uint32(4), decodedWithInjection.Series())
	s.Equal(uint32(5), decodedWithInjection.ShardedData().InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 5, Samples: 5}, decodedWithInjection.ShardedData().InputSize())

	empty, err := cppbridge.NewWALSnappyProtobufHashdex(
		snappy.Encode(nil, nil), cppbridge.DefaultWALHashdexLimits(),
	)
	s.Require().NoError(err)
	s.Equal(uint32(0), empty.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{}, empty.InputSize())
}

func (s *HashdexSuite) TestInputSizeCountsDuplicateEntries() {
	wr := prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels:  []prompb.Label{{Name: "__name__", Value: "value"}},
				Samples: []prompb.Sample{{Timestamp: 1000, Value: 1}, {Timestamp: 2000, Value: 2}},
			},
			{
				Labels:  []prompb.Label{{Name: "__name__", Value: "value"}},
				Samples: []prompb.Sample{{Timestamp: 3000, Value: 3}},
			},
		},
	}
	data, err := wr.Marshal()
	s.Require().NoError(err)
	h, err := cppbridge.NewWALSnappyProtobufHashdex(snappy.Encode(nil, data), cppbridge.DefaultWALHashdexLimits())
	s.Require().NoError(err)

	s.Equal(cppbridge.HashdexSize{Series: 2, Samples: 3}, h.InputSize())
	s.Equal(cppbridge.HashdexSize{Series: 2, Samples: 3}, h.InputSize())
}

func (s *HashdexSuite) TestSnappyProtobufHashdex() {
	wr := &prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "test"},
					{Name: "__replica__", Value: "second_replica"},
					{Name: "cluster", Value: "super_cluster"},
					{Name: "job", Value: "tester"},
					{Name: "instance", Value: "blablabla"},
				},
				Samples: []prompb.Sample{
					{Timestamp: 1654608420000, Value: 4444},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "test"},
					{Name: "__replica__", Value: "second_replica"},
					{Name: "cluster", Value: "super_cluster"},
					{Name: "job", Value: "tester"},
					{Name: "instance", Value: "blablabla"},
				},
				Samples: []prompb.Sample{
					{Timestamp: time.Now().UnixMilli(), Value: 42},
				},
			},
		},
	}
	b, err := wr.Marshal()
	s.Require().NoError(err)
	compressed := snappy.Encode(nil, b)

	hlimits := cppbridge.DefaultWALHashdexLimits()
	h, err := cppbridge.NewWALSnappyProtobufHashdex(compressed, hlimits)
	s.Require().NoError(err)
	cluster := h.Cluster()
	replica := h.Replica()

	s.T().Log("check that cluster and replica stay unchanged")
	s.Equal("second_replica", replica)
	s.Equal("super_cluster", cluster)
}

func (s *HashdexSuite) TestSnappyProtobufHashdexEmptySamplesError() {
	wr := &prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "test"},
					{Name: "__replica__", Value: "second_replica"},
					{Name: "cluster", Value: "super_cluster"},
					{Name: "job", Value: "tester"},
					{Name: "instance", Value: "blablabla"},
				},
				Samples: []prompb.Sample{
					{Timestamp: 1654608420000, Value: 4444},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "test"},
					{Name: "__replica__", Value: "second_replica"},
					{Name: "cluster", Value: "super_cluster"},
					{Name: "job", Value: "tester"},
					{Name: "instance", Value: "blablabla"},
				},
				Samples: []prompb.Sample{},
			},
		},
	}
	b, err := wr.Marshal()
	s.Require().NoError(err)
	compressed := snappy.Encode(nil, b)

	hlimits := cppbridge.DefaultWALHashdexLimits()
	_, err = cppbridge.NewWALSnappyProtobufHashdex(compressed, hlimits)
	s.Require().Error(err)
}

func (s *HashdexSuite) TestSnappyProtobufHashdexEmptySamplesSkipNoSamplesSeries() {
	var cppFeatures cppbridge.FeatureFlags
	cppFeatures.SkipNoSamplesSeries()
	cppbridge.InitializeFeatureFlags(cppFeatures)

	wr := &prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "test"},
					{Name: "__replica__", Value: "second_replica"},
					{Name: "cluster", Value: "super_cluster"},
					{Name: "job", Value: "tester"},
					{Name: "instance", Value: "blablabla"},
				},
				Samples: []prompb.Sample{
					{Timestamp: 1654608420000, Value: 4444},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "test"},
					{Name: "__replica__", Value: "second_replica"},
					{Name: "cluster", Value: "super_cluster"},
					{Name: "job", Value: "tester"},
					{Name: "instance", Value: "blablabla"},
				},
				Samples: []prompb.Sample{},
			},
		},
	}
	b, err := wr.Marshal()
	s.Require().NoError(err)
	compressed := snappy.Encode(nil, b)

	hlimits := cppbridge.DefaultWALHashdexLimits()
	_, err = cppbridge.NewWALSnappyProtobufHashdex(compressed, hlimits)
	s.Require().NoError(err)
}

func TestHashdex_SuccessfulParse(t *testing.T) {
	// Arrange
	wr := &prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{
						Name:  "__name__",
						Value: "test",
					},
					{
						Name:  "cluster",
						Value: "cluster-0",
					},
					{
						Name:  "__replica__",
						Value: "replica-1",
					},
				},
				Samples: []prompb.Sample{
					{
						Timestamp: -1654608420000,
						Value:     4444,
					},
				},
			},
		},
		Metadata: []prompb.MetricMetadata{
			{
				MetricFamilyName: "test1",
				Help:             "test counter",
			},
			{
				MetricFamilyName: "test2",
				Unit:             "test unit",
			},
			{
				MetricFamilyName: "test3",
				Type:             prompb.MetricMetadata_COUNTER,
			},
		},
	}
	b, err := wr.Marshal()
	require.NoError(t, err)

	// Act
	hlimits := cppbridge.DefaultWALHashdexLimits()
	h, err := cppbridge.NewWALSnappyProtobufHashdex(snappy.Encode(nil, b), hlimits)
	require.NoError(t, err)
	cluster := h.Cluster()
	replica := h.Replica()

	// Assert
	expectedMetadata := []cppbridge.WALScraperHashdexMetadata{
		{MetricName: "test1", Text: "test counter", Type: cppbridge.HashdexMetadataHelp},
		{MetricName: "test2", Text: "test unit", Type: cppbridge.HashdexMetadataUnit},
		{MetricName: "test3", Text: "COUNTER", Type: cppbridge.HashdexMetadataType},
	}
	actualMetadata := make([]cppbridge.WALScraperHashdexMetadata, 0, len(expectedMetadata))
	h.RangeMetadata(func(md cppbridge.WALScraperHashdexMetadata) bool {
		actualMetadata = append(actualMetadata, md)
		return true
	})
	assert.Equal(t, expectedMetadata, actualMetadata)

	t.Log("clean source protobuf message")
	copy(b, make([]byte, len(b)))
	t.Log("check that cluster and replica stay unchanged")
	assert.Equal(t, "cluster-0", cluster)
	assert.Equal(t, "replica-1", replica)
}

const (
	clusterLabelName = "cluster"
	replicaLabelName = "__replica__"
)

type GoModelHashdexTestSuite struct {
	suite.Suite
	ctx  context.Context
	rand *rand.Rand
}

func TestGoModelHashdexTestSuite(t *testing.T) {
	suite.Run(t, new(GoModelHashdexTestSuite))
}

func (s *GoModelHashdexTestSuite) SetupTest() {
	s.ctx = context.Background()
	s.rand = rand.New(rand.NewSource(time.Now().UnixNano()))
}

func (s *GoModelHashdexTestSuite) makeTestData(limits cppbridge.WALHashdexLimits, size int) []model.TimeSeries {
	tss := make([]model.TimeSeries, 0, size)

	for i := 0; i < size; i++ {
		lsb := model.NewLabelSetBuilder()
		for j := 0; j < 1+s.rand.Intn(int(limits.MaxLabelNamesPerTimeseries-1)); j++ {
			lsb.Set(
				faker.Word(options.WithRandomStringLength(1+uint(s.rand.Intn(int(limits.MaxLabelNameLength-1))))),
				faker.Word(options.WithRandomStringLength(1+uint(s.rand.Intn(int(limits.MaxLabelValueLength-1))))),
			)
		}
		ts := model.TimeSeries{
			LabelSet:  lsb.Build(),
			Timestamp: uint64(time.Now().Unix()),
			Value:     s.rand.ExpFloat64(),
		}
		tss = append(tss, ts)
	}
	return tss
}

func (s *GoModelHashdexTestSuite) TestHappyPath() {
	encodersVersion := cppbridge.EncodersVersion()
	limits := cppbridge.DefaultWALHashdexLimits()
	dec := cppbridge.NewWALDecoder(encodersVersion)
	enc := cppbridge.NewWALEncoder(0, 0)

	testData := s.makeTestData(limits, 1000)
	hdx, err := cppbridge.NewWALGoModelHashdex(limits, testData)
	s.Require().NoError(err)
	s.Equal(uint32(len(testData)), hdx.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: uint32(len(testData)), Samples: uint32(len(testData))}, hdx.InputSize())

	segStat, err := enc.Add(s.ctx, hdx)
	s.Require().NoError(err)

	s.Require().EqualValues(len(testData), segStat.Series())

	_, seg, err := enc.Finalize(s.ctx)
	s.Require().NoError(err)

	buf, err := framestest.ReadPayload(seg)
	s.Require().NoError(err)

	protoData, err := dec.Decode(s.ctx, buf)
	s.Require().NoError(err)

	prometheusWriteRequest := &prompb.WriteRequest{}
	s.Require().NoError(protoData.UnmarshalTo(prometheusWriteRequest))

	s.Require().Len(prometheusWriteRequest.Timeseries, len(testData))

	for i := range testData {
		s.Require().Len(prometheusWriteRequest.Timeseries[i].Samples, 1)
		s.Require().EqualValues(testData[i].Timestamp, prometheusWriteRequest.Timeseries[i].Samples[0].Timestamp)
		s.Require().Equal(testData[i].Value, prometheusWriteRequest.Timeseries[i].Samples[0].Value)
		for j := 0; j < testData[i].LabelSet.Len(); j++ {
			expectedName := testData[i].LabelSet.Key(j)
			expectedValue := testData[i].LabelSet.Value(j)
			s.Require().Equal(expectedName, prometheusWriteRequest.Timeseries[i].Labels[j].Name)
			s.Require().Equal(expectedValue, prometheusWriteRequest.Timeseries[i].Labels[j].Value)
		}
	}
}

func (s *GoModelHashdexTestSuite) TestHashdexLabels() {
	cluster := "the_cluster"
	replica := "the_replica"

	// cluster & replica labels
	{
		limits := cppbridge.DefaultWALHashdexLimits()
		ts := model.TimeSeries{
			LabelSet: model.NewLabelSetBuilder().
				Set(clusterLabelName, cluster).
				Set(replicaLabelName, replica).
				Build(),
			Timestamp: 42,
			Value:     25,
		}

		hdx, err := cppbridge.NewWALGoModelHashdex(limits, []model.TimeSeries{ts})
		s.Require().NoError(err)
		s.Require().Equal(cluster, hdx.Cluster())
		s.Require().Equal(replica, hdx.Replica())
	}

	// max label name size exceeded
	{
		limits := cppbridge.WALHashdexLimits{
			MaxLabelNameLength: 5,
		}

		ts := model.TimeSeries{
			LabelSet:  model.NewLabelSetBuilder().Set("123456", "value").Build(),
			Timestamp: 42,
			Value:     25,
		}
		valid := model.TimeSeries{LabelSet: model.LabelSetFromPairs("job", "api")}
		hdx, err := cppbridge.NewWALGoModelHashdex(limits, []model.TimeSeries{valid, ts})
		s.Require().Error(err)
		s.Equal(cppbridge.HashdexSize{Series: 1, Samples: 1}, hdx.InputSize())
	}

	// max label value size exceeded
	{
		limits := cppbridge.WALHashdexLimits{
			MaxLabelValueLength: 5,
		}

		ts := model.TimeSeries{
			LabelSet:  model.NewLabelSetBuilder().Set("123456", "1234567").Build(),
			Timestamp: 42,
			Value:     25,
		}
		_, err := cppbridge.NewWALGoModelHashdex(limits, []model.TimeSeries{ts})
		s.Require().Error(err)
	}

	// max number of time series exceeded
	{
		limits := cppbridge.WALHashdexLimits{
			MaxTimeseriesCount: 1,
		}

		tss := []model.TimeSeries{
			{}, {},
		}

		hdx, err := cppbridge.NewWALGoModelHashdex(limits, tss)
		s.Require().Error(err)
		s.Equal(cppbridge.HashdexSize{}, hdx.InputSize())
	}
}
