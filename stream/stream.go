// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// Stream is one reliable, ordered byte stream of a Conn, both ways. It
// satisfies net.Conn (only read deadlines are honoured) and has CloseWrite for
// half-close.
type Stream struct {
	c     *Conn
	id    uint64
	local bool // this end opened it

	mu   sync.Mutex
	cond *sync.Cond

	addr     string // where the opener asked to go
	accepted bool

	// Sending: sendQ holds the bytes written and not yet sent, from offset
	// sendNext on. What has gone is not kept here: no byte is sent twice, and
	// the packets it went in are kept by their stripes until the far end has
	// them. unacked counts the bytes gone and not yet known to be there.
	sendQ       byteQueue
	sendNext    uint64
	unacked     uint64
	writeClosed bool
	finSent     bool
	finAcked    bool
	fed         bool // the turn under way took bytes from it (Conn.fed)
	peerMax     uint64
	peerTold    bool // the peer has said how far this stream may go (fMaxData), not only where streams begin
	openSent    bool
	openAcked   bool
	idExposed   bool // Conn.run-only: true once any frame naming this stream ID has been emitted

	// Receiving: readQ holds bytes in order not yet read; segs, bytes that
	// arrived ahead of a gap.
	readQ      byteQueue
	readClosed bool
	consumed   uint64
	recvNext   uint64
	recvHigh   uint64
	recvMax    uint64
	// What the reader takes: the most it has read in one round trip, halved
	// for each round trip since, and what it had read, and when, as the
	// round trip now being counted began (readerPace).
	pace       uint64
	took       uint64
	tookAt     time.Time
	segs         []segment     // min-heap by offset
	segSeen      []segOffEntry // open-addressed table for duplicate-offset dedup (allocated lazily)
	segGen       uint32        // generation counter for O(1) clearing of segSeen
	segSeenCount int
	finRecv    bool
	recvFinOff uint64

	resetSent, resetRecv, resetAcked bool
	wantReset                        bool
	resetCode                        byte
	err                              error
	readDeadline                     time.Time
	deadlineTimer                    *time.Timer

	dgIn [][]byte // datagrams arrived and unread (datagram.go)
}

// newStream is called with the connection's mu held.
func newStream(c *Conn, id uint64, addr string, local bool) *Stream {
	s := &Stream{c: c, id: id, addr: addr, local: local,
		peerMax: c.peerWindow, recvMax: c.cfg.StreamWindow}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// Addr is where the stream's opener asked to go.
func (s *Stream) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// ID is the stream's number within its connection.
func (s *Stream) ID() uint64 { return s.id }

// Write queues p, blocking while the stream already holds as much unsent as
// the send buffer allows.
func (s *Stream) Write(p []byte) (int, error) {
	n := 0
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(p) > 0 {
		for s.err == nil && !s.writeClosed && s.sendQ.len() >= s.c.cfg.SendBuffer {
			s.cond.Wait()
		}
		if s.err != nil {
			return n, s.err
		}
		if s.writeClosed {
			return n, net.ErrClosed
		}
		take := s.c.cfg.SendBuffer - s.sendQ.len()
		if take > len(p) {
			take = len(p)
		}
		had := s.sendQ.len()
		s.sendQ.push(p[:take])
		p = p[take:]
		n += take
		if had == 0 {
			// The loop may be asleep for want of anything to send. With bytes
			// waiting already it knows it has them, and its timer or what
			// arrives brings it back.
			s.c.signal()
		}
	}
	return n, nil
}

// Read reads what has arrived in order; io.EOF once the peer's FIN is reached.
func (s *Stream) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if s.readQ.len() > 0 {
			n := s.readQ.read(p)
			if !s.resetRecv && !s.resetSent { // a reset stream's was counted when it was reset
				s.consumed += uint64(n)
			}
			if s.recvLimit() >= s.recvMax+s.window()/windowStep {
				s.c.signal() // time to let the peer send more
			}
			return n, nil
		}
		if s.finRecv && s.recvNext >= s.recvFinOff {
			return 0, io.EOF
		}
		if s.err != nil {
			return 0, s.err
		}
		if s.readClosed {
			return 0, net.ErrClosed
		}
		if !s.readDeadline.IsZero() && !time.Now().Before(s.readDeadline) {
			return 0, os.ErrDeadlineExceeded
		}
		s.cond.Wait()
	}
}

