// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && (amd64 || arm64)

package benchio

import (
	"errors"
	"fmt"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	DefaultGSO  = false
	maxGSOSegs  = 44
	maxGSOBytes = 65507 // IPv4 max UDP payload (65535 - 20 IP - 8 UDP)
)

// GSOSender coalesces compatible UDP packet runs using Linux UDP_SEGMENT (GSO)
// with zero-loss permanent fallback to MMSGSender when unsupported.
type GSOSender struct {
	sk       *net.UDPConn
	raw      syscall.RawConn
	mmsg     *MMSGSender
	counts   *BatchCounters
	disabled atomic.Bool

	mu      sync.Mutex
	buf     [64 << 10]byte
	oob     [32]byte // >= unix.CmsgSpace(2) (24 bytes on 64-bit Linux)
	oobLen  int
	cmsgOff int
	sa      unix.SockaddrInet4
	toAddr  unix.Sockaddr // pre-boxed interface for &sa (0 allocs/batch)

	payload   []byte
	oobSlice  []byte
	to        unix.Sockaddr
	sendErr   error
	writeFn   func(uintptr) bool
	sendMsgFn func(fd int, p, oob []byte, to unix.Sockaddr, flags int) (int, error)
}

// NewGSOSender initializes a reusable zero-alloc UDP_SEGMENT sender for sk.
func NewGSOSender(sk *net.UDPConn, mmsg *MMSGSender, counts *BatchCounters) (*GSOSender, error) {
	raw, err := sk.SyscallConn()
	if err != nil {
		return nil, err
	}
	if mmsg == nil {
		mmsg, err = NewMMSGSender(sk, counts)
		if err != nil {
			return nil, err
		}
	}
	oobLen := unix.CmsgSpace(2)
	cmsgOff := unix.CmsgLen(0)
	s := &GSOSender{
		sk:      sk,
		raw:     raw,
		mmsg:    mmsg,
		counts:  counts,
		oobLen:  oobLen,
		cmsgOff: cmsgOff,
	}
	if oobLen > len(s.oob) || cmsgOff+2 > oobLen {
		return nil, fmt.Errorf("gso: unexpected cmsg layout space=%d off=%d", oobLen, cmsgOff)
	}
	hdr := (*unix.Cmsghdr)(unsafe.Pointer(&s.oob[0]))
	hdr.Level = unix.SOL_UDP
	hdr.Type = unix.UDP_SEGMENT
	hdr.SetLen(unix.CmsgLen(2))
	s.oobSlice = s.oob[:oobLen]
	s.toAddr = &s.sa
	s.writeFn = s.writeLocked
	return s, nil
}

func isGSOFallbackErr(err error) bool {
	return errors.Is(err, unix.EIO) ||
		errors.Is(err, unix.EINVAL) ||
		errors.Is(err, unix.ENOPROTOOPT) ||
		errors.Is(err, unix.EMSGSIZE) ||
		errors.Is(err, unix.EPERM)
}

func (s *GSOSender) writeLocked(fd uintptr) bool {
	for {
		var (
			n   int
			err error
		)
		if s.sendMsgFn != nil {
			n, err = s.sendMsgFn(int(fd), s.payload, s.oobSlice, s.to, 0)
		} else {
			n, err = unix.SendmsgN(int(fd), s.payload, s.oobSlice, s.to, 0)
		}
		if err == unix.EINTR {
			continue
		}
		if err == unix.EAGAIN || err == unix.EWOULDBLOCK {
			return false
		}
		if err == nil && n != len(s.payload) {
			err = unix.EIO
		}
		s.sendErr = err
		return true
	}
}

func (s *GSOSender) sendGSORunLocked(payload []byte, segSize uint16) error {
	*(*uint16)(unsafe.Pointer(&s.oob[s.cmsgOff])) = segSize
	s.payload = payload
	s.sendErr = nil
	err := s.raw.Write(s.writeFn)
	sendErr := s.sendErr
	runtime.KeepAlive(s)
	if err != nil {
		return err
	}
	return sendErr
}

// SendBatch transmits ps using UDP_SEGMENT GSO where eligible and sendmmsg otherwise.
func (s *GSOSender) SendBatch(ps [][]byte, peer *net.UDPAddr) error {
	if len(ps) == 0 {
		return nil
	}
	if s.counts != nil {
		s.counts.BatchCalls.Add(1)
		s.counts.BatchPkts.Add(int64(len(ps)))
	}
	if s.disabled.Load() {
		return s.mmsg.sendChunks(ps, peer)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.disabled.Load() {
		return s.mmsg.sendChunks(ps, peer)
	}

	if peer != nil {
		ip4 := peer.IP.To4()
		if ip4 == nil {
			return fmt.Errorf("gso: non-IPv4 peer %v", peer.IP)
		}
		s.sa.Port = peer.Port
		copy(s.sa.Addr[:], ip4)
		s.to = s.toAddr
	} else {
		s.to = nil
	}

	plainStart := -1
	for i := 0; i < len(ps); {
		segSize := len(ps[i])
		end := i + 1
		if segSize > 0 && segSize <= maxGSOBytes {
			maxBytes := maxGSOSegs * segSize
			if maxBytes > maxGSOBytes {
				maxBytes = maxGSOBytes
			}
			total := segSize
			for end < len(ps) && end-i < maxGSOSegs {
				n := len(ps[end])
				if n == 0 || n > segSize || total+n > maxBytes {
					break
				}
				total += n
				end++
				if n < segSize {
					// Linux UDP_SEGMENT allows at most one shorter trailing segment.
					break
				}
			}
		}
		if end-i < 2 {
			if plainStart < 0 {
				plainStart = i
			}
			i = end
			continue
		}
		if plainStart >= 0 {
			if err := s.mmsg.sendChunks(ps[plainStart:i], peer); err != nil {
				return err
			}
			plainStart = -1
		}

		off := 0
		for _, p := range ps[i:end] {
			off += copy(s.buf[off:], p)
		}
		if err := s.sendGSORunLocked(s.buf[:off], uint16(segSize)); err != nil {
			if isGSOFallbackErr(err) {
				s.disabled.Store(true)
				if s.counts != nil {
					s.counts.GSOFallbacks.Add(1)
				}
				return s.mmsg.sendChunks(ps[i:], peer)
			}
			return err
		}
		if s.counts != nil {
			s.counts.BatchSyscalls.Add(1)
			s.counts.GSOBatches.Add(1)
			s.counts.GSOPkts.Add(int64(end - i))
		}
		i = end
	}

	if plainStart >= 0 {
		return s.mmsg.sendChunks(ps[plainStart:], peer)
	}
	return nil
}
