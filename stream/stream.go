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
	peerTold    bool   // the peer has said how far this stream may go (fMaxData), not only where streams begin
	heardAt     uint64 // sendNext when the peer last said it (sendLimit)
	openSent    bool
	openAcked   bool
	idExposed   bool // Conn.run-only: true once any frame naming this stream ID has been emitted

	// Receiving: readQ holds bytes in order not yet read; segBlocks holds
	// out-of-order segments ahead of a gap in sorted fixed-size blocks.
	readQ      byteQueue
	readClosed bool
	consumed   uint64
	recvNext   uint64
	recvHigh   uint64
	recvMax    uint64
	// What the reader had read when this end last said how far the peer may
	// send, and how far it reads before it says so again (queueWindowUpdates).
	said, step uint64
	// What the reader takes: the most it has read in one round trip, halved
	// for each round trip since, and what it had read, and when, as the
	// round trip now being counted began (readerPace).
	pace       uint64
	took       uint64
	tookAt     time.Time
	segBlocks  []segIndex // sorted blocks by minOff; blocks[i].maxOff < blocks[i+1].minOff
	segCount   int        // total buffered out-of-order segments
	segHint    int        // last accessed block index for O(1) interleaved inserts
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
		peerMax: c.peerWindow, recvMax: c.cfg.StreamWindow, step: max(c.cfg.ConnWindow/windowStep, 1)}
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
			if s.recvLimit() >= s.recvMax+s.window()/windowStep || s.consumed >= s.said+s.step {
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

// hasSendable: left is what the connection's credit has unspent.
func (s *Stream) hasSendable(left uint64) bool {
	if s.resetSent || s.resetRecv {
		return false
	}
	if s.local && !s.openSent {
		return true
	}
	if s.sendNext < s.finOff() && s.sendNext < s.sendLimit(left) {
		return true
	}
	return s.writeClosed && !s.finSent && s.sendNext == s.finOff()
}

// isShortFlow reports whether the stream is still within its first-flight
// interactive quota (below shortFlowBytes, or sending the trailing FIN right
// at that boundary) and eligible for short-flow priority in Conn.fill.
func (s *Stream) isShortFlow() bool {
	if s.resetSent || s.resetRecv {
		return false
	}
	if s.sendNext < shortFlowBytes {
		return true
	}
	return s.sendNext == shortFlowBytes && s.writeClosed && !s.finSent && s.sendQ.len() == 0
}

// sendLimit is how far the stream may be sent, left being what the
// connection's credit has unspent: as far as the peer lets it, and since
// the peer last said so, no more than a quarter of what the other streams
// leave. A peer speaks of a stream as its reader reads, and of one nobody
// reads says nothing; what was let through for it stands, as the peer
// cannot take it back. Each such stream, opened and never read or read
// and then paused, takes a quarter of what is left at the most, and
// however many there are the rest are still sent to.
func (s *Stream) sendLimit(left uint64) uint64 {
	return min(s.peerMax, s.sendNext+left, s.heardAt+(left+s.sendNext-s.heardAt)/4)
}

// takeBytes appends the next n bytes to send to b and lets go of them: they
// are the packet's now. A writer waiting for room is woken when the turn
// ends (Conn.wakeWriters).
func (s *Stream) takeBytes(b []byte, n uint64) []byte {
	b = s.sendQ.takeAppend(b, int(n))
	s.sendNext += n
	s.unacked += n
	if !s.fed {
		s.fed = true
		s.c.fed = append(s.c.fed, s)
	}
	return b
}

func (s *Stream) consumedTotal() uint64 { return s.consumed }

// releaseSegmentsLocked drops all buffered out-of-order segments and releases
// their pooled blocks and ref-counted FEC decode buffers.
func (s *Stream) releaseSegmentsLocked() {
	for i := range s.segBlocks {
		b := s.segBlocks[i].b
		for j := b.head; j < b.tail; j++ {
			b.segs[j].owner.put()
			b.segs[j] = segment{}
		}
		b.head, b.tail = 0, 0
		segBlockPool.Put(b)
		s.segBlocks[i] = segIndex{}
	}
	s.segBlocks = nil
	s.segCount = 0
	s.segHint = 0
}

// writeOffLocked takes all that has arrived of a stream that is reset as read,
// for the connection's window, and drops what waited behind a gap.
func (s *Stream) writeOffLocked() {
	s.consumed = max(s.consumed, s.recvHigh)
	s.releaseSegmentsLocked()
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

const (
	segBlockCap    = 64
	borrowMinBytes = 256
)

// segment is bytes that arrived ahead of a gap, kept until the gap fills.
// owner, when non-nil, holds a reference on a pooled FEC decode result backing b.
type segment struct {
	off   uint64
	b     []byte
	owner *stripeDecodeResult
}

type segBlock struct {
	head, tail int
	segs       [segBlockCap]segment
}

type segIndex struct {
	minOff uint64
	b      *segBlock
}

var segBlockPool = sync.Pool{New: func() any { return new(segBlock) }}

func getSegBlock() *segBlock {
	b := segBlockPool.Get().(*segBlock)
	b.head, b.tail = 0, 0
	return b
}

func makeSegment(off uint64, data []byte, owner *stripeDecodeResult) segment {
	if len(data) >= borrowMinBytes {
		if owner != nil {
			owner.refs++
		}
		return segment{off: off, b: data, owner: owner}
	}
	return segment{off: off, b: append([]byte(nil), data...)}
}

// keepSegment keeps data at off in offset order: duplicate offsets keep only
// strictly longer copies. Slices >= borrowMinBytes are borrowed without copying
// (ref-counting owner when backed by a pooled FEC decode result).
func (s *Stream) keepSegment(off uint64, data []byte, owner *stripeDecodeResult) {
	nBlocks := len(s.segBlocks)
	if nBlocks == 0 {
		b := getSegBlock()
		b.segs[0] = makeSegment(off, data, owner)
		b.tail = 1
		s.segBlocks = append(s.segBlocks, segIndex{minOff: off, b: b})
		s.segCount = 1
		s.segHint = 0
		return
	}

	// Fast path 1: strictly ascending append (common wire arrival order).
	last := s.segBlocks[nBlocks-1].b
	if off > last.segs[last.tail-1].off {
		sg := makeSegment(off, data, owner)
		if last.tail < segBlockCap {
			last.segs[last.tail] = sg
			last.tail++
		} else {
			nb := getSegBlock()
			nb.segs[0] = sg
			nb.tail = 1
			s.segBlocks = append(s.segBlocks, segIndex{minOff: off, b: nb})
			s.segHint = nBlocks
		}
		s.segCount++
		return
	}

	// Fast path 2: strictly descending prepend (reverse-order arrivals).
	if off < s.segBlocks[0].minOff {
		sg := makeSegment(off, data, owner)
		first := s.segBlocks[0].b
		if first.head > 0 {
			first.head--
			first.segs[first.head] = sg
			s.segBlocks[0].minOff = off
		} else {
			nb := getSegBlock()
			nb.head = segBlockCap - 1
			nb.tail = segBlockCap
			nb.segs[nb.head] = sg
			s.segBlocks = append(s.segBlocks, segIndex{})
			copy(s.segBlocks[1:], s.segBlocks)
			s.segBlocks[0] = segIndex{minOff: off, b: nb}
			s.segHint = 0
		}
		s.segCount++
		return
	}

	// General case: off lies within [segBlocks[0].minOff, last.maxOff].
	// Check segHint (and segHint+1) first for O(1) interleaved stripe rebuilds.
	bi := -1
	if h := s.segHint; h >= 0 && h < nBlocks && off >= s.segBlocks[h].minOff {
		if h+1 == nBlocks || off < s.segBlocks[h+1].minOff {
			bi = h
		} else if h+1 < nBlocks && off >= s.segBlocks[h+1].minOff && (h+2 == nBlocks || off < s.segBlocks[h+2].minOff) {
			bi = h + 1
		}
	}
	if bi < 0 {
		lo, hi := 0, nBlocks
		for lo < hi {
			mid := int(uint(lo+hi) >> 1)
			if s.segBlocks[mid].minOff <= off {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		bi = lo - 1
	}
	s.segHint = bi

	b := s.segBlocks[bi].b
	lo, hi := b.head, b.tail
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if b.segs[mid].off < off {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < b.tail && b.segs[lo].off == off {
		if len(b.segs[lo].b) < len(data) {
			oldOwner := b.segs[lo].owner
			b.segs[lo] = makeSegment(off, data, owner)
			oldOwner.put()
		}
		return
	}

	sg := makeSegment(off, data, owner)
	if b.tail-b.head == segBlockCap {
		const mid = segBlockCap / 2
		nb := getSegBlock()
		copy(nb.segs[:segBlockCap-mid], b.segs[mid:segBlockCap])
		clear(b.segs[mid:segBlockCap])
		b.tail = mid
		nb.head = 0
		nb.tail = segBlockCap - mid
		s.segBlocks = append(s.segBlocks, segIndex{})
		copy(s.segBlocks[bi+2:], s.segBlocks[bi+1:])
		s.segBlocks[bi+1] = segIndex{minOff: nb.segs[0].off, b: nb}
		if lo > mid {
			b = nb
			lo -= mid
			bi++
			s.segHint = bi
		}
	}

	if b.tail < segBlockCap && (b.head == 0 || b.tail-lo <= lo-b.head) {
		copy(b.segs[lo+1:b.tail+1], b.segs[lo:b.tail])
		b.segs[lo] = sg
		b.tail++
	} else {
		copy(b.segs[b.head-1:lo-1], b.segs[b.head:lo])
		b.head--
		b.segs[lo-1] = sg
	}
	s.segCount++
}

func (s *Stream) retireFrontSegBlock(b *segBlock) {
	b.head, b.tail = 0, 0
	segBlockPool.Put(b)
	last := len(s.segBlocks) - 1
	if last == 0 {
		s.segBlocks[0] = segIndex{}
		s.segBlocks = s.segBlocks[:0]
		if cap(s.segBlocks) > 256 {
			s.segBlocks = nil
		}
		s.segHint = 0
		return
	}
	copy(s.segBlocks, s.segBlocks[1:])
	s.segBlocks[last] = segIndex{}
	s.segBlocks = s.segBlocks[:last]
	if s.segHint > 0 {
		s.segHint--
	}
}

// popSegment removes and returns the lowest-offset segment.
func (s *Stream) popSegment() segment {
	b := s.segBlocks[0].b
	sg := b.segs[b.head]
	b.segs[b.head] = segment{}
	b.head++
	s.segCount--
	if b.head == b.tail {
		s.retireFrontSegBlock(b)
	} else {
		s.segBlocks[0].minOff = b.segs[b.head].off
	}
	return sg
}

// drainSegmentsLocked delivers buffered out-of-order segments now contiguous
// with recvNext and releases any ref-counted FEC decode buffers they borrow.
func (s *Stream) drainSegmentsLocked() {
	for len(s.segBlocks) > 0 && s.segBlocks[0].minOff <= s.recvNext {
		b := s.segBlocks[0].b
		h, t := b.head, b.tail
		for h < t && b.segs[h].off <= s.recvNext {
			sg := &b.segs[h]
			if e := sg.off + uint64(len(sg.b)); e > s.recvNext {
				s.deliverLocked(sg.b[s.recvNext-sg.off:])
			}
			sg.owner.put()
			*sg = segment{}
			h++
		}
		s.segCount -= h - b.head
		b.head = h
		if h == t {
			s.retireFrontSegBlock(b)
		} else {
			s.segBlocks[0].minOff = b.segs[h].off
		}
	}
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
