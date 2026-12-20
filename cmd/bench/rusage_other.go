// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !unix && !windows

package main

import "time"

func processCPUTime() (time.Duration, error) {
	return 0, nil
}

func processCPUTimeSplit() (time.Duration, time.Duration, error) {
	return 0, 0, nil
}
