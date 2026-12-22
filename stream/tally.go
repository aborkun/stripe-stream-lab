// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"math"
	"slices"
	"sort"
	"time"
)

// A report is the state of the receiver's account, whole each time it is
// sent: how far the numbers that reached it go, up to where nothing more is
// waited for, how much has come, and what it holds of each stripe it does
// not know to be whole. It is not a list of what arrived since the last one.
// A report that is lost took nothing with it that the next does not say, and
// none is numbered, kept or acknowledged.
//
// What "nothing more is waited for" means is the receiver's to say: it sees
// the order packets come in, and the sender only what it is told. Packets
// spread over paths of different delay arrive out of order by the difference
// of the delays, which is a length of time whatever the rate. The receiver
// measures how late its packets out of order have been, and settles a
// number -- takes one not here as lost -- when the numbers above it have
// been coming for that long.

const (
	// arrivalSpan is how many arrivals back the receiver remembers when
	// each came, and how many numbers it keeps open at once.
	arrivalSpan = 4096
	// lateSpan is how many arrivals the lateness of a packet out of order
	// is remembered for: the latest of the last one to two such spans.
	lateSpan = 512
	// maxStripesNamed is how many stripes one report speaks of, the oldest.
	// Byte-bounded appendReportBounded caps each report to maxPacket, so 512
	// lets high-BDP (2+ Gbps) lossy paths use the full packet budget instead
	// of truncating early.
	maxStripesNamed = 512

	// owdWindow is one bucket of the two-bucket windowed minimum for
	// forward-only one-way delay (total retention 1..2 windows = 10..20s).
	owdWindow = 10 * time.Second
	// owdJumpSlack is the slack above rawRTT beyond which an apparent forward
	// OWD queue is physically impossible without a receiver clock step jump.
	owdJumpSlack = 50 * time.Millisecond
)

// tally is what a report says.
type tally struct {
	largest  uint64 // the largest number that has arrived
	delay    uint64 // microseconds since it did
	settled  uint64 // below this number nothing more is waited for
	next     uint64 // every number below this one, from the watermark up, is there: arrived or rebuilt
	missing  uint64 // numbers below settled that have not arrived, of all there have been
	bytes    uint64 // of the packets that arrived, all there have been
	ahead    uint64 // and of those at or above settled
	recvAtUs uint64 // receiver monotonic clock at largest arrival (us since receiver epoch); valid when hasClock
	topBytes uint64 // cumulative arrived bytes at the moment largest arrived; valid when hasClock
	hasClock bool   // true when encoded/decoded as fTallyClock
	// The stripes it has something of and does not know to be whole, from
	// the one next is in, oldest first; with more, there are others after
	// the last named, of which nothing is said.
	stripes []heldStripe
	more    bool
}

// heldStripe is what a report says of one stripe: whole, or how many of its
// packets are held and how many repairs.
type heldStripe struct {
	first            uint64
	whole            bool
	packets, repairs int
}

// appendTally writes a report.
//
//	TALLY       = 0x0D | largest uv | delay uv | largest+1-settled uv | largest+1-next uv |
//	              missing uv | bytes uv | ahead uv | 2n+more uv | n stripes
//	TALLY_CLOCK = 0x11 | largest uv | delay uv | largest+1-settled uv | largest+1-next uv |
//	              missing uv | bytes uv | ahead uv | recvAtUs uv | lateBytes uv | 2n+more uv | n stripes
//	stripe      = gap uv | 0                        whole
//	            | gap uv | packets+1 uv | repairs uv
//
// gap is largest less the stripe's first packet for the first stripe, and
// for the others the first packet less that of the stripe before.
// lateBytes = bytes - topBytes (>= 0) is the bytes of out-of-order packets
// that arrived after largest, so topBytes is recovered exactly without
// pairing late bytes with largest's earlier arrival timestamp.
func appendTally(b []byte, t *tally) []byte {
	typ := byte(fTally)
	if t.hasClock {
		typ = fTallyClock
	}
	b = putUv(putUv(putUv(putUv(append(b, typ), t.largest), t.delay), t.largest+1-t.settled), t.largest+1-t.next)
	b = putUv(putUv(putUv(b, t.missing), t.bytes), t.ahead)
	if t.hasClock {
		var lateBytes uint64
		if t.bytes >= t.topBytes {
			lateBytes = t.bytes - t.topBytes
		}
		b = putUv(putUv(b, t.recvAtUs), lateBytes)
	}
	n := uint64(len(t.stripes)) << 1
	if t.more {
		n |= 1
	}
	b = putUv(b, n)
	prev := t.largest
	for i, s := range t.stripes {
		if i == 0 {
			b = putUv(b, prev-s.first)
		} else {
			b = putUv(b, s.first-prev)
		}
		prev = s.first
		if s.whole {
			b = append(b, 0)
		} else {
			b = putUv(putUv(b, uint64(s.packets)+1), uint64(s.repairs))
		}
	}
	return b
}

