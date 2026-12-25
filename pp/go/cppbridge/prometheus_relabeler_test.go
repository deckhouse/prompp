package cppbridge_test

import (
	"context"
	"runtime"
	"strconv"
	"testing"
	"time"
	"unsafe"

	"github.com/cespare/xxhash/v2"
	"github.com/golang/snappy"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gopkg.in/yaml.v3"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/prompb"
)

type RelabelerSuite struct {
	suite.Suite
	baseCtx context.Context
}

func TestRelabelerSuite(t *testing.T) {
	suite.Run(t, new(RelabelerSuite))
}

func (s *RelabelerSuite) SetupTest() {
	s.baseCtx = context.Background()
}

func (s *RelabelerSuite) TestRelabelConfigValidate() {
	tests := []struct {
		expected string
		config   cppbridge.RelabelConfig
	}{
		{
			config:   cppbridge.RelabelConfig{},
			expected: `relabel action cannot be empty`,
		},
		{
			config: cppbridge.RelabelConfig{
				Action: cppbridge.Replace,
			},
			expected: `requires 'target_label' value`,
		},
		{
			config: cppbridge.RelabelConfig{
				Action: cppbridge.Lowercase,
			},
			expected: `requires 'target_label' value`,
		},
		{
			config: cppbridge.RelabelConfig{
				Action:      cppbridge.Lowercase,
				Replacement: "$1",
				TargetLabel: "${3}",
			},
			expected: `"${3}" is invalid 'target_label'`,
		},
		{
			config: cppbridge.RelabelConfig{
				SourceLabels: []string{"a"},
				Regex:        "some-([^-]+)-([^,]+)",
				Action:       cppbridge.Replace,
				Replacement:  "${1}",
				TargetLabel:  "${3}",
			},
		},
		{
			config: cppbridge.RelabelConfig{
				SourceLabels: []string{"a"},
				Regex:        "some-([^-]+)-([^,]+)",
				Action:       cppbridge.Replace,
				Replacement:  "${1}",
				TargetLabel:  "0${3}",
			},
			expected: `"0${3}" is invalid 'target_label'`,
		},
		{
			config: cppbridge.RelabelConfig{
				SourceLabels: []string{"a"},
				Regex:        "some-([^-]+)-([^,]+)",
				Action:       cppbridge.Replace,
				Replacement:  "${1}",
				TargetLabel:  "-${3}",
			},
			expected: `"-${3}" is invalid 'target_label' for replace action`,
		},
	}
	for i, test := range tests {
		s.Run(strconv.Itoa(i), func() {
			err := test.config.Validate()
			if test.expected == "" {
				s.Require().NoError(err)
			} else {
				s.Require().ErrorContains(err, test.expected)
			}
		})
	}
}

func (s *RelabelerSuite) TestTargetLabelValidity() {
	tests := []struct {
		str   string
		valid bool
	}{
		{"-label", false},
		{"label", true},
		{"label${1}", true},
		{"${1}label", true},
		{"${1}", true},
		{"${1}label", true},
		{"${", false},
		{"$", false},
		{"${}", false},
		{"foo${", false},
		{"$1", true},
		{"asd$2asd", true},
		{"-foo${1}bar-", false},
		{"_${1}_", true},
		{"foo${bar}foo", true},
	}
	for _, test := range tests {
		s.Require().Equal(test.valid, cppbridge.RelabelTarget.MatchString(test.str),
			"Expected %q to be %v", test.str, test.valid)
	}
}

func (s *RelabelerSuite) TestAction() {
	raw := `action: Labelkeep`

	c := struct {
		Action cppbridge.Action `yaml:"action"`
	}{}

	err := yaml.Unmarshal([]byte(raw), &c)
	s.Require().NoError(err)

	s.Require().Equal(cppbridge.LabelKeep, c.Action)
}

func (s *RelabelerSuite) TestOutputPerShardRelabeler() {
	rCfgs := []*cppbridge.RelabelConfig{
		{
			SourceLabels: []string{"job"},
			Regex:        "abc",
			Action:       cppbridge.Keep,
		},
	}

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(rCfgs)
	s.Require().NoError(err)

	externalLabels := []cppbridge.Label{
		{"name0", "value0"},
		{"name1", "value1"},
	}

	_, err = cppbridge.NewOutputPerShardRelabeler(externalLabels, statelessRelabeler, 0, 0, 0)
	s.Require().NoError(err)
}

