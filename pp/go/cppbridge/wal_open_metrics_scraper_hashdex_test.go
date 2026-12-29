package cppbridge_test

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
)

type OpenMetricsScraperHashdexSuite struct {
	suite.Suite
	hasdex *cppbridge.WALOpenMetricsScraperHashdex
}

func TestOpenMetricsScraperHashdexSuite(t *testing.T) {
	suite.Run(t, new(OpenMetricsScraperHashdexSuite))
}

func (s *OpenMetricsScraperHashdexSuite) SetupTest() {
	s.hasdex = cppbridge.NewOpenMetricsScraperHashdex()
}

func (s *OpenMetricsScraperHashdexSuite) TestInputSizeOnReuse() {
	s.Equal(uint32(0), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 0, Samples: 0}, s.hasdex.InputSize())

	_, err := s.hasdex.Parse([]byte("first 1\nfirst 2\n# EOF\n"), 1)
	s.Require().NoError(err)
	s.Equal(uint32(2), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 2, Samples: 2}, s.hasdex.InputSize())

	_, err = s.hasdex.Parse([]byte("third 3\n# EOF\n"), 1)
	s.Require().NoError(err)
	s.Equal(uint32(1), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 1, Samples: 1}, s.hasdex.InputSize())

	_, err = s.hasdex.Parse([]byte("\xff"), 1)
	s.Require().ErrorIs(err, cppbridge.ErrScraperInvalidUtf8)
	s.Equal(uint32(0), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 0, Samples: 0}, s.hasdex.InputSize())

	_, err = s.hasdex.Parse([]byte("retained 1\nmetric{job=\"api\",job=\"other\"} 1\n# EOF\n"), 1)
	s.Require().ErrorIs(err, cppbridge.ErrScraperDuplicateLabelName)
	s.Equal(cppbridge.HashdexSize{Series: 1, Samples: 1}, s.hasdex.InputSize())

	_, err = s.hasdex.Parse([]byte("fourth 4\n# EOF\n"), 1)
	s.Require().NoError(err)
	s.Equal(uint32(1), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 1, Samples: 1}, s.hasdex.InputSize())

	_, err = s.hasdex.Parse([]byte("# EOF\n"), 1)
	s.Require().NoError(err)
	s.Equal(uint32(0), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 0, Samples: 0}, s.hasdex.InputSize())
}

func (s *OpenMetricsScraperHashdexSuite) TestParseOk() {
	// Arrange
	input := `# HELP go_gc_duration_seconds A summary of the GC invocation durations.
# TYPE go_gc_duration_seconds summary
# UNIT go_gc_duration_seconds seconds
go_gc_duration_seconds{quantile="0"} 4.9351e-05
go_gc_duration_seconds{quantile="0.25"} 7.424100000000001e-05
go_gc_duration_seconds{quantile="0.5",a="b"} 8.3835e-05
# HELP nohelp1 
# HELP help2 escape \ \n \\ \" \x chars
# UNIT nounit 
go_gc_duration_seconds{quantile="1.0",a="b"} 8.3835e-05
go_gc_duration_seconds_count 99
some:aggregate:rate5m{a_b="c"} 1
# HELP go_goroutines Number of goroutines that currently exist.
# TYPE go_goroutines gauge
go_goroutines 33 123.123
# TYPE hh histogram
hh_bucket{le="+Inf"} 1
# TYPE gh gaugehistogram
gh_bucket{le="+Inf"} 1
# TYPE hhh histogram
hhh_bucket{le="+Inf"} 1 # {id="histogram-bucket-test"} 4
hhh_count 1 # {id="histogram-count-test"} 4
# TYPE ggh gaugehistogram
ggh_bucket{le="+Inf"} 1 # {id="gaugehistogram-bucket-test",xx="yy"} 4 123.123
ggh_count 1 # {id="gaugehistogram-count-test",xx="yy"} 4 123.123
# TYPE smr_seconds summary
smr_seconds_count 2.0 # {id="summary-count-test"} 1 123.321
smr_seconds_sum 42.0 # {id="summary-sum-test"} 1 123.321
# TYPE ii info
ii{foo="bar"} 1
# TYPE ss stateset
ss{ss="foo"} 1
ss{ss="bar"} 0
ss{A="a"} 0
# TYPE un unknown
_metric_starting_with_underscore 1
testmetric{_label_starting_with_underscore="foo"} 1
testmetric{label="\"bar\""} 1
# TYPE foo counter
foo_total 17.0 1520879607.789 # {id="counter-test"} 5`

	input += "\n# HELP metric foo\x00bar"
	input += "\nnull_byte_metric{a=\"abc\x00\"} 1"
	input += "\n# EOF\n"

	// Act
	scraped, err := s.hasdex.Parse([]byte(input), -1)
	expectedMetadata := []cppbridge.WALScraperHashdexMetadata{
		{MetricName: "go_gc_duration_seconds", Text: "A summary of the GC invocation durations.", Type: cppbridge.HashdexMetadataHelp},
		{MetricName: "go_gc_duration_seconds", Text: "summary", Type: cppbridge.HashdexMetadataType},
		{MetricName: "go_gc_duration_seconds", Text: "seconds", Type: cppbridge.HashdexMetadataUnit},
		{MetricName: "nohelp1", Text: "", Type: cppbridge.HashdexMetadataHelp},
		{MetricName: "help2", Text: `escape \ \n \\ \" \x chars`, Type: cppbridge.HashdexMetadataHelp},
		{MetricName: "nounit", Text: "", Type: cppbridge.HashdexMetadataUnit},
		{MetricName: "go_goroutines", Text: "Number of goroutines that currently exist.", Type: cppbridge.HashdexMetadataHelp},
		{MetricName: "go_goroutines", Text: "gauge", Type: cppbridge.HashdexMetadataType},
		{MetricName: "hh", Text: "histogram", Type: cppbridge.HashdexMetadataType},
		{MetricName: "gh", Text: "gaugehistogram", Type: cppbridge.HashdexMetadataType},
		{MetricName: "hhh", Text: "histogram", Type: cppbridge.HashdexMetadataType},
		{MetricName: "ggh", Text: "gaugehistogram", Type: cppbridge.HashdexMetadataType},
		{MetricName: "smr_seconds", Text: "summary", Type: cppbridge.HashdexMetadataType},
		{MetricName: "ii", Text: "info", Type: cppbridge.HashdexMetadataType},
		{MetricName: "ss", Text: "stateset", Type: cppbridge.HashdexMetadataType},
		{MetricName: "un", Text: "unknown", Type: cppbridge.HashdexMetadataType},
		{MetricName: "foo", Text: "counter", Type: cppbridge.HashdexMetadataType},
		{MetricName: "metric", Text: "foo\x00bar", Type: cppbridge.HashdexMetadataHelp},
	}
	actualMetadata := make([]cppbridge.WALScraperHashdexMetadata, 0, len(expectedMetadata))
	s.hasdex.RangeMetadata(func(md cppbridge.WALScraperHashdexMetadata) bool {
		actualMetadata = append(actualMetadata, md)
		return true
	})

	// Assert
	s.Require().NoError(err)
	s.Equal(uint32(24), scraped)
	s.Equal(expectedMetadata, actualMetadata)
}