// readTally reads what appendTally wrote (legacy fTally), or nil.
func readTally(r *reader) *tally {
	return readTallyInto(r, nil, false)
}

const maxDurationUs = math.MaxInt64 / uint64(time.Microsecond)

func readTallyInto(r *reader, dst *tally, clocked bool) *tally {
	t := dst
	if t == nil {
		t = &tally{}
	} else {
		*t = tally{stripes: t.stripes[:0]}
	}
	t.largest, t.delay = r.uv(), r.uv()
	settled, next := r.uv(), r.uv()
	t.missing, t.bytes, t.ahead = r.uv(), r.uv(), r.uv()
	if clocked {
		t.recvAtUs = r.uv()
		lateBytes := r.uv()
		if r.err != nil || lateBytes > t.bytes || t.recvAtUs > maxDurationUs {
			return nil
		}
		t.topBytes = t.bytes - lateBytes
		t.hasClock = true
	}
	n := r.uv()
	count := int(n >> 1)
	if r.err != nil || settled > t.largest+1 || next > t.largest+1 || count > maxStripesNamed {
		return nil
	}
	t.settled, t.next, t.more = t.largest+1-settled, t.largest+1-next, n&1 != 0
	if count > 0 && cap(t.stripes) < count {
		t.stripes = make([]heldStripe, 0, count)
	}
	prev := t.largest
	for i := 0; i < count; i++ {
		gap := r.uv()
		s := heldStripe{}
		switch {
		case i == 0 && gap <= prev:
			s.first = prev - gap
		case i > 0 && gap > 0 && gap <= t.largest-prev:
			s.first = prev + gap
		default:
			return nil
		}
		prev = s.first
		if st := r.uv(); st == 0 {
			s.whole = true
		} else {
			rep := r.uv()
			if st-1 > stripeMax || rep > 4*stripeMax {
				return nil
			}
			s.packets, s.repairs = int(st-1), int(rep)
		}
		if r.err != nil || s.first == 0 {
			return nil
		}
		t.stripes = append(t.stripes, s)
	}
	return t
}

// ---- the receiver's account ----

// arrivals is the receiver's account of the numbered packets.
type arrivals struct {
	top      uint64    // the largest number that has arrived
	topAt    time.Time // and when
	topBytes uint64    // cumulative arrived bytes at the moment top arrived
	epoch    time.Time // receiver monotonic clock zero (first arrival)
	settled  uint64    // below this nothing more is waited for
	next     uint64    // every number below this, from the watermark up, is here (Conn.recvNext)
	sizes    []uint16  // from settled up: the size of each number that has arrived, 0 for one that has not
	open     int       // how many of those have not
	missing  uint64    // numbers the settled mark passed that had not arrived, less those that came after all
	bytes    uint64    // of all that arrived
	ahead    uint64    // of those at or above settled

	// Each number that was the largest when it arrived, and when: the last
	// arrivalSpan or so. The settled mark has gone past the first `past`.
	tops []topMark
	past int

	late, lateWas time.Duration // the longest a packet out of order was late, this span of arrivals and the last
	lateIn        int           // arrivals this span
}

type topMark struct {
	n  uint64
	at time.Time
}

// lateness is how long a number is waited for after one above it arrived.
func (a *arrivals) lateness() time.Duration { return max(a.late, a.lateWas) }

