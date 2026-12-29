package cppbridge_test

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
)

type PrometheusScraperHashdexSuite struct {
	suite.Suite
	hasdex *cppbridge.WALPrometheusScraperHashdex
}

func TestPrometheusScraperHashdexSuite(t *testing.T) {
	suite.Run(t, new(PrometheusScraperHashdexSuite))
}

func (s *PrometheusScraperHashdexSuite) SetupTest() {
	s.hasdex = cppbridge.NewPrometheusScraperHashdex()
}

func (s *PrometheusScraperHashdexSuite) TestParseOk() {
	// Arrange
	input := `# HELP go_gc_duration_seconds A summary of the GC invocation durations.
# 	TYPE go_gc_duration_seconds summary
go_gc_duration_seconds{quantile="0"} 4.9351e-05
go_gc_duration_seconds{quantile="0.25",} 7.424100000000001e-05
go_gc_duration_seconds{quantile="0.5",a="b"} 8.3835e-05
go_gc_duration_seconds{quantile="0.8", a="b"} 8.3835e-05
go_gc_duration_seconds{ quantile="0.9", a="b"} 8.3835e-05
# Hrandom comment starting with prefix of HELP
#
wind_speed{A="2",c="3"} 12345
# comment with escaped \n newline
# comment with escaped \ escape character
# HELP nohelp1
# HELP nohelp2
go_gc_duration_seconds{ quantile="1.0", a="b" } 8.3835e-05
go_gc_duration_seconds { quantile="1.0", a="b" } 8.3835e-05
go_gc_duration_seconds { quantile= "1.0", a= "b", } 8.3835e-05
go_gc_duration_seconds { quantile = "1.0", a = "b" } 8.3835e-05
go_gc_duration_seconds { quantile = "2.0" a = "b" } 8.3835e-05
go_gc_duration_seconds_count 99
some:aggregate:rate5m{a_b="c"}	1
# HELP go_goroutines Number of goroutines that currently exist.
# TYPE go_goroutines gauge
go_goroutines 33  	123123
_metric_starting_with_underscore 1
testmetric{_label_starting_with_underscore="foo"} 1
testmetric{label="\"bar\""} 1`
	input += "\n# HELP metric foo\x00bar"
	input += "\nnull_byte_metric{a=\"abc\x00\"} 1\n"

	// Act
	scraped, err := s.hasdex.Parse([]byte(input), -1)
	expectedMetadata := []cppbridge.WALScraperHashdexMetadata{
		{MetricName: "go_gc_duration_seconds", Text: "A summary of the GC invocation durations.", Type: cppbridge.HashdexMetadataHelp},
		{MetricName: "go_gc_duration_seconds", Text: "summary", Type: cppbridge.HashdexMetadataType},
		{MetricName: "nohelp1", Text: "", Type: cppbridge.HashdexMetadataHelp},
		{MetricName: "nohelp2", Text: "", Type: cppbridge.HashdexMetadataHelp},
		{MetricName: "go_goroutines", Text: "Number of goroutines that currently exist.", Type: cppbridge.HashdexMetadataHelp},
		{MetricName: "go_goroutines", Text: "gauge", Type: cppbridge.HashdexMetadataType},
		{MetricName: "metric", Text: "foo\x00bar", Type: cppbridge.HashdexMetadataHelp},
	}
	actualMetadata := make([]cppbridge.WALScraperHashdexMetadata, 0, len(expectedMetadata))
	s.hasdex.RangeMetadata(func(md cppbridge.WALScraperHashdexMetadata) bool {
		actualMetadata = append(actualMetadata, md)
		return true
	})

	// Assert
	s.Require().NoError(err)
	s.Equal(uint32(18), scraped)
	s.Equal(expectedMetadata, actualMetadata)
}

func (s *PrometheusScraperHashdexSuite) TestParseErrScraperParseUnexpectedToken() {
	// Arrange
	input := []byte("a{b='c'} 1\n")

	// Act
	scraped, err := s.hasdex.Parse(input, -1)

	// Assert
	s.Require().ErrorIs(err, cppbridge.ErrScraperParseUnexpectedToken)
	s.Equal(uint32(0), scraped)
}

func (s *PrometheusScraperHashdexSuite) TestParseErrScraperParseNoMetricName() {
	// Arrange
	input := []byte("{b=\"c\"} 1\n")

	// Act
	scraped, err := s.hasdex.Parse(input, -1)

	// Assert
	s.Require().ErrorIs(err, cppbridge.ErrScraperParseNoMetricName)
	s.Equal(uint32(0), scraped)
}

func (s *PrometheusScraperHashdexSuite) TestParseErrScraperInvalidUtf8() {
	// Arrange
	input := []byte("a{b=\"\x80\"} 1\n")

	// Act
	scraped, err := s.hasdex.Parse(input, -1)

	// Assert
	s.Require().ErrorIs(err, cppbridge.ErrScraperInvalidUtf8)
	s.Equal(uint32(0), scraped)
}

func (s *PrometheusScraperHashdexSuite) TestParseErrScraperParseInvalidValue() {
	// Arrange
	input := []byte("a{b=\"c\"} v\n")

	// Act
	scraped, err := s.hasdex.Parse(input, -1)

	// Assert
	s.Require().ErrorIs(err, cppbridge.ErrScraperParseInvalidValue)
	s.Equal(uint32(0), scraped)
}