func (s *RelabelerSuite) TestCacheAllocatedMemory() {
	cache := cppbridge.NewCache()
	s.Equal(uint64(16), cache.AllocatedMemory())
}

func (s *RelabelerSuite) TestToHash_EmptySlice() {
	rCfgs := []*cppbridge.RelabelConfig{}

	s.Require().Equal(xxhash.Sum64String(""), cppbridge.ToHash(rCfgs))
}

func (s *RelabelerSuite) TestToHash_EmptyConfig() {
	rCfgs := []*cppbridge.RelabelConfig{{}}
	var a cppbridge.Action

	s.Require().Equal(xxhash.Sum64String("0"+a.String()), cppbridge.ToHash(rCfgs))
}

//
// PerGoroutineRelabelerSuite
//

type PerGoroutineRelabelerSuite struct {
	suite.Suite
	baseCtx        context.Context
	options        cppbridge.RelabelerOptions
	hlimits        cppbridge.WALHashdexLimits
	rCfgs          []*cppbridge.RelabelConfig
	inputLss       *cppbridge.LabelSetStorage
	targetLss      *cppbridge.LabelSetStorage
	numberOfShards uint16
}

func TestPerGoroutineRelabelerSuite(t *testing.T) {
	suite.Run(t, new(PerGoroutineRelabelerSuite))
}

func (s *PerGoroutineRelabelerSuite) SetupSuite() {
	s.baseCtx = context.Background()
	s.hlimits = cppbridge.DefaultWALHashdexLimits()
	s.rCfgs = []*cppbridge.RelabelConfig{
		{
			SourceLabels: []string{"job"},
			Regex:        "abc",
			Action:       cppbridge.Keep,
		},
	}
	s.numberOfShards = 1
}

func (s *PerGoroutineRelabelerSuite) SetupTest() {
	s.options = cppbridge.RelabelerOptions{}
	s.inputLss = cppbridge.NewLssStorage()
	s.targetLss = cppbridge.NewQueryableLssStorage()
}

func TestRelabelerStatsAdd(t *testing.T) {
	stats := cppbridge.RelabelerStats{SamplesAdded: 3, SeriesAdded: 1, SeriesAccepted: 2}

	stats.Add(cppbridge.RelabelerStats{SamplesAdded: 4, SeriesDrop: 1, SeriesAccepted: 3})

	require.Equal(t, cppbridge.RelabelerStats{SamplesAdded: 7, SeriesAdded: 1, SeriesDrop: 1, SeriesAccepted: 5}, stats)
}

func (s *PerGoroutineRelabelerSuite) TestAcceptedEntriesWithMultipleSamplesAndCachedDrop() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels:  []prompb.Label{{Name: "__name__", Value: "value"}, {Name: "job", Value: "abc"}},
				Samples: []prompb.Sample{{Timestamp: 1000, Value: 1}, {Timestamp: 2000, Value: 2}},
			},
			{
				Labels:  []prompb.Label{{Name: "__name__", Value: "value"}, {Name: "job", Value: "abc"}},
				Samples: []prompb.Sample{{Timestamp: 3000, Value: 3}},
			},
			{
				Labels:  []prompb.Label{{Name: "__name__", Value: "dropped"}},
				Samples: []prompb.Sample{{Timestamp: 1000, Value: 4}, {Timestamp: 2000, Value: 5}},
			},
		},
	})
	s.Require().NoError(err)
	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(s.rCfgs)
	s.Require().NoError(err)
	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.SetStatelessRelabeler(statelessRelabeler)
	state.Reconfigure(0, s.numberOfShards, nil)
	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	inner := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	relabeled := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	stats, _, err := pgr.Relabeling(s.baseCtx, s.inputLss, s.targetLss, state, h, inner.DataByShard(0), relabeled.DataByShard(0))
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{SamplesAdded: 3, SeriesAdded: 1, SeriesDrop: 1, SeriesAccepted: 2}, stats)
	inner = cppbridge.NewShardedInnerSeries(s.numberOfShards)
	stats, ok, err := pgr.RelabelingFromCache(s.baseCtx, s.inputLss, s.targetLss, state, h, inner.DataByShard(0))
	s.Require().NoError(err)
	s.True(ok)
	s.Equal(cppbridge.RelabelerStats{SamplesAdded: 3, SeriesAccepted: 2}, stats)
	runtime.KeepAlive(inner)
	runtime.KeepAlive(relabeled)
}

