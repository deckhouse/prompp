package services_test

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/storage/head/services"
)

func TestRotationBudget(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name                string
		adjust              func(*services.RotationBudget, *services.RotationCapacity)
		expectedProbeError  error
		expectedReturnError error
	}{
		{name: "probe and return fit exactly"},
		{
			name: "return only needs its increment from live capacity",
			adjust: func(_ *services.RotationBudget, c *services.RotationCapacity) {
				c.RSSBytes += 2
				c.MemoryAvailableBytes -= 2
				c.OpenFDs += 2
				c.WALAvailableBytes -= 2
				c.Backlog++
			},
			expectedProbeError: services.ErrRotationBudget,
		},
		{
			name: "zero permitted backlog leaves no room for retirement",
			adjust: func(b *services.RotationBudget, _ *services.RotationCapacity) {
				b.MaxBacklog = 0
			},
			expectedProbeError:  services.ErrRotationBudget,
			expectedReturnError: services.ErrRotationBudget,
		},
		{
			name: "backlog projection must not wrap",
			adjust: func(b *services.RotationBudget, c *services.RotationCapacity) {
				b.MaxBacklog = math.MaxInt
				c.Backlog = math.MaxInt
			},
			expectedProbeError:  services.ErrRotationBudget,
			expectedReturnError: services.ErrRotationBudget,
		},
		{
			name: "negative live backlog is unavailable",
			adjust: func(_ *services.RotationBudget, c *services.RotationCapacity) {
				c.Backlog = -1
			},
			expectedProbeError:  services.ErrRotationBudget,
			expectedReturnError: services.ErrRotationBudget,
		},
		{
			name: "negative backlog limit is invalid",
			adjust: func(b *services.RotationBudget, _ *services.RotationCapacity) {
				b.MaxBacklog = -1
			},
			expectedProbeError:  services.ErrRotationBudget,
			expectedReturnError: services.ErrRotationBudget,
		},
		{
			name: "probe needs two backlog slots despite sufficient resources",
			adjust: func(_ *services.RotationBudget, c *services.RotationCapacity) {
				c.Backlog++
			},
			expectedProbeError: services.ErrRotationBudget,
		},
		{
			name: "rss and available memory are independent constraints",
			adjust: func(_ *services.RotationBudget, c *services.RotationCapacity) {
				c.MemoryAvailableBytes--
			},
			expectedProbeError: services.ErrRotationBudget,
		},
		{
			name: "rss projection exceeds the limit despite available memory",
			adjust: func(_ *services.RotationBudget, c *services.RotationCapacity) {
				c.RSSBytes++
			},
			expectedProbeError: services.ErrRotationBudget,
		},
		{
			name: "rss projection must not wrap",
			adjust: func(b *services.RotationBudget, c *services.RotationCapacity) {
				b.MaxRSSBytes = math.MaxUint64
				c.MemoryAvailableBytes = math.MaxUint64
				c.RSSBytes = math.MaxUint64 - b.Return.MemoryBytes
			},
			expectedProbeError: services.ErrRotationBudget,
		},
		{
			name: "summed memory increments must not wrap",
			adjust: func(b *services.RotationBudget, c *services.RotationCapacity) {
				b.Probe.MemoryBytes = math.MaxUint64
				b.MaxRSSBytes = math.MaxUint64
				c.MemoryAvailableBytes = math.MaxUint64
			},
			expectedProbeError: services.ErrRotationBudget,
		},
		{
			name: "summed file descriptor increments must not wrap",
			adjust: func(b *services.RotationBudget, c *services.RotationCapacity) {
				b.Probe.FDs = math.MaxUint64
				c.MaxFDs = math.MaxUint64
			},
			expectedProbeError: services.ErrRotationBudget,
		},
		{
			name: "live file descriptors over their limit must not underflow",
			adjust: func(_ *services.RotationBudget, c *services.RotationCapacity) {
				c.OpenFDs = c.MaxFDs + 1
			},
			expectedProbeError:  services.ErrRotationBudget,
			expectedReturnError: services.ErrRotationBudget,
		},
		{
			name: "summed wal increments must not wrap",
			adjust: func(b *services.RotationBudget, c *services.RotationCapacity) {
				b.Probe.WALBytes = math.MaxUint64
				c.WALAvailableBytes = math.MaxUint64
			},
			expectedProbeError: services.ErrRotationBudget,
		},
		{
			name: "wal space can be insufficient even for return",
			adjust: func(b *services.RotationBudget, c *services.RotationCapacity) {
				c.WALAvailableBytes = b.Return.WALBytes - 1
			},
			expectedProbeError:  services.ErrRotationBudget,
			expectedReturnError: services.ErrRotationBudget,
		},
		{
			name: "missing probe increment does not affect return",
			adjust: func(b *services.RotationBudget, _ *services.RotationCapacity) {
				b.Probe.WALBytes = 0
			},
			expectedProbeError: services.ErrRotationBudget,
		},
		{
			name: "missing return increment rejects both stages",
			adjust: func(b *services.RotationBudget, _ *services.RotationCapacity) {
				b.Return.FDs = 0
			},
			expectedProbeError:  services.ErrRotationBudget,
			expectedReturnError: services.ErrRotationBudget,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Arrange
			budget := services.RotationBudget{
				Probe:       services.RotationResources{MemoryBytes: 2, FDs: 2, WALBytes: 2},
				Return:      services.RotationResources{MemoryBytes: 3, FDs: 3, WALBytes: 3},
				MaxRSSBytes: 100,
				MaxBacklog:  2,
			}
			capacity := services.RotationCapacity{
				RSSBytes:             95,
				MemoryAvailableBytes: 5,
				OpenFDs:              5,
				MaxFDs:               10,
				WALAvailableBytes:    5,
			}
			if tt.adjust != nil {
				tt.adjust(&budget, &capacity)
			}

			// Act
			probeErr := budget.CheckProbe(&capacity)
			returnErr := budget.CheckReturn(&capacity)

			// Assert
			require.ErrorIs(t, probeErr, tt.expectedProbeError)
			require.ErrorIs(t, returnErr, tt.expectedReturnError)
		})
	}
}

func TestRotationBudgetRejectsMissingInputs(t *testing.T) {
	t.Parallel()

	// Arrange
	var budget *services.RotationBudget
	valid := &services.RotationBudget{
		Probe:       services.RotationResources{MemoryBytes: 1, FDs: 1, WALBytes: 1},
		Return:      services.RotationResources{MemoryBytes: 1, FDs: 1, WALBytes: 1},
		MaxRSSBytes: 2,
		MaxBacklog:  2,
	}

	// Act
	missingBudgetErr := budget.CheckProbe(&services.RotationCapacity{})
	missingCapacityErr := valid.CheckReturn(nil)

	// Assert
	require.ErrorIs(t, missingBudgetErr, services.ErrRotationBudget)
	require.ErrorIs(t, missingCapacityErr, services.ErrRotationBudget)
}