// add counts a packet that arrived. fresh says that it is not known to have
// been here before, which below the settled mark only the caller can tell.
func (a *arrivals) add(pn uint64, size int, now time.Time, fresh bool) {
	if a.epoch.IsZero() {
		a.epoch = now
	}
	if a.settled == 0 {
		a.settled = 1 // packets are numbered from 1
	}
	if pn >= a.settled {
		if pn-a.settled >= 4*arrivalSpan {
			a.settleTo(pn - arrivalSpan) // too far ahead of what is open to keep it all open
		}
		i := pn - a.settled
		if want := int(i) + 1; len(a.sizes) < want {
			add := want - len(a.sizes)
			if cap(a.sizes) >= want {
				prevLen := len(a.sizes)
				a.sizes = a.sizes[:want]
				clear(a.sizes[prevLen:])
			} else {
				next := make([]uint16, want, max(want, cap(a.sizes)*2))
				copy(next, a.sizes)
				a.sizes = next
			}
			a.open += add
		}
		if a.sizes[i] != 0 {
			return // here already
		}
		a.sizes[i] = uint16(min(max(size, 1), 1<<16-1))
		a.open--
		a.ahead += uint64(a.sizes[i])
		a.bytes += uint64(a.sizes[i])
	} else if fresh {
		a.bytes += uint64(size)
		if a.missing > 0 {
			a.missing-- // counted missing, and it came after all
		}
	} else {
		return
	}
	if a.lateIn++; a.lateIn >= lateSpan {
		a.lateWas, a.late, a.lateIn = a.late, 0, 0
	}
	if pn > a.top || a.topAt.IsZero() {
		a.top, a.topAt, a.topBytes = pn, now, a.bytes
		a.tops = append(a.tops, topMark{pn, now})
		if len(a.tops) >= 2*arrivalSpan {
			drop := len(a.tops) - arrivalSpan
			if a.past < drop {
				a.settleTo(a.tops[drop-1].n + 1)
			}
			a.past -= drop
			a.tops = append(a.tops[:0], a.tops[drop:]...)
		}
		return
	}
	// Out of order: late by as long as it is since a number above it came.
	i := sort.Search(len(a.tops), func(i int) bool { return a.tops[i].n > pn })
	if i < len(a.tops) {
		if d := now.Sub(a.tops[i].at); d > a.late {
			a.late = d
		}
	}
}

// settle moves the settled mark to where it is at now, and says whether it
// passed a number that has not arrived.
func (a *arrivals) settle(now time.Time) bool {
	before := now.Add(-a.lateness())
	i := a.past
	for i < len(a.tops) && !a.tops[i].at.After(before) {
		i++
	}
	if i == a.past {
		return false
	}
	return a.settleTo(a.tops[i-1].n + 1)
}

// settleTo moves the settled mark up to w.
func (a *arrivals) settleTo(w uint64) (lost bool) {
	if a.settled == 0 {
		a.settled = 1
	}
	if w <= a.settled {
		return false
	}
	n := w - a.settled
	for _, s := range a.sizes[:min(n, uint64(len(a.sizes)))] {
		if s != 0 {
			a.ahead -= uint64(s)
		} else {
			a.open--
			a.missing++
			lost = true
		}
	}
	if n >= uint64(len(a.sizes)) {
		if n > uint64(len(a.sizes)) {
			a.missing += n - uint64(len(a.sizes))
			lost = true
		}
		a.sizes = a.sizes[:0]
	} else {
		a.sizes = a.sizes[n:]
	}
	a.settled = w
	for a.past < len(a.tops) && a.tops[a.past].n < w {
		a.past++
	}
	return lost
}

// settleDue is when the settled mark next passes a number that has not
// arrived, if it stands before one: the sender waits to hear of it.
func (a *arrivals) settleDue() time.Time {
	if a.open == 0 || a.past >= len(a.tops) {
		return time.Time{}
	}
	return a.tops[a.past].at.Add(a.lateness())
}

