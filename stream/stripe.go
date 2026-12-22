// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"math"
	"math/bits"
	"sort"
	"time"

	"github.com/aborkun/stripe-stream-lab/fec"
)

// Stripes: how what is lost gets to the far end.
//
// Nothing is sent a second time. The packets that carry something are
// gathered, as they go out, into stripes of 64 to 256 packets,
// and a stripe is whole at the far end once it holds any of its symbols to
// the count of its packets: the packets themselves, or repair symbols, random
// linear combinations of them (internal/fec), each as good as any other. A
// lost packet is not asked for by name; the stripe is short of symbols, and
// the sender makes more.
//
// Sending a lost packet again fails as often as sending it did. On a path
// losing three packets in ten, of the thousands a round trip holds some are
// lost five and six times over, each time a round trip and more; the stream
// is read in order, so the far end waits behind the unluckiest of them with
// megabytes it cannot hand up, its window fills, and the sender stops: 43
// Mbit/s read of a path of 100, and 23 at four in ten. A repair is lost as
// often, but it is not one packet's: a stripe short of twenty symbols is sent
// thirty, and is whole unless more than ten of those are lost -- three times
// in a hundred -- where twenty packets sent again leave six still missing.
//
// One rule supplies a stripe: it is sent repairs whenever those on their way
// no longer make it likely to be whole.
//
//   - When it closes, ahead of any loss (Config.TailRepair): as many as the
//     path's loss will take of its packets, by the measured share. With the
//     sender falling silent, or sending less than the path carries, to the
//     chance sure that they suffice: the repairs cost it nothing it had to
//     send, and what a loss would cost is a round trip of waiting at the far
//     end. With more to send than the path carries, to the chance bulk: each
//     repair goes in place of data, and the stripes that fall short are found
//     out within the round trip.
//   - When packets of it are found lost and the repairs on their way have
//     become unlikely (doubt) to cover what is known missing: to the chance
//     sure, for what is known missing.
//   - When a probe timeout finds nothing coming back: the few that make
//     sure of one packet, to the oldest.
//
// How many repairs that is, is decided as each goes, by the loss measured
// then. A stripe closes when the next packet number falls outside its span,
// when the sender has stopped for stripeQuiet -- with nothing to send, or
// held by its window -- and when it needs repairs.
//
// Each packet is coded as two halves, so that a repair symbol and its header
// fit in a packet however full the packets it covers were: a lost packet
// takes two repairs, which together are its size.
//
// The receiver counts the packets that arrived and no others, repairs
// included: what it counts was delivered by the path, which is what the rate
// control and the loss estimate go by. Its reports say that count, and what
// it holds of each stripe (tally.go). That a stripe is whole -- every packet
// of it arrived or rebuilt -- every report says until the sender's watermark
// has passed the stripe: what is whole, not what has become so. With
// nothing else to send they may still all be lost: a stripe the sender has
// not heard to be whole, with nothing on its way, is sent one more repair,
// and a repair for a stripe that is whole is answered with a report.
//
// The sender keeps a stripe's packets until it is whole, and the receiver
// the packets that arrived until their stripe is: every packet carries the
// number of the first packet of the oldest stripe not yet whole (the
// watermark), below which the receiver need keep nothing.

const (
	// A stripe is as many packets as go in a round trip, stripeMin at least
	// and stripeMax at most. What a stripe is sent beyond its need is the
	// margin that makes it sure, and the margin is by the count: of 64
	// packets on a path losing a fifth it is 3 % of the bytes at best, of
	// 256 half that, of 1024 a fifth -- and making and solving for the
	// repairs costs by the count as well, for each byte: a stripe of 256
	// packets a third lost takes 3 ms to make repairs for and 7 ms to
	// rebuild, for each megabyte, on a processor that does the field
	// arithmetic 64 bytes at a time, and ten times that on one that does 16.
	// A round trip's worth, so that a stripe is closed, and its repairs on
	// their way, before the loss of its first packets is known anyway.
	stripeMin = 64
	stripeMax = 256
	// maxStripeSpan: packet numbers a stripe may spread over (repairs of
	// others go between its packets); the receiver looks through as
	// many to gather it.
	maxStripeSpan = 4 * stripeMax
	stripeQuiet   = 2 * time.Millisecond // the silence that closes the open stripe
	sure          = 0.97                 // the chance that the repairs on their way suffice, when it is made sure
	doubt         = 1 - sure             // the chance below which they are taken not to
	// A stripe of no more than small bytes -- a request, a keystroke -- is
	// made certain instead: the repairs that take it from sure to certain
	// are a few dozen bytes, and what a request lost costs is a timeout
	// before its response begins. (Made sure only, on a path losing a
	// fifth, one request in fifty was lost with its repairs, and waited
	// 350 ms and more for a probe timeout: half of the responses that took
	// a second trip.)
	small   = 512
	certain = 0.999
	maxLoss = 0.8 // the share of packets lost that repairs are sized for, at most
	// repairHeader is the most a repair takes besides its symbol: frame
	// type, first packet, span, count, seed, length.
	repairHeader = 1 + 10 + 2 + 2 + 4 + 3
	// repairOwnReserve is the worst-case overhead a standalone full-packet
	// repair adds over the longest member ownPart: maxPacketHead (20) +
	// repairHeader (22) + fec.SymOverhead (2) = 44 bytes. Capping source ownPart
	// to maxPacket - repairOwnReserve guarantees every repair fits in maxPacket.
	repairOwnReserve = maxPacketHead + repairHeader + fec.SymOverhead
	reportRepeat = 3 // reports that go, by themselves if need be, when a stripe becomes whole
	// markDelay: a sender with every stripe whole and nothing sent since to
	// say so sends a ping after this long, for the watermark in it: the far
	// end keeps the last packets of a burst until it hears they are done
	// with, which on a connection that then falls idle would be never.
	markDelay   = time.Second
	maxRecvSpan = 1 << 20 // packet numbers above the watermark a receiver keeps track of
	maxRecvSets = 1 << 12 // stripes it holds repairs of at once
)

// bulk is the chance to which a stripe is supplied ahead of loss while the
// sender has more to send than the path carries: as likely as not, the
// repairs the path's loss will have made necessary anyway. Measured on a
// path of 100 Mbit/s and 160 ms losing one to three packets in ten
// (TestLossGrid, which is what varies it): the rate read is what it is with
// no repairs ahead at all, 91 to 96 Mbit/s, and the far end holds half as
// much behind holes, 2 to 3 MB for 4 to 5. At nine chances in ten it holds
// half as much again and reads 5 Mbit/s less.
var bulk = 0.5

// lossShare is the share of packets lost lately, whatever lost them: over all
// of them until there have been lossSpan, then over about the last lossSpan.
//
// Repairs are sized by it. It began at nothing and moved a 512th of the way
// with each packet, so a connection on a path losing a tenth believed in 1 %
// after a first response of fifty packets and in 4 % after five: those
// responses went with too few repairs and waited a round trip for more --
// 570 to 620 ms for 64 kB on a 220 ms path where a protected response takes
// 275. The mean of what has been seen is the estimate while that is little:
// after the first response it is the path's loss as fifty packets show it.
//
// And it follows a path that changes. A share over 512 packets takes 512
// packets to forget: after a start that ran over a limiter, three packets in
// four lost for a second, the repairs of the next half second were still
// sized for that, on a path that by then lost one in ten -- at 9 Mbit/s,
// half a megabyte sent in place of data. So the last 64 packets are counted
// by themselves, and when their share is further from the long one than
// chance takes a share of 64 (three standard errors), the path has changed:
// the long share starts again from theirs, and once more 64 packets on, when
// all 64 are of the path as it has become.
type lossShare struct {
	share  float64
	seen   int    // packets it rests on, up to lossSpan
	recent uint64 // the last 64 packets, a bit set for each lost
	filled int    // how many of those bits are of packets, up to 64
	settle int    // packets until the share starts again from the last 64, after a change was seen
}

const (
	lossSpan   = 512 // packets the share is taken over
	lossRecent = 64  // the last packets, counted by themselves to see the path change
	lossHint   = 64  // packets a remembered loss counts for
)

// fates counts n packets of which so many were lost: a report settles them
// together, and says how many are missing, not which.
func (l *lossShare) fates(n, lost int) {
	for i := 0; i < n; i++ {
		// spread through the others, as a path's losses are
		l.fate(lost > 0 && (i+1)*lost/n > i*lost/n)
	}
}

func (l *lossShare) fate(lost bool) {
	x := 0.0
	if lost {
		x = 1
	}
	if l.seen < lossSpan {
		l.seen++
	}
	l.share += (x - l.share) / float64(l.seen)
	l.recent <<= 1
	if lost {
		l.recent |= 1
	}
	if l.filled < lossRecent {
		l.filled++
	}
	if l.filled < lossRecent {
		return
	}
	late := float64(bits.OnesCount64(l.recent)) / lossRecent
	if l.settle > 0 {
		if l.settle--; l.settle == 0 {
			l.share, l.seen = late, lossRecent
		}
		return
	}
	if l.seen > lossRecent {
		p := min(max(l.share, 1.0/lossRecent), 1-1.0/lossRecent) // a share of none or all has no error to speak of
		if d := late - l.share; d*d > 9*p*(1-p)/lossRecent {
			l.share, l.seen, l.settle = late, lossRecent, lossRecent
		}
	}
}

// remember starts the share from what an earlier connection over the path
// saw, as much as lossHint packets of this one's would say: its first
// response is then protected as the path calls for, and what this connection
// sees takes over within a response or two.
func (l *lossShare) remember(loss float64) {
	if loss > 0 && l.seen == 0 {
		l.share, l.seen = min(loss, 1), lossHint
	}
}

// sized is the share repairs are sized for: the share as measured, and with
// margin what its measurement may be off by, one standard error of a share
// taken over that many packets.
//
// The share over 512 packets of a path losing a fifth reads 18 % as often
// as 22 %. Sized for 18 %, the repairs of a response that are to suffice 97
// times in 100 suffice 92 times: measured so, one response in fourteen
// waited a round trip for more. The margin is for where that wait is a
// response's: the stripes supplied because the sender stopped, and the small
// ones. Behind more data a stripe that falls short is supplied again within
// the round trip, and the margin on every one of them is bytes that go in
// place of data.
func (l *lossShare) sized(margin bool) float64 {
	p := l.share
	if margin && l.seen > 0 && p > 0 && p < 1 {
		p += math.Sqrt(p * (1 - p) / float64(l.seen))
	}
	return min(p, maxLoss)
}

// What the path does to this end's packets the far end counts, and says in
// its reports (tally.go): the sender needs nothing more for the packets it
// numbers. An end that mostly listens numbers few: a request, and then
// reports, which have no numbers. Its own count of a path losing a fifth
// stayed at a handful of packets, most of them delivered, and its next
// request went out with no repair behind it; lost, it waited for a probe
// timeout. The tunnel below counts every datagram it carries, of this
// connection and of every other, reports among them: its count of what
// arrived here (Config.Arrived) goes back with each report, and with
// whatever else goes once there is more to it than was last said (fSeen).
// The far end sizes its repairs by it while its own count rests on less
// (sizing).
const (
	seenEvery = 16 // numbered packets arrived before the count goes back without a report to go with
	seenRoom  = 5  // the bytes of an fSeen at most
)