func (s *PerGoroutineRelabelerSuite) TestInvalidAction() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	rCfgs := []*cppbridge.RelabelConfig{
		{
			SourceLabels: []string{"job"},
			Regex:        "abc",
			Action:       cppbridge.Action(20),
		},
	}

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(rCfgs)
	s.Require().NoError(err)

	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.SetStatelessRelabeler(statelessRelabeler)
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().Error(err)
	s.Equal(cppbridge.RelabelerStats{}, stats)
	s.False(hasReallocations)

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabeling() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(s.rCfgs)
	s.Require().NoError(err)

	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.SetStatelessRelabeler(statelessRelabeler)
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 1, 1, 1}, stats)
	s.True(hasReallocations)
	s.Equal(uint64(1), shardsInnerSeries.DataByShard(0)[0].Size())

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingInvalidatesCachesAllocatedMemory() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(s.rCfgs)
	s.Require().NoError(err)

	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.SetStatelessRelabeler(statelessRelabeler)
	state.Reconfigure(0, s.numberOfShards, nil)

	// memoize the allocated memory of the empty caches
	emptyCachesMemory := state.CachesAllocatedMemory()
	s.Equal(emptyCachesMemory, state.CachesAllocatedMemory())

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	_, _, err = pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)

	// the relabeling has dropped a series, so the cache has grown and the memo is invalidated
	s.Greater(state.CachesAllocatedMemory(), emptyCachesMemory)

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingDrop() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(s.rCfgs)
	s.Require().NoError(err)

	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.SetStatelessRelabeler(statelessRelabeler)
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{0, 0, 2, 0}, stats)
	s.True(hasReallocations)

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingFromCacheTrue() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(s.rCfgs)
	s.Require().NoError(err)

	state := cppbridge.NewStateV2WithoutLock()
	state.SetStatelessRelabeler(statelessRelabeler)
	state.SetRelabelerOptions(&s.options)
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 1, 0, 1}, stats)
	s.True(hasReallocations)

	stats, ok, err := pgr.RelabelingFromCache(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 0, 0, 1}, stats)
	s.True(ok)

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingFromCacheFalse() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, ok, err := pgr.RelabelingFromCache(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{0, 0, 0, 0}, stats)
	s.False(ok)

	runtime.KeepAlive(shardsInnerSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingFromCachePartially() {
	ts := time.Now().UnixMilli()
	h1, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value0"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value0"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value1"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value2"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value2"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value3"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value3"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value3"},
					{Name: "instance", Value: "value3"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value4"},
					{Name: "instance", Value: "value4"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value5"},
					{Name: "instance", Value: "value5"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value6"},
					{Name: "instance", Value: "value6"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
		},
	})
	s.Require().NoError(err)

	ts += 6000
	h2, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value0"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value0"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value1"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value2"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value2"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value3"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value3"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value4"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value4"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(s.rCfgs)
	s.Require().NoError(err)

	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.SetStatelessRelabeler(statelessRelabeler)
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h1,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{4, 4, 4, 4}, stats)
	s.True(hasReallocations)
	runtime.KeepAlive(shardsInnerSeries)

	shardsInnerSeries = cppbridge.NewShardedInnerSeries(s.numberOfShards)
	stats, ok, err := pgr.RelabelingFromCache(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h2,
		shardsInnerSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{4, 0, 0, 4}, stats)
	s.False(ok)
	s.Equal(uint64(4), shardsInnerSeries.DataByShard(0)[0].Size())

	stats, _, err = pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h2,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 1, 0, 1}, stats)
	s.Equal(uint64(5), shardsInnerSeries.DataByShard(0)[0].Size())

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingTransition() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	state := cppbridge.NewTransitionStateV2()
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{2, 2, 0, 2}, stats)
	s.True(hasReallocations)

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingFromCacheTrueTransition() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	state := cppbridge.NewTransitionStateV2()
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 1, 0, 1}, stats)
	s.True(hasReallocations)

	stats, ok, err := pgr.RelabelingFromCache(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 0, 0, 1}, stats)
	s.True(ok)

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingFromCacheFalseTransition() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	state := cppbridge.NewTransitionStateV2()
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, ok, err := pgr.RelabelingFromCache(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{0, 0, 0, 0}, stats)
	s.False(ok)

	runtime.KeepAlive(shardsInnerSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingFromCachePartiallyTransition() {
	ts := time.Now().UnixMilli()
	h1, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value0"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value0"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value1"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value2"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value2"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value3"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value3"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value3"},
					{Name: "instance", Value: "value3"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value4"},
					{Name: "instance", Value: "value4"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value5"},
					{Name: "instance", Value: "value5"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value6"},
					{Name: "instance", Value: "value6"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
		},
	})
	s.Require().NoError(err)

	ts += 6000
	h2, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value0"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value0"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value1"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value2"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value2"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value3"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value3"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value4"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value4"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	state := cppbridge.NewTransitionStateV2()
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h1,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{8, 8, 0, 8}, stats)
	s.True(hasReallocations)
	runtime.KeepAlive(shardsInnerSeries)

	shardsInnerSeries = cppbridge.NewShardedInnerSeries(s.numberOfShards)
	stats, ok, err := pgr.RelabelingFromCache(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h2,
		shardsInnerSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{4, 0, 0, 4}, stats)
	s.False(ok)
	s.Equal(uint64(4), shardsInnerSeries.DataByShard(0)[0].Size())

	stats, _, err = pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h2,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 1, 0, 1}, stats)
	s.Equal(uint64(5), shardsInnerSeries.DataByShard(0)[0].Size())

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingWithStalenans() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(s.rCfgs)
	s.Require().NoError(err)

	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.SetStatelessRelabeler(statelessRelabeler)
	state.EnableTrackStaleness()
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	cppbridge.PerGoroutineRelabelerTrackStaleNans(shardsInnerSeries.DataByShard(0), state, 0)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 1, 1, 1}, stats)
	s.True(hasReallocations)
	s.Equal(uint64(1), shardsInnerSeries.DataByShard(0)[0].Size())

	h, err = s.makeSnappyProtobufHashdex(&prompb.WriteRequest{})
	s.Require().NoError(err)
	runtime.KeepAlive(shardsInnerSeries)

	shardsInnerSeries = cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries = cppbridge.NewShardedRelabeledSeries(s.numberOfShards)
	stats, hasReallocations, err = pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{0, 0, 0, 0}, stats)
	s.False(hasReallocations)

	cppbridge.PerGoroutineRelabelerTrackStaleNans(shardsInnerSeries.DataByShard(0), state, 0)
	s.Equal(uint64(1), shardsInnerSeries.DataByShard(0)[0].Size())

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingWithStalenansFromCacheTrue() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(s.rCfgs)
	s.Require().NoError(err)

	state := cppbridge.NewStateV2WithoutLock()
	state.SetStatelessRelabeler(statelessRelabeler)
	state.SetRelabelerOptions(&s.options)
	state.EnableTrackStaleness()
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 1, 0, 1}, stats)
	s.True(hasReallocations)

	stats, ok, err := pgr.RelabelingFromCache(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
	)
	cppbridge.PerGoroutineRelabelerTrackStaleNans(shardsInnerSeries.DataByShard(0), state, 0)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 0, 0, 1}, stats)
	s.True(ok)

	h, err = s.makeSnappyProtobufHashdex(&prompb.WriteRequest{})
	s.Require().NoError(err)
	runtime.KeepAlive(shardsInnerSeries)

	shardsInnerSeries = cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries = cppbridge.NewShardedRelabeledSeries(s.numberOfShards)
	stats, hasReallocations, err = pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	cppbridge.PerGoroutineRelabelerTrackStaleNans(shardsInnerSeries.DataByShard(0), state, 0)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{0, 0, 0, 0}, stats)
	s.False(hasReallocations)
	s.Equal(uint64(1), shardsInnerSeries.DataByShard(0)[0].Size())

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingWithStalenansFromCacheFalse() {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: time.Now().UnixMilli()},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.EnableTrackStaleness()
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, ok, err := pgr.RelabelingFromCache(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
	)
	cppbridge.PerGoroutineRelabelerTrackStaleNans(shardsInnerSeries.DataByShard(0), state, 0)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{0, 0, 0, 0}, stats)
	s.False(ok)

	runtime.KeepAlive(shardsInnerSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabelingWithStalenansFromCachePartially() {
	ts := time.Now().UnixMilli()
	h1, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value0"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value0"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value1"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value2"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value2"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value3"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value3"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value3"},
					{Name: "instance", Value: "value3"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value4"},
					{Name: "instance", Value: "value4"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value5"},
					{Name: "instance", Value: "value5"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value6"},
					{Name: "instance", Value: "value6"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
		},
	})
	s.Require().NoError(err)

	ts += 6000
	h2, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value0"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value0"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value1"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value2"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value2"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value3"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value3"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value4"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value4"},
				},
				Samples: []prompb.Sample{
					{Value: 0.1, Timestamp: ts},
				},
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(s.rCfgs)
	s.Require().NoError(err)

	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.SetStatelessRelabeler(statelessRelabeler)
	state.EnableTrackStaleness()
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, hasReallocations, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h1,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	cppbridge.PerGoroutineRelabelerTrackStaleNans(shardsInnerSeries.DataByShard(0), state, 0)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{4, 4, 4, 4}, stats)
	s.True(hasReallocations)
	runtime.KeepAlive(shardsInnerSeries)

	shardsInnerSeries = cppbridge.NewShardedInnerSeries(s.numberOfShards)
	stats, ok, err := pgr.RelabelingFromCache(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h2,
		shardsInnerSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{4, 0, 0, 4}, stats)
	s.False(ok)
	s.Equal(uint64(4), shardsInnerSeries.DataByShard(0)[0].Size())

	stats, _, err = pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h2,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	cppbridge.PerGoroutineRelabelerTrackStaleNans(shardsInnerSeries.DataByShard(0), state, 0)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{1, 1, 0, 1}, stats)
	s.Equal(uint64(5), shardsInnerSeries.DataByShard(0)[0].Size())

	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{})
	s.Require().NoError(err)
	runtime.KeepAlive(shardsInnerSeries)

	shardsInnerSeries = cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries = cppbridge.NewShardedRelabeledSeries(s.numberOfShards)
	stats, hasReallocations, err = pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	cppbridge.PerGoroutineRelabelerTrackStaleNans(shardsInnerSeries.DataByShard(0), state, 0)
	s.Require().NoError(err)
	s.Equal(cppbridge.RelabelerStats{0, 0, 0, 0}, stats)
	s.False(hasReallocations)
	s.Equal(uint64(5), shardsInnerSeries.DataByShard(0)[0].Size())

	runtime.KeepAlive(shardsInnerSeries)
	runtime.KeepAlive(shardsRelabeledSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabeling_InnerSeriesTimeInterval() {
	// Arrange
	shardsInnerSeries := s.relabelSamples([]prompb.Sample{
		{Value: 0.1, Timestamp: 1000},
		{Value: 0.2, Timestamp: 3000},
		{Value: 0.3, Timestamp: 2000},
	})

	// Act
	timeInterval := shardsInnerSeries.DataByShard(0)[0].TimeInterval()

	// Assert
	s.Equal(cppbridge.TimeInterval{MinT: 1000, MaxT: 3000}, timeInterval)

	runtime.KeepAlive(shardsInnerSeries)
}

func (s *PerGoroutineRelabelerSuite) TestRelabeling_EmptyInnerSeriesHasInvalidTimeInterval() {
	// Arrange
	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)

	// Act
	timeInterval := shardsInnerSeries.DataByShard(0)[0].TimeInterval()

	// Assert
	s.Equal(cppbridge.NewInvalidTimeInterval(), timeInterval)

	runtime.KeepAlive(shardsInnerSeries)
}

