// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux

package main

import (
	"net"

	"golang.org/x/sys/unix"
)

// probeClientSORcvBufBytes mirrors upstream relay's Linux UDP socket buffer
// allocation (SO_RCVBUFFORCE for 8 MiB falling back to SetReadBuffer step-down)
// and reads back the resulting kernel SO_RCVBUF size. On Linux without
// CAP_NET_ADMIN, values below 2 MiB trigger relay's readInTime GOMAXPROCS(1->2)
// lift on v313+.
func probeClientSORcvBufBytes() *int {
	const wantBuf = 8 << 20
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return nil
	}
	defer c.Close()

	var forced bool
	if rc, err := c.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) {
			forced = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUFFORCE, wantBuf) == nil
		})
	}
	if !forced {
		for _, sz := range []int{wantBuf, 4 << 20, 2 << 20, 1 << 20, 512 << 10, 256 << 10} {
			if c.SetReadBuffer(sz) == nil {
				break
			}
		}
	}

	var got int
	var gotErr error
	rc, err := c.SyscallConn()
	if err != nil {
		return nil
	}
	if err := rc.Control(func(fd uintptr) {
		got, gotErr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF)
	}); err != nil || gotErr != nil || got <= 0 {
		return nil
	}
	return intPtr(got)
}
