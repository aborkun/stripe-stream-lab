// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && (amd64 || arm64)

package benchio

import (
	"fmt"
	"net"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	DefaultSendMmsg = true
	sendmmsgChunk   = 64
)

// mmsghdr matches Linux struct mmsghdr on 64-bit little-endian architectures (amd64, arm64).
type mmsghdr struct {
	Hdr unix.Msghdr
	Len uint32
	_   uint32
}

// MMSGSender batches UDP datagram transmissions via Linux sendmmsg(2).
type MMSGSender struct {
	raw     syscall.RawConn
	mu      sync.Mutex
	msgs    [sendmmsgChunk]mmsghdr
	iovs    [sendmmsgChunk]unix.Iovec
	sa      unix.RawSockaddrInet4
	counts  *BatchCounters
	writeFn func(uintptr) bool
	off     int
	n       int
	sendErr error
}

// NewMMSGSender initializes a reusable zero-alloc sendmmsg sender for sk.
func NewMMSGSender(sk *net.UDPConn, counts *BatchCounters) (*MMSGSender, error) {
	raw, err := sk.SyscallConn()
	if err != nil {
		return nil, err
	}
	s := &MMSGSender{raw: raw, counts: counts}
	s.sa.Family = unix.AF_INET
	for i := range s.msgs {
		s.msgs[i].Hdr.Iov = &s.iovs[i]
		s.msgs[i].Hdr.SetIovlen(1)
	}
	s.writeFn = s.writeLocked
	return s, nil
}

func (s *MMSGSender) writeLocked(fd uintptr) bool {
	for s.off < s.n {
		r1, _, errno := unix.Syscall6(
			unix.SYS_SENDMMSG,
			fd,
			uintptr(unsafe.Pointer(&s.msgs[s.off])),
			uintptr(s.n-s.off),
			0,
			0,
			0,
		)
		if errno == unix.EINTR {
			continue
		}
		if errno == unix.EAGAIN || errno == unix.EWOULDBLOCK {
			return false
		}
		if errno != 0 {
			s.sendErr = errno
			return true
		}
		sent := int(r1)
		if s.counts != nil {
			s.counts.BatchSyscalls.Add(1)
		}
		if sent <= 0 {
			s.sendErr = syscall.EIO
			return true
		}
		if sent < s.n-s.off && s.counts != nil {
			s.counts.ShortWrites.Add(1)
		}
		s.off += sent
	}
	return true
}

func htons(v uint16) uint16 {
	return (v >> 8) | (v << 8)
}

var zeroByte byte

// SendBatch transmits ps in sendmmsg chunks of up to 64 datagrams.
func (s *MMSGSender) SendBatch(ps [][]byte, peer *net.UDPAddr) error {
	if len(ps) == 0 {
		return nil
	}
	if s.counts != nil {
		s.counts.BatchCalls.Add(1)
		s.counts.BatchPkts.Add(int64(len(ps)))
	}
	return s.sendChunks(ps, peer)
}

func (s *MMSGSender) sendChunks(ps [][]byte, peer *net.UDPAddr) error {
	if len(ps) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var namePtr *byte
	var nameLen uint32
	if peer != nil {
		ip4 := peer.IP.To4()
		if ip4 == nil {
			return fmt.Errorf("sendmmsg: non-IPv4 peer %v", peer.IP)
		}
		s.sa.Family = unix.AF_INET
		s.sa.Port = htons(uint16(peer.Port))
		copy(s.sa.Addr[:], ip4)
		namePtr = (*byte)(unsafe.Pointer(&s.sa))
		nameLen = unix.SizeofSockaddrInet4
	}

	for len(ps) > 0 {
		n := len(ps)
		if n > sendmmsgChunk {
			n = sendmmsgChunk
		}
		chunk := ps[:n]
		for i, p := range chunk {
			if len(p) == 0 {
				s.iovs[i].Base = &zeroByte
			} else {
				s.iovs[i].Base = unsafe.SliceData(p)
			}
			s.iovs[i].SetLen(len(p))
			s.msgs[i].Hdr.Name = namePtr
			s.msgs[i].Hdr.Namelen = nameLen
			s.msgs[i].Hdr.Flags = 0
			s.msgs[i].Len = 0
		}

		s.off = 0
		s.n = n
		s.sendErr = nil
		err := s.raw.Write(s.writeFn)
		sendErr := s.sendErr
		runtime.KeepAlive(chunk)
		runtime.KeepAlive(s)
		if err != nil {
			return err
		}
		if sendErr != nil {
			return sendErr
		}
		ps = ps[n:]
	}
	return nil
}