// TestRelabeling_DataStorageTimeIntervalFollowsAppend checks that an append widens the cached time
// interval of the data storage. The first append is only there to make the cache valid: while it is
// invalid, [cppbridge.DataStorage.TimeInterval] rescans the storage and would hide a cache left stale.
func (s *PerGoroutineRelabelerSuite) TestRelabeling_DataStorageTimeIntervalFollowsAppend() {
	// Arrange
	dataStorage := cppbridge.NewDataStorage(false, false)
	appended := s.relabelSamples([]prompb.Sample{
		{Value: 0.1, Timestamp: 1000},
		{Value: 0.2, Timestamp: 2000},
	})
	dataStorage.EncodeInnerSeriesSlice(appended.DataByShard(0))
	s.Require().Equal(cppbridge.TimeInterval{MinT: 1000, MaxT: 2000}, dataStorage.TimeInterval(false))

	// Act
	appendedLater := s.relabelSamples([]prompb.Sample{{Value: 0.3, Timestamp: 5000}})
	dataStorage.EncodeInnerSeriesSlice(appendedLater.DataByShard(0))

	// Assert
	s.Equal(cppbridge.TimeInterval{MinT: 1000, MaxT: 5000}, dataStorage.TimeInterval(false))
	s.Equal(dataStorage.TimeInterval(true), dataStorage.TimeInterval(false))

	runtime.KeepAlive(appended)
	runtime.KeepAlive(appendedLater)
}

