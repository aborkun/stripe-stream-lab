// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build windows

package main

import (
	"syscall"
	"time"
)

func processCPUTimeSplit() (user, sys time.Duration, ok bool, err error) {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, 0, false, err
	}
	var creation, exit, kernel, userT syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &userT); err != nil {
		return 0, 0, false, err
	}
	return time.Duration(userT.Nanoseconds()), time.Duration(kernel.Nanoseconds()), true, nil
}