// appendSeen writes the tunnel's count of what arrived here over its last
// lossSpan datagrams and more, not over the session's whole life.
func (c *Conn) appendSeen(b []byte) []byte {
	if c.cfg.Arrived == nil {
		return b
	}
	got, n := c.cfg.Arrived()
	if t := &c.tunnel; n < t[1].of || got < t[1].got {
		*t = [2]struct{ got, of uint64 }{} // another session's count: it begins again
	} else if n-t[1].of >= lossSpan {
		t[0], t[1] = t[1], struct{ got, of uint64 }{got, n}
	}
	dn, dg := n-c.tunnel[0].of, got-c.tunnel[0].got
	if dn == 0 || dg > dn {
		return b
	}
	m := min(dn, lossSpan)
	return appendSeen(b, uint64(float64(dn-dg)/float64(dn)*float64(m)+0.5), m)
}

// sizing is the loss repairs are sized by: this end's own count of what
// became of its packets, or the far end's count of them when that rests on
// more.
//
// Before either end has counted anything of this direction -- a
// connection's first request -- the other direction stands in for it, as
// the tunnel below has counted that: a path that loses a fifth of what
// comes is not taken to lose nothing of what goes. A request sent on that
// guess carries a few small repairs it may not have needed; one sent
// without waits, when it is lost, for a probe timeout with nothing to tell
// it sooner.
func (c *Conn) sizing() *lossShare {
	if c.told.seen > c.loss.seen {
		return &c.told
	}
	if c.loss.seen == 0 && c.cfg.Arrived != nil {
		if got, n := c.cfg.Arrived(); n >= lossRecent && got < n {
			c.standIn = lossShare{share: float64(n-got) / float64(n), seen: lossHint}
			return &c.standIn
		}
	}
	return &c.loss
}

// ---- the sender ----

// stripe is the sender's record of one. The connection's goroutine owns it.
type stripe struct {
	first   uint64        // its first packet's number
	span    uint64        // its last packet's number, less that
	k       int           // how many packets it has
	members []*sentPacket // its packets, in order: a packet's place here is its index
	size    int           // their bytes
	maxOwn  int           // longest member ownPart length, for peeking repair E before encoding
	reps       []*sentPacket // its repairs, in order
	repFirst   uint64        // first repair's packet number (0 when reps empty)
	repLast    uint64        // last repair's packet number (0 when reps empty)
	heard      int // how many of its packets, from the first, are known to be at the far end
	memSettled int // how many of its members are below the last report's settled mark
	repSettled int // how many of its repairs are below the last report's settled mark
	closed  bool          // no more packets join it
	done    bool          // whole at the far end, or nothing more to be done for it
	touched bool          // something about it changed since it was last reviewed

	profile       stripeProfile // wire/FEC coding profile, frozen before first repair
	symPerPkt     int           // F: symbols per packet (1 for full-packet, 2 for legacy half-packet)
	profileFrozen bool          // true once profile cannot change
	enc           stripeEncoder // its packets laid out for coding, once a repair is wanted
	nextR         int           // the next repair's index
	ready         []fec.Repair  // dense repairs made ahead of their sending, the next first

	fly    int // packets of it on their way: numbered at or above the settled mark of the report that last spoke of it
	must   int // packets of it with something that has to arrive
	repFly int // repairs on their way, likewise
	// What the far end last said it holds of it (stripeCount): so many of
	// its packets, so many repairs. The sender does not ask which packets:
	// the stripe is short of symbols, whichever are missing.
	got    int
	repGot int

	// What it is being supplied to: repairs go until those on their way make
	// it whole with chance aim -- counting, with ahead, the packets of it
	// still on their way as lost as often as the path loses packets -- by
	// the loss measured when each repair goes, not when the need was seen.
	// (Counted out when the need was seen, the repairs for what a start
	// through a limiter had lost -- thousands of packets, at a measured loss
	// of three in four -- were still going seconds later at four to each
	// symbol missing, on a path that by then lost one packet in twenty.)
	aim    float64
	ahead  bool
	poke   int  // repairs to go whatever the chances: to prompt the peer, or as probes
	queued bool // in the connection's queue of stripes to supply
	tail   bool // supplied when the sender stopped: its repairs are not held to the window
	short  bool // carries interactive short-flow packets (isolated from bulk stream stripes)

	// Cached coveredTargetF(wantP, wantF, wantNeed, wantSrcs, wantAim, wantLimit)
	// so stripeWants does not recompute binomial PMFs on every repair sent.
	wantValid bool
	wantF     int
	wantP     float64
	wantNeed  int
	wantSrcs  int
	wantAim   float64
	wantLimit int
	wantReps  int

	mtuBlockedUntil time.Time // earliest retry when repair exceeds shrunk maxPacket
	mtuBlockCount   int       // consecutive MTU deferrals for bounded backoff

	burstRate float64 // the rate of the short burst it went in, if it did: its repairs go as fast
}

// F is how many FEC symbols each source packet in this stripe produces (1 or 2).
func (s *stripe) F() int {
	if s.symPerPkt > 0 {
		return s.symPerPkt
	}
	return 2
}

// settled says nothing more is to be done for a stripe: all that has to
// arrive has, and of the rest -- datagrams, which are not asked for again --
// what was lost has no repairs coming that might still rebuild it.
func (s *stripe) settled() bool {
	if !s.closed || s.fly > 0 {
		return false
	}
	if s.missing() == 0 {
		return true
	}
	return s.must == 0 && s.repFly == 0 && s.aim == 0 && s.poke == 0
}

// missing is how many of a stripe's packets are neither at the far end nor
// on their way.
func (s *stripe) missing() int { return max(s.k-s.fly-s.got, 0) }

// need is how many symbols a stripe is short of, if what is on its way of
// its packets arrives: F for each packet missing, less the repairs there.
// Signed so surplus repairs can offset subsequent in-flight source losses.
func (s *stripe) need() int {
	return s.F()*s.missing() - s.repGot
}

// isTiny reports whether s is a tiny control or short-request stripe (at most
// 4 packets and small total payload).
func (s *stripe) isTiny() bool {
	return s.k <= 4 && s.size <= small
}

// repFlyLimit returns the maximum number of repairs allowed in flight at once
// for s, enforcing both a packet cap (2*F*k+8) and a byte cap (~2*s.size) so
// switching from F=2 to F=1 never doubles in-flight repair bytes while still
// allowing high-loss (e.g. 65%) first batches without choking.
func (s *stripe) repFlyLimit() int {
	f := s.F()
	pktLimit := 2*f*len(s.members) + 8
	if s.maxOwn <= 0 || s.size <= 0 {
		return pktLimit
	}
	repBytes := max(s.repairSymLen(), 1)
	byteLimit := max(2*s.size+8*repBytes, 16*repBytes)
	return min(pktLimit, byteLimit/repBytes)
}

// repFlyLimitFor returns the aim-based (proactive/rescue) in-flight repair cap
// for s at sized loss rate p. Bulk stripes stay at repFlyLimit(); tiny
// control/short stripes (k <= 4, size <= small) get a bounded higher aim cap
// when p > 0.50 so a single control packet can reach certain (99.9%) without
// raising global bulk repair caps. PTO pokes (s.poke > 0) bypass the aim cap
// as a liveness probe exit (with only maxPTOProbes per PTO bypassing cwnd).
func (s *stripe) repFlyLimitFor(p float64) int {
	limit := s.repFlyLimit()
	if p > 0.50 && s.isTiny() {
		f := s.F()
		if tinyCap := 4*f*s.k + 20*f; tinyCap > limit {
			limit = tinyCap
		}
	}
	return limit
}

// watermark is the number of the first packet of the oldest stripe still to
// be kept, or pn, the packet being built, when there is none.
func (c *Conn) watermark(pn uint64) uint64 {
	i := 0
	for i < len(c.stripes) && c.stripes[i].done {
		c.stripes[i] = nil
		i++
	}
	c.stripes = c.stripes[i:]
	w := pn
	if len(c.stripes) > 0 {
		w = c.stripes[0].first
	}
	return w
}

// markHeard notes that a packet carrying the watermark w has arrived: the
// far end has heard it. (That a packet carrying it was sent is not enough:
// it may have been lost.)
func (c *Conn) markHeard(w uint64) {
	c.peerMark = max(c.peerMark, w)
}

// markTimer sends the ping that tells the far end all is done with, when
// nothing it has acknowledged has.
func (c *Conn) markTimer(now time.Time) {
	if c.markDue.IsZero() || now.Before(c.markDue) {
		return
	}
	c.markDue = time.Time{}
	if c.live == 0 && c.peerMark <= c.lastMember {
		c.pingDue = true
	}
}

// stripeFor is the stripe the packet about to be built, if it carries
// anything, will be of, and its index there: the open stripe, or a new one.
func (c *Conn) stripeFor(pn uint64, now time.Time) (*stripe, int) {
	s := c.open
	if s != nil {
		if c.pktShort != s.short || pn-s.first >= maxStripeSpan || len(s.members) >= c.cfg.MaxStripe {
			c.stripeClose(s, now, c.openCloseConf(s))
			s = nil
		}
	}
	if s == nil {
		return nil, 0
	}
	return s, len(s.members)
}

// member says whether a packet with these frames is of a stripe, and whether
// something in it has to arrive: one that carries nothing but a ping is of
// none, and datagrams need not arrive.
func member(frames []sentFrame) (is, must bool) {
	for _, f := range frames {
		if f.typ != fPing {
			is = true
			must = must || f.typ != fDatagram
		}
	}
	return is, must
}

// initialStripeProfile returns the initial coding profile for a newly opened
// stripe and whether that profile is already frozen (before first repair).
func (c *Conn) initialStripeProfile(forceHalf bool) (stripeProfile, bool) {
	if forceHalf {
		return profileHalfDense, true
	}
	switch c.cfg.FECMode {
	case FECHalf:
		return profileHalfDense, true
	case FECFull:
		return profileFullDense, true
	case FECH12:
		if c.codecs[profileH12] != nil {
			// Freeze on first repair so single-packet (k == 1) stripes stay on
			// fullDense while k >= 2 stripes use profileH12.
			return profileFullDense, false
		}
		return profileFullDense, true
	default: // FECAuto
		if c.codecs[profileH12] != nil {
			// F=1 is frozen now; exact dense vs H12 profile freezes on the
			// first repair based on final stripe size k, wantReps, and poke.
			return profileFullDense, false
		}
		return profileFullDense, true
	}
}

// freezeStripeProfile locks s.profile before the first repair symbol is built.
func (c *Conn) freezeStripeProfile(s *stripe) {
	if s.profileFrozen {
		return
	}
	s.profileFrozen = true
	if s.F() == 2 {
		s.profile = profileHalfDense
		return
	}
	if c.codecs[profileH12] == nil {
		s.profile = profileFullDense
		return
	}
	switch c.cfg.FECMode {
	case FECH12:
		if s.k >= 2 {
			s.profile = profileH12
			return
		}
	case FECAuto:
		// Short stripes, low initial repair demand, or PTO-only probes stay on
		// full-packet dense F=1 (zero pre-coding overhead); large stripes with
		// substantial repair demand use Hybrid12.
		if s.poke == 0 && s.k >= 64 && s.wantReps >= 24 {
			s.profile = profileH12
			return
		}
	}
	s.profile = profileFullDense
}

