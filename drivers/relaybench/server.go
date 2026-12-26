// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
)

const (
	tcpOpDownload byte = 1
	tcpOpUpload   byte = 2

	tcpReqHeaderSize    = 1 + 8 + 8 + 8 // op(1) + seed(8) + streamID(8) + reqBytes(8)
	tcpUploadReadyByte  = byte(0x01)
	tcpUploadReceiptLen = 1 + 8 + 8 // ok(1) + bytesReceived(8) + firstBadOff(8)
)

func encodeTCPRequest(op byte, seed, streamID, reqBytes uint64) [tcpReqHeaderSize]byte {
	var hdr [tcpReqHeaderSize]byte
	hdr[0] = op
	binary.BigEndian.PutUint64(hdr[1:9], seed)
	binary.BigEndian.PutUint64(hdr[9:17], streamID)
	binary.BigEndian.PutUint64(hdr[17:25], reqBytes)
	return hdr
}

func decodeTCPRequest(hdr [tcpReqHeaderSize]byte) (op byte, seed, streamID, reqBytes uint64) {
	return hdr[0],
		binary.BigEndian.Uint64(hdr[1:9]),
		binary.BigEndian.Uint64(hdr[9:17]),
		binary.BigEndian.Uint64(hdr[17:25])
}

type uploadReceipt struct {
	OK          bool
	Received    uint64
	FirstBadOff uint64
}

func encodeUploadReceipt(r uploadReceipt) [tcpUploadReceiptLen]byte {
	var b [tcpUploadReceiptLen]byte
	if r.OK {
		b[0] = 1
	}
	binary.BigEndian.PutUint64(b[1:9], r.Received)
	binary.BigEndian.PutUint64(b[9:17], r.FirstBadOff)
	return b
}

func decodeUploadReceipt(b [tcpUploadReceiptLen]byte) uploadReceipt {
	return uploadReceipt{
		OK:          b[0] == 1,
		Received:    binary.BigEndian.Uint64(b[1:9]),
		FirstBadOff: binary.BigEndian.Uint64(b[9:17]),
	}
}

// localTCPServer serves deterministic download streams and verifying upload
// sinks on a loopback ephemeral port.
type localTCPServer struct {
	ln     net.Listener
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func startLocalTCPServer() (*localTCPServer, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &localTCPServer{
		ln:     ln,
		ctx:    ctx,
		cancel: cancel,
		conns:  make(map[net.Conn]struct{}),
	}
	s.wg.Add(1)
	go s.acceptLoop()
	return s, nil
}

func (s *localTCPServer) Addr() string { return s.ln.Addr().String() }

func (s *localTCPServer) Close() {
	s.cancel()
	_ = s.ln.Close()
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *localTCPServer) acceptLoop() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.ctx.Err() != nil {
			s.mu.Unlock()
			_ = c.Close()
			return
		}
		s.conns[c] = struct{}{}
		s.mu.Unlock()

		s.wg.Add(1)
		go func(conn net.Conn) {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, conn)
				s.mu.Unlock()
				_ = conn.Close()
			}()
			s.handle(conn)
		}(c)
	}
}

func (s *localTCPServer) handle(conn net.Conn) {
	var hdr [tcpReqHeaderSize]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return
	}
	op, seed, streamID, reqBytes := decodeTCPRequest(hdr)
	switch op {
	case tcpOpDownload:
		s.serveDownload(conn, seed, streamID, reqBytes)
	case tcpOpUpload:
		s.serveUpload(conn, seed, streamID, reqBytes)
	}
}

func (s *localTCPServer) serveDownload(conn net.Conn, seed, streamID, reqBytes uint64) {
	buf := make([]byte, 32<<10)
	var off uint64
	for {
		if s.ctx.Err() != nil {
			return
		}
		n := len(buf)
		if reqBytes > 0 {
			rem := reqBytes - off
			if rem == 0 {
				break
			}
			if rem < uint64(n) {
				n = int(rem)
			}
		}
		fillPattern(buf[:n], seed, streamID, off)
		if _, err := conn.Write(buf[:n]); err != nil {
			return
		}
		off += uint64(n)
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
}

func (s *localTCPServer) serveUpload(conn net.Conn, seed, streamID, reqBytes uint64) {
	v := newPatternVerifier(seed, streamID)
	buf := make([]byte, 32<<10)
	readySent := false
	sendReady := func() bool {
		if readySent {
			return true
		}
		readySent = true
		_, err := conn.Write([]byte{tcpUploadReadyByte})
		return err == nil
	}

	for {
		if s.ctx.Err() != nil {
			return
		}
		toRead := len(buf)
		if reqBytes > 0 {
			rem := reqBytes - v.Bytes()
			if rem == 0 {
				break
			}
			if rem < uint64(toRead) {
				toRead = int(rem)
			}
		}
		n, err := conn.Read(buf[:toRead])
		if n > 0 {
			if !sendReady() {
				return
			}
			v.Verify(buf[:n])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return
		}
	}
	if !sendReady() {
		return
	}
	rec := encodeUploadReceipt(uploadReceipt{
		OK:          v.OK() && (reqBytes == 0 || v.Bytes() == reqBytes),
		Received:    v.Bytes(),
		FirstBadOff: v.BadOffset(),
	})
	_, _ = conn.Write(rec[:])
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
}

// localUDPEchoServer echoes every received UDP datagram verbatim to its sender.
type localUDPEchoServer struct {
	conn *net.UDPConn
	wg   sync.WaitGroup
}

func startLocalUDPEchoServer() (*localUDPEchoServer, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return nil, err
	}
	s := &localUDPEchoServer{conn: conn}
	s.wg.Add(1)
	go s.run()
	return s, nil
}

func (s *localUDPEchoServer) Addr() string { return s.conn.LocalAddr().String() }

func (s *localUDPEchoServer) Close() {
	_ = s.conn.Close()
	s.wg.Wait()
}

func (s *localUDPEchoServer) run() {
	defer s.wg.Done()
	buf := make([]byte, 65535)
	for {
		n, from, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		_, _ = s.conn.WriteToUDP(buf[:n], from)
	}
}
