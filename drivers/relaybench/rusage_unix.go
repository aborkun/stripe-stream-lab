// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build unix

package main

import (
	"syscall"
	"time"
)

func processCPUTimeSplit() (user, sys time.Duration, ok bool, err error) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0, 0, false, err
	}
	user = time.Duration(ru.Utime.Sec)*time.Second + time.Duration(ru.Utime.Usec)*time.Microsecond
	sys = time.Duration(ru.Stime.Sec)*time.Second + time.Duration(ru.Stime.Usec)*time.Microsecond
	return user, sys, true, nil
}