func (s *PrometheusScraperHashdexSuite) TestParseErrScraperParseInvalidTimestamp() {
	// Arrange
	input := []byte("a{b=\"c\"} 1 9223372036854775808\n")

	// Act
	scraped, err := s.hasdex.Parse(input, -1)

	// Assert
	s.Require().ErrorIs(err, cppbridge.ErrScraperParseInvalidTimestamp)
	s.Equal(uint32(0), scraped)
}

func (s *PrometheusScraperHashdexSuite) TestInputSizeOnReuse() {
	s.Equal(uint32(0), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 0, Samples: 0}, s.hasdex.InputSize())

	_, err := s.hasdex.Parse([]byte("first 1\nfirst 2\n"), 1)
	s.Require().NoError(err)
	s.Equal(uint32(2), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 2, Samples: 2}, s.hasdex.InputSize())

	_, err = s.hasdex.Parse([]byte("third 3\n"), 1)
	s.Require().NoError(err)
	s.Equal(uint32(1), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 1, Samples: 1}, s.hasdex.InputSize())

	_, err = s.hasdex.Parse([]byte("\xff"), 1)
	s.Require().ErrorIs(err, cppbridge.ErrScraperInvalidUtf8)
	s.Equal(uint32(0), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 0, Samples: 0}, s.hasdex.InputSize())

	_, err = s.hasdex.Parse([]byte("retained 1\nmetric{job=\"api\",job=\"other\"} 1\n"), 1)
	s.Require().ErrorIs(err, cppbridge.ErrScraperDuplicateLabelName)
	s.Equal(cppbridge.HashdexSize{Series: 1, Samples: 1}, s.hasdex.InputSize())

	_, err = s.hasdex.Parse([]byte("fourth 4\n"), 1)
	s.Require().NoError(err)
	s.Equal(uint32(1), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 1, Samples: 1}, s.hasdex.InputSize())

	_, err = s.hasdex.Parse(nil, 1)
	s.Require().NoError(err)
	s.Equal(uint32(0), s.hasdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 0, Samples: 0}, s.hasdex.InputSize())
}

func (s *PrometheusScraperHashdexSuite) TestParseEmptyInput() {
	// Arrange
	input := []byte{}

	// Act
	scraped, err := s.hasdex.Parse(input, -1)
	var actualMetadata []cppbridge.WALScraperHashdexMetadata
	s.hasdex.RangeMetadata(func(md cppbridge.WALScraperHashdexMetadata) bool {
		actualMetadata = append(actualMetadata, md)
		return true
	})

	// Assert
	s.Require().NoError(err)
	s.Equal([]cppbridge.WALScraperHashdexMetadata(nil), actualMetadata)
	s.Equal(uint32(0), scraped)
}

// parseWithTrailingBytes parses body from a backing array whose spare capacity is filled with
// trailing, so a read past the end of the body sees a known byte.
func (s *PrometheusScraperHashdexSuite) parseWithTrailingBytes(body string, trailing byte) (uint32, error) {
	backing := make([]byte, len(body), len(body)+64)
	copy(backing, body)
	spare := backing[len(body):cap(backing)]
	for i := range spare {
		spare[i] = trailing
	}

	hashdex := cppbridge.NewPrometheusScraperHashdex()
	scraped, err := hashdex.Parse(backing[:len(body):len(body)], -1)
	runtime.KeepAlive(hashdex)

	return scraped, err
}

func (s *PrometheusScraperHashdexSuite) TestParseTruncatedBodyDoesNotDependOnTrailingBytes() {
	// Arrange
	const body = "#1010101010101010\n# TYPE"

	// Act
	scrapedZero, errZero := s.parseWithTrailingBytes(body, 0)
	scrapedSpace, errSpace := s.parseWithTrailingBytes(body, ' ')
	scrapedNewline, errNewline := s.parseWithTrailingBytes(body, '\n')
	scrapedLetter, errLetter := s.parseWithTrailingBytes(body, 'x')

	// Assert
	s.Require().NoError(errZero)
	s.Require().NoError(errSpace)
	s.Require().NoError(errNewline)
	s.Require().NoError(errLetter)
	s.Equal(uint32(0), scrapedZero)
	s.Equal(uint32(0), scrapedSpace)
	s.Equal(uint32(0), scrapedNewline)
	s.Equal(uint32(0), scrapedLetter)
}

func (s *PrometheusScraperHashdexSuite) TestParseLastLineWithoutNewline() {
	// Arrange
	const body = "metric 1 2"

	// Act
	scraped, err := s.parseWithTrailingBytes(body, 'x')

	// Assert
	s.Require().NoError(err)
	s.Equal(uint32(1), scraped)
}

func (s *PrometheusScraperHashdexSuite) TestParseInvalidUtf8DiscardsPreviousParse() {
	// Arrange
	previousScraped, err := s.hasdex.Parse([]byte("# HELP metric help text\nmetric 1\n"), -1)
	s.Require().NoError(err)
	s.Require().Equal(uint32(1), previousScraped)
	input := []byte("metric{label=\"\xff\"} 1\n")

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

func (s *PrometheusScraperHashdexSuite) TestRejectsDuplicateLabelNames() {
	input := []byte("metric{job=\"api\",job=\"other\"} 1\n")

	scraped, err := s.hasdex.Parse(input, -1)

	s.Require().ErrorIs(err, cppbridge.ErrScraperDuplicateLabelName)
	s.Equal(uint32(0), scraped)
}

func (s *PrometheusScraperHashdexSuite) TestAcceptsRepeatedLabelNameWithEmptyValue() {
	input := []byte("metric{job=\"\",job=\"api\"} 1\n")

	scraped, err := s.hasdex.Parse(input, -1)

	s.Require().NoError(err)
	s.Equal(uint32(1), scraped)
}
