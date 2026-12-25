//go:build !linux

package storage

import (
	"context"
	"fmt"

	"github.com/prometheus/prometheus/pp/go/storage/head/services"
)

// NewRotationCapacityReader fails closed where live capacity sampling is unsupported.
func NewRotationCapacityReader(string, func() int) services.RotationCapacityReader {
	return func(context.Context) (services.RotationCapacity, error) {
		return services.RotationCapacity{}, fmt.Errorf("%w: live capacity sampling requires linux", services.ErrRotationBudget)
	}
}