// parseWithTrailingBytes parses body from a backing array whose spare capacity is filled with
// trailing, so a read past the end of the body sees a known byte.
func (s *OpenMetricsScraperHashdexSuite) parseWithTrailingBytes(body string, trailing byte) (uint32, error) {
	backing := make([]byte, len(body), len(body)+64)
	copy(backing, body)
	spare := backing[len(body):cap(backing)]
	for i := range spare {
		spare[i] = trailing
	}

	hashdex := cppbridge.NewOpenMetricsScraperHashdex()
	scraped, err := hashdex.Parse(backing[:len(body):len(body)], -1)
	runtime.KeepAlive(hashdex)

	return scraped, err
}

func (s *OpenMetricsScraperHashdexSuite) TestParseTruncatedBodyDoesNotDependOnTrailingBytes() {
	// Arrange
	const body = "metric 1\n# TYPE"

	// Act
	_, errZero := s.parseWithTrailingBytes(body, 0)
	_, errSpace := s.parseWithTrailingBytes(body, ' ')
	_, errNewline := s.parseWithTrailingBytes(body, '\n')
	_, errLetter := s.parseWithTrailingBytes(body, 'x')

	// Assert
	s.Require().ErrorIs(errZero, cppbridge.ErrScraperParseUnexpectedToken)
	s.Require().ErrorIs(errSpace, cppbridge.ErrScraperParseUnexpectedToken)
	s.Require().ErrorIs(errNewline, cppbridge.ErrScraperParseUnexpectedToken)
	s.Require().ErrorIs(errLetter, cppbridge.ErrScraperParseUnexpectedToken)
}

func (s *OpenMetricsScraperHashdexSuite) TestParseEOFWordWithoutNewline() {
	// Arrange
	const body = "metric 1\n# EOF"

	// Act
	scraped, err := s.parseWithTrailingBytes(body, 'x')

	// Assert
	s.Require().NoError(err)
	s.Equal(uint32(1), scraped)
}

func (s *OpenMetricsScraperHashdexSuite) TestParseInvalidUtf8DiscardsPreviousParse() {
	// Arrange
	previousScraped, err := s.hasdex.Parse([]byte("# HELP metric help text\nmetric 1\n# EOF\n"), -1)
	s.Require().NoError(err)
	s.Require().Equal(uint32(1), previousScraped)
	input := []byte("metric{label=\"\xff\"} 1\n# EOF\n")

	// Act
	scraped, err := s.hasdex.Parse(input, -1)
	var actualMetadata []cppbridge.WALScraperHashdexMetadata
	s.hasdex.RangeMetadata(func(md cppbridge.WALScraperHashdexMetadata) bool {
		actualMetadata = append(actualMetadata, md)
		return true
	})

	// Assert
	s.Require().ErrorIs(err, cppbridge.ErrScraperInvalidUtf8)
	s.Equal(uint32(0), scraped)
	s.Empty(actualMetadata)
}

func (s *OpenMetricsScraperHashdexSuite) TestRejectsDuplicateLabelNames() {
	input := []byte("metric{job=\"api\",job=\"other\"} 1\n# EOF\n")

	scraped, err := s.hasdex.Parse(input, -1)

	s.Require().ErrorIs(err, cppbridge.ErrScraperDuplicateLabelName)
	s.Equal(uint32(0), scraped)
}

func (s *OpenMetricsScraperHashdexSuite) TestAcceptsRepeatedLabelNameWithEmptyValue() {
	input := []byte("metric{job=\"\",job=\"api\"} 1\n# EOF\n")

	scraped, err := s.hasdex.Parse(input, -1)

	s.Require().NoError(err)
	s.Equal(uint32(1), scraped)
}
