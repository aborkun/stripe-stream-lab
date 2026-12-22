// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package stream carries reliable, ordered byte streams over an unreliable
// datagram channel: the tunnel's encrypted session. It lets one end take an
// application's TCP connection where it starts and the other open its own TCP
// connection to where it was going, so that the long, lossy part of the way is
// covered by this layer instead of by the end-to-end TCP. That matters because
// a TCP sender halves its rate at every loss it sees and is clocked by the
// other end's acknowledgements; here the rate comes from bbr, which a path
// that drops at random does not slow, and what is lost is rebuilt at the far
// end from repair symbols rather than sent again (stripe.go).
//
// What became of the packets sent, the receiver says: its reports are the
// state of its account, not a list of what arrived (tally.go). The round-trip
// estimate is QUIC's (RFC 9002), and a probe timeout covers the tail.
package stream

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Config sets up one end of a connection.
type Config struct {
	// Client opens streams; the other end accepts them. (Stream numbers: odd
	// from the client, even from the server.)
	Client bool
	// Send transmits one packet. It is called from the connection's own
	// goroutine and may block briefly.
	Send func(p []byte) error
	// SendBatch, when set, transmits several packets at once in place of Send:
	// what one turn of the loop sends, in a single call (a system call that
	// sends many datagrams costs about what one that sends one does).
	//
	// Both the outer pkts slice and every inner packet slice are read-only
	// borrows backed by connection-owned pooled buffers and are valid only until
	// SendBatch returns. Callers that retain packets asynchronously, modify them
	// in place, or forward them directly to Receive must copy the packet bytes
	// before returning.
	SendBatch func(pkts [][]byte) error
	// MaxPacket is the largest packet Send can carry, read before each packet.
	MaxPacket func() int
	// StreamWindow and ConnWindow bound what the peer may send ahead of what the
	// application has read, per stream and for the connection. What a stream
	// holds behind a hole, waiting for the path, is not counted against the
	// stream's window (Stream.recvLimit); the connection's bounds it. They
	// are this end's alone, 8 MB and 32 MB unless set: an end that sets
	// them otherwise tells its peer (fWindows), which need not be set alike.
	StreamWindow uint64
	ConnWindow   uint64
	// SendBuffer bounds the bytes a stream holds unsent; Write blocks beyond
	// it. (What is sent and not yet at the far end is bounded by the far
	// end's windows.)
	SendBuffer int
	// MaxAckDelay is how long a receiver may hold an acknowledgement back.
	MaxAckDelay time.Duration
	// MaxStreams bounds the streams the peer may have open at once.
	MaxStreams int
	// InitialRTT is the round trip assumed until one is measured: the tunnel's
	// own estimate, when it has one (default 300ms).
	InitialRTT time.Duration
	// Reserve, when set, is told the size of each packet handed to Send and
	// says when the next may go at the earliest: a bound on the rate, which
	// other connections may share, kept whatever the rate control would send.
	Reserve func(n int) time.Time
	// Arrived, when set, is the count the tunnel below has of the peer's
	// packets: how many arrived, of how many the peer had sent by the highest
	// of them. A connection that has counted few of its own yet tells the far
	// end this instead (inbound), so that what it is sent first is sized for
	// the path as the tunnel has found it.
	Arrived func() (got, of uint64)
	// Resume, when set, is what an earlier connection measured of this path:
	// the connection starts near that rate instead of from the initial window,
	// carefully (resume.go, RFC 9959).
	Resume *Resume
	// TailRepair sends repair symbols ahead of loss (stripe.go): behind each
	// stripe of packets as many as the path's loss is expected to take, and
	// at the end of a burst enough to make it sure, so that what is lost is
	// rebuilt on arrival. Without it repairs are sent only for what has been
	// found lost, a round trip later. It is the sender's choice alone.
	TailRepair bool
	// IdleTimeout closes the connection when nothing has arrived for this long
	// (0: never).
	IdleTimeout time.Duration
	// Keepalive sends a PING after this long without sending, while streams are
	// open, so that an idle stream keeps the far end from timing out (0: never).
	Keepalive time.Duration
	// AsyncRebuild offloads FEC stripe decoding to background goroutine(s) so
	// Conn.run stays responsive for ACKs and pacing on multi-core hosts.
	AsyncRebuild bool
	// RebuildWorkers is the number of concurrent background FEC decode workers
	// (0 = 1 worker when AsyncRebuild is true, or sync when false; > 0 implies
	// AsyncRebuild).
	RebuildWorkers int
	// MaxStripe caps the number of packets in one FEC stripe (1..256; 0 = 256).
	MaxStripe int
	// FECMode selects the FEC stripe coding mode: "" / FECAuto adaptively picks
	// Hybrid12 (F=1, fRepairH12) for large stripes with substantial repair
	// demand (k >= 64, wantReps >= 24, poke == 0) and full-packet dense GF(256)
	// (F=1, fRepairFull) otherwise; FECFull always uses full-packet dense (F=1);
	// FECHalf uses legacy two-half dense (F=2, fRepair); FECH12 forces Hybrid12
	// for all multi-packet stripes (k >= 2; k == 1 stays full-packet dense).
	FECMode FECMode
	// RecvClockOWD enables receiver-clock forward OWD and delivery-rate
	// measurement by emitting extended TALLY reports (fTallyClock, 0x11)
	// carrying the receiver's monotonic arrival timestamp and byte total at
	// largest. Both peers must understand fTallyClock (negotiated out-of-band,
	// same as FECMode/fRepairH12): enabling RecvClockOWD or UseFwdOWD
	// unilaterally against an older peer that rejects frame type 0x11 drops
	// packets carrying reports. When UseFwdOWD is false, measurements are
	// exposed in Stats for parallel observation without changing BBR behavior.
	// When both are false, legacy fTally (0x0D) frames are sent for full wire
	// compatibility.
	RecvClockOWD bool
	// UseFwdOWD feeds receiver-clock forward-only OWD queue and delivery rate
	// into BBR instead of sender-clock RTT/ACK intervals. Implies RecvClockOWD
	// and requires peer support for fTallyClock (0x11).
	UseFwdOWD bool
	// OnStripeRecovered, when set, is called on the receiver's loop goroutine
	// each time a stripe with missing original packets is rebuilt via FEC.
	OnStripeRecovered func(StripeRecovery)
	// RandSeed seeds the connection's internal PRNG (used for BBR ProbeBW
	// initial cycle phase selection). Zero selects a wall-clock seed; any
	// non-zero value makes the control-loop phase sequence deterministic.
	RandSeed int64
	Logf     func(string, ...any)
}

// StripeRecovery describes the receiver-side recovery outcome of one FEC-rebuilt stripe.
type StripeRecovery struct {
	Profile     FECMode       // codec used ("half", "full", or "h12")
	K           int           // original packets in stripe
	Missing     int           // missing original packets rebuilt
	NeedSyms    int           // minimum repair symbols required (F * Missing)
	UsedRepairs int           // repair symbols passed to the successful decode
	RankRetries int           // rank-deficient decode attempts prior to success
	SpanLatency time.Duration // elapsed from stripe's first packet/repair to recovery
	RepairWait  time.Duration // elapsed from stripe's first repair to recovery
}

