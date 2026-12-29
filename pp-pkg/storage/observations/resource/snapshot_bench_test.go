package resource

import (
	"context"
	"testing"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
)

// BenchmarkResourceSnapshot measures uncached process probing, independently of the metrics export cache.
func BenchmarkResourceSnapshot(b *testing.B) {
	clock := clockwork.NewRealClock()
	observer := NewObservations(clock, appender.NewObservations(clock), func(context.Context) (Head, error) {
		return Head{CreatedAt: clock.Now()}, nil
	}, ReadProcess)
	snapshot := observer.Snapshot(b.Context())
	require.NoError(b, snapshot.Err())
	b.ReportAllocs()

	for b.Loop() {
		snapshot = observer.Snapshot(b.Context())
		if err := snapshot.Err(); err != nil {
			b.Fatal(err)
		}
	}

	b.ReportMetric(float64(snapshot.Process().RSSBytes), "rss-bytes")
}