// recvNext is the lowest number, from the watermark up, that is not here.
func (c *Conn) recvNext() uint64 {
	a := &c.arr
	if a.next < c.store.base {
		a.next = c.store.base
	}
	if a.next == 0 {
		a.next = 1
	}
	for a.next <= a.top && c.store.got(a.next) {
		a.next++
	}
	return a.next
}

// appendReport writes the report as it stands at now.
func (c *Conn) appendReport(b []byte, now time.Time) []byte {
	return c.appendReportBounded(b, now, 0)
}

// appendReportBounded writes the report as it stands at now, truncating the
// stripe list at the oldest prefix that fits within maxBytes (when maxBytes > 0)
// so report-only packets never exceed maxPacket and t.more accurately reflects
// byte-level truncation.
func (c *Conn) appendReportBounded(b []byte, now time.Time, maxBytes int) []byte {
	a := &c.arr
	a.settle(now)
	// The watermark may be ahead of all that has arrived: a packet that
	// brought it and could not be kept. The report says no more than next's
	// place among what did arrive.
	next := c.recvNext()
	delay := max(now.Sub(a.topAt), 0)
	t := tally{largest: a.top, delay: uint64(delay / time.Microsecond), settled: a.settled, next: min(next, a.top+1),
		missing: a.missing, bytes: a.bytes, ahead: a.ahead}
	if c.cfg.RecvClockOWD && !a.epoch.IsZero() && !a.topAt.Before(a.epoch) {
		t.recvAtUs = uint64(a.topAt.Sub(a.epoch) / time.Microsecond)
		t.topBytes = a.topBytes
		t.hasClock = true
	}
	c.setsBelow(next)
	limit := min(len(c.sets), maxStripesNamed)
	var named [maxStripesNamed]heldStripe
	n := 0
	if maxBytes <= 0 {
		for i, set := range c.sets[:limit] {
			named[i] = heldStripe{set.first, set.whole, set.got, len(set.repairs)}
		}
		n = limit
	} else {
		baseLen := 1 + uvLen(t.largest) + uvLen(t.delay) +
			uvLen(t.largest+1-t.settled) + uvLen(t.largest+1-t.next) +
			uvLen(t.missing) + uvLen(t.bytes) + uvLen(t.ahead)
		if t.hasClock {
			baseLen += uvLen(t.recvAtUs) + uvLen(t.bytes-t.topBytes)
		}
		used := 0
		prev := t.largest
		for i := 0; i < limit; i++ {
			set := c.sets[i]
			var gap uint64
			if i == 0 {
				if prev < set.first {
					break
				}
				gap = prev - set.first
			} else {
				gap = set.first - prev
			}
			entryLen := uvLen(gap)
			if set.whole {
				entryLen++
			} else {
				entryLen += uvLen(uint64(set.got)+1) + uvLen(uint64(len(set.repairs)))
			}
			cw := uint64(i+1) << 1
			if i+1 < len(c.sets) {
				cw |= 1
			}
			if baseLen+uvLen(cw)+used+entryLen > maxBytes {
				break
			}
			named[i] = heldStripe{set.first, set.whole, set.got, len(set.repairs)}
			prev = set.first
			used += entryLen
			n = i + 1
		}
	}
	t.more = n < len(c.sets)
	t.stripes = named[:n]
	return appendTally(b, &t)
}

// ---- forward-only OWD filter ----

// owdMinFilter tracks the minimum one-way delay (recvAt - sendAt) over the
// last 1..2 windows (10..20s). Unlike a simple rotation-only two-bucket
// filter, every sample records when its bucket minimum was observed so stale
// buckets expire strictly after 2*window even across long idle gaps or
// sudden path delay shifts.
type owdMinFilter struct {
	window    time.Duration
	cur, prev time.Duration
	curAt     time.Time // start of current bucket
	curMinAt  time.Time // when cur achieved its minimum
	prevMinAt time.Time // when prev achieved its minimum
	haveCur   bool
	havePrev  bool
}

func (w *owdMinFilter) reset() {
	win := w.window
	*w = owdMinFilter{window: win}
}

