// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build windows

package benchio

import (
	"time"

	"golang.org/x/sys/windows"
)

// ProcessCPUTime returns total process user+kernel CPU time.
func ProcessCPUTime() (time.Duration, error) {
	u, s, err := ProcessCPUTimeSplit()
	return u + s, err
}

// ProcessCPUTimeSplit returns process user and kernel CPU time via GetProcessTimes.
func ProcessCPUTimeSplit() (time.Duration, time.Duration, error) {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &creation, &exit, &kernel, &user); err != nil {
		return 0, 0, err
	}
	// Filetime is in 100-nanosecond intervals.
	k := time.Duration(kernel.Nanoseconds())
	u := time.Duration(user.Nanoseconds())
	return u, k, nil
}
