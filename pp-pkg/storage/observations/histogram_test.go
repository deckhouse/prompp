package observations_test

import (
	"math"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/testutil"
)

// HistogramSuite checks integer bucket boundaries and the exported cumulative representation.
type HistogramSuite struct {
	suite.Suite
	histogram observations.Histogram
}

func TestHistogramSuite(t *testing.T) {
	suite.Run(t, new(HistogramSuite))
}

func (s *HistogramSuite) SetupTest() {
	s.histogram = observations.Histogram{}
}

func (s *HistogramSuite) TestDeltaPreservesBothCumulativeInputs() {
	// Arrange
	s.histogram.Observe(3)
	before := s.histogram
	s.histogram.Observe(8)

	// Act
	delta, valid := s.histogram.Delta(&before)
	bounds, known := delta.Quantile(95)

	// Assert
	s.True(valid)
	s.True(known)
	s.Equal(observations.Bounds{Count: 1, Lower: 4, Upper: 8}, bounds)
	s.Equal(uint64(2), testutil.Histogram(s.T(), &s.histogram).GetSampleCount())
	s.Equal(uint64(1), testutil.Histogram(s.T(), &before).GetSampleCount())
}

func (s *HistogramSuite) TestDeltaRejectsCounterAndIndividualBucketResets() {
	cases := []struct {
		name    string
		before  []uint64
		current []uint64
	}{
		{"count", []uint64{8, 8}, []uint64{8}},
		{"bucket", []uint64{8}, []uint64{16, 16}},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			var before, current observations.Histogram
			for _, value := range tc.before {
				before.Observe(value)
			}
			for _, value := range tc.current {
				current.Observe(value)
			}

			// Act
			_, valid := current.Delta(&before)

			// Assert
			s.False(valid)
		})
	}
}

func (s *HistogramSuite) TestEmptyDeltaDoesNotInventAZeroPercentile() {
	// Arrange
	s.histogram.Observe(8)
	before := s.histogram

	// Act
	delta, valid := s.histogram.Delta(&before)
	_, known := delta.Quantile(95)

	// Assert
	s.True(valid)
	s.False(known)
}

func (s *HistogramSuite) TestMaximumValueDoesNotOverflow() {
	// Act
	s.histogram.Observe(math.MaxUint64)

	// Assert
	histogram := testutil.Histogram(s.T(), &s.histogram)
	s.Equal(uint64(1), histogram.GetSampleCount())
	s.Equal(float64(math.MaxUint64), histogram.GetSampleSum())
	s.Require().Len(histogram.Bucket, observations.BucketCount-1)
	last := histogram.Bucket[len(histogram.Bucket)-1]
	s.Equal(uint64(1), histogram.GetSampleCount()-last.GetCumulativeCount())
	s.Equal(math.Exp2(63), last.GetUpperBound())
	s.True(math.IsInf(observations.UpperBound(observations.BucketCount-1), 1))
	s.Equal(math.Exp2(63), observations.UpperBound(observations.BucketCount-2))
}

func (s *HistogramSuite) TestMergePreservesIndependentCounts() {
	// Arrange
	s.histogram.Observe(3)
	var other observations.Histogram
	other.Observe(4)
	other.Observe(8)

	// Act
	s.histogram.Merge(&other)

	// Assert
	histogram := testutil.Histogram(s.T(), &s.histogram)
	s.Equal(uint64(3), histogram.GetSampleCount())
	s.Equal(float64(15), histogram.GetSampleSum())
	s.Require().Len(histogram.Bucket, observations.BucketCount-1)
	s.Equal(uint64(2), histogram.Bucket[3].GetCumulativeCount()-histogram.Bucket[2].GetCumulativeCount())
	s.Equal(uint64(1), histogram.Bucket[4].GetCumulativeCount()-histogram.Bucket[3].GetCumulativeCount())
	s.Equal(uint64(2), testutil.Histogram(s.T(), &other).GetSampleCount())
}

