package resource

import (
	"context"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
)

func TestSnapshotForwardsCancellationToTheProcessProbe(t *testing.T) {
	// Arrange
	clock := clockwork.NewFakeClockAt(time.Unix(0, 0))
	observer := NewObservations(clock, appender.NewObservations(clock), func(context.Context) (Head, error) {
		return Head{CreatedAt: clock.Now()}, nil
	}, ReadProcess)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// Act
	snapshot := observer.Snapshot(ctx)

	// Assert
	require.ErrorIs(t, snapshot.Err(), context.Canceled)
}