func (c *Conn) codecFor(p stripeProfile) stripeCodec {
	if int(p) < len(c.codecs) && c.codecs[p] != nil {
		return c.codecs[p]
	}
	if p == profileHalfDense {
		return halfDenseCodec{}
	}
	return fullDenseCodec{}
}

// stripeAdd puts a packet just built, b, in the stripe stripeFor gave for
// it, opening one if there was none.
func (c *Conn) stripeAdd(s *stripe, p *sentPacket, b []byte, tb *txBuf, must, forceHalf bool) {
	if s == nil {
		prof, frozen := c.initialStripeProfile(forceHalf)
		s = &stripe{first: p.pn, profile: prof, symPerPkt: prof.symPerPkt(), profileFrozen: frozen, short: c.pktShort}
		c.stripes = append(c.stripes, s)
		c.open = s
		c.live++
	}
	c.lastMember = p.pn
	p.st, p.b, p.txBuf, p.must = s, b, tb, must
	s.members = append(s.members, p)
	s.k = len(s.members)
	s.span = p.pn - s.first
	s.size += len(b)
	if len(b) > s.maxOwn {
		s.maxOwn = len(b)
	}
	s.fly++
	if must {
		s.must++
	}
	if c.burstLeft > 0 {
		s.burstRate = c.burstRate
	}
	c.quietDue, c.quietDone = time.Time{}, false // the sender is not silent
}

// stripeSize is how many packets a stripe is closed at: those of a round
// trip at the rate the path carries, within stripeMin and Config.MaxStripe.
func (c *Conn) stripeSize() int {
	hi := c.cfg.MaxStripe
	lo := min(stripeMin, hi)
	return min(max(c.cc.bdp()/c.cc.mss, lo), hi)
}

// stripeFull closes the open stripe when it has its count of packets, or
// the next packet's number falls outside its span, so that its repairs
// follow its last packet.
func (c *Conn) stripeFull(now time.Time) {
	if s := c.open; s != nil && (len(s.members) >= c.stripeSize() || c.pn+1-s.first >= maxStripeSpan) {
		c.stripeClose(s, now, c.openCloseConf(s))
	}
}

func (c *Conn) openCloseConf(s *stripe) float64 {
	if s.short {
		return s.sure()
	}
	return c.aheadConf()
}

// aheadConf is the chance to which a stripe closing now is supplied ahead of
// loss: sure when the sender has less to send than the path carries.
func (c *Conn) aheadConf() float64 {
	if c.appLimitedUntil > 0 {
		return sure
	}
	return bulk
}

// stripeClose closes a stripe and, with conf above zero, supplies it ahead
// of loss.
func (c *Conn) stripeClose(s *stripe, now time.Time, conf float64) {
	if s.closed {
		return
	}
	s.closed = true
	c.stripesClosed++
	c.stripePackets += uint64(len(s.members))
	if c.open == s {
		c.open = nil
	}
	if conf > 0 {
		c.stripeAhead(s, conf)
	}
	c.touch(s)
}

// stripeAhead has a stripe supplied ahead of loss: with the repairs that make
// it whole with chance conf when the packets of it still on their way are
// lost as often as the path loses packets.
func (c *Conn) stripeAhead(s *stripe, conf float64) {
	if !c.cfg.TailRepair || s.done || s.got == s.k {
		return
	}
	c.stripeAim(s, conf, true)
}

// stripeAim has a stripe supplied to the chance conf, if it is not being
// supplied to as much already.
func (c *Conn) stripeAim(s *stripe, conf float64, ahead bool) {
	if conf > s.aim {
		s.aim = conf
		s.ahead = s.ahead || ahead
	} else if !ahead || s.ahead {
		return
	} else {
		s.ahead = true
	}
	c.stripeQueue(s)
}

// stripeQueue puts a stripe among those to supply, which are kept oldest
// first: the far end waits behind the oldest.
func (c *Conn) stripeQueue(s *stripe) {
	if s.queued || s.done {
		return
	}
	s.queued = true
	if s.short {
		c.shortSupply++
	}
	i := sort.Search(len(c.supply), func(i int) bool { return c.supply[i].first > s.first })
	c.supply = append(c.supply, nil)
	copy(c.supply[i+1:], c.supply[i:])
	c.supply[i] = s
}

func (c *Conn) supplyRemoveAt(i int) {
	s := c.supply[i]
	s.queued = false
	if s.short && c.shortSupply > 0 {
		c.shortSupply--
	}
	copy(c.supply[i:], c.supply[i+1:])
	c.supply[len(c.supply)-1] = nil
	c.supply = c.supply[:len(c.supply)-1]
}

// stripeWants says whether a stripe is to be sent a repair now: by the loss
// as it is measured now, bounded by both packet and byte in-flight limits.
func (c *Conn) stripeWants(s *stripe) bool {
	if s.done {
		return false
	}
	if c.stripeGrants(s, s.poke, s.repFly) {
		return true
	}
	s.aim, s.ahead = 0, false
	return false
}

// stripeGrants says whether a stripe with poke repairs to go whatever the
// chances and fly on their way is to be sent one more (stripeWants).
func (c *Conn) stripeGrants(s *stripe, poke, fly int) bool {
	if poke > 0 {
		return true
	}
	f := s.F()
	if s.aim > 0 {
		p := c.sizing().sized(s.tail || s.short || s.size <= small)
		if s.aim < sure && c.cc.fateRuns > 0 {
			// As likely as not, the repairs the path's loss will make
			// necessary: the loss the path has whatever is sent, as the rate
			// control tells it from what its own probing overflows. Sized by
			// all that is lost, a path that loses nothing of itself got a
			// repair or two behind every stripe for the packets its queue
			// drops once in each cycle of probing, 1.3 % of the rate.
			p = min(p, c.cc.lossDown)
		}
		limit := s.repFlyLimitFor(p)
		if fly < limit {
			srcs := 0
			if s.ahead {
				srcs = s.fly
			}
			need := s.need()
			if !s.wantValid || s.wantF != f || s.wantP != p || s.wantNeed != need || s.wantSrcs != srcs || s.wantAim != s.aim || s.wantLimit != limit {
				s.wantReps = c.coveredTargetF(p, f, need, srcs, s.aim, limit)
				s.wantValid, s.wantF, s.wantP, s.wantNeed, s.wantSrcs, s.wantAim, s.wantLimit = true, f, p, need, srcs, s.aim, limit
			}
			if fly < s.wantReps {
				return true
			}
		}
	}
	return false
}

// stripeDue is how many repairs in a row a stripe is to be sent as things
// stand, each counted on its way as it goes: at least one, and no more than
// are best made at once (fec.Together).
func (c *Conn) stripeDue(s *stripe) int {
	n := 1
	for n < fec.Together() && c.stripeGrants(s, s.poke-n, s.repFly+n) {
		n++
	}
	return n
}

func (c *Conn) touch(s *stripe) {
	if !s.touched && !s.done {
		s.touched = true
		c.touched = append(c.touched, s)
	}
}

// stripesReview supplies the stripes that what just arrived, or a timer, has
// left in doubt, lets go of those that are whole, and refreshes any expired
// MTU-backoff deadlines in c.supply so full-cwnd stalls never busy-spin.
func (c *Conn) stripesReview(now time.Time) {
	c.drainTouched(now)
	if c.refreshSupplyMTU(now) {
		c.drainTouched(now)
	}
}

func (c *Conn) drainTouched(now time.Time) {
	for i := 0; i < len(c.touched); i++ { // a review may touch others
		s := c.touched[i]
		s.touched = false
		c.stripeReview(s, now)
	}
	c.touched = c.touched[:0]
}

// refreshSupplyMTU updates queued stripes whose MTU retry backoff has expired.
// Even when cwnd prevents sendAll from entering stripeOwingFor, renewing still-
// oversized stripes or clearing now-fitting ones ensures nextDeadline never
// busy-spins on a past mtuBlockedUntil.
func (c *Conn) refreshSupplyMTU(now time.Time) bool {
	if len(c.supply) == 0 {
		return false
	}
	mp := 0
	headLen := 0
	pruned := false
	for i := 0; i < len(c.supply); {
		s := c.supply[i]
		if s.done || s.mtuBlockedUntil.IsZero() || now.Before(s.mtuBlockedUntil) {
			i++
			continue
		}
		if mp == 0 {
			mp = c.cfg.MaxPacket()
			if mp < minPacketBytes {
				return false
			}
			headLen = c.peekHeadLen()
		}
		if !c.stripeWants(s) {
			s.mtuBlockedUntil = time.Time{}
			s.mtuBlockCount = 0
			c.supplyRemoveAt(i)
			c.touch(s)
			pruned = true
			continue
		}
		if headLen+s.repairFrameLen() <= mp || s.canDowngradeHalf(headLen, mp) {
			s.mtuBlockedUntil = time.Time{}
			s.mtuBlockCount = 0
		} else {
			c.deferStripeMTU(s, now)
		}
		i++
	}
	return pruned
}

func (c *Conn) stripeReview(s *stripe, now time.Time) {
	if s.done {
		return
	}
	if s.settled() {
		c.stripeDone(s)
		if c.live == 0 && c.peerMark <= c.lastMember {
			c.markDue = now.Add(markDelay)
		}
		return
	}
	if s.must == 0 || s.missing() == 0 {
		return // nothing that has to arrive is known missing
	}
	if !s.closed {
		c.stripeClose(s, now, 0) // it needs repairs: they are made of a stripe that is closed
	}
	need := s.need()
	if need <= 0 {
		// The peer has acknowledged repairs enough to rebuild what is
		// missing, and has not said that it did: its reports were lost, or
		// the repairs were not all independent. With nothing more on its way
		// to prompt it, one more repair does.
		if s.repFly == 0 && s.fly == 0 && s.aim == 0 && s.poke == 0 {
			s.poke = 1
			c.stripeQueue(s)
		}
		return
	}
	if conf := s.sure(); s.aim < conf && c.coveredF(c.sizing().sized(false), s.F(), need, 0, s.repFly) < 1-conf {
		c.stripeAim(s, conf, false)
	}
}

// sure is the chance to which a stripe is supplied when it is made sure of.
// Small stripes (<= small) and isolated 1-2 packet short-flow stripes aim for
// certain (99.9%) so interactive RPCs stay single-flight even past 512 B.
func (s *stripe) sure() float64 {
	if s.size <= small || (s.short && s.k <= 2) {
		return certain
	}
	return sure
}