// relabelSamples relabels a single kept series carrying the given samples into inner series of shard 0.
func (s *PerGoroutineRelabelerSuite) relabelSamples(samples []prompb.Sample) *cppbridge.ShardedInnerSeries {
	h, err := s.makeSnappyProtobufHashdex(&prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "value"},
					{Name: "job", Value: "abc"},
					{Name: "instance", Value: "value1"},
				},
				Samples: samples,
			},
		},
	})
	s.Require().NoError(err)

	shardsInnerSeries := cppbridge.NewShardedInnerSeries(s.numberOfShards)
	shardsRelabeledSeries := cppbridge.NewShardedRelabeledSeries(s.numberOfShards)

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler(s.rCfgs)
	s.Require().NoError(err)

	state := cppbridge.NewStateV2WithoutLock()
	state.SetRelabelerOptions(&s.options)
	state.SetStatelessRelabeler(statelessRelabeler)
	state.Reconfigure(0, s.numberOfShards, nil)

	pgr := cppbridge.NewPerGoroutineRelabeler(s.numberOfShards, 0)
	stats, _, err := pgr.Relabeling(
		s.baseCtx,
		s.inputLss,
		s.targetLss,
		state,
		h,
		shardsInnerSeries.DataByShard(0),
		shardsRelabeledSeries.DataByShard(0),
	)
	s.Require().NoError(err)
	s.Require().Equal(uint32(len(samples)), stats.SamplesAdded)

	runtime.KeepAlive(shardsRelabeledSeries)

	return shardsInnerSeries
}