// CloseWrite sends FIN after what has been written.
func (s *Stream) CloseWrite() error {
	s.mu.Lock()
	s.writeClosed = true
	s.cond.Broadcast()
	s.mu.Unlock()
	s.c.signal()
	return nil
}

// Close ends both directions: FIN after what has been written, and whatever
// still arrives is acknowledged and dropped.
func (s *Stream) Close() error {
	s.mu.Lock()
	s.writeClosed = true
	s.readClosed = true
	if !s.resetRecv && !s.resetSent {
		s.consumed += uint64(s.readQ.len())
	}
	s.readQ.reset()
	s.cond.Broadcast()
	s.mu.Unlock()
	s.c.signal()
	return nil
}

// Reset aborts the stream both ways; the peer's end fails with ErrReset.
func (s *Stream) Reset(code byte) {
	s.mu.Lock()
	if !s.resetSent && !s.resetRecv {
		s.wantReset, s.resetCode = true, code
	}
	if s.err == nil {
		s.err = ErrReset
	}
	s.cond.Broadcast()
	s.mu.Unlock()
	s.c.signal()
}

func (s *Stream) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.cond.Broadcast()
	s.mu.Unlock()
}

// SetReadDeadline makes Read give up at t (zero: never).
func (s *Stream) SetReadDeadline(t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readDeadline = t
	if s.deadlineTimer != nil {
		s.deadlineTimer.Stop()
		s.deadlineTimer = nil
	}
	if !t.IsZero() {
		s.deadlineTimer = time.AfterFunc(time.Until(t), func() {
			s.mu.Lock()
			s.cond.Broadcast()
			s.mu.Unlock()
		})
	}
	return nil
}

// SetDeadline sets the read deadline (writes are not bounded in time).
func (s *Stream) SetDeadline(t time.Time) error { return s.SetReadDeadline(t) }

// SetWriteDeadline is accepted and ignored.
func (s *Stream) SetWriteDeadline(time.Time) error { return nil }

type streamAddr string

func (a streamAddr) Network() string { return "tsubasa-stream" }
func (a streamAddr) String() string  { return string(a) }

func (s *Stream) LocalAddr() net.Addr  { return streamAddr("local") }
func (s *Stream) RemoteAddr() net.Addr { return streamAddr(s.Addr()) }

// The helpers below are for the connection's goroutine; the caller holds s.mu.

func (s *Stream) finQueued() bool { return s.writeClosed }

func (s *Stream) finOff() uint64 { return s.sendNext + uint64(s.sendQ.len()) }

func (s *Stream) hasSendable(connCredit bool) bool {
	if s.resetSent || s.resetRecv {
		return false
	}
	if s.local && !s.openSent {
		return true
	}
	if s.sendNext < s.finOff() && s.sendNext < s.peerMax && connCredit {
		return true
	}
	return s.writeClosed && !s.finSent && s.sendNext == s.finOff()
}

// takeBytes appends the next n bytes to send to b and lets go of them: they
// are the packet's now. A writer waiting for room is woken when the turn
// ends (Conn.wakeWriters).
func (s *Stream) takeBytes(b []byte, n uint64) []byte {
	b = s.sendQ.appendAt(b, 0, int(n))
	s.sendQ.discard(int(n))
	s.sendNext += n
	s.unacked += n
	if !s.fed {
		s.fed = true
		s.c.fed = append(s.c.fed, s)
	}
	return b
}

func (s *Stream) consumedTotal() uint64 { return s.consumed }

// writeOffLocked takes all that has arrived of a stream that is reset as read,
// for the connection's window, and drops what waited behind a gap.
func (s *Stream) writeOffLocked() {
	s.consumed = max(s.consumed, s.recvHigh)
	s.segs = nil
	s.segSeen = nil
	s.segSeenCount = 0
}