// stripeDone lets go of a stripe. Repairs of it still on their way no longer
// matter, arrive or not: they leave the count of what is in flight now.
// Left there, one lost behind everything else -- the last packet of a
// response, one time in five on a path losing a fifth -- stayed in flight
// with nothing after it to show it lost, until a probe timeout sent a ping
// to find out; and a response that began meanwhile was not taken for a burst
// after a pause.
func (c *Conn) stripeDone(s *stripe) {
	if s.done {
		return
	}
	s.done = true
	c.live--
	s.aim, s.poke = 0, 0
	s.mtuBlockedUntil = time.Time{}
	s.mtuBlockCount = 0
	if s.queued {
		for i, q := range c.supply {
			if q == s {
				c.supplyRemoveAt(i)
				break
			}
		}
	}
	if len(c.unacked) > 0 {
		minPN := c.unacked[0].pn
		for i := len(s.reps) - 1; i >= 0; i-- {
			p := s.reps[i]
			if p.settled || p.pn < minPN {
				break
			}
			if !p.doneRep {
				p.doneRep = true
				c.doneRepBytes += p.size
				if p.pn > c.far.largest {
					c.doneRepAbove += p.size
					p.inDoneAbove = true
					c.doneAbove = append(c.doneAbove, p)
				}
			}
		}
	}
	allArrived := s.got == s.k
	for _, p := range s.members {
		if allArrived {
			c.memberIn(p)
		}
		p.b = nil
		if p.txBuf != nil {
			c.putTxBuf(p.txBuf)
			p.txBuf = nil
		}
		c.tryRecyclePacket(p)
	}
	for _, p := range s.reps {
		c.tryRecyclePacket(p)
	}
	if s.enc != nil {
		s.enc.Release()
		s.enc = nil
	}
	s.members, s.reps, s.ready = nil, nil, nil
	c.updateInflight()
}

// stripeOwing is the oldest stripe to be sent a repair now, if any.
func (c *Conn) stripeOwing() *stripe {
	for len(c.supply) > 0 {
		s := c.supply[0]
		if c.stripeWants(s) {
			return s
		}
		c.supplyRemoveAt(0)
		c.touch(s) // supplied: it may have nothing more to wait for
	}
	return nil
}

// repairFrameLen returns the exact wire bytes of one repair frame for s.
func (s *stripe) repairFrameLen() int {
	symLen := s.repairSymLen()
	return repairFrameHeaderLen(s.first, s.span, s.k, symLen) + symLen
}

// canDowngradeHalf reports whether an un-repaired F=1 stripe still holding its
// source packets can downgrade in-place to F=2 (half-packet dense) to fit maxPacket.
func (s *stripe) canDowngradeHalf(headLen, maxPacket int) bool {
	if s.F() != 1 || s.nextR != 0 || s.enc != nil || len(s.members) == 0 || s.members[0].b == nil {
		return false
	}
	halfSym := (s.maxOwn+1)/2 + fec.SymOverhead
	halfFrame := repairFrameHeaderLen(s.first, s.span, s.k, halfSym) + halfSym
	return headLen+halfFrame <= maxPacket
}

// downgradeStripeHalf switches an un-repaired F=1 stripe to F=2 half-packet dense,
// invalidating cached repair targets and scaling any pending PTO poke count.
func (c *Conn) downgradeStripeHalf(s *stripe) {
	s.profile = profileHalfDense
	s.symPerPkt = 2
	s.profileFrozen = true
	s.wantValid = false
	s.mtuBlockedUntil = time.Time{}
	s.mtuBlockCount = 0
	if s.poke > 0 {
		f := s.F()
		poke := max(s.poke*2, 2*f)
		maxPoke := 8 * f
		for p := c.sizing().sized(true); poke < maxPoke && c.coveredF(p, f, f, 0, poke) < s.sure(); {
			poke++
		}
		s.poke = min(poke, maxPoke)
	}
}

// deferStripeMTU sets an exponentially backed-off retry deadline for a stripe
// whose repair cannot fit in the current MTU, avoiding a zero-delay timer spin.
func (c *Conn) deferStripeMTU(s *stripe, now time.Time) {
	base := 25 * time.Millisecond
	if c.srtt > 0 {
		base = min(max(c.srtt/4, 25*time.Millisecond), 100*time.Millisecond)
	}
	shift := min(s.mtuBlockCount, 4)
	d := base << shift
	capD := max(c.srtt, 100*time.Millisecond)
	if capD > 500*time.Millisecond {
		capD = 500 * time.Millisecond
	}
	if d > capD {
		d = capD
	}
	s.mtuBlockCount++
	s.mtuBlockedUntil = now.Add(d)
}

func (c *Conn) peekHeadLen() int {
	pn := c.pn + 1
	w := pn
	for _, s := range c.stripes {
		if !s.done {
			w = s.first
			break
		}
	}
	return uvLen(pn) + uvLen(pn-w)
}

// hasReadySupply reports whether any queued stripe can send a repair at mp now
// or has reached its MTU retry deadline.
func (c *Conn) hasReadySupply(now time.Time, mp int) bool {
	if len(c.supply) == 0 {
		return false
	}
	headLen := c.peekHeadLen()
	for _, s := range c.supply {
		if s.done {
			continue
		}
		if headLen+s.repairFrameLen() <= mp || s.canDowngradeHalf(headLen, mp) {
			return true
		}
		if s.mtuBlockedUntil.IsZero() || !now.Before(s.mtuBlockedUntil) {
			return true
		}
	}
	return false
}

// stripeOwingFor returns the oldest queued stripe whose repair fits maxPacket
// (downgrading un-repaired F=1 stripes to F=2 when possible). Stripes whose
// repair exceeds maxPacket are deferred with bounded backoff so later smaller
// stripes are not head-of-line blocked and the loop does not spin.
//
// When an interactive short-flow burst is active, rescue repairs for any
// incomplete stripe (!ahead, missing > 0, poke > 0, or tail) still go strictly
// first, followed by proactive repairs for short-flow stripes, followed by
// short-flow data (returning nil), and finally speculative ahead-of-loss bulk
// repairs.
// When tailOnly is true (sending above normal cwnd via the 2*cwnd quiet-tail
// exception), only stripes with s.tail are eligible so non-tail short or bulk
// repairs are never emitted above cwnd.
func (c *Conn) stripeOwingFor(now time.Time, headLen, maxPacket int, tailOnly bool) *stripe {
	shortPreempt := !tailOnly && c.shortPreemptActive()
	deferSpec := !tailOnly && (shortPreempt || c.shortSupply > 0)
	var shortRep, specBulkRep *stripe
	for i := 0; i < len(c.supply); {
		s := c.supply[i]
		if !c.stripeWants(s) {
			c.supplyRemoveAt(i)
			c.touch(s) // supplied: it may have nothing more to wait for
			continue
		}
		if tailOnly && !s.tail {
			i++
			continue
		}
		ready := false
		if headLen+s.repairFrameLen() <= maxPacket {
			s.mtuBlockedUntil = time.Time{}
			s.mtuBlockCount = 0
			ready = true
		} else if s.canDowngradeHalf(headLen, maxPacket) {
			c.downgradeStripeHalf(s)
			if c.stripeWants(s) {
				ready = true
			} else {
				c.supplyRemoveAt(i)
				c.touch(s)
				continue
			}
		} else if s.mtuBlockedUntil.IsZero() || !now.Before(s.mtuBlockedUntil) {
			c.deferStripeMTU(s, now)
		}
		if ready {
			if !deferSpec {
				return s
			}
			// Rescue repairs for known missing packets, PTO probes, or quiet-tail
			// stripes ALWAYS go first so the oldest incomplete stripe is never starved.
			if !s.ahead || s.missing() > 0 || s.poke > 0 || s.tail {
				return s
			}
			if s.short {
				if shortRep == nil {
					shortRep = s
				}
			} else if specBulkRep == nil {
				specBulkRep = s
			}
		}
		i++
	}
	if shortRep != nil {
		return shortRep
	}
	if shortPreempt {
		return nil
	}
	return specBulkRep
}

// stripeProbe is the oldest stripe with something that has to arrive still
// out, for a probe timeout to send repairs of: where a probe used to repeat
// the oldest data, it now carries what would rebuild that and its neighbours
// alike.
//
// Nothing has come back, so nothing is known lost: the stripe is sent what
// makes sure of one packet -- its two symbols twice over, as the two probes
// that each repeated the data were, and more where the path's loss calls for
// more. The probes the timeout sends at once are the first of them. (One
// repair to a probe, two probes: a request of one packet, lost, was rebuilt
// only if both arrived, and on a path losing a tenth waited a second timeout
// one time in five -- a second and more for a response that takes 280 ms.)
func (c *Conn) stripeProbe(now time.Time, headLen, maxPacket int) *stripe {
	for _, s := range c.stripes {
		if s.done || s.must == 0 || s.got == s.k {
			continue
		}
		if !s.closed {
			c.stripeClose(s, now, 0)
		}
		if headLen+s.repairFrameLen() > maxPacket {
			if s.canDowngradeHalf(headLen, maxPacket) {
				c.downgradeStripeHalf(s)
			} else {
				if s.mtuBlockedUntil.IsZero() || !now.Before(s.mtuBlockedUntil) {
					c.deferStripeMTU(s, now)
				}
				continue
			}
		} else {
			s.mtuBlockedUntil = time.Time{}
			s.mtuBlockCount = 0
		}
		if s.poke == 0 {
			f := s.F()
			s.poke = 2 * f
			maxPoke := 8 * f
			if s.isTiny() {
				if c.sizing().seen == 0 && c.ptoCount <= 2 {
					// Cold-start tiny control/open stripe on unseen loss: escalate
					// early PTO poke to 8 so high-loss (50-70%) paths recover on
					// PTO #1 instead of stalling across exponential PTO backoffs.
					// Only the first maxPTOProbes bypass cwnd; the rest stay
					// strictly inside existing pacing and cwnd.
					s.poke = max(s.poke, 8)
				}
				if p := c.sizing().sized(true); p > 0.50 {
					maxPoke = 16 * f
				}
			}
			for p := c.sizing().sized(true); s.poke < maxPoke && c.coveredF(p, f, f, 0, s.poke) < s.sure(); {
				s.poke++
			}
		}
		c.stripeQueue(s)
		return s
	}
	return nil
}

// repairSymLen returns the exact wire length E of one coded repair symbol for
// s without building the FEC encoder or advancing s.nextR.
func (s *stripe) repairSymLen() int {
	if s.enc != nil {
		return s.enc.E()
	}
	if s.F() == 1 {
		return s.maxOwn + fec.SymOverhead
	}
	return (s.maxOwn+1)/2 + fec.SymOverhead
}

func (c *Conn) ensureStripeEncoder(s *stripe) {
	if s.enc != nil {
		return
	}
	c.freezeStripeProfile(s)
	n := len(s.members)
	if cap(c.encSrc) < n {
		c.encSrc = make([][]byte, n)
	}
	src := c.encSrc[:n]
	for i, p := range s.members {
		src[i] = p.b
	}
	enc, err := c.codecFor(s.profile).NewEncoder(s.first, src)
	if err != nil {
		if s.F() == 2 {
			s.profile = profileHalfDense
			enc, _ = halfDenseCodec{}.NewEncoder(s.first, src)
		} else {
			s.profile = profileFullDense
			enc, _ = fullDenseCodec{}.NewEncoder(s.first, src)
		}
	}
	clear(src)
	s.enc = enc
	if be, ok := enc.(*blockEncoder); !ok || !be.InPlace() {
		for _, p := range s.members {
			p.b = nil // the encoder holds its own copy now
			if p.txBuf != nil {
				c.putTxBuf(p.txBuf)
				p.txBuf = nil
			}
		}
	}
	c.repaired++
}