func (w *owdMinFilter) expire(now time.Time) {
	if !w.haveCur {
		return
	}
	if w.window <= 0 {
		w.window = owdWindow
	}
	if now.Before(w.curAt) || now.Before(w.curMinAt) {
		w.reset()
		return
	}
	if w.havePrev && (now.Before(w.prevMinAt) || now.Sub(w.prevMinAt) >= 2*w.window) {
		w.havePrev = false
	}
	if now.Sub(w.curMinAt) >= 2*w.window {
		w.reset()
	}
}

func (w *owdMinFilter) add(v time.Duration, now time.Time) time.Duration {
	if w.window <= 0 {
		w.window = owdWindow
	}
	w.expire(now)
	if !w.haveCur {
		w.cur, w.curAt, w.curMinAt, w.haveCur = v, now, now, true
	} else if now.Sub(w.curAt) >= w.window {
		w.prev, w.prevMinAt, w.havePrev = w.cur, w.curMinAt, true
		w.cur, w.curAt, w.curMinAt = v, now, now
	} else if v <= w.cur {
		w.cur, w.curMinAt = v, now
	}
	if w.havePrev && w.prev < w.cur {
		return w.prev
	}
	return w.cur
}

func (w *owdMinFilter) min(now time.Time) (time.Duration, bool) {
	w.expire(now)
	if !w.haveCur {
		return 0, false
	}
	if w.havePrev && w.prev < w.cur {
		return w.prev, true
	}
	return w.cur, true
}

func (c *Conn) recordFwdQueue(q time.Duration) {
	c.fwdQueue = q
	c.fwdQueueSamples++
	if q > c.fwdQueueMax {
		c.fwdQueueMax = q
	}
	c.fwdQueueRing[c.fwdQueuePos] = q
	c.fwdQueuePos = (c.fwdQueuePos + 1) % len(c.fwdQueueRing)
	if c.fwdQueueCount < len(c.fwdQueueRing) {
		c.fwdQueueCount++
	}
	var sorted [len(c.fwdQueueRing)]time.Duration
	s := sorted[:c.fwdQueueCount]
	copy(s, c.fwdQueueRing[:c.fwdQueueCount])
	slices.Sort(s)
	c.fwdQueueP50 = s[(len(s)-1)/2]
}

// ---- the sender's reading of it ----

// farState is the far end's account as its last report said it. The next
// is not to say less: reports have no numbers, and over several paths an
// older one may come after a newer.
type farState struct {
	largest, settled, next, bytes, ahead, missing uint64
}

// sent is the packet numbered pn, if the far end's settled mark has not
// passed it.
func (c *Conn) sent(pn uint64) *sentPacket {
	if len(c.unacked) == 0 || pn < c.unacked[0].pn || pn-c.unacked[0].pn >= uint64(len(c.unacked)) {
		return nil
	}
	return c.unacked[pn-c.unacked[0].pn]
}