// recvLimit is how far the peer may send: the stream's window beyond what
// the application has read, and beyond that what has arrived ahead of a
// hole.
//
// The window is there for the application's pace: one that reads slowly
// holds the sender back. Bytes that arrived behind a hole are not the
// application's to read yet -- the path lost what goes before them -- and
// charged to the window they closed it on a reader that kept up: on a path
// of 100 Mbit/s and 160 ms losing a tenth, some 2 MB wait so at any moment
// and 6 at times, of a window of 8 that is renewed by halves; the sender
// stood idle a third of the time. They are bounded by the connection's
// window, which counts everything.
func (s *Stream) recvLimit() uint64 {
	return s.consumed + s.window() + (s.recvHigh - s.recvNext)
}

// window is how far ahead of its reader the stream lets the peer send.
//
// It is the reader's pace that sets it, four times what the reader takes
// in a round trip: a sender's own window lets twice the path's worth be on
// its way (bbr), it sends as much again while the news of what was read
// travels back, and a reader takes what arrives in bursts; and a step more,
// for the news goes a step at a time. (At twice, which is the least that
// lets a sender speed up, a download over a real path of 95 Mbit/s ran at
// 87.6 Mbit/s where it had run at 88.4, five runs of each by turns.) A
// reader that takes all that arrives has the window grow as fast as a
// sender can speed up; one that stops is owed no more than that. With the
// window a constant, every stream nobody read came to hold all of it, and
// four of them the whole of the connection's: nothing more could be sent
// on any stream, new ones included, until one of the four was read or
// closed.
//
// It is never less than a first flight, so that a reader that begins again
// is sent to again, and never more than the stream's window as set. What
// was let through before the pace was known stands: a stream is begun with
// the whole window, as a sender that knows the path may fill it at once.
func (s *Stream) window() uint64 {
	if s.tookAt.IsZero() {
		return s.c.cfg.StreamWindow // no round trip of reading counted yet
	}
	w := 4 * s.pace
	w += w / (windowStep - 1)
	return min(max(w, uint64(initCwndPackets*s.c.cfg.MaxPacket())), s.c.cfg.StreamWindow)
}

// readerPace counts what the reader took in the round trip just over, if
// one is over.
func (s *Stream) readerPace(now time.Time, rtt time.Duration) {
	if rtt <= 0 {
		return // no round trip known: the window stays as it is set
	}
	if s.tookAt.IsZero() {
		s.pace, s.took, s.tookAt = s.c.cfg.StreamWindow, s.consumed, now
		return
	}
	trips := uint64(now.Sub(s.tookAt) / rtt)
	if trips == 0 {
		return
	}
	s.pace = max((s.consumed-s.took)/trips, s.pace>>min(trips, 63))
	s.took, s.tookAt = s.consumed, now
}

// segment is bytes that arrived ahead of a gap, kept until the gap fills.
type segment struct {
	off uint64
	b   []byte
}

func segLess(a, b segment) bool {
	return a.off < b.off || (a.off == b.off && len(a.b) > len(b.b))
}

type segOffEntry struct {
	off uint64
	len int32
	gen uint32
}

func segHash(off uint64, mask uint64) uint64 {
	return ((off * 0x9e3779b97f4a7c15) >> 32) & mask
}

func (s *Stream) resetSegSeen() {
	if len(s.segSeen) == 0 {
		return
	}
	if len(s.segSeen) > 8192 {
		s.segSeen = nil
		s.segSeenCount = 0
		return
	}
	s.segGen++
	if s.segGen == 0 {
		clear(s.segSeen)
		s.segGen = 1
	}
	s.segSeenCount = 0
}

func (s *Stream) segSeenGrow(minCap int) {
	newCap := len(s.segSeen) * 2
	if newCap < minCap {
		newCap = minCap
	}
	// If pruning already-delivered offsets (<= recvNext) leaves the table sparse,
	// keep the current capacity instead of doubling needlessly.
	if len(s.segSeen) >= minCap {
		live := 0
		gen := s.segGen
		for i := range s.segSeen {
			if s.segSeen[i].gen == gen && s.segSeen[i].off > s.recvNext {
				live++
			}
		}
		if live*4 < len(s.segSeen) {
			newCap = len(s.segSeen)
		}
	}
	tbl := make([]segOffEntry, newCap)
	mask := uint64(newCap - 1)
	gen := s.segGen
	if gen == 0 {
		gen = 1
		s.segGen = 1
	}
	count := 0
	for i := range s.segSeen {
		e := s.segSeen[i]
		if e.gen != gen || e.off <= s.recvNext {
			continue
		}
		idx := segHash(e.off, mask)
		for tbl[idx].gen == gen {
			idx = (idx + 1) & mask
		}
		tbl[idx] = e
		count++
	}
	s.segSeen = tbl
	s.segSeenCount = count
}