func (s *PerGoroutineRelabelerSuite) makeSnappyProtobufHashdex(
	wr *prompb.WriteRequest,
) (cppbridge.ShardedData, error) {
	data, err := wr.Marshal()
	if err != nil {
		return nil, err
	}

	return cppbridge.NewWALSnappyProtobufHashdex(snappy.Encode(nil, data), s.hlimits)
}

//
// StateV2Suite
//

type StateV2Suite struct {
	suite.Suite
}

func TestStateV2Suite(t *testing.T) {
	suite.Run(t, new(StateV2Suite))
}

func (s *StateV2Suite) TestInitState() {
	s.initState(cppbridge.NewStateV2())
	s.initState(cppbridge.NewStateV2WithoutLock())
}

func (s *StateV2Suite) initState(state *cppbridge.StateV2) {
	s.Panics(func() { state.CacheByShard(0) })
	s.GreaterOrEqual(state.DefTimestamp(), time.Now().UnixMilli())

	newDeftime := time.Now().Add(5 * time.Minute).UnixMilli()
	state.SetDefTimestamp(newDeftime)
	s.Equal(newDeftime, state.DefTimestamp())

	s.False(state.IsTransition())
	s.Equal(cppbridge.RelabelerOptions{}, state.RelabelerOptions())
	s.Panics(func() { state.StaleNansStateByShard(0) })
	s.False(state.TrackStaleness())
}

func (s *StateV2Suite) TestStateReconfigure() {
	s.stateReconfigure(cppbridge.NewStateV2())
	s.stateReconfigure(cppbridge.NewStateV2WithoutLock())
}

func (s *StateV2Suite) stateReconfigure(state *cppbridge.StateV2) {
	state.Reconfigure(0, 1, nil)

	s.NotNil(state.CacheByShard(0))
	s.False(state.TrackStaleness())
	s.Panics(func() { state.StaleNansStateByShard(0) })
}

func (s *StateV2Suite) TestStateReconfigureWithoutReconfigure() {
	s.stateReconfigureWithoutReconfigure(cppbridge.NewStateV2())
	s.stateReconfigureWithoutReconfigure(cppbridge.NewStateV2WithoutLock())
}

func (s *StateV2Suite) stateReconfigureWithoutReconfigure(state *cppbridge.StateV2) {
	state.Reconfigure(0, 1, nil)

	cache1 := state.CacheByShard(0)
	s.NotNil(cache1)

	state.Reconfigure(0, 1, nil)
	cache2 := state.CacheByShard(0)
	s.NotNil(cache2)
	s.Equal(cache1, cache2)
}

func (s *StateV2Suite) TestStateReconfigureNumberOfShards() {
	s.stateReconfigureNumberOfShards(cppbridge.NewStateV2())
	s.stateReconfigureNumberOfShards(cppbridge.NewStateV2WithoutLock())
}