// stripeRepair makes the next repair of a stripe and returns its wire frame
// type, identifier (seed or rowID), and a fresh coded symbol slice.
func (c *Conn) stripeRepair(s *stripe) (typ byte, id uint32, sym []byte) {
	c.ensureStripeEncoder(s)
	if be, ok := s.enc.(*blockEncoder); ok {
		if len(s.ready) == 0 {
			s.ready = be.Repairs(s.nextR, c.stripeDue(s))
		}
		rep := s.ready[0]
		s.ready[0] = fec.Repair{}
		s.ready = s.ready[1:]
		s.nextR++
		return s.profile.frameType(), rep.Seed, rep.Coded
	}
	id, sym = s.enc.Repair(s.nextR)
	s.nextR++
	return s.profile.frameType(), id, sym
}

// appendStripeRepair encodes the next repair of s directly into packet buffer b
// via RepairInto (for H12) or batched Block.Repairs (for dense), avoiding
// wasted multi-repair work on single-repair stripes while batching up to
// fec.Together() repairs when multiple are due. On error b is rolled back and
// s.nextR is not incremented.
func (c *Conn) appendStripeRepair(b []byte, s *stripe) ([]byte, byte, bool) {
	start := len(b)
	c.ensureStripeEncoder(s)
	if s.enc == nil {
		return b[:start], 0, false
	}
	typ := s.profile.frameType()
	e := s.enc.E()
	if e <= 0 {
		return b[:start], 0, false
	}
	r := s.nextR

	b = append(b, typ)
	b = putUv(b, s.first)
	b = putUv(b, s.span)
	b = putUv(b, uint64(s.k))
	idPos := len(b)
	b = append(b, 0, 0, 0, 0)
	b = putUv(b, uint64(e))
	off := len(b)
	if cap(b)-off < e {
		nb := make([]byte, off+e)
		copy(nb, b)
		b = nb
	} else {
		b = b[:off+e]
	}
	var id uint32
	if be, ok := s.enc.(*blockEncoder); ok {
		if len(s.ready) == 0 {
			s.ready = be.Repairs(r, c.stripeDue(s))
		}
		rep := s.ready[0]
		s.ready[0] = fec.Repair{}
		s.ready = s.ready[1:]
		id = rep.Seed
		copy(b[off:off+e], rep.Coded)
	} else {
		var err error
		id, err = s.enc.RepairInto(b[off:off+e], r)
		if err != nil {
			return b[:start], 0, false
		}
	}
	s.nextR++
	b[idPos] = byte(id >> 24)
	b[idPos+1] = byte(id >> 16)
	b[idPos+2] = byte(id >> 8)
	b[idPos+3] = byte(id)
	return b, typ, true
}

// releaseStripeResources stops async decode workers, releases all pooled
// encoder slabs and unread decode results, and clears retained buffer slices
// when Conn.run exits.
func (c *Conn) releaseStripeResources() {
	select {
	case <-c.done:
	default:
		c.Close()
	}
	// Wait for all background decode workers to exit before draining rebuildRes
	// so no in-flight result can be sent after draining. Never hold c.mu here.
	c.rebuildWG.Wait()
	if c.rebuildRes != nil {
		for {
			select {
			case res := <-c.rebuildRes:
				res.res.Release()
			default:
				goto drainedRes
			}
		}
	}
drainedRes:
	if c.rebuildReq != nil {
		for {
			select {
			case <-c.rebuildReq:
			default:
				goto drainedReq
			}
		}
	}
drainedReq:
	clear(c.rebuildQueue)
	c.rebuildQueue = nil
	c.rebuildInflight = 0
	for i, s := range c.stripes {
		if s != nil {
			for _, p := range s.members {
				p.b = nil
				p.txBuf = nil
			}
			if s.enc != nil {
				s.enc.Release()
				s.enc = nil
			}
			s.members, s.reps, s.ready = nil, nil, nil
		}
		c.stripes[i] = nil
	}
	c.stripes = nil
	c.open = nil
	clear(c.supply)
	c.supply = nil
	c.shortSupply = 0
	clear(c.touched)
	c.touched = nil
	clear(c.outq)
	c.outq = nil
	clear(c.outqBufs)
	c.outqBufs = nil
	clear(c.txBufFree)
	c.txBufFree = nil
	clear(c.pktFree)
	c.pktFree = nil
	clear(c.streamSnap)
	c.streamSnap = nil
	clear(c.encSrc)
	c.encSrc = nil
	clear(c.unacked)
	c.unacked = nil
	clear(c.doneAbove)
	c.doneAbove = nil
	clear(c.fed)
	c.fed = nil
	clear(c.gatherHave)
	c.gatherHave = nil
	clear(c.syncEqs)
	c.syncEqs = nil
	c.syncDecoders = [numStripeProfiles]stripeDecoder{}
	for i, set := range c.sets {
		if set != nil {
			set.repairs = nil
		}
		c.sets[i] = nil
	}
	c.sets = nil
	c.store.slots = nil
	c.mu.Lock()
	for _, s := range c.streams {
		s.mu.Lock()
		s.releaseSegmentsLocked()
		s.mu.Unlock()
	}
	c.mu.Unlock()
	c.store.top = c.store.base
	c.store.held = 0
}

// quiet notes that the sender has stopped: it has nothing more to send for
// now, or, with held, the window holds back what it has.
func (c *Conn) quiet(now time.Time, held bool) {
	if c.quietDone || len(c.stripes) == 0 {
		return
	}
	if c.quietDue.IsZero() {
		c.quietDue, c.quietHeld = now.Add(stripeQuiet), held
	} else if !held {
		c.quietHeld = false
	}
}

// quietTimer acts on a stop that has lasted: the open stripe closes, and
// what closes it decides what is sent behind it.
//
// With nothing more to send, every stripe not yet whole is made sure of:
// while data flowed, what a stripe fell short by would have been found out
// behind more data; now it would be the end of a response waiting a round
// trip.
//
// With the window holding the sender back, the stripe just closed gets what
// any stripe gets at closing. The sender will wait for acknowledgements
// either way, and with nothing behind its last packets their loss shows only
// when the next flight is acknowledged: of a first flight of ten on a path
// losing a tenth, the last one or two lost cost a response its third round
// trip, one time in five.
func (c *Conn) quietTimer(now time.Time) {
	if c.quietDue.IsZero() || now.Before(c.quietDue) {
		return
	}
	c.quietDue, c.quietDone = time.Time{}, true
	open := c.open
	if open != nil {
		c.stripeClose(open, now, 0)
	}
	if c.quietHeld {
		if open != nil {
			c.stripeAhead(open, c.openCloseConf(open))
			open.tail = true
		}
		return
	}
	for _, s := range c.stripes {
		if !s.done && s.closed {
			c.stripeAhead(s, s.sure())
			s.tail = true
			c.touch(s)
		}
	}
}

// ---- how many repairs ----

const (
	binomTailCutoff = 1e-18
	binomTableMax   = 2048
)

var (
	logFactTable [binomTableMax + 1]float64 // log(k!) = lgamma(k+1)
	invIntTable  [binomTableMax + 1]float64 // 1.0 / float64(k) for k >= 1
)

func init() {
	for i := 0; i <= binomTableMax; i++ {
		logFactTable[i], _ = math.Lgamma(float64(i) + 1)
		if i > 0 {
			invIntTable[i] = 1.0 / float64(i)
		}
	}
}

func logFact(x int) float64 {
	if uint(x) <= binomTableMax {
		return logFactTable[x]
	}
	v, _ := math.Lgamma(float64(x) + 1)
	return v
}

func invInt(x int) float64 {
	if uint(x) <= binomTableMax {
		return invIntTable[x]
	}
	return 1.0 / float64(x)
}

// normInv approximates the standard normal quantile Phi^-1(aim) for 0 < aim < 1.
// Used solely as an initial guess for coveredTargetF; exact binomial evaluation
// always determines the returned repair count.
func normInv(aim float64) float64 {
	switch aim {
	case bulk:
		return 0
	case sure:
		return 2.3263478740408408
	case certain:
		return 3.7190164854556804
	}
	// Abramowitz & Stegun 26.2.23 rational approximation (error < 4.5e-4).
	p := aim
	neg := false
	if p > 0.5 {
		p = 1 - p
	} else {
		neg = true
	}
	if p <= 0 {
		return 8.5
	}
	t := math.Sqrt(-2 * math.Log(p))
	z := t - (2.515517+0.802853*t+0.010328*t*t)/(1+1.432788*t+0.189269*t*t+0.001308*t*t*t)
	if neg {
		return -z
	}
	return z
}

// binomTail computes the exact upper tail Pr[Bin(n, 1-p) >= k] and the adjacent
// PMF term Pr[Bin(n, 1-p) = k-1] for 0 < p < 1 and 1 <= k <= n, using only the
// shorter tail outward from k (upper tail if k >= mode, complementary lower tail
// if k < mode) with zero scratch buffers.
func binomTail(n, k int, p, logQ, logP float64) (prob, pmfKm1 float64) {
	q := 1 - p
	mode := int(float64(n+1) * q)
	if mode > n {
		mode = n
	}
	odds := q / p
	invOdds := p / q
	if k >= mode {
		t := math.Exp(logFact(n) - logFact(k) - logFact(n-k) + float64(k)*logQ + float64(n-k)*logP)
		pmfKm1 = t * (float64(k) * invInt(n-k+1)) * invOdds
		if t == 0 {
			return 0, pmfKm1
		}
		sum := t
		if n <= binomTableMax {
			for i := k; i < n; i++ {
				t *= (float64(n-i) * invIntTable[i+1]) * odds
				sum += t
				if t <= sum*1e-17 {
					break
				}
			}
		} else {
			for i := k; i < n; i++ {
				t *= float64(n-i) / float64(i+1) * odds
				sum += t
				if t <= sum*1e-17 {
					break
				}
			}
		}
		return min(sum, 1.0), pmfKm1
	}
	m := k - 1
	t := math.Exp(logFact(n) - logFact(m) - logFact(n-m) + float64(m)*logQ + float64(n-m)*logP)
	pmfKm1 = t
	if t == 0 {
		return 1.0, 0
	}
	sum := t
	if n <= binomTableMax {
		for i := m; i > 0; i-- {
			t *= (float64(i) * invIntTable[n-i+1]) * invOdds
			sum += t
			if t <= sum*1e-17 {
				break
			}
		}
	} else {
		for i := m; i > 0; i-- {
			t *= float64(i) / float64(n-i+1) * invOdds
			sum += t
			if t <= sum*1e-17 {
				break
			}
		}
	}
	if sum >= 1.0 {
		return 0, pmfKm1
	}
	return 1.0 - sum, pmfKm1
}

// covered is the chance that a two-half (F=2) stripe short of need symbols gets
// them from what is on its way.
func covered(p float64, need, srcs, reps int) float64 {
	return coveredF(p, 2, need, srcs, reps)
}