// onTally takes a report: everything the sender knows of what became of
// its packets.
func (c *Conn) onTally(t *tally, now time.Time) {
	if t.largest > c.pn {
		c.gone()
		return
	}
	was := c.far
	if t.bytes < was.bytes || t.settled < was.settled || t.next < was.next || t.largest < was.largest {
		return // older than one heard already
	}
	c.far = farState{t.largest, t.settled, t.next, t.bytes, t.ahead, t.missing}
	// What has arrived, by the far end's count of bytes.
	if t.bytes > was.bytes {
		c.delivered, c.deliveredAt = t.bytes, now
		c.ptoCount = 0
	}
	// The round trip and the rate, by the packet that is now the largest
	// to have arrived: when it went, and how much had arrived by then.
	var rs rateSample
	if p := c.sent(t.largest); p != nil && t.largest > was.largest {
		c.markHeard(p.mark)
		sample := now.Sub(p.at)
		if sample <= 0 {
			// Shorter than the clock can tell (Windows reads it in steps of
			// half a millisecond): a round trip all the same.
			sample = time.Microsecond
		}
		rawHold := time.Duration(math.MaxInt64)
		if t.delay <= maxDurationUs {
			rawHold = time.Duration(t.delay) * time.Microsecond
		}
		rawRTT := max(sample-rawHold, time.Microsecond)
		c.updateRTT(sample, rawHold)
		rs.rtt = c.latestRTT
		if c.minRTT > 0 && c.latestRTT > 8*c.minRTT+20*time.Millisecond {
			c.note("rtt sample %v for pn %d (held %dus, min %v)", c.latestRTT, t.largest, t.delay, c.minRTT)
		}
		c.firstSentAt = p.at
		interval := p.at.Sub(p.firstSentAt)
		if ack := now.Sub(p.deliveredAt); ack > interval {
			interval = ack
		}
		floor := c.minRTT
		if floor <= 0 {
			floor = time.Millisecond
		}
		var sendRate float64
		if interval >= floor/2 && interval > 0 && c.delivered > p.delivered {
			sendRate = float64(c.delivered-p.delivered) / interval.Seconds()
			if c.cfg.RecvClockOWD || t.hasClock {
				c.lastSendRate = sendRate
				if !p.appLimited || sendRate > c.obsSendBW.get() {
					c.obsSendBW.update(c.cc.round, sendRate)
				}
			}
		}
		rs.rate = sendRate
		rs.priorDelivered = p.delivered
		rs.appLimited = p.appLimited

		// Receiver-clock forward-only OWD and delivery rate (parallel
		// observation always when t.hasClock; fed into BBR when UseFwdOWD).
		var fwdOut time.Duration
		var hasFwdOWD bool
		var recvClocked bool
		var recvRate float64
		clockBad := false
		if t.hasClock {
			recvAt := time.Duration(t.recvAtUs) * time.Microsecond
			if c.owdEpoch.IsZero() {
				c.owdEpoch = p.at
			}
			sendAt := p.at.Sub(c.owdEpoch)
			if sendAt < 0 || (c.hasRealRecvAt && recvAt < c.lastRealRecvAt) {
				clockBad = true
			}
			owd := recvAt - sendAt
			if !clockBad {
				if prevMin, ok := c.owdMin.min(now); ok && owd-prevMin > rawRTT+owdJumpSlack {
					clockBad = true
				}
			}
			if clockBad {
				c.fwdQueueInvalid++
				c.owdMin.reset()
				c.owdResetPN = c.pn
				c.cc.revQueue = 0
				if sendAt < 0 {
					c.owdEpoch = p.at
				}
				c.farHasClock = false
				c.farIdleBase = false
				c.hasRealRecvAt = false
			} else {
				minOWD := c.owdMin.add(owd, now)
				fwdQ := owd - minOWD
				c.recordFwdQueue(fwdQ)
				hasFwdOWD = true
				base := c.cc.minRTT
				if base == 0 || c.latestRTT < base {
					base = c.latestRTT
				}
				fwdOut = base + fwdQ
				// Packets already in flight at the last clockBad reset carry a
				// pre-reset recvAt snapshot and must only re-anchor, never emit
				// a cross-epoch delivery-rate sample.
				recvClocked = p.recvClocked && t.largest > c.owdResetPN
				if recvClocked {
					dRecv := recvAt - p.recvAt
					dSend := p.at.Sub(p.recvSentAt)
					if dSend < 0 || (!p.recvIdle && dRecv < 0) {
						c.fwdQueueInvalid++
					} else {
						if dRecv < 0 {
							dRecv = 0 // idle baseline overestimated minOWD slightly due to jitter
						}
						rInterval := max(dRecv, dSend)
						if rInterval >= floor/2 && rInterval > 0 && t.topBytes > p.recvDelivered {
							recvRate = float64(t.topBytes-p.recvDelivered) / rInterval.Seconds()
							c.lastRecvRate = recvRate
							if !p.appLimited || recvRate > c.obsRecvBW.get() {
								c.obsRecvBW.update(c.cc.round, recvRate)
							}
						}
					}
				}
				c.farRecvAt = recvAt
				c.farTopBytes = t.topBytes
				c.farTopSentAt = p.at
				c.farHasClock = true
				c.farIdleBase = false
				c.lastRealRecvAt = recvAt
				c.hasRealRecvAt = true
			}
		}

		if c.cfg.UseFwdOWD && hasFwdOWD {
			rs.useFwdOWD = true
			rs.fwdQueue = c.fwdQueue
			rs.out = fwdOut
			// Use hold-subtracted rawRTT for reverse-queue compensation, skipping
			// abnormally large peer hold delays so scheduler stalls or delayed
			// reports cannot inflate cwnd/drainTarget.
			if rawHold <= min(c.cfg.MaxAckDelay, 25*time.Millisecond) ||
				(rawHold <= rawRTT && rawHold <= max(2*c.minRTT, 100*time.Millisecond)) {
				rs.rawRTT = rawRTT
			}
			c.crRTT(fwdOut)
		} else {
			c.crRTT(sample)
		}
		if c.cfg.UseFwdOWD && t.hasClock && (clockBad || recvClocked) {
			rs.rate = recvRate
		}
	}
	if c.appLimitedUntil > 0 && c.delivered > c.appLimitedUntil {
		c.appLimitedUntil = 0
	}
	c.settle(t, &was)
	c.updateInflight()
	c.stripesHeld(t, now)
	if t.bytes > was.bytes || t.settled > was.settled {
		before := c.cc.bw.get()
		c.cc.onAck(now, c.delivered, rs, c.inflight)
		if after := c.cc.bw.get(); after < before/2 {
			c.note("bw %.0f -> %.0f: sample %.0f app-limited %v round %d", before, after, rs.rate, rs.appLimited, c.cc.round)
		}
	}
}

