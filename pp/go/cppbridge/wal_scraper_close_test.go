package cppbridge

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScraperHashdexClose(t *testing.T) {
	type owner interface {
		Parse([]byte, int64) (uint32, error)
		RangeMetadata(func(WALScraperHashdexMetadata) bool)
		cptr() uintptr
		Close()
	}
	for _, format := range []struct {
		name, suffix string
		newParser    func() owner
	}{
		{"prometheus", "", func() owner { return NewPrometheusScraperHashdex() }},
		{"openmetrics", "# EOF\n", func() owner { return NewOpenMetricsScraperHashdex() }},
	} {
		t.Run(format.name, func(t *testing.T) {
			for _, body := range []string{"", "g 1\n", "g{l=\"\xff\"} 1\n"} {
				h := format.newParser()
				require.NotZero(t, h.cptr())
				// A parser can still be reused until its owner closes it.
				_, err := h.Parse([]byte("# HELP g test\ng 1\n"+format.suffix), NullTimestamp)
				require.NoError(t, err)
				_, err = h.Parse([]byte(body+format.suffix), NullTimestamp)
				if body == "g{l=\"\xff\"} 1\n" {
					require.ErrorIs(t, err, ErrScraperInvalidUtf8)
				} else {
					require.NoError(t, err)
				}
				h.Close()
				require.Zero(t, h.cptr())
				switch parser := h.(type) {
				case *WALPrometheusScraperHashdex:
					require.Nil(t, parser.buffer)
				case *WALOpenMetricsScraperHashdex:
					require.Nil(t, parser.buffer)
				}
				h.Close()
				_, err = h.Parse(nil, NullTimestamp)
				require.ErrorIs(t, err, ErrScraperHashdexClosed)
				h.RangeMetadata(func(WALScraperHashdexMetadata) bool {
					t.Fatal("metadata escaped a closed scrape")
					return false
				})
			}
		})
	}
	// The constructors also register finalizers for legacy callers. A closed
	// owner must no longer schedule destruction of its old native pointer.
	runtime.GC()
}
