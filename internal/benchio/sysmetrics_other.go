// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux

package benchio

// ReadUDPSnmp returns zero counters and false on non-Linux platforms.
func ReadUDPSnmp() (UDPSnmp, bool) {
	return UDPSnmp{}, false
}

// ReadCPUStat returns zero counters and false on non-Linux platforms.
func ReadCPUStat() (CPUStat, bool) {
	return CPUStat{}, false
}

// PinCPU is a no-op when core < 0 and returns ErrAffinityUnsupported otherwise.
func PinCPU(core int) error {
	if core < 0 {
		return nil
	}
	return ErrAffinityUnsupported
}