// coveredF is the chance that a stripe with f symbols per packet (f=1 or f=2),
// short of need symbols, gets them from reps in-flight repairs and srcs
// in-flight source packets, each lost independently with probability p.
func coveredF(p float64, f, need, srcs, reps int) float64 {
	if f == 1 || srcs == 0 {
		return coveredWithBufF(p, f, need, srcs, reps, nil, nil)
	}
	var atStack [128]float64
	var srcStack [128]float64
	return coveredWithBufF(p, f, need, srcs, reps, atStack[:], srcStack[:])
}

func (c *Conn) covered(p float64, need, srcs, reps int) float64 {
	return c.coveredF(p, 2, need, srcs, reps)
}

func (c *Conn) coveredF(p float64, f, need, srcs, reps int) float64 {
	if f == 1 || srcs == 0 {
		return coveredWithBufF(p, f, need, srcs, reps, nil, nil)
	}
	if cap(c.covAt) <= reps {
		c.covAt = make([]float64, reps+1)
	}
	if cap(c.covSrc) <= srcs {
		c.covSrc = make([]float64, srcs+1)
	}
	return coveredWithBufF(p, f, need, srcs, reps, c.covAt[:reps+1], c.covSrc[:srcs+1])
}

// coveredTarget returns the smallest r in [0, limit] such that
// covered(p, need, srcs, r) >= aim, or limit if none below limit suffices.
func (c *Conn) coveredTarget(p float64, need, srcs int, aim float64, limit int) int {
	return c.coveredTargetF(p, 2, need, srcs, aim, limit)
}

// coveredTargetF returns the smallest r in [0, limit] such that
// coveredF(p, f, need, srcs, r) >= aim, or limit if none below limit suffices.
func (c *Conn) coveredTargetF(p float64, f, need, srcs int, aim float64, limit int) int {
	if limit <= 0 {
		return 0
	}
	if need <= 0 && srcs == 0 {
		return 0
	}
	if f*srcs+need <= 0 {
		return 0
	}
	if p <= 0 {
		return min(max(need, 0), limit)
	}
	lo := max(need, 0)
	if lo >= limit {
		return limit
	}
	if aim <= 0 {
		return lo
	}
	if p >= 1 || aim > 1 {
		return limit
	}
	logQ, logP := math.Log1p(-p), math.Log(p)
	if f == 1 || srcs == 0 {
		return coveredTargetSingle(p, logQ, logP, need, srcs, aim, lo, limit)
	}
	return c.coveredTargetConv(p, logQ, logP, f, need, srcs, aim, lo, limit)
}

