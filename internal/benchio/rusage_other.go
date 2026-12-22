// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !unix && !windows

package benchio

import "time"

// ProcessCPUTime returns 0 on unsupported platforms.
func ProcessCPUTime() (time.Duration, error) {
	return 0, nil
}

// ProcessCPUTimeSplit returns (0, 0, nil) on unsupported platforms.
func ProcessCPUTimeSplit() (time.Duration, time.Duration, error) {
	return 0, 0, nil
}