func (c *Config) defaults() {
	if c.ConnWindow == 0 {
		c.ConnWindow = defaultConnWindow
	}
	if c.StreamWindow == 0 {
		c.StreamWindow = max(c.ConnWindow/4, 1)
	}
	if c.SendBuffer == 0 {
		c.SendBuffer = 8 << 20
	}
	if c.MaxAckDelay == 0 {
		c.MaxAckDelay = 5 * time.Millisecond
	}
	if c.MaxStreams == 0 {
		c.MaxStreams = 1024
	}
	if c.InitialRTT == 0 {
		c.InitialRTT = 300 * time.Millisecond
	}
	if c.MaxStripe <= 0 || c.MaxStripe > stripeMax {
		c.MaxStripe = stripeMax
	}
	if c.UseFwdOWD {
		c.RecvClockOWD = true
	}
	c.FECMode = normalizeFECMode(c.FECMode)
	if c.RebuildWorkers > 0 {
		c.AsyncRebuild = true
	} else if c.AsyncRebuild {
		c.RebuildWorkers = 1
	}
	if c.MaxPacket == nil {
		c.MaxPacket = func() int { return 1200 }
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
}

var (
	// ErrClosed is the connection closed under the stream.
	ErrClosed = errors.New("stream: connection closed")
	// ErrReset is the stream aborted by either end.
	ErrReset = errors.New("stream: reset")
)

const (
	ackEvery      = 8 // acknowledge at once after this many packets that ask for one
	inQueue       = 16384
	maxPTOProbes  = 2
	resetStopped  = 4         // reset code: data for a stream closed here
	maxShortBurst = 256 << 10 // a burst after a pause this short goes out within a quarter round trip
	maxBatch      = 64        // packets handed to SendBatch at once, at most
	// pacingQuantum: packets due within this go out together, one wakeup and
	// one system call for them. The loop wakes when the next packet is due
	// within a quantum and sends what is due within two: a quantum's worth
	// each time, none of it later than it went one at a time. (Woken a
	// quantum before each packet and sending what was due within one, it
	// sent that packet and slept again: at 340 Mbit/s 24 000 turns of the
	// loop a second, 1.6 packets to a system call, and a quarter of the
	// processor time spent putting threads to sleep and waking them.)
	pacingQuantum  = time.Millisecond
	minPacketBytes = 256
	// noPacketPoll: how often the loop looks again while no packet can go.
	noPacketPoll = 20 * time.Millisecond
	// windowStep: the peer is told it may send further each time that has
	// moved on by this share of the window. What a sender can count on is
	// the window less a step, and less what it sends while the news travels:
	// told at each half, as it was, a window of 8 MB was worth 4, and a path
	// of 100 Mbit/s and 160 ms, with 2 MB on its way and 1 more sent before
	// the news arrives, was held back whenever that news came a trip late.
	windowStep = 8
	// The windows an end has unless it says otherwise (fWindows): what its
	// peer takes them to be until then. An end with smaller ones that is
	// spoken to first may be sent this much before its peer has heard, and
	// takes it: its first packet back says what it holds from then on.
	defaultStreamWindow = 8 << 20
	defaultConnWindow   = 32 << 20
	// Interactive short-flow scheduling (soft priority): streams whose sendNext
	// at packet start is below shortFlowBytes get priority turn in Conn.fill and
	// an isolated stripe when competing with bulk work, so tiny RPCs avoid
	// waiting behind bulk round-robin or shared 256-packet bulk stripes. After
	// shortFlowBurst consecutive short-flow packets, shortHold pauses preemption
	// for 2*shortFlowBurst non-short packets (falling back to normal round-robin
	// across streams and repairs) so bulk keeps moving under short-flow floods.
	shortFlowBytes = 16 << 10
	shortFlowBurst = 16
)

// Conn is one end of a connection.
type Conn struct {
	cfg Config

	in     chan []byte
	wake   chan struct{}
	done   chan struct{}
	closeO sync.Once
	accept chan *Stream

	mu      sync.Mutex // guards streams, nextID, closed
	streams map[uint64]*Stream
	nextID  uint64
	closed  bool

	// Everything below belongs to the connection's goroutine.
	pn       uint64
	unacked  []*sentPacket // the numbered packets sent, from the far end's settled mark up, in order
	listed   int           // their bytes
	settled  uint64        // the bytes of those that were below it
	inflight int           // listed, less what the far end says has arrived of them

	srtt, rttvar    time.Duration
	latestRTT       time.Duration
	minRTT          time.Duration
	ptoCount        int
	lastEliciting   time.Time
	probesDue       int
	delivered       uint64
	deliveredAt     time.Time
	firstSentAt     time.Time
	appLimitedUntil uint64
	cc              *bbr
	nextSend        time.Time
	heldAt          time.Time // when pacing last held back sendable data; zero once sending again

	// Receiver-clock forward OWD and delivery-rate tracking (tally.go).
	owdEpoch        time.Time
	owdMin          owdMinFilter
	owdResetPN      uint64 // highest PN sent at last clockBad reset; pre-reset packets only re-anchor
	farRecvAt       time.Duration
	farTopBytes     uint64
	farTopSentAt    time.Time
	farHasClock     bool
	farIdleBase     bool
	lastRealRecvAt  time.Duration
	hasRealRecvAt   bool
	fwdQueue        time.Duration
	fwdQueueP50     time.Duration
	fwdQueueMax     time.Duration
	fwdQueueSamples uint64
	fwdQueueInvalid uint64
	fwdQueueRing    [64]time.Duration
	fwdQueuePos     int
	fwdQueueCount   int
	obsRecvBW       maxFilter
	obsSendBW       maxFilter
	lastRecvRate    float64
	lastSendRate    float64

	elicitedNoAk int
	ackThresh    int           // acknowledge after this many packets that ask for one (the peer's fAckFreq)
	ackDelay     time.Duration // or this long after the first of them
	peerAfSeq    uint64        // the peer's latest fAckFreq
	afSeq        uint64        // ours: the latest sent, and what it asked
	afThresh     int
	afDelay      time.Duration
	ackDue       time.Time
	ackNow       bool

	connPeerMax  uint64 // the peer lets us send this many new bytes in all
	peerWindow   uint64 // and each stream this far, to begin with (under mu)
	connTold     bool   // the peer has since said how far in all (fMaxData)
	windowsDue   bool   // this end's windows are not the usual ones, and still to be said
	connSent     uint64
	connRecvMax  uint64 // what we have let the peer send
	connRecvd    uint64 // highest offsets received, summed over streams
	connConsumed uint64
	ctrl         []ctrlFrame

	lastRecv     time.Time // when a packet last arrived
	lastSendAt   time.Time // when an ack-eliciting packet last went out
	pingDue      bool
	pingReq      chan struct{}
	dumpReq      chan chan string
	sentBytes    uint64 // handed to Send, every kind of packet
	sentPackets  uint64
	turns        [3]uint64  // turns of the loop: for a packet, for the timer, for anything else
	flushes      uint64     // calls of SendBatch
	fed          []*Stream  // streams this turn took bytes from: their writers are woken at its end
	lostBytes    uint64     // of packets found lost
	trace        [24]string // the latest notable events, for Dump
	traceN       int
	outq         [][]byte  // packets built and waiting for SendBatch
	outqBufs     []*txBuf  // pooled txBufs aligned 1:1 with outq (nil entries for non-pooled)
	txBufFree    []*txBuf  // Conn.run-owned free list of outgoing packet buffers
	pktFree      []*sentPacket // Conn.run-owned free list of settled sentPacket structs
	streamSnap   []*Stream // Conn.run-owned reusable snapshot for fill and queueWindowUpdates
	encSrc       [][]byte  // Conn.run-owned reusable slice for ensureStripeEncoder
	headLen      int       // the bytes of the packet being built that every packet begins with
	sendErrAt    time.Time // when a failed Send was last logged
	sendErrCount int

	loss         lossShare                   // the share of packets lost lately
	seenSaid     int                         // numbered packets arrived since the tunnel's count last went back
	seenOnce     bool                        // it has gone back at least once
	told         lossShare                   // the share of this end's packets the far end last said never reached it
	tunnel       [2]struct{ got, of uint64 } // the tunnel's count of what arrived here, a while ago and before that (appendSeen)
	standIn      lossShare                   // the other direction's loss, while nothing is known of this one (sizing)
	cr           careful
	spurious     uint64        // packets the far end counted missing that arrived after all
	dgOut        []outDatagram // datagrams queued to go (datagram.go), under mu
	dgSent       uint64        // under mu
	dgDropped    uint64        // under mu
	dgRecv       uint64
	dgOverrun    uint64        // received, and dropped unread: the stream held maxDatagramsIn
	lossPermille atomic.Uint32 // loss.share as last published, for PacketLoss
	newData      bool          // the packet being built carries data never sent before
	pktShort     bool          // the packet being built carries short-flow stream frames (unmixed with bulk STREAM frames)
	shortWaiting bool          // at least one short-flow stream has sendable frames
	bulkWaiting  bool          // at least one non-short stream or datagram has sendable work
	shortSent    int           // consecutive short-flow packets sent while bulk work competes
	shortHold    int           // non-short packets to send before re-enabling short preemption (soft cooldown)
	shortSupply  int           // short-flow stripes currently queued in supply
	backlog      uint64        // bytes the streams hold unsent, as of the turn's start
	burstLeft    int           // bytes of a short burst after a pause still to send at burstRate
	burstRate    float64       // bytes per second
	lostCount    uint64
	ptoTotal     uint64

	// Stripes (stripe.go), sending: those not yet whole at the far end, in
	// order; the one packets still join; those to review.
	stripes                      []*stripe
	live                         int // of them, not yet done
	open                         *stripe
	touched                      []*stripe
	supply                       []*stripe // those being sent repairs, oldest first
	quietDue                     time.Time // when the sender's stop closes the open stripe
	quietHeld                    bool      // it stopped because the window holds it, not for want of anything to send
	quietDone                    bool      // the stop has been acted on
	lastMember                   uint64    // the last packet put in a stripe
	peerMark                     uint64    // the highest watermark a packet known to have arrived carried
	markDue                      time.Time // when a ping goes to carry a later one (markDelay)
	repairsSent                  uint64    // repair packets sent
	repaired                     uint64    // stripes they were sent for
	stripesClosed, stripePackets uint64    // stripes closed, and the packets in them
	covAt, covSrc                []float64 // reusable scratch buffers for covered()

	// And receiving: the packets at and above the peer's watermark, the
	// repairs of stripes not yet whole, the stripes that are, and the
	// account the reports say.
	store           recvStore
	sets            []*recvSet
	rebuildReq      chan rebuildJob
	rebuildRes      chan rebuildResult
	rebuildQueue    []rebuildJob
	rebuildInflight int
	rebuildWG       sync.WaitGroup
	arr       arrivals // the account of what has arrived, as the reports say it (tally.go)
	far       farState // and the far end's, as its last report said it
	tellWhole int      // reports still to go by themselves after a stripe became whole (reportsSent)
	rebuilt   uint64   // packets rebuilt from repairs
	// the peer's repairs: arrived; for a stripe already whole; held by a stripe beyond its need when it became whole
	repairsIn, repairsLate, repairsOver uint64
	// per-stripe FEC recovery counters on the receiver
	stripesRebuilt, stripesRankRetried, rankDeficient, stripesExtraRepair uint64

	snap             Stats                 // published by the loop under mu, for Stats
	connConsumedBase uint64                // what streams since forgotten had consumed
	forgotten        map[uint64]goneStream // streams forgotten lately

	// Incremental O(1) inflight tracking for repairs of stripes already whole.
	doneRepBytes int           // sum of p.size for unacked repairs with p.doneRep
	doneRepAbove int           // subset of doneRepBytes with p.pn > c.far.largest
	doneAbove    []*sentPacket // unacked done-stripe repairs with p.pn > c.far.largest

	lastSetIdx     int                              // O(1) hint for findSet
	lastPeerStream *Stream                          // O(1) hint for peerStream (under c.mu)
	gatherHave     [][]byte                         // reusable scratch buffer for gather()
	codecs         [numStripeProfiles]stripeCodec   // codec registry per stripeProfile
	syncDecoders   [numStripeProfiles]stripeDecoder // Conn.run-owned decoders for sync rebuild
	syncEqs        []stripeEquation                 // reusable scratch slice for sync Decode
	rxTally        tally                            // reusable scratch tally for onPacket
	reportBuf      []byte                           // reusable scratch buffer for outgoing reports
}

// goneStream is a stream forgotten lately: a peer's is not opened again by a
// late packet, and what still arrives for any is taken as read.
type goneStream struct {
	at   time.Time
	high uint64 // its highest offset received
}

type ctrlFrame struct {
	typ  byte
	id   uint64
	max  uint64
	off  uint64
	code byte
}

// txBuf is a Conn.run-owned pooled outgoing packet buffer. refs tracks active
// holders: 1 for outq until SendBatch returns, plus 1 while a stripe retains
// its ownPart before encoding or stripeDone.
type txBuf struct {
	b    []byte
	refs uint8
}

func (c *Conn) getTxBuf(minCap int) *txBuf {
	if n := len(c.txBufFree); n > 0 {
		tb := c.txBufFree[n-1]
		c.txBufFree[n-1] = nil
		c.txBufFree = c.txBufFree[:n-1]
		if cap(tb.b) < minCap {
			tb.b = make([]byte, 0, minCap)
		} else {
			tb.b = tb.b[:0]
		}
		tb.refs = 0
		return tb
	}
	return &txBuf{b: make([]byte, 0, minCap)}
}

func (c *Conn) putTxBuf(tb *txBuf) {
	if tb == nil || tb.refs == 0 {
		return
	}
	tb.refs--
	if tb.refs == 0 {
		if len(c.txBufFree) < 1024 {
			tb.b = tb.b[:0]
			c.txBufFree = append(c.txBufFree, tb)
		} else {
			tb.b = nil
		}
	}
}

func (c *Conn) allocSentPacket() *sentPacket {
	if n := len(c.pktFree); n > 0 {
		p := c.pktFree[n-1]
		c.pktFree[n-1] = nil
		c.pktFree = c.pktFree[:n-1]
		return p
	}
	return &sentPacket{}
}

func (c *Conn) tryRecyclePacket(p *sentPacket) {
	if p == nil || !p.settled || p.inDoneAbove || (p.st != nil && !p.st.done) || p.txBuf != nil {
		return
	}
	*p = sentPacket{}
	if len(c.pktFree) < 2048 {
		c.pktFree = append(c.pktFree, p)
	}
}

// sentPacket is a packet that asks for an acknowledgement, and what became
// of it.
type sentPacket struct {
	pn           uint64
	at           time.Time
	size         int
	frames       []sentFrame
	inlineFrames [2]sentFrame
	delivered     uint64
	deliveredAt   time.Time
	firstSentAt   time.Time
	recvDelivered uint64        // farTopBytes baseline when sent
	recvAt        time.Duration // receiver clock baseline when sent
	recvSentAt    time.Time     // sender clock of that baseline (or send time on idle)
	recvClocked   bool          // recvAt is valid
	recvIdle      bool          // recvAt came from an idle owdMin estimate
	appLimited    bool
	phase        uint8 // the congestion controller's, when it was sent
	cycle        uint8 // and its gain cycle (bbr.cycleID)

	mark        uint64  // the watermark it carried
	st          *stripe // the stripe it is of, or is a repair of
	repair      bool    // a repair of st
	b           []byte  // the packet as it went, until st has it laid out for coding or is whole
	txBuf       *txBuf  // pooled backing buffer for b when SendBatch is used
	must        bool    // something in it has to arrive
	in          bool    // the far end has it: below the number nothing is missing under, or its stripe is whole
	settled     bool    // removed from c.unacked by settle
	doneRep     bool    // repair of a stripe already marked done while still in c.unacked
	inDoneAbove bool    // currently referenced by c.doneAbove
}

type sentFrame struct {
	typ      byte
	id       uint64
	off, len uint64
	fin      bool
	max      uint64
	code     byte
}

// New starts a connection. Feed it the packets that arrive with Receive.
func New(cfg Config) *Conn {
	c := newConn(cfg)
	go c.run()
	return c
}

// newConn is a connection whose loop is not running: New starts it, and tests
// that drive the loop's parts themselves leave it off.
func newConn(cfg Config) *Conn {
	cfg.defaults()
	c := &Conn{
		cfg:         cfg,
		in:          make(chan []byte, inQueue),
		wake:        make(chan struct{}, 1),
		done:        make(chan struct{}),
		accept:      make(chan *Stream, 64),
		streams:     make(map[uint64]*Stream),
		connPeerMax: defaultConnWindow,
		peerWindow:  defaultStreamWindow,
		windowsDue:  cfg.StreamWindow != defaultStreamWindow || cfg.ConnWindow != defaultConnWindow,
		connRecvMax: cfg.ConnWindow,
		forgotten:   make(map[uint64]goneStream),
		pingReq:     make(chan struct{}, 1),
		dumpReq:     make(chan chan string),
		lastRecv:    time.Now(),
		codecs:      defaultCodecs,
		owdMin:      owdMinFilter{window: owdWindow},
	}
	if cfg.Client {
		c.nextID = 1
	} else {
		c.nextID = 2
	}
	mss := cfg.MaxPacket()
	if mss < 1200 {
		mss = 1200 // not known yet: a typical path's
	}
	c.cc = newBBRSeeded(mss, cfg.RandSeed)
	c.ackThresh, c.ackDelay = ackEvery, cfg.MaxAckDelay
	c.crStart(cfg.Resume)
	return c
}

// Receive hands the connection a packet that arrived, and p with it: the
// caller must not touch p again. It does not block: when the connection is
// this far behind, the packet is dropped, as the path would.
func (c *Conn) Receive(p []byte) {
	select {
	case c.in <- p:
	default:
	}
}

// Close ends the connection; its streams fail with ErrClosed.
func (c *Conn) Close() {
	c.closeO.Do(func() {
		c.mu.Lock()
		c.closed = true
		ss := make([]*Stream, 0, len(c.streams))
		for _, s := range c.streams {
			ss = append(ss, s)
		}
		c.mu.Unlock()
		close(c.done)
		for _, s := range ss {
			s.fail(ErrClosed)
		}
	})
}

// gone ends a connection whose far end has been talking to another (this
// side restarted, or dropped the one it had): its report named a packet this
// one never sent. GONE goes in a report, which the far end reads whatever it
// thinks of the packet's numbers.
func (c *Conn) gone() {
	c.cfg.Logf("stream: the far end reports packets this connection never sent: it was talking to another; closing")
	pkt := reportPart(nil, []byte{fGone})
	if c.cfg.SendBatch != nil {
		_ = c.cfg.SendBatch([][]byte{pkt})
	} else if c.cfg.Send != nil {
		_ = c.cfg.Send(pkt)
	}
	c.Close()
}

// Ping makes the connection send a packet that asks for an acknowledgement:
// after the path under it changes, so that the far end learns the new one.
func (c *Conn) Ping() {
	select {
	case c.pingReq <- struct{}{}:
	default:
	}
}

// Dump describes the connection's state, for diagnosis.
func (c *Conn) Dump() string {
	r := make(chan string, 1)
	select {
	case c.dumpReq <- r:
		return <-r
	case <-c.done:
		return "closed"
	case <-time.After(time.Second):
		return "the connection's loop did not answer"
	}
}

// note records an event for Dump.
func (c *Conn) note(format string, a ...any) {
	c.trace[c.traceN%len(c.trace)] = time.Now().Format("15:04:05.000000 ") + fmt.Sprintf(format, a...)
	c.traceN++
}

func (c *Conn) dump(now time.Time) string {
	var b strings.Builder
	for i := c.traceN - len(c.trace); i < c.traceN; i++ {
		if i >= 0 {
			fmt.Fprintf(&b, "  | %s\n", c.trace[i%len(c.trace)])
		}
	}
	fmt.Fprintf(&b, "bbr round %d filled %v app-limited until %d (delivered %d)\n", c.cc.round, c.cc.filled, c.appLimitedUntil, c.delivered)
	if c.fwdQueueSamples > 0 || c.fwdQueueInvalid > 0 {
		fmt.Fprintf(&b, "owd fwdQueue %v (p50 %v max %v n=%d invalid=%d) recvBW %.0f sendBW %.0f revQueue %v useFwdOWD %v\n",
			c.fwdQueue, c.fwdQueueP50, c.fwdQueueMax, c.fwdQueueSamples, c.fwdQueueInvalid,
			c.obsRecvBW.get(), c.obsSendBW.get(), c.cc.revQueue, c.cfg.UseFwdOWD)
	}
	fmt.Fprintf(&b, "pn %d inflight %d cwnd %d unacked %d srtt %v minrtt %v pto#%d probes %d ping %v bbr %d bw %.0f nextSend %v lastRecv %v ago lossTime %v ackDue %v ctrl %d conn sent %d/%d recv %d/%d",
		c.pn, c.inflight, c.cc.cwnd(), len(c.unacked), c.srtt, c.minRTT, c.ptoCount, c.probesDue, c.pingDue, c.cc.mode, c.cc.bw.get(),
		c.nextSend.Sub(now), now.Sub(c.lastRecv), !c.arr.settleDue().IsZero(), !c.ackDue.IsZero(), len(c.ctrl), c.connSent, c.connPeerMax, c.connRecvd, c.connRecvMax)
	fmt.Fprintf(&b, "\nstripes %d not whole, %d being sent repairs, loss %.3f | receiving from %d: %d packets tracked, %d bytes kept, %d stripes known",
		len(c.stripes), len(c.supply), c.loss.share, c.store.base, c.store.tracked(), c.store.held, len(c.sets))
	for i, s := range c.stripes {
		if i >= 6 {
			fmt.Fprintf(&b, "\n  ...")
			break
		}
		fmt.Fprintf(&b, "\n  stripe %d: %d packets (%d that must arrive), closed %v done %v; on their way %d, held at the far end %d and %d repairs, missing %d; repairs on their way %d, made %d, supplied to %.2f",
			s.first, s.k, s.must, s.closed, s.done, s.fly, s.got, s.repGot, s.missing(), s.repFly, s.nextR, s.aim)
	}
	c.mu.Lock()
	for id, s := range c.streams {
		s.mu.Lock()
		fmt.Fprintf(&b, "\n  stream %d local %v open %v/%v sent %d (%d not yet there) buf %d fin %v/%v/%v peerMax %d | recv next %d high %d max %d fin %v segs %d readBuf %d err %v",
			id, s.local, s.openSent, s.openAcked, s.sendNext, s.unacked, s.sendQ.len(), s.writeClosed, s.finSent, s.finAcked, s.peerMax,
			s.recvNext, s.recvHigh, s.recvMax, s.finRecv, s.segCount, s.readQ.len(), s.err)
		s.mu.Unlock()
	}
	c.mu.Unlock()
	return b.String()
}

// Done is closed when the connection is.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Open starts a stream to addr (the far end connects there). Data written to it
// goes out at once, in the same packet as the request when it is there in time:
// nothing waits for the far end to answer.
func (c *Conn) Open(addr string) (*Stream, error) {
	if len(addr) > 255 {
		return nil, errors.New("stream: address too long")
	}
	mp := c.cfg.MaxPacket()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	if mp >= minPacketBytes {
		openLen := 1 + uvLen(c.nextID) + 1 + len(addr)
		if openLen > mp-repairOwnReserve-memberRoom-maxPacketHead {
			c.mu.Unlock()
			return nil, errors.New("stream: address too long for packet")
		}
	}
	s := newStream(c, c.nextID, addr, true)
	c.nextID += 2
	c.streams[s.id] = s
	c.mu.Unlock()
	c.signal()
	return s, nil
}

// Accept waits for a stream the peer opened.
func (c *Conn) Accept(ctx context.Context) (*Stream, error) {
	select {
	case s := <-c.accept:
		return s, nil
	case <-c.done:
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Stats is a snapshot of the connection's estimates.
type Stats struct {
	SRTT, MinRTT time.Duration
	Bandwidth    float64 // bytes per second
	Cwnd         int
	Inflight     int
	Streams      int
	// Repairs counts repair packets sent, and Repaired the stripes they went
	// for; Rebuilt, packets rebuilt from the peer's. Stripes counts the
	// stripes closed, and StripePackets the packets in them.
	Repairs, Repaired, Rebuilt uint64
	Stripes, StripePackets     uint64
	// RepairsIn counts the peer's repair packets that arrived; RepairsLate,
	// those of them that came for a stripe already whole; RepairsOver, those a
	// stripe held beyond what it needed when it became whole.
	RepairsIn, RepairsLate, RepairsOver uint64
	// Receiver-side per-stripe FEC recovery counters: stripes rebuilt via FEC,
	// stripes that experienced at least one rank-deficient retry before solving,
	// total rank-deficient decode attempts, and stripes solved with more repair
	// symbols than the theoretical minimum F*missing.
	StripesRebuilt, StripesRankRetried, RankDeficient, StripesExtraRepair uint64
	// Lost counts packets found lost; PTOs, probe timeouts.
	Lost, PTOs uint64
	// Spurious counts packets found lost that were acknowledged after all
	// (reordering taken for loss).
	Spurious uint64
	// Datagrams sent, dropped before they could go (too old, the queue full,
	// too large), received, and received but dropped unread because the
	// reader fell maxDatagramsIn behind.
	DatagramsSent, DatagramsDropped, DatagramsRecv, DatagramsOverrun uint64
	// Filled says startup has seen the pipe full at least once (the bandwidth
	// estimate is the path's, not a guess); Loss is the random loss measured,
	// or -1 when none was.
	Filled bool
	Loss   float64
	// SentBytes and SentPackets count what was handed to Send, every kind of
	// packet; LostBytes, the bytes of packets found lost; DeliveredBytes, of
	// packets acknowledged.
	SentBytes, SentPackets, LostBytes, DeliveredBytes uint64
	// Turns counts the turns of the connection's loop, by what woke it: a
	// packet that arrived, its timer, anything else (an application's write
	// or read, a ping). Flushes counts the batches handed to SendBatch.
	// Each turn is a sleep and a wake, and each batch a system call.
	Turns   [3]uint64
	Flushes uint64
	// Mode is the rate control's state ("startup", "drain", "probe-bw",
	// "probe-rtt"); PacingRate what it sends at now, bytes per second, the
	// loss it makes up for included; LossFactor that share; LossBelow and
	// LossAt the loss of packets sent below the estimated rate and at it;
	// Overdriven that the second is markedly the higher.
	Mode              string
	PacingRate        float64
	LossFactor        float64
	LossBelow, LossAt float64
	Overdriven        bool
	Knee              float64       // bytes per second: the rate held as the path's knee, 0 for none
	PathRTT           time.Duration // the shortest round trip the rate control goes by: the path's, with no queue on it
	// PacketLoss is the share of packets lost lately, whatever lost them.
	PacketLoss float64
	// Resume says what became of Config.Resume: "" (there was none),
	// "waiting" (for a round trip and more to send than the initial window),
	// "jumped", "validated", "retreated" or "not used: ...".
	Resume string
	// Receiver-clock forward-only OWD and delivery-rate parallel observation
	// (populated when Config.RecvClockOWD or Config.UseFwdOWD is enabled).
	FwdQueue        time.Duration // most recent valid forward-only OWD queue
	FwdQueueP50     time.Duration // median of recent valid forward-only OWD queue samples
	FwdQueueMax     time.Duration // maximum valid forward-only OWD queue observed
	FwdQueueSamples uint64        // count of valid forward-only OWD samples
	FwdQueueInvalid uint64        // count of rejected OWD/clock samples (clock jump, invalid delta)
	RecvRate        float64       // receiver-clock delivery rate (bytes/sec, windowed max over bwRounds)
	SendRate        float64       // sender-clock delivery rate (bytes/sec, windowed max over bwRounds)
	LastRecvRate    float64       // most recent valid receiver-clock rate sample (bytes/sec)
	LastSendRate    float64       // most recent valid sender-clock rate sample (bytes/sec)
}

// Stats reads the estimates as the connection last published them.
func (c *Conn) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snap
}

// publish refreshes what Stats returns; the loop calls it.
func (c *Conn) publish() {
	st := Stats{SRTT: c.srtt, MinRTT: c.minRTT, Bandwidth: c.cc.bw.get(), Cwnd: c.cc.cwnd(), Inflight: c.inflight,
		Repairs: c.repairsSent, Repaired: c.repaired, Rebuilt: c.rebuilt,
		RepairsIn: c.repairsIn, RepairsLate: c.repairsLate, RepairsOver: c.repairsOver,
		StripesRebuilt: c.stripesRebuilt, StripesRankRetried: c.stripesRankRetried,
		RankDeficient: c.rankDeficient, StripesExtraRepair: c.stripesExtraRepair,
		Stripes: c.stripesClosed, StripePackets: c.stripePackets,
		Lost: c.lostCount, PTOs: c.ptoTotal,
		Filled: c.cc.filled, Loss: -1, Resume: c.cr.outcome, Spurious: c.spurious,
		DatagramsRecv: c.dgRecv, DatagramsOverrun: c.dgOverrun,
		SentBytes: c.sentBytes, SentPackets: c.sentPackets, LostBytes: c.lostBytes, DeliveredBytes: c.delivered,
		Turns: c.turns, Flushes: c.flushes,
		Mode: c.cc.mode.String(), PacingRate: c.cc.pacingRate(c.srtt), LossFactor: c.cc.lossFactor(),
		LossBelow: c.cc.lossDown, LossAt: c.cc.lossUp, Overdriven: c.cc.congested, Knee: c.cc.knee, PathRTT: c.cc.minRTT,
		PacketLoss: c.loss.share,
		FwdQueue: c.fwdQueue, FwdQueueP50: c.fwdQueueP50, FwdQueueMax: c.fwdQueueMax,
		FwdQueueSamples: c.fwdQueueSamples, FwdQueueInvalid: c.fwdQueueInvalid,
		RecvRate: c.obsRecvBW.get(), SendRate: c.obsSendBW.get(),
		LastRecvRate: c.lastRecvRate, LastSendRate: c.lastSendRate}
	if c.cc.fateRuns > 0 {
		st.Loss = c.cc.lossDown
	}
	c.lossPermille.Store(uint32(c.loss.share * 1000))
	c.mu.Lock()
	st.Streams = len(c.streams)
	st.DatagramsSent, st.DatagramsDropped = c.dgSent, c.dgDropped
	c.snap = st
	c.mu.Unlock()
}

// PacketLoss is the share of packets lost lately, as last published. It takes
// no lock: SendBatch may call it.
func (c *Conn) PacketLoss() float64 { return float64(c.lossPermille.Load()) / 1000 }

func (c *Conn) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Conn) run() {
	t := time.NewTimer(time.Hour)
	defer t.Stop()
	defer c.releaseStripeResources()
	for {
		select {
		case p := <-c.in:
			c.turns[0]++
			// Count packets already queued BEFORE reading the clock so
			// preemption between time.Now() and len(c.in) cannot backdate
			// newly arriving packets into an earlier timestamp; packets
			// dequeued after this batch read a fresh clock.
			pending := len(c.in)
			now := time.Now()
			c.onPacket(p, now)
			for i := 0; i < 256; i++ { // take what else is waiting before replying
				select {
				case p := <-c.in:
					if i >= pending {
						pending = i + 1 + len(c.in)
						now = time.Now()
					}
					c.onPacket(p, now)
					continue
				default:
				}
				break
			}
		case res := <-c.rebuildRes:
			c.turns[0]++
			now := time.Now()
			c.onAsyncRebuilt(res, now)
			for {
				select {
				case res := <-c.rebuildRes:
					c.onAsyncRebuilt(res, now)
					continue
				default:
				}
				break
			}
		case <-c.wake:
			c.turns[2]++
		case <-c.pingReq:
			c.turns[2]++
			c.pingDue = true
		case r := <-c.dumpReq:
			r <- c.dump(time.Now())
		case <-t.C:
			c.turns[1]++
		case <-c.done:
			return
		}
		now := time.Now()
		c.onTimers(now)
		c.sendAll(now)
		c.reap()
		c.publish()
		t.Reset(c.nextDeadline(time.Now()))
	}
}

// ---- receiving ----

func (c *Conn) onPacket(p []byte, now time.Time) {
	var frameBuf [8]frame
	pn, below, frames, err := parsePacketInto(p, frameBuf[:0], &c.rxTally)
	if err != nil || below > pn {
		return
	}
	c.lastRecv = now
	// What the peer reports of what arrived there comes first, and by itself
	// when it has nothing else to send: it has no number, and none of what
	// follows -- what is counted, kept, acknowledged -- is about it.
	nr := 0
	for nr < len(frames) && isReport(frames[nr].typ) {
		nr++
	}
	c.onFrames(frames[:nr], now, nil)
	if frames = frames[nr:]; pn == 0 {
		return
	}
	c.recvAdvance(pn - below)
	// A packet with a number asks to be reported. One that says it is of a stripe is kept, to rebuild
	// the stripe's others with.
	eliciting := false
	var repair *frame
	of, index := memberOf(pn, frames)
	for i := range frames {
		switch frames[i].typ {
		case fTally, fTallyClock, fMember, fSeen:
		case fRepair, fRepairFull, fRepairH12:
			eliciting, repair = true, &frames[i]
		default:
			eliciting = true
		}
	}
	isMember := of != 0
	// Below the watermark nothing is new: what mattered there has arrived.
	dup := c.store.got(pn)
	fresh := !c.store.arrived(pn)
	if !dup {
		// What cannot be kept is dropped unacknowledged, as the path might
		// have dropped it: the sender counts on what it hears acknowledged
		// being held.
		if (isMember && (c.store.held > c.recvCap() || !c.setFits(of))) || (repair != nil && !c.setFits(repair.off)) {
			return
		}
		var keep []byte
		if isMember {
			keep = ownPart(p) // as its stripe has it
		}
		if !c.store.put(pn, keep, of, index, true) {
			// If pn exceeds maxRecvSpan while an older stripe pins base, still
			// accept repair frames targeting an already-tracked stripe so rescue
			// repairs cannot be deadlocked by the span they unblock.
			if !isMember && repair != nil {
				if _, ok := c.findSet(repair.off); ok {
					c.onRepair(repair, now, false)
					c.ackNow = true
				}
			}
			return
		}
		if isMember {
			set := c.setOf(of)
			set.got++
			if set.firstAt.IsZero() {
				set.firstAt = now
			}
		}
	} else if fresh {
		if sl := c.store.slot(pn); sl != nil {
			sl.arrived = true
		}
	}
	// The sender waits to hear of a number given up, and of one it was told
	// was missing that came after all. Of a packet that is only out of
	// order, within the wait, there is nothing to tell it.
	top, settled := c.arr.top, c.arr.settled
	c.arr.add(pn, len(p), now, fresh)
	c.seenSaid++
	if pn > top {
		if c.arr.settle(now) {
			c.ackNow = true
		}
	} else if eliciting && pn < settled {
		c.ackNow = true
	}
	if eliciting {
		c.elicitedNoAk++
		if c.elicitedNoAk >= c.ackThresh {
			c.ackNow = true
		} else if c.ackDue.IsZero() {
			c.ackDue = now.Add(c.ackDelay)
		}
	}
	if dup {
		return
	}
	c.onFrames(frames, now, nil)
	if isMember && len(c.sets) > 0 {
		c.setsOnData(of, now)
	}
}

// memberOf reads from a packet's frames which stripe it is of, by the
// stripe's first packet, and its index there; 0 if it is of none.
func memberOf(pn uint64, frames []frame) (first uint64, index int) {
	for i := range frames {
		if f := &frames[i]; f.typ == fMember && f.off < pn && f.id < stripeMax {
			return pn - f.off, int(f.id)
		}
	}
	return 0, 0
}

// onRebuilt takes a packet rebuilt from repairs. It has reached this end,
// but the path lost it: it is not acknowledged as one that arrived.
// owner, when non-nil, is a ref-counted pooled FEC decode result backing b.
func (c *Conn) onRebuilt(b []byte, owner *stripeDecodeResult, now time.Time) {
	var frameBuf [8]frame
	pn, _, frames, err := parsePacketInto(b, frameBuf[:0], nil)
	if err != nil || c.store.got(pn) || !c.store.put(pn, nil, 0, 0, false) { // its stripe is whole: where it was in it no longer matters
		return
	}
	c.rebuilt++
	c.onFrames(frames, now, owner)
}

// onFrames acts on a packet's frames. owner, when non-nil, backs the packet's
// slices via a ref-counted pooled FEC decode result.
func (c *Conn) onFrames(frames []frame, now time.Time, owner *stripeDecodeResult) {
	for i := range frames {
		f := &frames[i]
		switch f.typ {
		case fTally, fTallyClock:
			c.onTally(f.tally, now)
		case fGone:
			c.cfg.Logf("stream: the far end has no connection this one was talking to: closing")
			c.Close()
		case fSeen:
			if f.max > 0 {
				c.told = lossShare{share: float64(f.off) / float64(f.max), seen: int(min(f.max, lossSpan))}
			}
		case fRepair, fRepairFull, fRepairH12:
			c.onRepair(f, now, owner != nil)
		case fDatagram:
			if s := c.peerStream(f.id); s != nil {
				if s.pushDatagram(append([]byte(nil), f.data...)) {
					c.dgOverrun++
				}
				c.dgRecv++
			}
		case fAckFreq:
			if f.id > c.peerAfSeq {
				c.peerAfSeq = f.id
				c.ackThresh = int(min(max(f.max, 1), ackEvery))
				c.ackDelay = min(time.Duration(f.off)*time.Microsecond, c.cfg.MaxAckDelay)
			}
		case fStream:
			if s := c.peerStream(f.id); s != nil {
				c.onStreamDataCopy(s, f.off, f.data, f.fin, owner)
			} else {
				c.lateData(f.id, f.off+uint64(len(f.data)))
			}
		case fOpen:
			if s := c.peerStream(f.id); s != nil {
				s.mu.Lock()
				announce := s.addr == "" && !s.accepted
				s.addr = f.addr
				s.accepted = s.accepted || announce
				s.mu.Unlock()
				if announce {
					select {
					case c.accept <- s:
					default:
						c.resetStream(s, 1)
					}
				}
			}
		case fWindows:
			// What the far end holds, where it is not the usual: every
			// stream begins there, and those it has not yet moved on stand
			// there now.
			if !c.connTold {
				c.connPeerMax = f.max
			}
			c.mu.Lock()
			c.peerWindow = f.id
			for _, s := range c.streams {
				s.mu.Lock()
				if !s.peerTold {
					s.peerMax = f.id
				}
				s.mu.Unlock()
			}
			c.mu.Unlock()
		case fMaxData:
			if f.id == 0 {
				c.connTold = true
				if f.max > c.connPeerMax {
					c.connPeerMax = f.max
				}
			} else if s := c.stream(f.id); s != nil {
				s.mu.Lock()
				if f.max >= s.peerMax || !s.peerTold { // the same again: its reader has read on (queueWindowUpdates)
					s.peerMax, s.heardAt = f.max, s.sendNext
				}
				s.peerTold = true
				s.mu.Unlock()
			}
		case fReset:
			if s := c.stream(f.id); s != nil {
				s.mu.Lock()
				s.resetRecv = true
				s.writeOffLocked()
				s.mu.Unlock()
				s.fail(ErrReset)
			}
		}
	}
}

func (c *Conn) stream(id uint64) *Stream {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.streams[id]
}

// peerStream finds a stream by number, making one when the peer opens it.
func (c *Conn) peerStream(id uint64) *Stream {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.lastPeerStream; s != nil && s.id == id && !c.closed {
		return s
	}
	if s := c.streams[id]; s != nil {
		c.lastPeerStream = s
		return s
	}
	peerOdd := !c.cfg.Client
	if id == 0 || (id%2 == 1) != peerOdd || c.closed {
		return nil // ours and gone, or not a number the peer may use
	}
	if _, gone := c.forgotten[id]; gone {
		return nil // finished here; this is a late copy
	}
	n := 0
	for sid := range c.streams {
		if (sid%2 == 1) == peerOdd {
			n++
		}
	}
	if n >= c.cfg.MaxStreams {
		return nil
	}
	s := newStream(c, id, "", false)
	c.streams[id] = s
	c.lastPeerStream = s
	return s
}

func (c *Conn) onStreamData(s *Stream, off uint64, data []byte, fin bool) {
	c.onStreamDataCopy(s, off, data, fin, nil)
}

func (c *Conn) onStreamDataCopy(s *Stream, off uint64, data []byte, fin bool, owner *stripeDecodeResult) {
	end := off + uint64(len(data))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resetRecv || s.resetSent {
		// The peer counted what it sent of a stream that is reset against the
		// connection's window: taken as read, it is given back.
		if end > s.recvHigh {
			c.connRecvd += end - s.recvHigh
			s.recvHigh = end
		}
		s.writeOffLocked()
		return
	}
	// A peer that has not heard this end's windows takes them for the usual
	// ones: what it sends by that is taken, not held against it.
	if end > s.recvMax+max(defaultStreamWindow, c.cfg.StreamWindow)-c.cfg.StreamWindow {
		s.mu.Unlock()
		c.resetStream(s, 2) // the peer ignored flow control
		s.mu.Lock()
		return
	}
	if s.readClosed && end > s.recvNext && len(data) > 0 {
		// Closed here, and the peer still sends: as TCP answers data for a
		// closed socket with a reset, so that the far end stops (a download
		// abandoned half way would otherwise go on to its end, unread).
		s.mu.Unlock()
		c.resetStream(s, resetStopped)
		s.mu.Lock()
		return
	}
	if fin {
		s.finRecv, s.recvFinOff = true, end
	}
	if end > s.recvHigh {
		c.connRecvd += end - s.recvHigh
		s.recvHigh = end
	}
	if end > s.recvNext && len(data) > 0 {
		if off > s.recvNext {
			s.keepSegment(off, data, owner) // ahead of a gap
		} else {
			s.deliverLocked(data[s.recvNext-off:])
			// Pull in the kept segments the stream now reaches, in order of
			// offset; retransmissions may cut the bytes differently than the
			// first sending, so they can overlap what is delivered and each other.
			s.drainSegmentsLocked()
		}
	}
	s.cond.Broadcast()
}

func (c *Conn) updateRTT(sample, ackDelay time.Duration) {
	if sample <= 0 {
		return
	}
	c.latestRTT = sample
	if c.minRTT == 0 || sample < c.minRTT {
		c.minRTT = sample
	}
	if ackDelay > c.cfg.MaxAckDelay {
		ackDelay = c.cfg.MaxAckDelay
	}
	adj := sample
	if sample-ackDelay >= c.minRTT {
		adj = sample - ackDelay
	}
	if c.srtt == 0 {
		c.srtt, c.rttvar = adj, adj/2
		return
	}
	d := c.srtt - adj
	if d < 0 {
		d = -d
	}
	c.rttvar = (3*c.rttvar + d) / 4
	c.srtt = (7*c.srtt + adj) / 8
}

func (c *Conn) onFramesAcked(p *sentPacket) {
	for _, f := range p.frames {
		switch f.typ {
		case fStream:
			if s := c.stream(f.id); s != nil {
				s.mu.Lock()
				s.unacked -= f.len
				if f.fin {
					s.finAcked = true
				}
				s.mu.Unlock()
			}
		case fOpen:
			if s := c.stream(f.id); s != nil {
				s.mu.Lock()
				s.openAcked = true
				s.mu.Unlock()
			}
		case fReset:
			if s := c.stream(f.id); s != nil {
				s.mu.Lock()
				s.resetAcked = true
				s.mu.Unlock()
			}
		}
	}
}

// compact gives back the room of a list of packets that has shrunk.
func (c *Conn) compact() {
	if len(c.unacked) > 256 && cap(c.unacked) > 4*len(c.unacked) {
		c.unacked = append([]*sentPacket(nil), c.unacked...)
	}
}

// A report for every eighth packet, or within 5 ms, keeps a sender with a
// window of hundreds of packets clocked while sparing both ends the cost of
// reports; a sender whose window holds a handful -- a path of little delay or
// little rate -- would send them and then wait for the timer, every round
// trip: four packets every 5 ms on a loopback. As
// draft-ietf-quic-ack-frequency has it, the sender says what it needs: an
// report for every quarter of its window, at most every eighth packet, and none
// later than a quarter of a round trip (but 1 ms, the timers' grain, at
// least, and the 5 ms the probe timeout allows for, at most).
func (c *Conn) queueAckFrequency() {
	if c.srtt == 0 {
		return
	}
	mp := c.cfg.MaxPacket()
	if mp < minPacketBytes {
		return
	}
	every := ackEveryFor(c.cc.cwnd(), mp)
	delay := min(max(c.srtt/4, time.Millisecond), c.cfg.MaxAckDelay)
	if every == c.afThresh && delay > c.afDelay*3/4 && delay < c.afDelay*5/4 {
		return
	}
	c.afSeq++
	c.afThresh, c.afDelay = every, delay
	c.ctrl = append(c.ctrl, ctrlFrame{typ: fAckFreq, id: c.afSeq, max: uint64(every), off: uint64(delay / time.Microsecond)})
}

// ackEveryFor is how many packets a sender whose window is cwnd bytes lets its
// peer receive before a report: those of a quarter of the window, one at least
// and ackEvery at most.
func ackEveryFor(cwnd, maxPacket int) int {
	return min(max(cwnd/(4*maxPacket), 1), ackEvery)
}

func (c *Conn) pto() time.Duration {
	srtt, v := c.srtt, c.rttvar
	if srtt == 0 {
		srtt, v = c.cfg.InitialRTT, c.cfg.InitialRTT/2
	}
	if 4*v < time.Millisecond {
		v = time.Millisecond / 4
	}
	return (srtt + 4*v + c.cfg.MaxAckDelay) << c.ptoCount
}

func (c *Conn) onTimers(now time.Time) {
	if c.cfg.IdleTimeout > 0 && now.Sub(c.lastRecv) > c.cfg.IdleTimeout {
		c.cfg.Logf("stream: nothing heard for %v: closing", c.cfg.IdleTimeout)
		c.Close()
		return
	}
	if c.keepsAlive() && !c.pingDue && now.Sub(c.lastSendAt) >= c.cfg.Keepalive {
		c.pingDue = true
	}
	if c.inflight > 0 && !c.lastEliciting.IsZero() && !now.Before(c.lastEliciting.Add(c.pto())) {
		// Nothing has been heard for a probe timeout: send probes, which go out
		// whatever the window says, and wait twice as long for the next.
		c.ptoCount++
		c.ptoTotal++
		c.note("probe timeout #%d, inflight %d", c.ptoCount, c.inflight)
		if c.ptoCount > 10 {
			c.ptoCount = 10
		}
		c.probesDue = maxPTOProbes
		c.lastEliciting = now
	}
	if !c.ackDue.IsZero() && !now.Before(c.ackDue) {
		c.ackNow = true
	}
	if due := c.arr.settleDue(); !due.IsZero() && !now.Before(due) && c.arr.settle(now) {
		c.ackNow = true // a number waited for is now taken as lost: the sender waits to hear it
	}
	c.quietTimer(now)
	c.markTimer(now)
}

func (c *Conn) nextDeadline(now time.Time) time.Duration {
	next := now.Add(time.Hour)
	consider := func(t time.Time) {
		if !t.IsZero() && t.Before(next) {
			next = t
		}
	}
	consider(c.ackDue)
	consider(c.arr.settleDue())
	if c.cfg.IdleTimeout > 0 {
		consider(c.lastRecv.Add(c.cfg.IdleTimeout + time.Millisecond))
	}
	if c.keepsAlive() {
		consider(c.lastSendAt.Add(c.cfg.Keepalive))
	}
	consider(c.quietDue)
	consider(c.markDue)
	if c.inflight > 0 && !c.lastEliciting.IsZero() {
		consider(c.lastEliciting.Add(c.pto()))
	}
	mp := c.cfg.MaxPacket()
	for _, s := range c.supply {
		if !s.done && !s.mtuBlockedUntil.IsZero() {
			consider(s.mtuBlockedUntil)
		}
	}
	if c.wantSendAt(now, mp) && c.windowOpen(mp) {
		consider(c.paceWake())
	}
	d := next.Sub(now)
	if d < 0 {
		d = 0
	}
	if mp < minPacketBytes && d < noPacketPoll {
		// No packet can go: the tunnel under the connection is between
		// links. What is due stays due, and with nothing to send it by the
		// loop came straight back, a processor's worth for as long as that
		// lasted. It looks again a little later instead; nothing tells it
		// when a packet can go.
		d = noPacketPoll
	}
	return d
}

// keepsAlive says whether keepalive pings are in order: with a stream open
// and nothing in flight. The timer that sends them and the deadline that
// wakes the loop for it both ask here. (The deadline did not look at the
// streams: with none open no ping was sent, the deadline stayed in the
// past, and the loop woke at once, over and over -- a processor to each
// connection from the keepalive's time after its last stream closed until
// the idle timeout closed it.)
func (c *Conn) keepsAlive() bool {
	if c.cfg.Keepalive <= 0 || c.inflight != 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.streams) > 0
}