func (s *Stream) segSeenCheckOrPut(off uint64, n int) bool {
	if s.segSeenCount*2 >= len(s.segSeen) {
		s.segSeenGrow(64)
	}
	tbl := s.segSeen
	mask := uint64(len(tbl) - 1)
	gen := s.segGen
	idx := segHash(off, mask)
	for {
		e := &tbl[idx]
		if e.gen != gen {
			*e = segOffEntry{off: off, len: int32(n), gen: gen}
			s.segSeenCount++
			return true
		}
		if e.off == off {
			if int(e.len) >= n {
				return false
			}
			e.len = int32(n)
			return true
		}
		idx = (idx + 1) & mask
	}
}

// keepSegment keeps data at off in a min-heap ordered by offset: duplicate
// offsets keep only strictly longer copies. When copyData is false and data is
// large enough (>= 256 B) not to pin a packet for a tiny fragment, data is
// borrowed directly from the immutable received packet without copying.
func (s *Stream) keepSegment(off uint64, data []byte, copyData bool) {
	const (
		tableThreshold   = 16
		borrowMinBytes   = 256
	)
	storeBytes := func(d []byte) []byte {
		if !copyData && len(d) >= borrowMinBytes {
			return d
		}
		return append([]byte(nil), d...)
	}
	if len(s.segSeen) == 0 {
		for i := range s.segs {
			if s.segs[i].off == off {
				if len(s.segs[i].b) < len(data) {
					s.segs[i].b = storeBytes(data)
				}
				return
			}
		}
		if len(s.segs) >= tableThreshold {
			if s.segGen == 0 {
				s.segGen = 1
			}
			s.segSeenGrow(64)
			for i := range s.segs {
				s.segSeenCheckOrPut(s.segs[i].off, len(s.segs[i].b))
			}
		}
	}
	if len(s.segSeen) > 0 {
		if !s.segSeenCheckOrPut(off, len(data)) {
			return
		}
	}
	sg := segment{off, storeBytes(data)}
	i := len(s.segs)
	s.segs = append(s.segs, sg)
	for i > 0 {
		p := (i - 1) >> 1
		if !segLess(sg, s.segs[p]) {
			break
		}
		s.segs[i] = s.segs[p]
		i = p
	}
	s.segs[i] = sg
}

// popSegment removes and returns the lowest-offset segment from the min-heap.
func (s *Stream) popSegment() segment {
	top := s.segs[0]
	last := len(s.segs) - 1
	if last == 0 {
		s.segs[0] = segment{}
		s.segs = s.segs[:0]
		return top
	}
	x := s.segs[last]
	s.segs[last] = segment{}
	s.segs = s.segs[:last]
	i := 0
	for {
		l := (i << 1) + 1
		if l >= last {
			break
		}
		c := l
		if r := l + 1; r < last && segLess(s.segs[r], s.segs[l]) {
			c = r
		}
		if !segLess(s.segs[c], x) {
			break
		}
		s.segs[i] = s.segs[c]
		i = c
	}
	s.segs[i] = x
	return top
}

// deliverLocked appends bytes that continue the stream in order.
func (s *Stream) deliverLocked(b []byte) {
	if s.readClosed {
		s.consumed += uint64(len(b))
	} else {
		s.readQ.push(b)
	}
	s.recvNext += uint64(len(b))
}

// finished: nothing more will go either way.
func (s *Stream) finished() bool {
	if s.resetRecv || (s.resetSent && s.resetAcked) {
		return true
	}
	sendDone := s.writeClosed && s.finAcked && s.sendQ.len() == 0 && s.unacked == 0
	recvDone := s.finRecv && s.recvNext >= s.recvFinOff && (s.readClosed || s.readQ.len() == 0)
	return sendDone && recvDone
}