// updateInflight recomputes bytes in flight in O(1), excluding repairs of
// stripes that are already whole.
func (c *Conn) updateInflight() {
	if len(c.doneAbove) > 0 {
		n := 0
		for _, p := range c.doneAbove {
			if p.settled || p.pn <= c.far.largest {
				c.doneRepAbove -= p.size
				p.inDoneAbove = false
				c.tryRecyclePacket(p)
				continue
			}
			c.doneAbove[n] = p
			n++
		}
		clear(c.doneAbove[n:])
		c.doneAbove = c.doneAbove[:n]
	}
	largestSize := 0
	if c.far.largest > 0 {
		if p := c.sent(c.far.largest); p != nil && !p.doneRep {
			largestSize = p.size
		}
	}
	need := max(c.listed-c.doneRepBytes-largestSize, 0)
	c.inflight = min(max(c.listed-int(c.far.ahead)-c.doneRepAbove, 0), need)
}

// settle takes out of the account of what is on its way the packets the far
// end waits for no longer: each has arrived or is lost. Which, the report
// does not say: it says how many numbers are missing below the mark and how
// many bytes arrived there. Every packet settled together takes the same
// share of each.
func (c *Conn) settle(t *tally, was *farState) {
	n, sent := 0, 0
	for n < len(c.unacked) && c.unacked[n].pn < t.settled {
		sent += c.unacked[n].size
		n++
	}
	missing := int64(t.missing) - int64(was.missing)
	if missing < 0 {
		c.spurious += uint64(-missing) // counted missing, and they came after all
		missing = 0
	}
	c.lostCount = t.missing
	if n == 0 {
		return
	}
	arrived := float64(t.bytes-t.ahead) - float64(was.bytes-was.ahead)
	share := min(max(arrived/float64(sent), 0), 1)
	for _, p := range c.unacked[:n] {
		p.settled = true
		if p.doneRep {
			c.doneRepBytes -= p.size
		}
		got := float64(p.size) * share
		c.cc.fateOf(p.phase, got, float64(p.size)-got)
		c.cc.cycleFateOf(p.cycle, p.phase, got, float64(p.size)-got)
		c.crFate(p, got, float64(p.size)-got)
		c.tryRecyclePacket(p)
	}
	c.loss.fates(n, int(min(missing, int64(n))))
	clear(c.unacked[:n])
	c.unacked = c.unacked[n:]
	c.listed -= sent
	c.settled += uint64(sent)
	c.lostBytes = c.settled - min(c.settled, t.bytes-t.ahead)
	c.compact()
}