// ---- sending ----

// windowOpen says whether the window lets a packet of size bytes go.
//
// The repairs of a stripe supplied because the sender stopped are held to
// twice the window: they complete what the window has let go already, and
// the window of a connection that sends in bursts is the size of its bursts,
// not of the path. Held to it, the repairs of a 64 kB response on a path
// losing a fifth went half at once and half a round trip later, when the
// first acknowledgements made room -- and one response in six, short of
// symbols until then, took that trip longer.
func (c *Conn) windowOpen(size int) bool {
	w := c.cc.cwnd()
	if c.inflight+size <= w {
		return true
	}
	if c.cc.mode != bbrProbeRTT && c.inflight+size <= 2*w && len(c.supply) > 0 {
		headLen := c.peekHeadLen()
		for _, s := range c.supply {
			if !s.done && s.tail && c.stripeWants(s) && (headLen+s.repairFrameLen() <= size || s.canDowngradeHalf(headLen, size)) {
				return true // (not in ProbeRTT, which is there to empty the path)
			}
		}
	}
	return false
}

// hasUnsent says whether there is something yet to go: repairs owed, or data
// a stream holds unsent, whether or not the peer's window lets it go now.
func (c *Conn) hasUnsent() bool {
	if len(c.supply) > 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.dgOut) > 0 {
		return true
	}
	for _, s := range c.streams {
		s.mu.Lock()
		u := !s.resetSent && !s.resetRecv && s.sendNext < s.finOff()
		s.mu.Unlock()
		if u {
			return true
		}
	}
	return false
}

