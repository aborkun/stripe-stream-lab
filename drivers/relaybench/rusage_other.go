// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !unix && !windows

package main

import "time"

func processCPUTimeSplit() (user, sys time.Duration, ok bool, err error) {
	return 0, 0, false, nil
}