func (s *StateV2Suite) stateReconfigureNumberOfShards(state *cppbridge.StateV2) {
	state.EnableTrackStaleness()
	state.Reconfigure(0, 2, nil)

	cache0 := state.CacheByShard(0)
	s.NotNil(cache0)
	cache1 := state.CacheByShard(1)
	s.NotNil(cache1)

	state.Reconfigure(1, 1, nil)
	newCache0 := state.CacheByShard(0)
	s.NotNil(newCache0)
	s.NotEqual(cache0, newCache0)
	s.Panics(func() { state.CacheByShard(1) })
}

func (s *StateV2Suite) TestStateReconfigureTrackStaleness() {
	s.stateReconfigureTrackStaleness(cppbridge.NewStateV2())
	s.stateReconfigureTrackStaleness(cppbridge.NewStateV2WithoutLock())
}

func (s *StateV2Suite) stateReconfigureTrackStaleness(state *cppbridge.StateV2) {
	state.EnableTrackStaleness()
	state.Reconfigure(0, 1, nil)

	s.NotNil(state.CacheByShard(0))
	s.True(state.TrackStaleness())
	s.NotNil(state.StaleNansStateByShard(0))
}

func (s *StateV2Suite) TestStateCachesAllocatedMemory() {
	s.stateCachesAllocatedMemory(cppbridge.NewStateV2())
	s.stateCachesAllocatedMemory(cppbridge.NewStateV2WithoutLock())
}

func (s *StateV2Suite) stateCachesAllocatedMemory(state *cppbridge.StateV2) {
	const numberOfShards = 3
	// an empty cache takes 16 bytes, see RelabelerSuite.TestCacheAllocatedMemory
	const emptyCacheMemory = 16

	s.Zero(state.CachesAllocatedMemory())

	state.Reconfigure(0, numberOfShards, nil)
	s.Equal(uint64(numberOfShards*emptyCacheMemory), state.CachesAllocatedMemory())

	state.Reconfigure(1, 1, nil)
	s.Equal(uint64(emptyCacheMemory), state.CachesAllocatedMemory())
}

func (s *StateV2Suite) TestStatelessRelabeler() {
	s.statelessRelabeler(cppbridge.NewStateV2())
	s.statelessRelabeler(cppbridge.NewStateV2WithoutLock())
}

func (s *StateV2Suite) statelessRelabeler(state *cppbridge.StateV2) {
	s.Panics(func() { state.StatelessRelabeler() })

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler([]*cppbridge.RelabelConfig{})
	s.Require().NoError(err)

	state.SetStatelessRelabeler(statelessRelabeler)
	s.NotNil(state.StatelessRelabeler())
}

func (s *StateV2Suite) TestInitTransitionStateV2() {
	s.initTransitionState(cppbridge.NewTransitionStateV2())
	s.initTransitionState(cppbridge.NewTransitionStateV2WithoutLock())
}

func (s *StateV2Suite) initTransitionState(state *cppbridge.StateV2) {
	s.True(state.IsTransition())
	s.Equal(cppbridge.RelabelerOptions{}, state.RelabelerOptions())
	s.Panics(func() { state.CacheByShard(0) })
	s.Panics(func() { state.StaleNansStateByShard(0) })
	s.False(state.TrackStaleness())
}

func (s *StateV2Suite) TestStateTransitionReconfigure() {
	s.stateTransitionReconfigure(cppbridge.NewTransitionStateV2())
	s.stateTransitionReconfigure(cppbridge.NewTransitionStateV2WithoutLock())
}

func (s *StateV2Suite) stateTransitionReconfigure(state *cppbridge.StateV2) {
	state.Reconfigure(0, 1, nil)

	s.Zero(state.CachesAllocatedMemory())
	s.False(state.TrackStaleness())
	s.Panics(func() { state.CacheByShard(0) })
	s.Panics(func() { state.StaleNansStateByShard(0) })
}

func (s *StateV2Suite) TestStateTransitionReconfigureTrackStaleness() {
	s.stateTransitionReconfigureTrackStaleness(cppbridge.NewTransitionStateV2())
	s.stateTransitionReconfigureTrackStaleness(cppbridge.NewTransitionStateV2WithoutLock())
}