func (c *Conn) wantSend() bool {
	return c.wantSendAt(time.Now(), c.cfg.MaxPacket())
}

func (c *Conn) wantSendAt(now time.Time, mp int) bool {
	if len(c.ctrl) > 0 || c.probesDue > 0 || c.pingDue || c.hasReadySupply(now, mp) {
		return true
	}
	c.mu.Lock()
	if len(c.dgOut) > 0 {
		c.mu.Unlock()
		return true
	}
	defer c.mu.Unlock()
	left := c.creditLeft()
	for _, s := range c.streams {
		s.mu.Lock()
		w := s.hasSendable(left)
		s.mu.Unlock()
		if w {
			return true
		}
	}
	return false
}

func (c *Conn) sendAll(now time.Time) {
	c.queueWindowUpdates(now)
	c.queueAckFrequency()
	defer func() {
		c.flush(now)
		c.wakeWriters()
	}()
	c.crCheck(now)
	c.stripesReview(now)
	if c.inflight == 0 {
		c.cc.onIdle(now)
	}
	if c.backlog == 0 && c.inflight > 0 {
		// All sent, the window full or not: the burst has ended as far as new
		// data goes, and waiting for room in the window to notice would hold
		// its last repairs back a round trip.
		c.quiet(now, false)
	}
	if c.inflight == 0 && c.backlog > 0 && c.backlog <= maxShortBurst && c.burstLeft <= 0 {
		srtt := c.srtt
		if srtt == 0 {
			srtt = c.cfg.InitialRTT
		}
		c.burstLeft = int(c.backlog)
		c.burstRate = float64(c.backlog) / (srtt / 4).Seconds()
	}
	// What is waiting to go: the streams' data, and a packet at least for
	// each stripe being sent repairs.
	waiting := c.backlog + uint64(len(c.supply))*uint64(c.cfg.MaxPacket())
	if bdp := c.cc.bdp(); (c.cc.bw.get() > 0 && uint64(c.inflight)+waiting < uint64(bdp)) ||
		(c.cc.bw.get() == 0 && waiting < uint64(c.cfg.MaxPacket()) && c.inflight < c.cc.cwnd()) {
		// What is in flight and waiting cannot fill the pipe: a burst shorter
		// than the path's worth measures how fast it was sent, not how fast
		// the path is, and its rate samples must not lower the estimate.
		// Before there is an estimate, Linux's rule: less than a packet
		// waiting, and room in the window. The first sample otherwise came
		// from a lone datagram or a short request, a few hundred bytes a
		// second, and was taken for a measure of the path.
		c.appLimitedUntil = max(c.appLimitedUntil, c.delivered+uint64(c.inflight)+waiting+1)
	}
	batched := c.cfg.SendBatch != nil
	nowStale := false
	for i := 0; i < 1024; i++ {
		mp := c.cfg.MaxPacket()
		if mp < minPacketBytes {
			c.heldAt = time.Time{}
			return
		}
		probe := c.probesDue > 0
		if probe {
			c.heldAt = time.Time{}
		}
		cwndNormal := c.inflight+mp <= c.cc.cwnd()
		cwndOK := cwndNormal || c.windowOpen(mp)
		tailOnly := !probe && !cwndNormal
		if nowStale && !probe && cwndOK && !c.paceMaySend(now) {
			now = time.Now()
			nowStale = false
		}
		if !probe && !(cwndOK && c.paceMaySend(now)) {
			if c.ackNow {
				c.sendPacket(now, mp, false, false) // a report alone, which neither window nor pacing holds back
			}
			if !c.wantSendAt(now, mp) {
				// The last of the data went out just now: nothing will wake the
				// loop for it until acknowledgements return, a round trip on.
				c.heldAt = time.Time{}
				c.quiet(now, false)
			} else if !cwndOK {
				c.heldAt = time.Time{}
				c.quiet(now, true)
			} else if c.heldAt.IsZero() {
				c.heldAt = now // pacing holds what there is to send: how long, bbr is told
			}
			return // a report, or the pacing timer brings the loop back
		}
		prevFlushes := c.flushes
		prevShortWaiting := c.shortWaiting
		sent, eliciting := c.sendPacket(now, mp, true, tailOnly)
		if !sent {
			if prevShortWaiting && !c.shortWaiting && len(c.supply) > 0 {
				continue
			}
			c.heldAt = time.Time{}
			if cwndNormal && !c.hasUnsent() {
				// Nothing to send with room to send it: rates measured now say
				// little about the path, and a burst may have ended. (Data held
				// back by the peer's window is not this: the sender has data,
				// and the path is what it would measure -- as Linux has it. Taken
				// for application-limited, such pauses kept startup from ever
				// seeing the pipe full on a path losing a fifth of its packets,
				// where holes at the receiver often close its window.)
				c.appLimitedUntil = c.delivered + uint64(c.inflight) + 1
				c.quiet(now, false)
			}
			return
		}
		if probe && eliciting {
			c.probesDue--
		}
		if !eliciting {
			if !c.wantSendAt(now, mp) {
				c.heldAt = time.Time{}
				return // a report went out alone: there was no data
			}
			continue
		}
		if !c.heldAt.IsZero() {
			if d := now.Sub(c.heldAt); d > 0 {
				c.cc.gap(d)
			}
			c.heldAt = time.Time{}
		}
		// Refresh now on every unbatched send, immediately after a batch flush,
		// or every 16 packets within a batch so sentPacket.at stays tight
		// without a clock read per queued packet.
		if !batched || c.flushes != prevFlushes || (i&15) == 15 {
			now = time.Now()
			nowStale = false
		} else {
			nowStale = true
		}
	}
}