// stripesHeld takes from a report what the far end holds of each stripe.
// A stripe that is closed, with every packet below the report's next, is
// whole: all of it arrived. One the report names is whole or holds what it
// says. One it does not name, that began before the settled mark and is not
// after the last named of a report cut short, has nothing there: had any
// packet or repair of it arrived, the report would name it. Of the rest the
// report says nothing, and what was known of them stands.
func (c *Conn) stripesHeld(t *tally, now time.Time) {
	named := t.stripes
	var last uint64
	if len(named) > 0 {
		last = named[len(named)-1].first
	}
	for _, s := range c.stripes {
		if s.first >= max(t.settled, t.next) && s.first > last {
			break
		}
		if s.done {
			continue
		}
		for len(named) > 0 && named[0].first < s.first {
			named = named[1:]
		}
		// What its packets below next carried has arrived.
		for s.heard < len(s.members) && s.members[s.heard].pn < t.next {
			c.memberIn(s.members[s.heard])
			s.heard++
		}
		switch {
		case s.closed && s.first+s.span < t.next:
			c.stripeWhole(s)
		case len(named) > 0 && named[0].first == s.first:
			if named[0].whole {
				if s.closed {
					c.stripeWhole(s)
				}
			} else {
				c.stripeCount(s, named[0].packets, named[0].repairs, t.settled)
			}
		case s.first < t.settled && (!t.more || s.first < last):
			c.stripeCount(s, s.heard, 0, t.settled)
		}
	}
	// A report cut short that speaks of stripes this end is done with was
	// made by a far end that has not heard how far the watermark has come.
	// It spends its room on them, and with nothing being sent it would go on
	// doing so, short of the stripes this end waits to hear of. A ping takes
	// the watermark there.
	if t.more && len(t.stripes) > 0 {
		c.stripesReview(now)
		if t.stripes[0].first < c.watermark(c.pn+1) {
			c.pingDue = true
		}
	}
}

// stripeCount sets what the far end holds of a stripe, by a report whose
// settled mark is settled: the packets and repairs of it numbered from there
// up are on their way still, for all the sender knows.
func (c *Conn) stripeCount(s *stripe, packets, repairs int, settled uint64) {
	s.got, s.repGot = min(packets, s.k), repairs
	nMem := len(s.members)
	if nMem == 0 || s.first+s.span < settled {
		s.memSettled = nMem
		s.fly = 0
	} else if s.first >= settled {
		s.memSettled = 0
		s.fly = nMem
	} else {
		if s.memSettled > nMem || (s.memSettled > 0 && s.members[s.memSettled-1].pn >= settled) {
			s.memSettled = 0
		}
		for s.memSettled < nMem && s.members[s.memSettled].pn < settled {
			s.memSettled++
		}
		s.fly = nMem - s.memSettled
	}
	nReps := len(s.reps)
	if nReps == 0 {
		s.repSettled, s.repFly = 0, 0
	} else if (s.repLast > 0 && s.repLast < settled) || (s.repLast == 0 && s.reps[nReps-1].pn < settled) {
		s.repSettled = nReps
		s.repFly = 0
	} else if (s.repFirst > 0 && s.repFirst >= settled) || (s.repFirst == 0 && s.reps[0].pn >= settled) {
		s.repSettled = 0
		s.repFly = nReps
	} else {
		if s.repSettled > nReps || (s.repSettled > 0 && s.reps[s.repSettled-1].pn >= settled) {
			s.repSettled = 0
		}
		for s.repSettled < nReps && s.reps[s.repSettled].pn < settled {
			s.repSettled++
		}
		s.repFly = nReps - s.repSettled
	}
	c.touch(s)
}

// stripeWhole takes a stripe to be whole at the far end: every packet of
// it arrived or was rebuilt.
func (c *Conn) stripeWhole(s *stripe) {
	for _, p := range s.members {
		c.memberIn(p)
	}
	s.got, s.fly = s.k, 0
	c.touch(s)
}

// memberIn notes that a packet is at the far end, and with it what it
// carried: this is all that says so of a stream's bytes.
func (c *Conn) memberIn(p *sentPacket) {
	if !p.in {
		p.in = true
		c.onFramesAcked(p)
	}
}
