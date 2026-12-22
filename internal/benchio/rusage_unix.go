// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build unix

package benchio

import (
	"time"

	"golang.org/x/sys/unix"
)

// ProcessCPUTime returns total process user+sys CPU time.
func ProcessCPUTime() (time.Duration, error) {
	u, s, err := ProcessCPUTimeSplit()
	return u + s, err
}

// ProcessCPUTimeSplit returns process user and system CPU time via getrusage(2).
func ProcessCPUTimeSplit() (user, sys time.Duration, err error) {
	var ru unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &ru); err != nil {
		return 0, 0, err
	}
	user = time.Duration(ru.Utime.Sec)*time.Second + time.Duration(ru.Utime.Usec)*time.Microsecond
	sys = time.Duration(ru.Stime.Sec)*time.Second + time.Duration(ru.Stime.Usec)*time.Microsecond
	return user, sys, nil
}