func (c *Conn) hasBulkWork() bool {
	return c.bulkWaiting || len(c.supply) > 0
}

func (c *Conn) shortPreemptActive() bool {
	return c.shortWaiting && c.shortHold == 0 && (c.bulkWaiting || len(c.supply) > 0 || (c.open != nil && (c.open.short || c.open.k >= shortFlowBurst)))
}

func (c *Conn) onNonShortPacket() {
	c.shortSent = 0
	if c.shortHold > 0 {
		c.shortHold--
	}
}

func (c *Conn) anyShortSendable(ss []*Stream, start int) bool {
	n := len(ss)
	left := c.creditLeft()
	for j := start; j < n; j++ {
		st := ss[(int(c.pn)+j)%n]
		st.mu.Lock()
		w := st.isShortFlow() && st.hasSendable(left)
		st.mu.Unlock()
		if w {
			return true
		}
	}
	return false
}

// sendPacket builds one packet: the report when one is due, then either a repair
// that is owed, or control frames and new data, streams in turn. withData
// false sends only a report. tailOnly restricts sending above normal cwnd to
// quiet-tail repairs (or a standalone report if ackNow). It says whether a
// packet went out and whether it had a number.
func (c *Conn) sendPacket(now time.Time, maxPacket int, withData, tailOnly bool) (bool, bool) {
	if !tailOnly {
		c.stripeFull(now)
		if withData && c.open != nil && c.open.short && (!c.shortWaiting || c.shortHold > 0) && c.hasBulkWork() {
			c.stripeClose(c.open, now, c.open.sure())
		}
	}
	c.pn++
	pn := c.pn
	c.newData = false
	c.pktShort = false
	mark := c.watermark(pn)
	c.headLen = uvLen(pn) + uvLen(pn-mark)
	// Repairs go before new data, the oldest stripe's first: it is what the
	// far end is waiting behind. A probe with nothing owed sends one too.
	// Peek the repair frame length BEFORE generating a repair symbol or
	// advancing rep.nextR so an ackNow preemption never wastes a repair row.
	var rep *stripe
	repFrameLen := 0
	if withData {
		if rep = c.stripeOwingFor(now, c.headLen, maxPacket, tailOnly); rep == nil && !tailOnly && c.probesDue > 0 {
			rep = c.stripeProbe(now, c.headLen, maxPacket)
		}
		if rep != nil {
			repFrameLen = rep.repairFrameLen()
			if c.headLen+repFrameLen > maxPacket {
				// Current MTU cannot carry a repair for this stripe; never emit >MTU.
				rep, repFrameLen = nil, 0
			}
		}
		if tailOnly && rep == nil {
			// Tail-repair 2*cwnd window exception must never fall through to new
			// data or fPing; only a standalone ackNow report may be emitted.
			withData = false
		}
	}
	// A datagram cannot be cut, and one of the largest size fills a packet.
	// What is written before it -- a report, the count of what arrived -- can
	// wait or go by itself, and does when the two do not fit one packet.
	// (Written first regardless, a report of some length left the datagram
	// neither room nor a packet: one that fitted a packet by itself was
	// dropped as too large for any, and behind a report that was only riding
	// nothing was sent at all and the loop turned until the report came due.)
	maxOwn := maxPacket - repairOwnReserve
	need := 0
	soloHalf := false
	if withData && rep == nil {
		need = c.datagramHead()
		if need > 0 && c.headLen+need > maxOwn-memberRoom && c.headLen+need <= maxPacket-memberRoom {
			// Accepted before an MTU shrink: fits in maxPacket but exceeds maxOwn.
			// Put it in its own half-packet stripe so it is neither dropped nor >MTU.
			soloHalf = true
		}
	}
	// The reports go ahead of the packet's own content (wire.go). before is
	// what a packet holds ahead of its frames with n bytes of them.
	var reports []byte
	before := func(n int) int { return 1 + uvLen(uint64(n)) + n + c.headLen }
	// Bound report size so even a report-only packet never exceeds maxPacket.
	seenReserve := 0
	if c.cfg.Arrived != nil {
		seenReserve = seenRoom
	}
	maxTallyBytes := maxPacket - (1 + uvLen(uint64(maxPacket))) - seenReserve
	// A report that is due only by its timer rides along with whatever
	// else goes; it does not go alone before then.
	hasAck, ackRides := false, !c.ackNow
	if (c.ackNow || (!c.ackDue.IsZero() && withData)) && !c.arr.topAt.IsZero() {
		ack := c.appendSeen(c.appendReportBounded(c.reportBuf[:0], now, maxTallyBytes))
		c.reportBuf = ack
		n := before(len(ack))
		frameNeed := need
		if withData && rep == nil && frameNeed == 0 && n+280 > maxPacket-memberRoom {
			frameNeed = c.minFrameNeed()
		}
		if (rep != nil && n+repFrameLen > maxPacket) || (withData && rep == nil && frameNeed > 0 && n+frameNeed > maxPacket-memberRoom) {
			if c.ackNow {
				// No room for both: the report goes first, alone, and the
				// repair or data in the next packet.
				rep, repFrameLen, withData, soloHalf = nil, 0, false, false
				reports, hasAck = ack, true
			}
		} else {
			reports, hasAck = ack, true
		}
	}
	// The tunnel's count of what arrived here rides with whatever else goes,
	// once there is more to it than was last said.
	saw := hasAck
	if n := before(seenRoom); !hasAck && (c.seenSaid >= seenEvery || !c.seenOnce) && (rep == nil || n+repFrameLen <= maxPacket) &&
		(need == 0 || n+need <= maxPacket-memberRoom) {
		reports = c.appendSeen(c.reportBuf[:0])
		c.reportBuf = reports
		saw = len(reports) > 0
	}
	pktCap := maxPacket
	if !withData {
		pktCap = len(reports) + 8 + c.headLen
	} else if rep != nil {
		pktCap = min(maxPacket, len(reports)+8+c.headLen+repFrameLen)
	}
	var tb *txBuf
	var b []byte
	if c.cfg.SendBatch != nil {
		tb = c.getTxBuf(pktCap)
		b = reportPart(tb.b, reports)
	} else {
		b = reportPart(make([]byte, 0, pktCap), reports)
	}
	own := len(b) // where the packet's own content begins
	b = binary.AppendUvarint(binary.AppendUvarint(b, pn), pn-mark)
	var frameBuf [8]sentFrame
	frames := frameBuf[:0]
	var of *stripe // the stripe this packet is of, if it turns out to carry something
	isMember, must := false, false
	if rep != nil {
		// Single commit point: generate the repair symbol directly into b and
		// advance nextR only after the repair packet is committed to emit.
		var typ byte
		var ok bool
		b, typ, ok = c.appendStripeRepair(b, rep)
		if ok {
			frames = append(frames, sentFrame{typ: typ})
		} else {
			rep = nil
		}
	} else if withData {
		sourceLimit := min(maxPacket, own+maxOwn) - memberRoom
		ownLimit := maxOwn - memberRoom
		soloLimit := maxPacket - memberRoom
		if soloHalf {
			if c.open != nil {
				c.stripeClose(c.open, now, c.openCloseConf(c.open))
			}
			sourceLimit = soloLimit
			ownLimit = soloLimit
		}
		b, frames = c.fill(b, sourceLimit, ownLimit, soloLimit, frames)
		if len(frames) == 0 && (c.pingDue || c.probesDue > 0) && len(b)+1 <= maxPacket {
			b = append(b, fPing)
			frames = append(frames, sentFrame{typ: fPing})
		}
		if isMember, must = member(frames); isMember {
			// It says, last of all, which stripe it is of and where in it.
			var index int
			of, index = c.stripeFor(pn, now)
			first := pn
			if of != nil {
				first = of.first
			}
			b = appendMember(b, index, pn-first)
		}
	}
	if tb != nil {
		tb.b = b
	}
	if len(frames) == 0 && (!hasAck || ackRides) {
		if tb != nil {
			tb.refs = 1
			c.putTxBuf(tb)
		}
		c.pn--
		return false, false
	}
	if hasAck {
		c.ackNow, c.ackDue, c.elicitedNoAk = false, time.Time{}, 0
		c.reportsSent(now)
	}
	if saw {
		c.seenSaid, c.seenOnce = 0, true
	}
	if len(frames) == 0 {
		// Reports alone: they go without a number, and the one taken for
		// this packet is the next packet's.
		c.pn--
		if tb != nil {
			tb.refs = 1
		}
		c.emit(now, 0, b[:own], tb)
		return true, false
	}
	// Hold a second reference on tb BEFORE emit() for stripe members: emit()
	// may flush outq immediately when len(outq) == maxBatch, while the stripe
	// still needs b[own:] until ensureStripeEncoder() or stripeDone().
	if tb != nil {
		if isMember {
			tb.refs = 2
		} else {
			tb.refs = 1
		}
	}
	c.emit(now, pn, b, tb)
	c.pingDue = false
	c.lastSendAt = now
	if c.owdEpoch.IsZero() {
		c.owdEpoch = now
	}
	if c.inflight == 0 {
		c.firstSentAt, c.deliveredAt = now, now
		c.farTopBytes = c.delivered
		c.farTopSentAt = now
		if d, ok := c.owdMin.min(now); ok && !now.Before(c.owdEpoch) {
			c.farRecvAt = now.Sub(c.owdEpoch) + d
			c.farHasClock = true
			c.farIdleBase = true
		} else {
			c.farHasClock = false
			c.farIdleBase = false
		}
	}
	// A packet with neither data nor a repair in it (a ping, a window update)
	// was not sent because there was something to send: what its delivery
	// measures is the sender's pause, not the path's rate. Nor does one sent
	// in ProbeRTT, where the sender holds itself to half the path's worth on
	// purpose, nor a PTO probe sent after a timeout stall.
	carries := rep != nil
	for _, f := range frames {
		if f.typ == fStream || f.typ == fDatagram {
			carries = true
			break
		}
	}
	limited := c.appLimitedUntil > 0 || !carries || c.cc.mode == bbrProbeRTT || c.probesDue > 0
	p := c.allocSentPacket()
	*p = sentPacket{pn: pn, at: now, size: len(b), delivered: c.delivered,
		deliveredAt: c.deliveredAt, firstSentAt: c.firstSentAt,
		recvDelivered: c.farTopBytes, recvAt: c.farRecvAt, recvSentAt: c.farTopSentAt,
		recvClocked: c.farHasClock, recvIdle: c.farIdleBase,
		appLimited: limited,
		phase: c.crPhaseNow(limited), cycle: c.cc.cycleID(limited), mark: mark}
	if rep != nil {
		if !rep.short {
			c.onNonShortPacket()
		}
		p.st, p.repair = rep, true
		if len(rep.reps) == 0 {
			rep.repFirst = pn
		}
		rep.repLast = pn
		rep.reps = append(rep.reps, p)
		rep.poke = max(rep.poke-1, 0)
		rep.repFly++
		c.repairsSent++
	} else {
		if c.pktShort {
			if c.hasBulkWork() {
				c.shortSent++
				if c.shortSent >= shortFlowBurst {
					c.shortSent = 0
					c.shortHold = shortFlowBurst * 2
				}
			}
		} else {
			c.onNonShortPacket()
		}
		if len(frames) <= len(p.inlineFrames) {
			copy(p.inlineFrames[:], frames)
			p.frames = p.inlineFrames[:len(frames)]
		} else {
			p.frames = append([]sentFrame(nil), frames...)
		}
		if isMember {
			c.stripeAdd(of, p, b[own:], tb, must, soloHalf)
			if soloHalf && c.open != nil {
				c.stripeClose(c.open, now, c.openCloseConf(c.open))
			}
		}
	}
	if p.phase == crPhase {
		c.cr.sent += float64(p.size)
	}
	if p.deliveredAt.IsZero() {
		p.deliveredAt = now
	}
	c.unacked = append(c.unacked, p)
	c.listed += len(b)
	c.inflight += len(b)
	c.lastEliciting = now
	srtt := c.srtt
	if srtt == 0 {
		srtt = c.cfg.InitialRTT
	}
	rate := c.cc.pacingRate(srtt)
	if c.burstLeft > 0 {
		// A short burst after a pause goes out within a quarter of the round
		// trip, whatever the estimate: bursts this short cannot measure the
		// path (their samples are too brief to count), so the estimate they
		// leave is low, and pacing them at it would add up to half a round trip
		// to every response.
		rate = max(rate, c.burstRate)
		c.burstLeft -= len(b)
	} else if rep != nil {
		rate = max(rate, rep.burstRate) // and the repairs of such a burst are of it
	}
	if rate > 0 {
		gap := time.Duration(float64(len(b)) / rate * float64(time.Second))
		if floor := now.Add(-2 * time.Millisecond); c.nextSend.Before(floor) {
			c.nextSend = floor // a quiet spell earns no more than a short burst
		}
		c.nextSend = c.nextSend.Add(gap)
	}
	if c.cfg.Reserve != nil {
		if t := c.cfg.Reserve(len(b)); t.After(c.nextSend) {
			c.nextSend = t
		}
	}
	return true, true
}