func (s *StateV2Suite) stateTransitionReconfigureTrackStaleness(state *cppbridge.StateV2) {
	s.Panics(func() { state.EnableTrackStaleness() })
	state.Reconfigure(0, 1, nil)

	s.False(state.TrackStaleness())
	s.Panics(func() { state.CacheByShard(0) })
	s.Panics(func() { state.StaleNansStateByShard(0) })
}

func (s *StateV2Suite) TestStatelessRelabelerTransition() {
	s.statelessRelabelerTransition(cppbridge.NewTransitionStateV2())
	s.statelessRelabelerTransition(cppbridge.NewTransitionStateV2WithoutLock())
}

func (s *StateV2Suite) statelessRelabelerTransition(state *cppbridge.StateV2) {
	s.Panics(func() { state.StatelessRelabeler() })

	statelessRelabeler, err := cppbridge.NewStatelessRelabeler([]*cppbridge.RelabelConfig{})
	s.Require().NoError(err)

	s.Panics(func() { state.SetStatelessRelabeler(statelessRelabeler) })
	s.Panics(func() { state.StatelessRelabeler() })
}

func (s *StateV2Suite) createIdsMapping() *cppbridge.IdsMapping {
	lss1 := cppbridge.NewQueryableLssStorage()
	lss1.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "1").Build())
	snapshot := lss1.CreateLabelSetSnapshot()

	return snapshot.CopyAddedSeries(lss1.BitsetSeries(), cppbridge.NewQueryableLssStorage())
}

func (s *StateV2Suite) TestReconfigureWithInvalidOrderOfGenerationHead() {
	// Arrange
	state := cppbridge.NewStateV2()
	state.EnableTrackStaleness()
	state.Reconfigure(0, 1, nil)
	staleNanState := state.StaleNansStateByShard(0)

	// Act
	state.Reconfigure(2, 1, func(maps []*cppbridge.IdsMapping) {
		maps[0] = s.createIdsMapping()
	})

	// Assert
	s.NotEqual(unsafe.Pointer(staleNanState), unsafe.Pointer(state.StaleNansStateByShard(0)))
}

func (s *StateV2Suite) TestReconfigureWithShardNumberChange() {
	// Arrange
	state := cppbridge.NewStateV2()
	state.EnableTrackStaleness()
	state.Reconfigure(0, 1, nil)
	staleNanState := state.StaleNansStateByShard(0)

	// Act
	state.Reconfigure(1, 2, func(maps []*cppbridge.IdsMapping) {
		maps[0] = s.createIdsMapping()
	})

	// Assert
	s.NotEqual(unsafe.Pointer(staleNanState), unsafe.Pointer(state.StaleNansStateByShard(0)))
}

func (s *StateV2Suite) TestReconfigureWithNilIdsMapping() {
	// Arrange
	state := cppbridge.NewStateV2()
	state.EnableTrackStaleness()
	state.Reconfigure(0, 1, nil)
	staleNanState := state.StaleNansStateByShard(0)

	// Act
	state.Reconfigure(1, 2, nil)

	// Assert
	s.NotEqual(unsafe.Pointer(staleNanState), unsafe.Pointer(state.StaleNansStateByShard(0)))
}

func (s *StateV2Suite) TestReconfigureWithEmptyIdsMapping() {
	// Arrange
	state := cppbridge.NewStateV2()
	state.EnableTrackStaleness()
	state.Reconfigure(0, 1, nil)
	staleNanState := state.StaleNansStateByShard(0)

	// Act
	state.Reconfigure(1, 1, func([]*cppbridge.IdsMapping) {})

	// Assert
	s.NotEqual(unsafe.Pointer(staleNanState), unsafe.Pointer(state.StaleNansStateByShard(0)))
}

func (s *StateV2Suite) TestReconfigureWithRemap() {
	// Arrange
	state := cppbridge.NewStateV2()
	state.EnableTrackStaleness()
	state.Reconfigure(0, 2, nil)
	staleNanState1 := state.StaleNansStateByShard(0)
	staleNanState2 := state.StaleNansStateByShard(1)

	mapping := s.createIdsMapping()

	// Act
	state.Reconfigure(1, 2, func(maps []*cppbridge.IdsMapping) {
		for i := range maps {
			maps[i] = mapping
		}
	})

	// Assert
	s.Equal(unsafe.Pointer(staleNanState1), unsafe.Pointer(state.StaleNansStateByShard(0)))
	s.Equal(unsafe.Pointer(staleNanState2), unsafe.Pointer(state.StaleNansStateByShard(1)))
}
