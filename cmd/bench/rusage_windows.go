// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build windows

package main

import (
	"time"

	"golang.org/x/sys/windows"
)

func processCPUTime() (time.Duration, error) {
	u, s, err := processCPUTimeSplit()
	return u + s, err
}

func processCPUTimeSplit() (time.Duration, time.Duration, error) {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &creation, &exit, &kernel, &user); err != nil {
		return 0, 0, err
	}
	// Filetime is in 100-nanosecond intervals.
	k := time.Duration(kernel.Nanoseconds())
	u := time.Duration(user.Nanoseconds())
	return u, k, nil
}