// emit sends a built packet, now or with the turn's batch.
func (c *Conn) emit(now time.Time, pn uint64, b []byte, tb *txBuf) {
	c.sentBytes += uint64(len(b))
	c.sentPackets++
	if c.cfg.SendBatch != nil {
		c.outq = append(c.outq, b)
		c.outqBufs = append(c.outqBufs, tb)
		if len(c.outq) >= maxBatch {
			c.flush(now)
		}
	} else if err := c.cfg.Send(b); err != nil {
		c.sendFailed(now, 1, err)
	}
}

// flush hands SendBatch what is waiting and releases ephemeral packet buffers.
func (c *Conn) flush(now time.Time) {
	if len(c.outq) == 0 {
		return
	}
	c.flushes++
	if err := c.cfg.SendBatch(c.outq); err != nil {
		c.sendFailed(now, len(c.outq), err)
	}
	for i, tb := range c.outqBufs {
		c.putTxBuf(tb)
		c.outqBufs[i] = nil
	}
	clear(c.outq)
	c.outq = c.outq[:0]
	c.outqBufs = c.outqBufs[:0]
}

// paceMaySend says whether the pacing lets a packet go at now: one that is
// due within two quanta. paceWake is when the loop is to wake for the
// pacing: a quantum before the next packet is due. Between them a wake
// sends a quantum's worth, and no packet goes later than it would have gone
// by itself, a quantum before it was due.
func (c *Conn) paceMaySend(now time.Time) bool { return c.nextSend.Sub(now) <= 2*pacingQuantum }
func (c *Conn) paceWake() time.Time            { return c.nextSend.Add(-pacingQuantum) }

