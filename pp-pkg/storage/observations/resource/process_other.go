//go:build !linux

package resource

import "errors"

// readProcess reports that process resource sampling is unavailable on non-Linux platforms.
func readProcess() (Process, error) {
	return Process{}, errors.New("process resource sampling is only supported on Linux")
}