// coveredTargetSingle finds the smallest r in [lo, limit] such that
// Pr[Bin(srcs+r, 1-p) >= srcs+need] >= aim. It starts at a normal-approximation
// guess and walks exact single-step negative-binomial increments
// S(N+1) = S(N) + q*Pr[Bin(N, q) = T-1], falling back to binary search if needed.
func coveredTargetSingle(p, logQ, logP float64, need, srcs int, aim float64, lo, limit int) int {
	target := srcs + need
	if target <= 0 {
		return lo
	}
	hi := limit
	if aim <= 1-1e-9 {
		minR := lo
		q := 1 - p
		z := normInv(aim)
		b := z * math.Sqrt(p*q)
		disc := b*b + 4*q*(float64(target)-0.5)
		x := (b + math.Sqrt(max(disc, 0))) / (2 * q)
		r := int(math.Round(x*x)) - srcs
		if r < lo {
			r = lo
		} else if r > limit {
			r = limit
		}
		n := srcs + r
		prob, pmfKm1 := binomTail(n, target, p, logQ, logP)
		d := q * pmfKm1
		const (
			maxWalk = 24
			tieTol  = 1e-11
		)
		exactVerify := func(cand int) int {
			cur, _ := binomTail(srcs+cand, target, p, logQ, logP)
			for cand < limit && cur < aim {
				cand++
				cur, _ = binomTail(srcs+cand, target, p, logQ, logP)
			}
			for cand > minR {
				prev, _ := binomTail(srcs+cand-1, target, p, logQ, logP)
				if prev < aim {
					break
				}
				cand--
			}
			return cand
		}
		if prob < aim {
			if r >= limit {
				return limit
			}
			lo = r + 1
			if d > 0 {
				for steps := 0; steps < maxWalk && r < limit; steps++ {
					prev := prob
					prob += d
					r++
					if prob >= aim {
						if prob-aim < tieTol || aim-prev < tieTol {
							return exactVerify(r)
						}
						return r
					}
					if r >= limit {
						return limit
					}
					lo = r + 1
					n = srcs + r
					d *= (float64(n) * invInt(n+1-target)) * p
					if d == 0 {
						break
					}
				}
			}
		} else {
			hi = r
			if r == lo {
				return lo
			}
			if d > 0 {
				invP := 1.0 / p
				for steps := 0; steps < maxWalk && r > lo; steps++ {
					n = srcs + r
					dPrev := d * (float64(n+1-target) * invInt(n)) * invP
					next := prob - dPrev
					if next < aim {
						if prob-aim < tieTol || aim-next < tieTol {
							return exactVerify(r)
						}
						return r
					}
					prob = next
					d = dPrev
					r--
					hi = r
					if d == 0 {
						break
					}
				}
				if r == lo {
					if prob-aim < tieTol {
						return exactVerify(lo)
					}
					return lo
				}
			}
		}
	}
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if mv, _ := binomTail(srcs+mid, target, p, logQ, logP); mv >= aim {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

// coveredTargetConv finds the smallest r in [lo, limit] for f > 1 and srcs > 0
// by hoisting the source-loss PMF out of the search and bracketing around a
// normal-approximation initial guess.
func (c *Conn) coveredTargetConv(p, logQ, logP float64, f, need, srcs int, aim float64, lo, limit int) int {
	if cap(c.covSrc) <= srcs {
		c.covSrc = make([]float64, srcs+1)
	}
	srcRow := c.covSrc[:srcs+1]
	slo, shi := binomRowRangeLog(srcRow, srcs, p, logP, logQ)
	eval := func(r int) float64 {
		if cap(c.covAt) <= r {
			c.covAt = make([]float64, r+1)
		}
		return coveredConv(f, need, r, p, logQ, logP, c.covAt[:r+1], srcRow, slo, shi)
	}
	hi := limit
	if aim <= 1-1e-9 {
		// Normal approximation for Z = Bin(r, q) - f*Bin(srcs, p) >= need - 0.5:
		// let u = r + f^2*srcs, then u*q - z*sqrt(p*q*u) = need - 0.5 + f*srcs*p + f^2*srcs*q.
		q := 1 - p
		z := normInv(aim)
		f2s := float64(f * f * srcs)
		rhs := float64(need) - 0.5 + float64(f*srcs)*p + f2s*q
		b := z * math.Sqrt(p*q)
		disc := b*b + 4*q*rhs
		x := (b + math.Sqrt(max(disc, 0))) / (2 * q)
		r0 := int(math.Round(x*x - f2s))
		if r0 < lo {
			r0 = lo
		} else if r0 > limit {
			r0 = limit
		}
		if eval(r0) >= aim {
			hi = r0
			for step := 2; hi > lo; step <<= 1 {
				cand := max(lo, hi-step)
				if eval(cand) < aim {
					lo = cand + 1
					break
				}
				hi = cand
			}
		} else {
			if r0 >= limit {
				return limit
			}
			lo = r0 + 1
			for step := 2; lo < hi; step <<= 1 {
				cand := min(limit, lo+step-1)
				if eval(cand) >= aim {
					hi = cand
					break
				}
				if cand >= limit {
					return limit
				}
				lo = cand + 1
			}
		}
	}
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if eval(mid) >= aim {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

func coveredConv(f, need, reps int, p, logQ, logP float64, atBuf, srcRow []float64, slo, shi int) float64 {
	atLeast := atBuf
	if len(atLeast) <= reps {
		atLeast = make([]float64, reps+1)
	}
	alo, ahi := binomRowRangeLog(atLeast, reps, 1-p, logQ, logP)
	sum := 0.0
	for m := ahi; m >= alo; m-- {
		sum += atLeast[m]
		atLeast[m] = sum
	}
	chance := 0.0
	for y := slo; y <= shi; y++ {
		m := need + f*y
		if m > ahi {
			break
		}
		var at float64
		if m <= 0 {
			at = 1
		} else if m < alo {
			at = sum
		} else {
			at = atLeast[m]
		}
		chance += srcRow[y] * at
	}
	return chance
}

func coveredWithBufF(p float64, f, need, srcs, reps int, atBuf, srcBuf []float64) float64 {
	if need <= 0 && srcs == 0 {
		return 1
	}
	if f*srcs+need <= 0 {
		return 1
	}
	if p <= 0 {
		if reps >= need {
			return 1
		}
		return 0
	}
	if p >= 1 {
		return 0
	}
	if reps < need {
		return 0
	}
	logQ, logP := math.Log1p(-p), math.Log(p)
	if f == 1 || srcs == 0 {
		// Exact single binomial tail: Pr[Bin(srcs+reps, 1-p) >= srcs+need].
		total := srcs + reps
		target := srcs + need
		if target <= 0 {
			return 1
		}
		if target > total {
			return 0
		}
		prob, _ := binomTail(total, target, p, logQ, logP)
		return prob
	}
	srcRow := srcBuf
	if len(srcRow) <= srcs {
		srcRow = make([]float64, srcs+1)
	}
	slo, shi := binomRowRangeLog(srcRow, srcs, p, logP, logQ)
	return coveredConv(f, need, reps, p, logQ, logP, atBuf, srcRow, slo, shi)
}

// binomRowRange fills row[lo..hi] with the binomial PMF for n trials with
// chance q (0 < q < 1), outward from the mode until terms fall below
// binomTailCutoff. Elements outside [lo, hi] are untouched.
func binomRowRange(row []float64, n int, q float64) (lo, hi int) {
	if n == 0 {
		row[0] = 1
		return 0, 0
	}
	return binomRowRangeLog(row, n, q, math.Log(q), math.Log1p(-q))
}

func binomRowRangeLog(row []float64, n int, q, logQ, log1mQ float64) (lo, hi int) {
	if n == 0 {
		row[0] = 1
		return 0, 0
	}
	mode := int(float64(n+1) * q)
	if mode > n {
		mode = n
	}
	v := math.Exp(logFact(n) - logFact(mode) - logFact(n-mode) + float64(mode)*logQ + float64(n-mode)*log1mQ)
	row[mode] = v
	odds := q / (1 - q)
	invOdds := (1 - q) / q
	hi = mode
	if n <= binomTableMax {
		for hi < n {
			v *= (float64(n-hi) * invIntTable[hi+1]) * odds
			if v < binomTailCutoff {
				break
			}
			hi++
			row[hi] = v
		}
		v = row[mode]
		lo = mode
		for lo > 0 {
			v *= (float64(lo) * invIntTable[n-lo+1]) * invOdds
			if v < binomTailCutoff {
				break
			}
			lo--
			row[lo] = v
		}
	} else {
		for hi < n {
			v *= float64(n-hi) / float64(hi+1) * odds
			if v < binomTailCutoff {
				break
			}
			hi++
			row[hi] = v
		}
		v = row[mode]
		lo = mode
		for lo > 0 {
			v *= float64(lo) / float64(n-lo+1) * invOdds
			if v < binomTailCutoff {
				break
			}
			lo--
			row[lo] = v
		}
	}
	return lo, hi
}

// binomRow is the chance of each count 0..n of n things happening, each with
// chance q (0 < q < 1): from the likeliest count outwards, each from its
// neighbour, so that neither end of a long row is lost to rounding.
func binomRow(n int, q float64) []float64 {
	row := make([]float64, n+1)
	binomRowRange(row, n, q)
	return row
}

// ---- the receiver ----

// recvStore is what a receiver knows of the packets at and above the
// watermark: which have reached it, and the bytes of those a stripe may yet
// be rebuilt with. Backed by a power-of-2 ring buffer indexed by pn & mask so
// watermark advances never drift or reallocate in steady state.
type recvStore struct {
	base  uint64     // the watermark
	top   uint64     // highest tracked pn+1 (>= base)
	slots []recvSlot // power-of-2 circular buffer
	held  int        // bytes kept
}

type recvSlot struct {
	got     bool
	arrived bool
	b       []byte
	first   uint64 // the first packet of the stripe it is of, if it is of one (packets are numbered from 1)
	index   int    // and its index there
}

func (r *recvStore) tracked() int {
	if r.top <= r.base {
		return 0
	}
	return int(r.top - r.base)
}

// advance moves the watermark to w and forgets what is below it.
func (r *recvStore) advance(w uint64) {
	if w <= r.base {
		return
	}
	if len(r.slots) > 0 && r.top > r.base {
		mask := uint64(len(r.slots) - 1)
		end := min(w, r.top)
		for pn := r.base; pn < end; pn++ {
			sl := &r.slots[pn&mask]
			r.held -= len(sl.b)
			*sl = recvSlot{}
		}
	}
	r.base = w
	if r.top < w {
		r.top = w
	}
}

// got says whether packet pn has reached the receiver, arrived or rebuilt.
// Below the watermark every packet that mattered has.
func (r *recvStore) got(pn uint64) bool {
	if pn < r.base {
		return true
	}
	if pn >= r.top || len(r.slots) == 0 {
		return false
	}
	return r.slots[pn&uint64(len(r.slots)-1)].got
}

// arrived says whether packet pn has arrived on the wire.
// Below the watermark every packet that mattered has.
func (r *recvStore) arrived(pn uint64) bool {
	if pn < r.base {
		return true
	}
	if pn >= r.top || len(r.slots) == 0 {
		return false
	}
	return r.slots[pn&uint64(len(r.slots)-1)].arrived
}

func (r *recvStore) grow(need uint64) {
	n := uint64(len(r.slots))
	if n == 0 {
		n = 256
	}
	for n <= need {
		n <<= 1
	}
	if n > maxRecvSpan {
		n = maxRecvSpan
	}
	next := make([]recvSlot, n)
	newMask := n - 1
	if len(r.slots) > 0 && r.top > r.base {
		oldMask := uint64(len(r.slots) - 1)
		for pn := r.base; pn < r.top; pn++ {
			next[pn&newMask] = r.slots[pn&oldMask]
		}
	}
	r.slots = next
}

// put records packet pn: with first not zero, as packet index of the stripe
// beginning at first, and with its bytes if they are to be kept. wire says
// whether it arrived on the wire (false when rebuilt from repairs). It refuses
// one too far above the watermark to keep track of.
func (r *recvStore) put(pn uint64, b []byte, first uint64, index int, wire bool) bool {
	if pn < r.base {
		return true
	}
	i := pn - r.base
	if i >= maxRecvSpan {
		return false
	}
	if i >= uint64(len(r.slots)) {
		r.grow(i)
	}
	sl := &r.slots[pn&uint64(len(r.slots)-1)]
	if pn+1 > r.top {
		r.top = pn + 1
	}
	if !sl.got {
		*sl = recvSlot{true, wire, b, first, index}
		r.held += len(b)
	}
	return true
}

// slot is what is known of packet pn, or nil: below the watermark, or not
// heard of.
func (r *recvStore) slot(pn uint64) *recvSlot {
	if pn < r.base || pn >= r.top || len(r.slots) == 0 {
		return nil
	}
	return &r.slots[pn&uint64(len(r.slots)-1)]
}

// recvSet is the repairs a receiver holds of a stripe not yet whole.
// recvSet is what the receiver knows of one stripe that it has something
// of: how many of its packets, and its repairs. How many packets it has in
// all, and how far it spans, the repairs say: until one has come they are
// not known (k is 0).
type recvSet struct {
	first, span   uint64
	k, e          int
	profile       stripeProfile
	hasMeta       bool // true once span/k/e/profile are set from the first repair
	got           int  // packets of it that arrived
	whole         bool // every packet of it is here: arrived or rebuilt
	rebuilding    bool // async decode in flight for this stripe
	firstAt       time.Time
	firstRepairAt time.Time
	rankRetries   int
	repairs       []recvRepair
}

func (s *recvSet) F() int {
	if !s.hasMeta {
		return 2
	}
	return s.profile.symPerPkt()
}

type rebuildJob struct {
	first   uint64
	k, e    int
	profile stripeProfile
	missing int
	usedRep int
	have    [][]byte
	eqs     []stripeEquation
}

type rebuildResult struct {
	first   uint64
	profile stripeProfile
	missing int
	usedRep int
	res     *stripeDecodeResult
	err     error
}

type recvRepair struct {
	id    uint32 // seed (dense) or rowID (H12)
	coded []byte
}

// recvAdvance takes a watermark the peer sent.
func (c *Conn) recvAdvance(w uint64) {
	if w <= c.store.base {
		return
	}
	c.store.advance(w)
	i := 0
	for i < len(c.sets) && c.sets[i].first < w {
		c.sets[i] = nil
		i++
	}
	c.sets = c.sets[i:]
}

// setsBelow forgets the stripes that are whole for having no packet
// missing: a stripe's packets are all numbered below the first of the
// stripe after it, so once every number below that is here, it is whole,
// and the report says so by its next alone.
func (c *Conn) setsBelow(next uint64) {
	for len(c.sets) > 1 && c.sets[1].first <= next {
		c.sets[0] = nil
		c.sets = c.sets[1:]
	}
}

// setFits says whether a packet or repair of the stripe beginning at first
// can be taken: one that cannot is dropped, unacknowledged, so that the
// sender does not count on it.
func (c *Conn) setFits(first uint64) bool {
	if _, ok := c.findSet(first); ok {
		return true
	}
	return len(c.sets) < maxRecvSets
}

// setOf is the set of the stripe beginning at first, begun if need be.
func (c *Conn) setOf(first uint64) *recvSet {
	i, ok := c.findSet(first)
	if !ok {
		c.sets = append(c.sets, nil)
		copy(c.sets[i+1:], c.sets[i:])
		c.sets[i] = &recvSet{first: first}
	}
	return c.sets[i]
}

// recvCap is the most bytes of packets a receiver keeps. What stripes not
// yet whole can hold of stream data is bounded by the windows; twice that
// leaves room for what else packets carry. Past it the oldest stripe has
// stood unfinished through everything since, and packets are dropped
// unacknowledged, as a path would, until it is whole.
func (c *Conn) recvCap() int { return int(2*c.cfg.ConnWindow) + 4<<20 }

// findSet is the position of the set beginning at first, or where it goes.
func (c *Conn) findSet(first uint64) (int, bool) {
	n := len(c.sets)
	if n == 0 {
		return 0, false
	}
	if i := c.lastSetIdx; i < n && c.sets[i].first == first {
		return i, true
	}
	last := n - 1
	if c.sets[last].first == first {
		c.lastSetIdx = last
		return last, true
	}
	if c.sets[last].first < first {
		return n, false
	}
	i := sort.Search(n, func(i int) bool { return c.sets[i].first >= first })
	if i < n && c.sets[i].first == first {
		c.lastSetIdx = i
		return i, true
	}
	return i, false
}

// onRepair takes a repair symbol and rebuilds what it can. When copyData is
// false and f.data fills nearly all of its backing packet buffer, f.data is
// kept directly without copying.
func (c *Conn) onRepair(f *frame, now time.Time, copyData bool) {
	prof, ok := profileForFrame(f.typ)
	if !ok {
		return
	}
	first, span, k := f.off, f.max, int(f.id)
	c.repairsIn++
	if first != 0 && first < c.store.base {
		c.repairsLate++ // below the watermark: its stripe was whole long since
	}
	if k < 1 || k > stripeMax || span >= maxStripeSpan || uint64(k) > span+1 || len(f.data) == 0 || first < c.store.base || first == 0 {
		return
	}
	// A stripe begun below next was heard of when its first packet came: if
	// nothing is known of it now, it was whole and forgotten (setsBelow).
	if _, ok := c.findSet(first); (!ok && first < c.recvNext()) || (ok && c.setOf(first).whole) {
		c.repairsLate++
		c.reportWhole(first) // the sender does not know: tell it again
		return
	}
	set := c.setOf(first)
	if set.firstAt.IsZero() {
		set.firstAt = now
	}
	if set.firstRepairAt.IsZero() {
		set.firstRepairAt = now
	}
	if !set.hasMeta {
		set.span, set.k, set.e, set.profile, set.hasMeta = span, k, len(f.data), prof, true
	}
	if set.span != span || set.k != k || len(f.data) != set.e || set.profile != prof {
		return
	}
	// Deduplicate by (first, profile, id) before checking storage caps so
	// repeated rows cannot fill the buffer and crowd out fresh equations.
	for _, r := range set.repairs {
		if r.id == f.seed {
			return
		}
	}
	if len(set.repairs) >= set.F()*k+16 {
		return
	}
	coded := f.data
	if copyData || cap(f.data)-len(f.data) > 256 {
		coded = append([]byte(nil), f.data...)
	}
	set.repairs = append(set.repairs, recvRepair{id: f.seed, coded: coded})
	c.setTry(set, now)
}

// gather is the packets of a set that are here, by index, and how many are
// not: each kept packet says which stripe it is of and where in it.
// The returned slice is backed by c.gatherHave and valid until the next gather.
func (c *Conn) gather(set *recvSet) (have [][]byte, missing int) {
	if cap(c.gatherHave) < set.k {
		c.gatherHave = make([][]byte, set.k)
	}
	if len(c.gatherHave) > set.k {
		clear(c.gatherHave[set.k:])
	}
	c.gatherHave = c.gatherHave[:set.k]
	have = c.gatherHave
	clear(have)
	missing = set.k
	for pn := set.first; pn <= set.first+set.span; pn++ {
		if sl := c.store.slot(pn); sl != nil && sl.got && sl.first == set.first && sl.index < set.k && have[sl.index] == nil {
			if sl.b == nil {
				return nil, -1 // here, and not kept: nothing can be rebuilt with it
			}
			have[sl.index] = sl.b
			missing--
		}
	}
	return have, missing
}

// setsOnData tries again the set that packet pn, just arrived, is of. A set
// is tried when a repair of it comes, and on one path the repairs come after
// all of its packets. Spread over paths of different delay, they may come
// before packets that were only slower: counted missing, those made the
// repairs too few, and with no repair to come after them nothing tried the
// set again (64 kB responses over four source ports of a real path: 600 ms
// against 290 on one).
func (c *Conn) setsOnData(first uint64, now time.Time) {
	if i, ok := c.findSet(first); ok {
		c.setTry(c.sets[i], now)
	}
}

// validateRebuilt checks every recovered packet in res against set's bounds,
// pure ownPart wire framing (no leading report prefix, below <= pn), unique
// trailing MEMBER alignment, PN uniqueness/order, store conflict absence, and
// recvStore span before committing setWhole + onRebuilt.
func (c *Conn) validateRebuilt(set *recvSet, missingIdx []int, packets [][]byte) bool {
	if len(packets) == 0 || len(missingIdx) != len(packets) {
		return false
	}
	var frameBuf [8]frame
	var prevPN uint64
	for j, pkt := range packets {
		if len(pkt) == 0 || pkt[0] == 0 {
			return false
		}
		pn, below, frames, err := parsePacketInto(pkt, frameBuf[:0], nil)
		if err != nil || pn == 0 || below > pn {
			return false
		}
		if pn < set.first || pn > set.first+set.span {
			return false
		}
		if pn >= c.store.base && pn-c.store.base >= maxRecvSpan {
			return false
		}
		memberCount := 0
		for i := range frames {
			if frames[i].typ == fMember {
				memberCount++
			}
		}
		if memberCount != 1 || frames[len(frames)-1].typ != fMember {
			return false
		}
		of, idx := memberOf(pn, frames)
		if of != set.first || idx != missingIdx[j] {
			return false
		}
		if sl := c.store.slot(pn); sl != nil && sl.got {
			if sl.first != set.first || sl.index != missingIdx[j] {
				return false
			}
		}
		if j > 0 && pn <= prevPN {
			return false
		}
		prevPN = pn
	}
	return true
}

// setTry rebuilds a set's missing packets if its repairs suffice.
func (c *Conn) setTry(set *recvSet, now time.Time) {
	if !set.hasMeta || set.k == 0 || set.whole {
		return // no repair of it has come, or none is needed
	}
	f := set.F()
	// set.got >= set.k - trueMissing, so estMissing <= trueMissing. Skip the
	// O(span) gather scan until enough repairs have arrived or all originals
	// are here.
	estMissing := set.k - set.got
	if set.rebuilding && estMissing > 0 {
		return
	}
	if estMissing > 0 && len(set.repairs) < f*estMissing {
		return // wait for more
	}
	have, missing := c.gather(set)
	if missing < 0 {
		return
	}
	if missing == 0 {
		set.rebuilding = false
		c.repairsOver += uint64(len(set.repairs))
		c.setWhole(set)
		return
	}
	if set.rebuilding {
		return
	}
	needSyms := f * missing
	if len(set.repairs) < needSyms {
		return // wait for more
	}
	if c.cfg.AsyncRebuild {
		haveSnap := make([][]byte, set.k)
		copy(haveSnap, have)
		eqs := make([]stripeEquation, len(set.repairs))
		for i, r := range set.repairs {
			eqs[i] = stripeEquation{ID: r.id, Coded: r.coded}
		}
		set.rebuilding = true
		c.enqueueRebuild(rebuildJob{
			first:   set.first,
			k:       set.k,
			e:       set.e,
			profile: set.profile,
			missing: missing,
			usedRep: len(eqs),
			have:    haveSnap,
			eqs:     eqs,
		})
		return
	}
	dec := c.syncDecoders[set.profile]
	if dec == nil {
		dec = c.codecFor(set.profile).NewDecoder()
		c.syncDecoders[set.profile] = dec
	}
	if cap(c.syncEqs) < len(set.repairs) {
		c.syncEqs = make([]stripeEquation, len(set.repairs))
	}
	eqs := c.syncEqs[:len(set.repairs)]
	for i, r := range set.repairs {
		eqs[i] = stripeEquation{ID: r.id, Coded: r.coded}
	}
	res, err := dec.Decode(set.first, set.k, set.e, have, eqs)
	clear(eqs)
	owner := res.hold()
	defer owner.put()
	if err != nil || res == nil || res.Deficit > 0 || len(res.Packets) != missing {
		if err == nil && res != nil && res.Deficit > 0 {
			set.rankRetries++
			c.rankDeficient++
		}
		return // rank-deficient or error: keep set.whole false so next repair/original retries
	}
	if !c.validateRebuilt(set, res.Missing, res.Packets) {
		return
	}
	usedRep := len(set.repairs)
	if extra := usedRep - needSyms; extra > 0 {
		c.repairsOver += uint64(extra)
	}
	c.recordStripeRecovery(set, missing, usedRep, now)
	c.setWhole(set)
	for _, b := range res.Packets {
		c.onRebuilt(b, owner, now)
	}
}

func (c *Conn) startRebuildWorker() {
	if c.rebuildReq != nil {
		return
	}
	workers := max(c.cfg.RebuildWorkers, 1)
	c.rebuildReq = make(chan rebuildJob, workers)
	c.rebuildRes = make(chan rebuildResult, workers)
	for w := 0; w < workers; w++ {
		c.rebuildWG.Add(1)
		go func() {
			defer c.rebuildWG.Done()
			var decoders [numStripeProfiles]stripeDecoder
			for {
				select {
				case <-c.done:
					return
				default:
				}
				select {
				case job := <-c.rebuildReq:
					dec := decoders[job.profile]
					if dec == nil {
						dec = c.codecFor(job.profile).NewDecoder()
						decoders[job.profile] = dec
					}
					decRes, err := dec.Decode(job.first, job.k, job.e, job.have, job.eqs)
					res := rebuildResult{
						first:   job.first,
						profile: job.profile,
						missing: job.missing,
						usedRep: job.usedRep,
						res:     decRes,
						err:     err,
					}
					select {
					case <-c.done:
						decRes.Release()
						return
					default:
					}
					select {
					case c.rebuildRes <- res:
					case <-c.done:
						decRes.Release()
						return
					}
				case <-c.done:
					return
				}
			}
		}()
	}
}

func (c *Conn) enqueueRebuild(job rebuildJob) {
	c.startRebuildWorker()
	c.rebuildQueue = append(c.rebuildQueue, job)
	c.dispatchRebuild()
}

func (c *Conn) dispatchRebuild() {
	workers := max(c.cfg.RebuildWorkers, 1)
	for c.rebuildInflight < workers && len(c.rebuildQueue) > 0 {
		job := c.rebuildQueue[0]
		c.rebuildQueue[0] = rebuildJob{}
		c.rebuildQueue = c.rebuildQueue[1:]
		if len(c.rebuildQueue) == 0 {
			c.rebuildQueue = nil
		}
		if job.first < c.store.base {
			continue
		}
		i, ok := c.findSet(job.first)
		if !ok || c.sets[i].whole || !c.sets[i].rebuilding {
			continue
		}
		c.rebuildInflight++
		c.rebuildReq <- job
	}
}

func (c *Conn) onAsyncRebuilt(res rebuildResult, now time.Time) {
	owner := res.res.hold()
	defer owner.put()
	if c.rebuildInflight > 0 {
		c.rebuildInflight--
	}
	defer c.dispatchRebuild()
	if res.first < c.store.base {
		return
	}
	i, ok := c.findSet(res.first)
	if !ok {
		return
	}
	set := c.sets[i]
	if set.whole || set.profile != res.profile {
		set.rebuilding = false
		return
	}
	set.rebuilding = false
	if res.err != nil || res.res == nil || res.res.Deficit > 0 || len(res.res.Packets) != res.missing {
		if res.err == nil && res.res != nil && res.res.Deficit > 0 {
			set.rankRetries++
			c.rankDeficient++
		}
		// Repairs submitted were not linearly independent; retry if more
		// repairs or originals arrived while decoding.
		if len(set.repairs) > res.usedRep || set.got > set.k-res.missing {
			c.setTry(set, now)
		}
		return
	}
	if !c.validateRebuilt(set, res.res.Missing, res.res.Packets) {
		if len(set.repairs) > res.usedRep || set.got > set.k-res.missing {
			c.setTry(set, now)
		}
		return
	}
	if extra := len(set.repairs) - set.F()*res.missing; extra > 0 {
		c.repairsOver += uint64(extra)
	}
	c.recordStripeRecovery(set, res.missing, res.usedRep, now)
	c.setWhole(set)
	for _, b := range res.res.Packets {
		c.onRebuilt(b, owner, now)
	}
}

func (c *Conn) recordStripeRecovery(set *recvSet, missing, usedRep int, now time.Time) {
	needSyms := set.F() * missing
	c.stripesRebuilt++
	if set.rankRetries > 0 {
		c.stripesRankRetried++
	}
	if usedRep > needSyms {
		c.stripesExtraRepair++
	}
	if cb := c.cfg.OnStripeRecovered; cb != nil {
		var spanLat, repWait time.Duration
		if !set.firstAt.IsZero() && now.After(set.firstAt) {
			spanLat = now.Sub(set.firstAt)
		}
		if !set.firstRepairAt.IsZero() && now.After(set.firstRepairAt) {
			repWait = now.Sub(set.firstRepairAt)
		}
		cb(StripeRecovery{
			Profile:     set.profile.mode(),
			K:           set.k,
			Missing:     missing,
			NeedSyms:    needSyms,
			UsedRepairs: usedRep,
			RankRetries: set.rankRetries,
			SpanLatency: spanLat,
			RepairWait:  repWait,
		})
	}
}

// setWhole lets go of a set that is whole and reports it.
func (c *Conn) setWhole(set *recvSet) {
	for pn := set.first; pn <= set.first+set.span; pn++ {
		if sl := c.store.slot(pn); sl != nil && sl.first == set.first {
			c.store.held -= len(sl.b)
			sl.b = nil
		}
	}
	set.whole, set.repairs = true, nil
	c.reportWhole(set.first)
}

// reportWhole has the next report go at once: a stripe is whole, or the
// sender has shown that it does not know one to be.
func (c *Conn) reportWhole(uint64) {
	c.tellWhole = reportRepeat
	c.ackNow = true
}

// reportsSent notes that a report went out. Any report names what is whole,
// and while the sender sends, reports go; but a response rebuilt at its end
// is followed by nothing. Then reportRepeat of them go by themselves, a
// little apart, so that one burst of loss does not take them all and leave
// the sender to ask.
func (c *Conn) reportsSent(now time.Time) {
	if c.tellWhole == 0 {
		return
	}
	if c.tellWhole--; c.tellWhole > 0 && c.ackDue.IsZero() {
		c.ackDue = now.Add(c.reportGap())
	}
}

// reportGap is how far apart the reports that repeat one go when nothing
// else sends one: a sixteenth of a round trip, 2 to 20 ms.
func (c *Conn) reportGap() time.Duration {
	srtt := c.srtt
	if srtt == 0 {
		srtt = c.cfg.InitialRTT
	}
	return min(max(srtt/16, 2*time.Millisecond), 20*time.Millisecond)
}