// wakeWriters wakes the writers of the streams this turn took bytes from:
// once for the turn, not for each packet, which had a writer at a full
// buffer woken, to add a packet's worth and wake the loop in turn, as often
// as a packet went.
func (c *Conn) wakeWriters() {
	for i, s := range c.fed {
		s.mu.Lock()
		s.fed = false
		s.cond.Broadcast()
		s.mu.Unlock()
		c.fed[i] = nil
	}
	c.fed = c.fed[:0]
}

// sendFailed counts packets that did not go: counted as sent all the same, so
// loss detection finds them lost.
func (c *Conn) sendFailed(now time.Time, n int, err error) {
	c.sendErrCount += n
	c.note("%d packet(s) not sent: %v", n, err)
	if now.Sub(c.sendErrAt) >= 10*time.Second {
		c.cfg.Logf("stream: %d send(s) failed, the latest: %v", c.sendErrCount, err)
		c.sendErrAt, c.sendErrCount = now, 0
	}
}

// queueWindowUpdates raises what the peer may send as the application reads,
// and counts what the streams hold unsent (backlog).
//
// A stream is spoken of again, with the same figure if its window has not
// moved, once its reader has read an eighth of what unread bytes leave free
// of the connection's window: between words its sender takes no more than
// a quarter of what the other streams leave (Stream.sendLimit). The
// connection's step is that eighth too: a step of all of it, with most of
// it held by streams nobody read, was more than the rest could read, and
// nothing was renewed.
func (c *Conn) queueWindowUpdates(now time.Time) {
	c.backlog = 0
	rtt := c.srtt
	if rtt == 0 {
		rtt = c.cfg.InitialRTT
	}
	renew := max(c.free()/windowStep, 1) // by the last turn's count of what was read: no more than now
	c.mu.Lock()
	ss := c.streamSnap[:0]
	for _, s := range c.streams {
		ss = append(ss, s)
	}
	c.streamSnap = ss
	c.mu.Unlock()
	var consumed uint64
	var resets []*Stream
	shortWait, bulkWait := false, false
	left := c.creditLeft()
	for _, s := range ss {
		s.mu.Lock()
		if s.wantReset && !s.resetSent {
			resets = append(resets, s)
		}
		consumed += s.consumedTotal()
		if !s.resetSent && !s.resetRecv {
			c.backlog += s.finOff() - s.sendNext
			if s.hasSendable(left) {
				if s.isShortFlow() {
					shortWait = true
				} else {
					bulkWait = true
				}
			}
		}
		s.readerPace(now, rtt)
		s.step = renew
		if limit := s.recvLimit(); !s.finRecv && !s.resetRecv && !s.resetSent && (limit >= s.recvMax+s.window()/windowStep || s.consumed >= s.said+s.step) {
			s.recvMax, s.said = max(s.recvMax, limit), s.consumed
			c.ctrl = append(c.ctrl, ctrlFrame{typ: fMaxData, id: s.id, max: s.recvMax})
		}
		s.mu.Unlock()
	}
	clear(ss)
	c.streamSnap = ss[:0]
	for _, s := range resets {
		s.mu.Lock()
		code := s.resetCode
		s.mu.Unlock()
		c.resetStream(s, code)
	}
	c.mu.Lock()
	for _, d := range c.dgOut {
		c.backlog += uint64(len(d.b))
	}
	if len(c.dgOut) > 0 {
		bulkWait = true
	}
	c.mu.Unlock()
	c.shortWaiting = shortWait
	c.bulkWaiting = bulkWait
	c.connConsumed = c.connConsumedBase + consumed
	if next := c.connConsumed + c.cfg.ConnWindow; next >= c.connRecvMax+max(c.free()/windowStep, 1) {
		c.connRecvMax = next
		c.ctrl = append(c.ctrl, ctrlFrame{typ: fMaxData, id: 0, max: c.connRecvMax})
	}
}

