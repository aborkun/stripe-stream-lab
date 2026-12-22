// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux

package benchio

import (
	"os"

	"golang.org/x/sys/unix"
)

// ReadUDPSnmp reads UDP error/packet counters from /proc/net/snmp.
func ReadUDPSnmp() (UDPSnmp, bool) {
	f, err := os.Open("/proc/net/snmp")
	if err != nil {
		return UDPSnmp{}, false
	}
	defer f.Close()
	s, err := ParseUDPSnmp(f)
	if err != nil {
		return UDPSnmp{}, false
	}
	return s, true
}

// ReadCPUStat reads aggregate CPU counters (including steal ticks) from /proc/stat.
func ReadCPUStat() (CPUStat, bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return CPUStat{}, false
	}
	defer f.Close()
	s, err := ParseCPUStat(f)
	if err != nil {
		return CPUStat{}, false
	}
	return s, true
}

// PinCPU pins the calling process/thread to a single logical CPU core when core >= 0.
func PinCPU(core int) error {
	if core < 0 {
		return nil
	}
	var set unix.CPUSet
	set.Zero()
	set.Set(core)
	return unix.SchedSetaffinity(0, &set)
}
