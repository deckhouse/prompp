//go:build !linux

package resource

import (
	"context"
	"errors"
)

// ReadProcess reports that process resource sampling is unavailable on non-Linux platforms.
func ReadProcess(context.Context) (Process, error) {
	return Process{}, errors.New("process resource sampling is only supported on Linux")
}