// free is what unread bytes leave of the connection's window.
func (c *Conn) free() uint64 {
	held := c.connRecvd - min(c.connConsumed, c.connRecvd)
	return c.cfg.ConnWindow - min(held, c.cfg.ConnWindow)
}

// creditLeft is what the peer lets this end send, in all, and is unsent.
func (c *Conn) creditLeft() uint64 { return c.connPeerMax - min(c.connSent, c.connPeerMax) }

// minFrameNeed returns the minimum frame room needed so a large report does
// not crowd out pending control, OPEN, or STREAM frames into a 0-frame packet.
func (c *Conn) minFrameNeed() int {
	if c.windowsDue || len(c.ctrl) > 0 {
		return 24
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	left := c.creditLeft()
	minNeed := 0
	for _, s := range c.streams {
		s.mu.Lock()
		if !s.resetSent && !s.resetRecv {
			if s.local && !s.openSent {
				n := 1 + uvLen(s.id) + 1 + len(s.addr)
				if minNeed == 0 || n < minNeed {
					minNeed = n
				}
			} else if s.hasSendable(left) {
				n := 2 + uvLen(s.id) + uvLen(s.sendNext) + 2
				if minNeed == 0 || n < minNeed {
					minNeed = n
				}
			}
		}
		s.mu.Unlock()
	}
	return minNeed
}

// fill adds control frames, then data, to the packet.
func (c *Conn) fill(b []byte, maxPacket, ownLimit, soloLimit int, frames []sentFrame) ([]byte, []sentFrame) {
	// This end's windows, where they are not the usual, go with the first
	// packet it has occasion to build: by themselves if nothing else does.
	if c.windowsDue {
		if nb := appendWindows(b, c.cfg.StreamWindow, c.cfg.ConnWindow); len(nb) <= maxPacket {
			b, frames = nb, append(frames, sentFrame{typ: fWindows})
			c.windowsDue = false
		}
	}
	ctrlSent := 0
	for ctrlSent < len(c.ctrl) {
		f := c.ctrl[ctrlSent]
		var nb []byte
		switch f.typ {
		case fMaxData:
			nb = appendMaxData(b, f.id, f.max)
		case fReset:
			nb = appendReset(b, f.id, f.code)
		case fAckFreq:
			nb = appendAckFreq(b, f.id, f.max, f.off)
		}
		if len(nb) > maxPacket {
			break
		}
		b = nb
		frames = append(frames, sentFrame{typ: f.typ, id: f.id, max: f.max, off: f.off, code: f.code})
		ctrlSent++
	}
	if ctrlSent == len(c.ctrl) {
		c.ctrl = c.ctrl[:0]
	} else if ctrlSent > 0 {
		copy(c.ctrl, c.ctrl[ctrlSent:])
		c.ctrl = c.ctrl[:len(c.ctrl)-ctrlSent]
	}
	b, frames = c.fillDatagrams(b, maxPacket, ownLimit, soloLimit, frames)
	c.mu.Lock()
	ss := c.streamSnap[:0]
	for _, s := range c.streams {
		ss = append(ss, s)
	}
	c.streamSnap = ss
	c.mu.Unlock()
	// Young streams within their first-flight quota go ahead of bulk STREAM
	// frames (never mixed with bulk STREAM frames in the same packet) when bulk
	// traffic or bulk repairs compete, so short RPCs avoid bulk round-robin and
	// shared-stripe head-of-line delay.
	n := len(ss)
	if n > 0 && c.shortPreemptActive() {
		beforeFrames := len(frames)
		moreShort := false
		for k := 0; k < n; k++ {
			if len(b)+3 > maxPacket {
				if !moreShort {
					moreShort = c.anyShortSendable(ss, k)
				}
				break
			}
			s := ss[(int(c.pn)+k)%n]
			var still bool
			b, frames, still = c.fillStream(s, b, maxPacket, ownLimit, frames, true)
			if still {
				moreShort = true
			}
		}
		c.shortWaiting = moreShort
		if len(frames) > beforeFrames {
			c.pktShort = true
			clear(ss)
			c.streamSnap = ss[:0]
			return b, frames
		}
	}
	// Streams take turns from where the last packet left off, so one busy
	// stream cannot starve the rest.
	for k := 0; k < n; k++ {
		if len(b)+3 > maxPacket {
			break
		}
		s := ss[(int(c.pn)+k)%n]
		b, frames, _ = c.fillStream(s, b, maxPacket, ownLimit, frames, false)
	}
	if c.shortWaiting {
		c.shortWaiting = c.anyShortSendable(ss, 0)
	}
	clear(ss)
	c.streamSnap = ss[:0]
	return b, frames
}

func (c *Conn) fillStream(s *Stream, b []byte, maxPacket, ownLimit int, frames []sentFrame, shortOnly bool) ([]byte, []sentFrame, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resetSent || s.resetRecv {
		return b, frames, false
	}
	if shortOnly && !s.isShortFlow() {
		return b, frames, false
	}
	if s.local && !s.openSent {
		nb := appendOpen(b, s.id, s.addr)
		if len(nb) <= maxPacket {
			b = nb
			frames = append(frames, sentFrame{typ: fOpen, id: s.id})
			s.openSent = true
		} else {
			if c.headLen+len(nb)-len(b) > ownLimit {
				// Cannot fit in any standalone packet at the current MTU:
				// fail the stream, free queued bytes, and allow reap().
				if s.err == nil {
					s.err = errors.New("stream: address too long for packet")
				}
				s.sendQ.reset()
				s.readQ.reset()
				s.writeClosed = true
				s.resetSent = true
				s.writeOffLocked()
				if !s.idExposed && s.sendNext == 0 && s.recvHigh == 0 {
					s.resetAcked = true
				} else {
					c.ctrl = append(c.ctrl, ctrlFrame{typ: fReset, id: s.id})
				}
				s.cond.Broadcast()
			}
			return b, frames, shortOnly && !s.resetSent
		}
	}
	for {
		var off, n uint64
		fin := false
		end := min(s.finOff(), s.sendLimit(c.creditLeft()))
		room := streamMaxData(maxPacket-len(b), s.id, s.sendNext)
		if room < 0 {
			break
		}
		if s.sendNext >= end {
			if s.finQueued() && !s.finSent && s.sendNext == s.finOff() {
				off, n, fin = s.sendNext, 0, true // only the FIN is left: it goes alone
			} else {
				break
			}
		} else {
			if room == 0 {
				break
			}
			off, n = s.sendNext, end-s.sendNext
			if n > uint64(room) {
				n = uint64(room)
			}
			c.connSent += n
			c.newData = true
		}
		if s.finQueued() && off+n == s.finOff() {
			fin = true
		}
		b = s.takeBytes(appendStreamHeader(b, s.id, off, n, fin), n)
		frames = append(frames, sentFrame{typ: fStream, id: s.id, off: off, len: n, fin: fin})
		if fin {
			s.finSent = true
		}
		if n == 0 {
			break
		}
	}
	stillShort := shortOnly && s.isShortFlow() && s.hasSendable(c.creditLeft())
	return b, frames, stillShort
}

func (c *Conn) resetStream(s *Stream, code byte) {
	s.mu.Lock()
	already := s.resetSent
	s.resetSent = true
	s.writeOffLocked()
	s.mu.Unlock()
	if !already {
		c.ctrl = append(c.ctrl, ctrlFrame{typ: fReset, id: s.id, code: code})
	}
	s.fail(ErrReset)
}

// reap forgets streams that are finished both ways.
func (c *Conn) reap() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, s := range c.streams {
		s.mu.Lock()
		done := s.finished()
		consumed, high := s.consumedTotal(), s.recvHigh
		s.mu.Unlock()
		if done {
			c.connConsumedBase += consumed
			delete(c.streams, id)
			if c.lastPeerStream == s {
				c.lastPeerStream = nil
			}
			c.forgotten[id] = goneStream{time.Now(), high}
		}
	}
	if len(c.forgotten) > 1024 {
		cut := time.Now().Add(-time.Minute)
		for id, g := range c.forgotten {
			if g.at.Before(cut) {
				delete(c.forgotten, id)
			}
		}
	}
}

// lateData takes what arrives for a stream forgotten here as read: the peer
// counted it against the connection's window, and is given it back.
func (c *Conn) lateData(id, end uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if g, ok := c.forgotten[id]; ok && end > g.high {
		c.connConsumedBase += end - g.high
		c.connRecvd += end - g.high
		g.high = end
		c.forgotten[id] = g
	}
}