func (s *HistogramSuite) TestMetricConvertsUnitsAndExportsCumulativeBuckets() {
	// Arrange
	s.histogram.Observe(2)
	s.histogram.Observe(3)
	desc := prometheus.NewDesc("test_distribution", "Test observations.", []string{"kind"}, nil)
	metric := &dto.Metric{}

	// Act
	err := s.histogram.Metric(desc, 0.5, "input").Write(metric)

	// Assert
	s.Require().NoError(err)
	s.Require().Len(metric.Label, 1)
	s.Equal("kind", metric.Label[0].GetName())
	s.Equal("input", metric.Label[0].GetValue())
	histogram := metric.GetHistogram()
	s.Require().NotNil(histogram)
	s.Equal(uint64(2), histogram.GetSampleCount())
	s.Equal(2.5, histogram.GetSampleSum())
	s.Require().Len(histogram.Bucket, observations.BucketCount-1)
	s.Equal(float64(1), histogram.Bucket[2].GetUpperBound())
	s.Equal(uint64(1), histogram.Bucket[2].GetCumulativeCount())
	s.Equal(float64(2), histogram.Bucket[3].GetUpperBound())
	s.Equal(uint64(2), histogram.Bucket[3].GetCumulativeCount())
}

func (s *HistogramSuite) TestObserveZeroAndInclusiveBounds() {
	// Act
	s.histogram.Observe(0)
	s.histogram.Observe(1)
	s.histogram.Observe(2)
	s.histogram.Observe(3)
	s.histogram.Observe(4)
	s.histogram.Observe(5)

	// Assert
	histogram := testutil.Histogram(s.T(), &s.histogram)
	s.Equal(uint64(6), histogram.GetSampleCount())
	s.Equal(float64(15), histogram.GetSampleSum())
	s.Require().Len(histogram.Bucket, observations.BucketCount-1)

	for index, expected := range []uint64{1, 2, 3, 5} {
		s.Equal(expected, histogram.Bucket[index].GetCumulativeCount())
	}

	for _, bucket := range histogram.Bucket[4:] {
		s.Equal(uint64(6), bucket.GetCumulativeCount())
	}
}

func (s *HistogramSuite) TestQuantilePreservesZeroAndOverflowBounds() {
	// Arrange
	var zero observations.Histogram
	zero.Observe(0)
	s.histogram.Observe(math.MaxUint64)

	// Act
	zeroBounds, zeroKnown := zero.Quantile(95)
	overflow, overflowKnown := s.histogram.Quantile(95)

	// Assert
	s.True(zeroKnown)
	s.Equal(observations.Bounds{Count: 1}, zeroBounds)
	s.True(overflowKnown)
	s.Equal(math.Exp2(63), overflow.Lower)
	s.True(math.IsInf(overflow.Upper, 1))
}

func (s *HistogramSuite) TestQuantileRejectsInvalidPercentiles() {
	// Arrange
	s.histogram.Observe(8)

	// Act
	_, zeroValid := s.histogram.Quantile(0)
	_, excessiveValid := s.histogram.Quantile(101)

	// Assert
	s.False(zeroValid)
	s.False(excessiveValid)
}

func (s *HistogramSuite) TestQuantileUsesNearestRankRatherThanInterpolation() {
	// Arrange
	for range 95 {
		s.histogram.Observe(3)
	}
	for range 5 {
		s.histogram.Observe(16)
	}

	cases := []struct {
		name       string
		percentile uint8
		bounds     observations.Bounds
	}{
		{"first", 1, observations.Bounds{Count: 100, Lower: 2, Upper: 4}},
		{"p95", 95, observations.Bounds{Count: 100, Lower: 2, Upper: 4}},
		{"maximum", 100, observations.Bounds{Count: 100, Lower: 8, Upper: 16}},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Act
			bounds, known := s.histogram.Quantile(tc.percentile)

			// Assert
			s.True(known)
			s.Equal(tc.bounds, bounds)
		})
	}
}
