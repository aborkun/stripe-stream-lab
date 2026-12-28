// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build unix && !linux

package main

import (
	"net"
	"syscall"
)

func probeClientSORcvBufBytes() *int {
	const wantBuf = 8 << 20
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return nil
	}
	defer c.Close()

	for _, sz := range []int{wantBuf, 4 << 20, 2 << 20, 1 << 20, 512 << 10, 256 << 10} {
		if c.SetReadBuffer(sz) == nil {
			break
		}
	}

	var got int
	var gotErr error
	rc, err := c.SyscallConn()
	if err != nil {
		return nil
	}
	if err := rc.Control(func(fd uintptr) {
		got, gotErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
	}); err != nil || gotErr != nil || got <= 0 {
		return nil
	}
	return intPtr(got)
}
