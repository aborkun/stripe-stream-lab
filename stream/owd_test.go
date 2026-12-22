// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	mrand "math/rand"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Legacy fTally (0x0D) is emitted when hasClock is false, while extended
// fTallyClock (0x11) round-trips recvAtUs and topBytes (preserving lateBytes)
// and rejects truncations and malformed lateBytes > bytes.
func TestTallyClockWireRoundTripAndCompatibility(t *testing.T) {
	// 1. Legacy tally remains byte-for-byte fTally (0x0D).
	legacy := &tally{
		largest: 500, delay: 1200, settled: 495, next: 490,
		missing: 3, bytes: 650000, ahead: 6500,
		stripes: []heldStripe{{first: 480, packets: 12, repairs: 2}, {first: 496, whole: true}},
	}
	rawLegacy := appendTally(nil, legacy)
	if rawLegacy[0] != fTally {
		t.Fatalf("legacy tally type 0x%02x, want 0x%02x", rawLegacy[0], fTally)
	}
	pLegacy := reportPart(nil, rawLegacy)
	if pn, _, fs, err := parsePacket(pLegacy); err != nil || pn != 0 || len(fs) != 1 || fs[0].typ != fTally || !reflect.DeepEqual(fs[0].tally, legacy) {
		t.Fatalf("legacy round-trip mismatch: pn=%d fs=%+v err=%v", pn, fs, err)
	}

	// 2. Clocked tally (in-order: lateBytes == 0, and reordered: lateBytes > 0).
	for _, tc := range []struct {
		name     string
		bytes    uint64
		topBytes uint64
		recvAtUs uint64
	}{
		{"in_order", 650000, 650000, 12345678},
		{"reordered_late_bytes", 652600, 650000, 12345678},
		{"zero_recv_us", 1300, 1300, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			told := &tally{
				largest: 500, delay: 900, settled: 495, next: 490,
				missing: 2, bytes: tc.bytes, ahead: 5200,
				recvAtUs: tc.recvAtUs, topBytes: tc.topBytes, hasClock: true,
				more:    true,
				stripes: []heldStripe{{first: 480, packets: 12, repairs: 1}, {first: 496, whole: true}},
			}
			raw := appendTally(nil, told)
			if raw[0] != fTallyClock {
				t.Fatalf("clocked tally type 0x%02x, want 0x%02x", raw[0], fTallyClock)
			}
			pkt := reportPart(nil, raw)
			pn, _, fs, err := parsePacket(pkt)
			if err != nil || pn != 0 || len(fs) != 1 || fs[0].typ != fTallyClock {
				t.Fatalf("clocked round-trip failed: pn=%d fs=%+v err=%v", pn, fs, err)
			}
			if !reflect.DeepEqual(fs[0].tally, told) {
				t.Fatalf("got %+v, want %+v", fs[0].tally, told)
			}
			// Every truncation of pkt must fail cleanly without panicking.
			for n := 1; n < len(pkt); n++ {
				if _, _, _, err := parsePacket(pkt[:n]); err == nil {
					t.Fatalf("truncated clocked tally at %d/%d was accepted", n, len(pkt))
				}
			}
		})
	}

	// 3. Reject malformed fTallyClock where lateBytes > bytes.
	bad := append([]byte{fTallyClock},
		putUv(putUv(putUv(putUv(putUv(putUv(putUv(putUv(putUv(putUv(nil,
			10), // largest
			0),  // delay
			0),  // largest+1-settled
			0),  // largest+1-next
			0),  // missing
			100), // bytes
			0),   // ahead
			500), // recvAtUs
			101), // lateBytes > bytes (invalid)
			0)...) // 2n+more
	if _, _, _, err := parsePacket(reportPart(nil, bad)); err == nil {
		t.Fatal("accepted fTallyClock with lateBytes > bytes")
	}

	// 3b. Reject fTallyClock whose recvAtUs would overflow time.Duration (int64 ns),
	// while accepting the exact maxDurationUs boundary.
	const maxUs = math.MaxInt64 / uint64(time.Microsecond)
	maxOK := appendTally(nil, &tally{
		largest: 10, settled: 11, next: 11, bytes: 100, topBytes: 100,
		recvAtUs: maxUs, hasClock: true,
	})
	if _, _, fs, err := parsePacket(reportPart(nil, maxOK)); err != nil || len(fs) != 1 || fs[0].tally.recvAtUs != maxUs {
		t.Fatalf("rejected exact maxDurationUs boundary: fs=%+v err=%v", fs, err)
	}
	overflowUs := appendTally(nil, &tally{
		largest: 10, settled: 11, next: 11, bytes: 100, topBytes: 100,
		recvAtUs: maxUs + 1, hasClock: true,
	})
	if _, _, _, err := parsePacket(reportPart(nil, overflowUs)); err == nil {
		t.Fatal("accepted fTallyClock with recvAtUs > math.MaxInt64/1000")
	}

	// 4. Reject fTallyClock inside a packet's own (non-report) part.
	head := binary.AppendUvarint(binary.AppendUvarint(nil, 1), 0)
	if _, _, _, err := parsePacket(appendTally(head, &tally{largest: 1, settled: 2, next: 2, bytes: 100, topBytes: 100, hasClock: true})); err == nil {
		t.Fatal("accepted fTallyClock outside report section")
	}

	// 5. appendReportBounded respects maxBytes when RecvClockOWD is enabled.
	c := newConn(Config{RecvClockOWD: true})
	t0 := time.Now()
	c.arr.add(100, 1300, t0, true)
	for i := 0; i < 40; i++ {
		c.sets = append(c.sets, &recvSet{first: uint64(1 + i*2), got: 1})
	}
	const budget = 64
	rep := c.appendReportBounded(nil, t0.Add(2*time.Millisecond), budget)
	if len(rep) > budget {
		t.Fatalf("clocked report len %d exceeds budget %d", len(rep), budget)
	}
	if rep[0] != fTallyClock {
		t.Fatalf("expected fTallyClock (0x%02x), got 0x%02x", fTallyClock, rep[0])
	}
	_, _, fs, err := parsePacket(reportPart(nil, rep))
	if err != nil || len(fs) != 1 || !fs[0].tally.hasClock || !fs[0].tally.more {
		t.Fatalf("bounded clocked report parse failed: fs=%+v err=%v", fs, err)
	}
}

// owdMinFilter maintains a 10s..20s sliding minimum and strictly expires stale
// buckets after 2*window (20s), including across long idle gaps, path delay
// shifts, and backward clock jumps.
func TestOWDMinFilterWindowAndIdleExpiry(t *testing.T) {
	w := owdMinFilter{window: 10 * time.Second}
	t0 := time.Unix(1000, 0)
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

	// Initial sample at t=0: 10ms -> min=10ms, queue=0.
	if m := w.add(10*time.Millisecond, at(0)); m != 10*time.Millisecond {
		t.Fatalf("t=0 min %v, want 10ms", m)
	}
	// Standing shift to 70ms during [1s..19s]: 10ms stays active across 2 windows.
	if m := w.add(70*time.Millisecond, at(5)); m != 10*time.Millisecond {
		t.Fatalf("t=5s min %v, want 10ms", m)
	}
	if m := w.add(70*time.Millisecond, at(11)); m != 10*time.Millisecond {
		t.Fatalf("t=11s min %v, want 10ms (in prev bucket)", m)
	}
	if m := w.add(70*time.Millisecond, at(19)); m != 10*time.Millisecond {
		t.Fatalf("t=19s min %v, want 10ms (prev bucket age 19s < 20s)", m)
	}
	// At t=20s (2*window since 10ms was observed): prev expires cleanly -> min=70ms.
	if m := w.add(70*time.Millisecond, at(20)); m != 70*time.Millisecond {
		t.Fatalf("t=20s min %v, want 70ms (prev expired at 2*window)", m)
	}

	// Long idle (> 20s, e.g. 60s later) with path shift 70ms -> 130ms:
	// stale buckets must expire completely so queue is 0ms, not 60ms.
	if _, ok := w.min(at(80)); ok {
		t.Fatal("expected min() to expire after 60s idle")
	}
	if m := w.add(130*time.Millisecond, at(80)); m != 130*time.Millisecond {
		t.Fatalf("t=80s post-idle min %v, want 130ms (queue=0)", m)
	}

	// Backward clock jump resets filter cleanly.
	if _, ok := w.min(at(79)); ok {
		t.Fatal("expected backward clock jump to invalidate filter")
	}
}

// Reordered late bytes arriving while largest does not advance must NEVER be
// paired with largest's stale arrival timestamp, and must be accounted for when
// the next new largest arrives.
func TestRecvClockRepeatedLargestDoesNotPairLateBytes(t *testing.T) {
	h := newHand(t, false)
	h.a.cfg.RecvClockOWD = true
	h.b.cfg.RecvClockOWD = true
	h.a.cfg.UseFwdOWD = true
	h.b.cfg.UseFwdOWD = true

	// Hand-craft a controlled sequence of 4 packets from a -> b:
	//   pn 1 sent at t=0ms,  arrives at t=30ms (1000 B) -> establishes baseline
	//   pn 3 sent at t=10ms, arrives at t=40ms (1000 B) -> new largest=3
	//   pn 2 sent at t=5ms,  arrives LATE at t=45ms (1000 B) -> largest stays 3!
	//   pn 4 sent at t=20ms, arrives at t=50ms (1000 B) -> new largest=4
	t0 := h.now
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

	// Seed sentPackets on sender a.
	h.a.owdEpoch = t0
	addSent := func(pn uint64, sendMs int, size int) *sentPacket {
		sendAt := at(sendMs)
		p := &sentPacket{
			pn: pn, at: sendAt, size: size,
			delivered: h.a.delivered, deliveredAt: h.a.deliveredAt, firstSentAt: h.a.firstSentAt,
			recvDelivered: h.a.farTopBytes, recvAt: h.a.farRecvAt, recvSentAt: h.a.farTopSentAt,
			recvClocked: h.a.farHasClock,
		}
		if p.deliveredAt.IsZero() {
			p.deliveredAt = sendAt
			p.firstSentAt = sendAt
		}
		h.a.unacked = append(h.a.unacked, p)
		h.a.pn = pn
		h.a.listed += size
		h.a.inflight += size
		return p
	}

	// Send pn 1 at t=0ms, arrives at b at t=30ms, report arrives at a at t=60ms.
	addSent(1, 0, 1000)
	h.b.arr.add(1, 1000, at(30), true)
	rep1 := h.b.appendReport(nil, at(30))
	_, _, fs1, err := parsePacket(reportPart(nil, rep1))
	if err != nil || len(fs1) != 1 || !fs1[0].tally.hasClock {
		t.Fatalf("rep1 parse: fs=%+v err=%v", fs1, err)
	}
	h.a.onTally(fs1[0].tally, at(60))
	if h.a.farTopBytes != 1000 || !h.a.farHasClock || h.a.fwdQueueSamples != 1 {
		t.Fatalf("after rep1: topBytes=%d clocked=%v samples=%d", h.a.farTopBytes, h.a.farHasClock, h.a.fwdQueueSamples)
	}

	// Send pn 2 (t=65ms) and pn 3 (t=70ms); pn 3 arrives first at t=100ms.
	addSent(2, 65, 1000)
	addSent(3, 70, 1000)
	h.b.arr.add(3, 1000, at(100), true)
	rep3 := h.b.appendReport(nil, at(100))
	_, _, fs3, _ := parsePacket(reportPart(nil, rep3))
	if fs3[0].tally.topBytes != 2000 || fs3[0].tally.bytes != 2000 {
		t.Fatalf("rep3: bytes=%d topBytes=%d, want 2000/2000", fs3[0].tally.bytes, fs3[0].tally.topBytes)
	}
	h.a.onTally(fs3[0].tally, at(130))
	samplesBeforeLate := h.a.fwdQueueSamples
	rateBeforeLate := h.a.lastRecvRate

	// pn 2 arrives LATE at t=115ms: largest is STILL 3!
	h.b.arr.add(2, 1000, at(115), true)
	repLate := h.b.appendReport(nil, at(115))
	_, _, fsLate, _ := parsePacket(reportPart(nil, repLate))
	if fsLate[0].tally.largest != 3 || fsLate[0].tally.bytes != 3000 || fsLate[0].tally.topBytes != 2000 {
		t.Fatalf("repLate: largest=%d bytes=%d topBytes=%d, want 3/3000/2000",
			fsLate[0].tally.largest, fsLate[0].tally.bytes, fsLate[0].tally.topBytes)
	}
	if fsLate[0].tally.recvAtUs != fs3[0].tally.recvAtUs {
		t.Fatalf("repLate recvAtUs=%d changed from %d", fsLate[0].tally.recvAtUs, fs3[0].tally.recvAtUs)
	}
	// Sender processes repLate: must NOT take a rate/OWD sample and must NOT
	// overwrite farTopBytes (2000) with late bytes (3000).
	h.a.onTally(fsLate[0].tally, at(145))
	if h.a.fwdQueueSamples != samplesBeforeLate || h.a.lastRecvRate != rateBeforeLate {
		t.Fatalf("repeated largest falsely sampled: samples %d->%d rate %.0f->%.0f",
			samplesBeforeLate, h.a.fwdQueueSamples, rateBeforeLate, h.a.lastRecvRate)
	}
	if h.a.farTopBytes != 2000 {
		t.Fatalf("farTopBytes=%d overwritten by late bytes on repeated largest (want 2000)", h.a.farTopBytes)
	}

	// Send pn 4 at t=150ms (records baseline topBytes=2000, recvAt=100ms, sentAt=70ms).
	// pn 4 arrives at t=180ms: topBytes=4000, recvAt=180ms -> deltaBytes=2000 (pn2+pn4),
	// deltaRecv=80ms, deltaSend=80ms -> exact rate = 2000 / 0.080 = 25000 B/s!
	addSent(4, 150, 1000)
	h.b.arr.add(4, 1000, at(180), true)
	rep4 := h.b.appendReport(nil, at(180))
	_, _, fs4, _ := parsePacket(reportPart(nil, rep4))
	h.a.onTally(fs4[0].tally, at(210))
	wantRate := 2000.0 / 0.080
	if h.a.lastRecvRate < wantRate*0.99 || h.a.lastRecvRate > wantRate*1.01 {
		t.Fatalf("recvRate after late packet = %.1f B/s, want %.1f B/s (must include pn2+pn4 over 80ms)", h.a.lastRecvRate, wantRate)
	}
}

// Rebuilt packets (reconstructed from FEC repairs) must never enter receiver
// arrival bytes, topBytes, or receiver-clock delivery rate.
func TestRecvClockExcludesRebuiltPackets(t *testing.T) {
	h := newHand(t, true)
	h.a.cfg.RecvClockOWD = true
	h.b.cfg.RecvClockOWD = true

	s, err := h.a.Open("fec.test:1")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Write(randomBytes(6000))
	dropped := 0
	h.trip(func(i int, p []byte) bool {
		if i == 1 {
			dropped++
			return true
		}
		return false
	}, nil)
	h.trip(nil, nil)

	if dropped == 0 || h.b.rebuilt == 0 {
		t.Fatalf("expected packet drop and FEC rebuild: dropped=%d rebuilt=%d", dropped, h.b.rebuilt)
	}
	// Count exact bytes of real packets that arrived at h.b (excluding dropped).
	var realArrived uint64
	for i, p := range h.sent {
		if i == 1 {
			continue
		}
		if pn, _, _, _ := parsePacket(p); pn != 0 {
			realArrived += uint64(len(p))
		}
	}
	if h.b.arr.bytes != realArrived || h.b.arr.topBytes != realArrived {
		t.Fatalf("arrivals bytes=%d topBytes=%d, want exact real arrived %d (rebuilt=%d must be excluded)",
			h.b.arr.bytes, h.b.arr.topBytes, realArrived, h.b.rebuilt)
	}
}

// Clock jumps (backward and impossible forward step), long idle (>20s), and
// out-of-order reports are invalidated or re-anchored cleanly without polluting
// FwdQueue or RecvRate.
func TestRecvClockJumpIdleAndReordering(t *testing.T) {
	c := newConn(Config{RecvClockOWD: true, UseFwdOWD: true})
	t0 := time.Unix(2000, 0)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	c.owdEpoch = t0

	send := func(pn uint64, sendOff time.Duration, size int) {
		now := at(sendOff)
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
		p := &sentPacket{
			pn: pn, at: now, size: size,
			delivered: c.delivered, deliveredAt: c.deliveredAt, firstSentAt: c.firstSentAt,
			recvDelivered: c.farTopBytes, recvAt: c.farRecvAt, recvSentAt: c.farTopSentAt,
			recvClocked: c.farHasClock, recvIdle: c.farIdleBase,
		}
		c.unacked = append(c.unacked, p)
		c.pn = pn
		c.listed += size
		c.inflight += size
	}

	// Establish clean baseline: 30ms forward + 30ms reverse = 60ms RTT.
	send(1, 0, 1200)
	c.onTally(&tally{largest: 1, settled: 2, next: 2, bytes: 1200, topBytes: 1200, recvAtUs: 30_000, hasClock: true}, at(60*time.Millisecond))
	if c.fwdQueue != 0 || c.fwdQueueSamples != 1 || c.fwdQueueInvalid != 0 {
		t.Fatalf("baseline: q=%v samples=%d invalid=%d", c.fwdQueue, c.fwdQueueSamples, c.fwdQueueInvalid)
	}

	// 1. Out-of-order older report (largest 0 / bytes < was) is ignored.
	c.onTally(&tally{largest: 1, settled: 1, next: 1, bytes: 600, topBytes: 600, recvAtUs: 20_000, hasClock: true}, at(65*time.Millisecond))
	if c.fwdQueueSamples != 1 || c.fwdQueueInvalid != 0 {
		t.Fatalf("stale report mutated state: samples=%d invalid=%d", c.fwdQueueSamples, c.fwdQueueInvalid)
	}

	// 2. Forward receiver clock step jump (+5 seconds while rawRTT is 60ms):
	// must be rejected and NOT pollute FwdQueueMax.
	send(2, 100*time.Millisecond, 1200)
	c.onTally(&tally{largest: 2, settled: 3, next: 3, bytes: 2400, topBytes: 2400, recvAtUs: 5_130_000, hasClock: true}, at(160*time.Millisecond))
	if c.fwdQueueInvalid != 1 || c.fwdQueueMax != 0 {
		t.Fatalf("forward clock jump: invalid=%d max=%v, want 1 and 0", c.fwdQueueInvalid, c.fwdQueueMax)
	}
	// Next packet cleanly re-anchors to the post-jump clock.
	send(3, 200*time.Millisecond, 1200)
	c.onTally(&tally{largest: 3, settled: 4, next: 4, bytes: 3600, topBytes: 3600, recvAtUs: 5_230_000, hasClock: true}, at(260*time.Millisecond))
	if c.fwdQueue != 0 || c.fwdQueueSamples != 2 || c.fwdQueueInvalid != 1 {
		t.Fatalf("re-anchor after forward jump: q=%v samples=%d invalid=%d", c.fwdQueue, c.fwdQueueSamples, c.fwdQueueInvalid)
	}

	// 3. Backward receiver clock jump (recvAt jumps from 5.23s down to 1.00s):
	// must be rejected and then re-anchor cleanly.
	send(4, 300*time.Millisecond, 1200)
	c.onTally(&tally{largest: 4, settled: 5, next: 5, bytes: 4800, topBytes: 4800, recvAtUs: 1_000_000, hasClock: true}, at(360*time.Millisecond))
	if c.fwdQueueInvalid != 2 {
		t.Fatalf("backward clock jump: invalid=%d, want 2", c.fwdQueueInvalid)
	}
	send(5, 400*time.Millisecond, 1200)
	c.onTally(&tally{largest: 5, settled: 6, next: 6, bytes: 6000, topBytes: 6000, recvAtUs: 1_100_000, hasClock: true}, at(460*time.Millisecond))
	if c.fwdQueue != 0 || c.fwdQueueSamples != 3 || c.fwdQueueInvalid != 2 {
		t.Fatalf("re-anchor after backward jump: q=%v samples=%d invalid=%d", c.fwdQueue, c.fwdQueueSamples, c.fwdQueueInvalid)
	}

	// 4. Long idle (>20s, here 25s) with path delay shifted by +40ms (30ms -> 70ms):
	// old OWD baseline must expire so post-idle forward queue is 0ms and post-idle
	// delivery rate is NOT stretched by the 25s pause.
	send(6, 25_400*time.Millisecond, 1200)
	if c.unacked[len(c.unacked)-1].recvClocked {
		t.Fatal("expected post-25s-idle packet to clear recvClocked after 2-window OWD expiry")
	}
	c.onTally(&tally{largest: 6, settled: 7, next: 7, bytes: 7200, topBytes: 7200, recvAtUs: 26_140_000, hasClock: true}, at(25_500*time.Millisecond))
	if c.fwdQueue != 0 || c.fwdQueueMax != 0 {
		t.Fatalf("post-25s-idle shift: q=%v max=%v, want 0/0", c.fwdQueue, c.fwdQueueMax)
	}
	// Send a multi-packet flight (pn 7..16 over 90ms while inflight > 0) and
	// verify clean receiver-clock rate (~120,000 B/s) not stretched by the 25s idle.
	for i := uint64(0); i < 10; i++ {
		send(7+i, 25_510*time.Millisecond+time.Duration(i*10)*time.Millisecond, 1200)
	}
	// Report pn 7 establishes flight start (topBytes=8400, recvAt=26.250s, sentAt=25.510s).
	c.onTally(&tally{largest: 7, settled: 8, next: 8, bytes: 8400, topBytes: 8400, recvAtUs: 26_250_000, hasClock: true}, at(25_610*time.Millisecond))
	// Send pn 17 at 25.610s (inherits baseline from pn 7: topBytes=8400, recvAt=26.250s, sentAt=25.510s)
	// and acknowledge pn 17 arriving 100ms after pn 7 with 10*1200 = 12000 bytes delivered.
	send(17, 25_610*time.Millisecond, 1200)
	c.onTally(&tally{largest: 17, settled: 18, next: 18, bytes: 20400, topBytes: 20400, recvAtUs: 26_350_000, hasClock: true}, at(25_710*time.Millisecond))
	wantRate := 12000.0 / 0.100
	if c.lastRecvRate < wantRate*0.99 || c.lastRecvRate > wantRate*1.01 {
		t.Fatalf("post-idle recvRate=%.1f B/s, want %.1f B/s", c.lastRecvRate, wantRate)
	}
}

// Parallel observation (RecvClockOWD: true, UseFwdOWD: false) populates
// FwdQueueP50/Max and RecvRate vs SendRate without altering BBR's decisions
// when reverse delay is injected.
func TestParallelObservationDoesNotAlterLegacyBBR(t *testing.T) {
	run := func(recvClock bool) *Conn {
		c := newConn(Config{RecvClockOWD: recvClock, UseFwdOWD: false})
		t0 := time.Unix(3000, 0)
		at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
		c.owdEpoch = t0
		const pktSize = 1200
		var bytes uint64
		// Keep a rolling flight in the pipe (send 1 packet every 10ms, acked after
		// 30ms forward + revDelay reverse) so both RecvRate and SendRate measure
		// continuous multi-packet delivery intervals.
		type pendingAck struct {
			pn     uint64
			recvMs int
			ackMs  int
		}
		var queue []pendingAck
		for i := 1; i <= 40; i++ {
			sendMs := i * 10
			// Flush any reports due at or before sendMs.
			for len(queue) > 0 && queue[0].ackMs <= sendMs {
				a := queue[0]
				queue = queue[1:]
				bytes += pktSize
				tl := &tally{
					largest: a.pn, settled: a.pn + 1, next: a.pn + 1,
					bytes: bytes, topBytes: bytes, recvAtUs: uint64(a.recvMs * 1000), hasClock: recvClock,
				}
				c.onTally(tl, at(a.ackMs))
			}
			sendAt := at(sendMs)
			if c.inflight == 0 {
				c.firstSentAt, c.deliveredAt = sendAt, sendAt
				c.farTopBytes = c.delivered
				c.farTopSentAt = sendAt
				if d, ok := c.owdMin.min(sendAt); ok {
					c.farRecvAt = sendAt.Sub(c.owdEpoch) + d
					c.farHasClock = true
					c.farIdleBase = true
				}
			}
			p := &sentPacket{
				pn: uint64(i), at: sendAt, size: pktSize,
				delivered: c.delivered, deliveredAt: c.deliveredAt, firstSentAt: c.firstSentAt,
				recvDelivered: c.farTopBytes, recvAt: c.farRecvAt, recvSentAt: c.farTopSentAt,
				recvClocked: c.farHasClock, recvIdle: c.farIdleBase,
			}
			c.unacked = append(c.unacked, p)
			c.pn = uint64(i)
			c.listed += pktSize
			c.inflight += pktSize

			revDelay := 30
			if i > 20 {
				revDelay = 110 // inject +80ms reverse-only delay
			}
			queue = append(queue, pendingAck{pn: uint64(i), recvMs: sendMs + 30, ackMs: sendMs + 30 + revDelay})
		}
		for _, a := range queue {
			bytes += pktSize
			tl := &tally{
				largest: a.pn, settled: a.pn + 1, next: a.pn + 1,
				bytes: bytes, topBytes: bytes, recvAtUs: uint64(a.recvMs * 1000), hasClock: recvClock,
			}
			c.onTally(tl, at(a.ackMs))
		}
		c.publish()
		return c
	}

	base := run(false)
	obs := run(true)

	bs, os := base.Stats(), obs.Stats()
	if bs.Bandwidth != os.Bandwidth || bs.Cwnd != os.Cwnd || bs.Mode != os.Mode || bs.PathRTT != os.PathRTT {
		t.Fatalf("parallel observation altered BBR: base=(bw=%.0f cwnd=%d mode=%s rtt=%v) obs=(bw=%.0f cwnd=%d mode=%s rtt=%v)",
			bs.Bandwidth, bs.Cwnd, bs.Mode, bs.PathRTT, os.Bandwidth, os.Cwnd, os.Mode, os.PathRTT)
	}
	if os.FwdQueueSamples != 40 || os.FwdQueueP50 != 0 || os.FwdQueueMax != 0 {
		t.Fatalf("parallel observation fwdQueue: samples=%d p50=%v max=%v, want 40/0/0 despite +80ms reverse delay",
			os.FwdQueueSamples, os.FwdQueueP50, os.FwdQueueMax)
	}
	// True delivery rate is 1200 B / 10 ms = 120,000 B/s. When +80ms reverse
	// delay is injected at packet 21, SendRate stretches while RecvRate stays exact.
	wantRate := 120000.0
	if os.RecvRate < wantRate*0.95 || os.RecvRate > wantRate*1.05 {
		t.Fatalf("RecvRate=%.0f B/s, want ~%.0f B/s", os.RecvRate, wantRate)
	}
	if os.SendRate <= 0 {
		t.Fatalf("expected non-zero SendRate=%.0f", os.SendRate)
	}
	if os.LastRecvRate < wantRate*0.95 || os.LastRecvRate > wantRate*1.05 {
		t.Fatalf("LastRecvRate=%.0f B/s, want ~%.0f B/s", os.LastRecvRate, wantRate)
	}
}

// Injecting +80ms of reverse-only delay inflates SRTT by ~80ms, must NOT
// inflate forward OWD queue, and with UseFwdOWD upload stays fast and stable.
func TestReverseDelayInjectionDoesNotInflateFwdOWD(t *testing.T) {
	// 1. Paced (non-queueing) forward flow on a 100 Mbps link: forward queue is
	// genuinely 0ms, so injecting +80ms reverse-only delay must raise SRTT by
	// ~80ms while FwdQueueP50 stays near 0ms (never inflated by reverse delay).
	t.Run("uncongested_forward_zero_inflation", func(t *testing.T) {
		timed(t, 1, func() string {
			const rateMbps = 100.0
			up := newBidirSimLink(rateMbps, 30*time.Millisecond, 0.05, 80*time.Millisecond, false, 101)
			down := newBidirSimLink(rateMbps, 30*time.Millisecond, 0.05, 80*time.Millisecond, false, 202)
			defer func() { up.close(); down.close() }()

			ccfg := Config{
				Client: true, Send: up.send, SendBatch: up.sendBatch, MaxPacket: func() int { return 1300 },
				StreamWindow: 16 << 20, ConnWindow: 64 << 20, SendBuffer: 16 << 20,
				TailRepair: true, RecvClockOWD: true, UseFwdOWD: true,
			}
			scfg := Config{
				Client: false, Send: down.send, SendBatch: down.sendBatch, MaxPacket: func() int { return 1300 },
				StreamWindow: 16 << 20, ConnWindow: 64 << 20, SendBuffer: 16 << 20,
				TailRepair: true, RecvClockOWD: true, UseFwdOWD: true,
			}
			cl, sv := New(ccfg), New(scfg)
			up.deliver, down.deliver = sv.Receive, cl.Receive
			defer func() { cl.Close(); sv.Close() }()

			stop := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				st, err := sv.Accept(context.Background())
				if err != nil {
					return
				}
				buf := make([]byte, 64<<10)
				for {
					if _, err := st.Read(buf); err != nil {
						return
					}
				}
			}()

			st, err := cl.Open("paced.test:80")
			if err != nil {
				return err.Error()
			}
			// Write at ~20 Mbps (25 KB every 10ms), well below 100 Mbps so forward
			// queue stays near 0ms throughout both phases.
			wg.Add(1)
			go func() {
				defer wg.Done()
				chunk := make([]byte, 25<<10)
				tick := time.NewTicker(10 * time.Millisecond)
				defer tick.Stop()
				for {
					select {
					case <-stop:
						return
					case <-tick.C:
						if _, err := st.Write(chunk); err != nil {
							return
						}
					}
				}
			}()

			time.Sleep(1000 * time.Millisecond)
			stBefore := cl.Stats()

			// Inject +80ms reverse-only propagation delay.
			down.mu.Lock()
			down.delay += 80 * time.Millisecond
			down.mu.Unlock()
			time.Sleep(1500 * time.Millisecond)
			stAfter := cl.Stats()

			close(stop)
			cl.Close()
			sv.Close()
			wg.Wait()

			t.Logf("paced rev+80ms: before SRTT=%v FwdQ(p50=%v max=%v); after SRTT=%v FwdQ(p50=%v max=%v n=%d invalid=%d)",
				stBefore.SRTT.Round(time.Millisecond), stBefore.FwdQueueP50.Round(time.Millisecond), stBefore.FwdQueueMax.Round(time.Millisecond),
				stAfter.SRTT.Round(time.Millisecond), stAfter.FwdQueueP50.Round(time.Millisecond), stAfter.FwdQueueMax.Round(time.Millisecond),
				stAfter.FwdQueueSamples, stAfter.FwdQueueInvalid)

			if stAfter.SRTT < stBefore.SRTT+60*time.Millisecond {
				return "SRTT did not reflect +80ms reverse delay injection"
			}
			if stAfter.FwdQueueP50 > 15*time.Millisecond {
				return "FwdQueueP50 inflated under reverse-only +80ms delay: " + stAfter.FwdQueueP50.String()
			}
			if stAfter.FwdQueueMax > 30*time.Millisecond {
				return "FwdQueueMax inflated under reverse-only +80ms delay: " + stAfter.FwdQueueMax.String()
			}
			if stAfter.FwdQueueSamples < 20 {
				return "too few forward OWD samples collected"
			}
			return ""
		})
	})

	// 2. Saturated 100 Mbps bulk upload with +80ms reverse-only delay injected
	// mid-transfer: SRTT - FwdQueueP50 increases by ~80ms (clean separation of
	// reverse vs forward queue) and upload keeps high throughput.
	t.Run("saturated_upload_keeps_rate", func(t *testing.T) {
		timed(t, 1, func() string {
			const rateMbps = 100.0
			up := newBidirSimLink(rateMbps, 30*time.Millisecond, 0.05, 80*time.Millisecond, true, 101)
			down := newBidirSimLink(rateMbps, 30*time.Millisecond, 0.05, 80*time.Millisecond, true, 202)
			defer func() { up.close(); down.close() }()

			ccfg := Config{
				Client: true, Send: up.send, SendBatch: up.sendBatch, MaxPacket: func() int { return 1300 },
				StreamWindow: 16 << 20, ConnWindow: 64 << 20, SendBuffer: 16 << 20,
				TailRepair: true, RecvClockOWD: true, UseFwdOWD: true,
			}
			scfg := Config{
				Client: false, Send: down.send, SendBatch: down.sendBatch, MaxPacket: func() int { return 1300 },
				StreamWindow: 16 << 20, ConnWindow: 64 << 20, SendBuffer: 16 << 20,
				TailRepair: true, RecvClockOWD: true, UseFwdOWD: true,
			}
			cl, sv := New(ccfg), New(scfg)
			up.deliver, down.deliver = sv.Receive, cl.Receive
			defer func() { cl.Close(); sv.Close() }()

			var rxBytes atomic.Int64
			stop := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				st, err := sv.Accept(context.Background())
				if err != nil {
					return
				}
				buf := make([]byte, 128<<10)
				for {
					n, err := st.Read(buf)
					if n > 0 {
						rxBytes.Add(int64(n))
					}
					if err != nil {
						return
					}
				}
			}()

			st, err := cl.Open("revdelay.test:80")
			if err != nil {
				return err.Error()
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				buf := make([]byte, 256<<10)
				for {
					select {
					case <-stop:
						return
					default:
					}
					if _, err := st.Write(buf); err != nil {
						return
					}
				}
			}()

			time.Sleep(1500 * time.Millisecond)
			stBefore := cl.Stats()

			down.mu.Lock()
			down.delay += 80 * time.Millisecond
			down.mu.Unlock()
			time.Sleep(400 * time.Millisecond)
			t0 := time.Now()
			rx0 := rxBytes.Load()
			time.Sleep(2100 * time.Millisecond)
			wall := time.Since(t0)
			rx1 := rxBytes.Load()
			stAfter := cl.Stats()

			close(stop)
			cl.Close()
			sv.Close()
			wg.Wait()

			mbps := float64(rx1-rx0) * 8 / wall.Seconds() / 1e6
			nonFwdBefore := stBefore.SRTT - stBefore.FwdQueueP50
			nonFwdAfter := stAfter.SRTT - stAfter.FwdQueueP50
			t.Logf("saturated rev+80ms: before SRTT=%v FwdQp50=%v (nonFwd=%v); after SRTT=%v FwdQp50=%v (nonFwd=%v) RecvBW=%.1fM SendBW=%.1fM goodput=%.1f Mbps",
				stBefore.SRTT.Round(time.Millisecond), stBefore.FwdQueueP50.Round(time.Millisecond), nonFwdBefore.Round(time.Millisecond),
				stAfter.SRTT.Round(time.Millisecond), stAfter.FwdQueueP50.Round(time.Millisecond), nonFwdAfter.Round(time.Millisecond),
				stAfter.RecvRate*8/1e6, stAfter.SendRate*8/1e6, mbps)

			if nonFwdAfter < nonFwdBefore+50*time.Millisecond {
				return "SRTT - FwdQueueP50 did not isolate +80ms reverse delay"
			}
			minMbps := 60.0
			if underRace {
				minMbps = 25.0
			}
			if mbps < minMbps {
				return "upload throughput collapsed under +80ms reverse delay"
			}
			return ""
		})
	})
}

// bidirSimLink is a rate-first (rate cap -> FIFO queue -> transit loss -> delay)
// link model matching real bottleneck queues for bidirectional upload+download tests.
type bidirSimLink struct {
	mu         sync.Mutex
	rateBytes  float64
	delay      time.Duration
	loss       float64
	queueLimit time.Duration
	dropFirst  bool
	rng        *mrand.Rand
	nextFree   time.Time
	deliver    func([]byte)
	ch         chan timedPacket
	done       chan struct{}
	wg         sync.WaitGroup
}

func newBidirSimLink(rateMbps float64, delay time.Duration, loss float64, queueLimit time.Duration, dropFirst bool, seed int64) *bidirSimLink {
	l := &bidirSimLink{
		rateBytes:  rateMbps * 1e6 / 8,
		delay:      delay,
		loss:       loss,
		queueLimit: queueLimit,
		dropFirst:  dropFirst,
		rng:        mrand.New(mrand.NewSource(seed)),
		ch:         make(chan timedPacket, 1<<16),
		done:       make(chan struct{}),
	}
	l.wg.Add(1)
	go l.run()
	return l
}

func (l *bidirSimLink) send(p []byte) error {
	l.mu.Lock()
	now := time.Now()
	if l.dropFirst && l.rng.Float64() < l.loss {
		l.mu.Unlock()
		return nil
	}
	start := now
	if l.nextFree.After(start) {
		start = l.nextFree
	}
	if l.queueLimit > 0 && start.Sub(now) > l.queueLimit {
		l.mu.Unlock()
		return nil
	}
	if l.rateBytes > 0 {
		start = start.Add(time.Duration(float64(len(p)+28) / l.rateBytes * float64(time.Second)))
	}
	l.nextFree = start
	if !l.dropFirst && l.rng.Float64() < l.loss {
		l.mu.Unlock()
		return nil
	}
	arrive := start.Add(l.delay)
	l.mu.Unlock()
	cp := append([]byte(nil), p...)
	select {
	case l.ch <- timedPacket{p: cp, arrive: arrive}:
	default:
	}
	return nil
}

func (l *bidirSimLink) sendBatch(pkts [][]byte) error {
	for _, p := range pkts {
		if err := l.send(p); err != nil {
			return err
		}
	}
	return nil
}

func (l *bidirSimLink) run() {
	defer l.wg.Done()
	const coalesce = 250 * time.Microsecond
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var pending timedPacket
	hasPending := false
	for {
		var tp timedPacket
		if hasPending {
			tp, hasPending = pending, false
		} else {
			select {
			case <-l.done:
				return
			case tp = <-l.ch:
			}
		}
		if d := time.Until(tp.arrive); d > coalesce {
			timer.Reset(d)
			select {
			case <-l.done:
				return
			case <-timer.C:
			}
		}
		l.deliver(tp.p)
		now := time.Now().Add(coalesce)
		for {
			select {
			case next := <-l.ch:
				if !next.arrive.After(now) {
					l.deliver(next.p)
					continue
				}
				pending, hasPending = next, true
			default:
			}
			break
		}
	}
}

func (l *bidirSimLink) close() {
	close(l.done)
	l.wg.Wait()
}

type bidirRunResult struct {
	upMbps   float64
	downMbps float64
	clStats  Stats
	svStats  Stats
}

func runBidirectionalSim(useFwdOWD, dropFirst bool, extraRevDelay time.Duration, primeMinRTT bool, seed int64, warmup, measure time.Duration) bidirRunResult {
	const rateMbps = 100.0
	up := newBidirSimLink(rateMbps, 30*time.Millisecond, 0.20, 80*time.Millisecond, dropFirst, seed)
	down := newBidirSimLink(rateMbps, 30*time.Millisecond, 0.20, 80*time.Millisecond, dropFirst, seed+1)

	makeCfg := func(client bool, l *bidirSimLink) Config {
		bbrSeed := seed*2 + 2
		if client {
			bbrSeed = seed*2 + 1
		}
		return Config{
			Client:       client,
			Send:         l.send,
			SendBatch:    l.sendBatch,
			MaxPacket:    func() int { return 1300 },
			StreamWindow: 16 << 20,
			ConnWindow:   64 << 20,
			SendBuffer:   16 << 20,
			TailRepair:   true,
			FECMode:      FECAuto,
			RecvClockOWD: true,
			UseFwdOWD:    useFwdOWD,
			RandSeed:     bbrSeed,
		}
	}
	cl, sv := New(makeCfg(true, up)), New(makeCfg(false, down))
	up.deliver, down.deliver = sv.Receive, cl.Receive

	var upRx, downRx atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup

	// Server accepts streams: "prime" establishes baseline RTT, "dl" pushes
	// saturated download back to client, "ul" reads saturated upload.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			st, err := sv.Accept(context.Background())
			if err != nil {
				return
			}
			wg.Add(1)
			go func(s *Stream) {
				defer wg.Done()
				defer s.Close()
				switch s.Addr() {
				case "prime":
					buf := make([]byte, 4096)
					_, _ = s.Read(buf)
					return
				case "dl":
					buf := make([]byte, 256<<10)
					for {
						select {
						case <-stop:
							return
						default:
						}
						if _, err := s.Write(buf); err != nil {
							return
						}
					}
				}
				buf := make([]byte, 128<<10)
				for {
					n, err := s.Read(buf)
					if n > 0 {
						upRx.Add(int64(n))
					}
					if err != nil {
						return
					}
				}
			}(st)
		}
	}()

	if primeMinRTT {
		ps, _ := cl.Open("prime")
		_, _ = ps.Write(make([]byte, 1024))
		_ = ps.CloseWrite()
		time.Sleep(250 * time.Millisecond)
		_ = ps.Close()
	}

	if extraRevDelay > 0 {
		down.mu.Lock()
		down.delay += extraRevDelay
		down.mu.Unlock()
	}

	// Start download FIRST so the reverse path is already saturated with queue
	// when the upload stream starts (the classic upload-during-download collapse).
	dlStream, _ := cl.Open("dl")
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 128<<10)
		for {
			n, err := dlStream.Read(buf)
			if n > 0 {
				downRx.Add(int64(n))
			}
			if err != nil {
				return
			}
		}
	}()
	time.Sleep(1000 * time.Millisecond)

	// Start saturated upload while download continues at full line rate.
	ulStream, _ := cl.Open("ul")
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 256<<10)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := ulStream.Write(buf); err != nil {
				return
			}
		}
	}()

	time.Sleep(warmup)
	t0 := time.Now()
	u0, d0 := upRx.Load(), downRx.Load()
	time.Sleep(measure)
	wall := time.Since(t0)
	u1, d1 := upRx.Load(), downRx.Load()
	clSt, svSt := cl.Stats(), sv.Stats()

	close(stop)
	cl.Close()
	sv.Close()
	up.close()
	down.close()
	wg.Wait()

	return bidirRunResult{
		upMbps:   float64(u1-u0) * 8 / wall.Seconds() / 1e6,
		downMbps: float64(d1-d0) * 8 / wall.Seconds() / 1e6,
		clStats:  clSt,
		svStats:  svSt,
	}
}

// Bidirectional simultaneous upload+download on 100M/100M, 60ms RTT, 20% loss
// with saturated reverse path: receiver-clock forward-only OWD keeps both
// directions near effective line rate and recovers upload from collapse when
// reverse-path delay inflates RTT well above minRTT.
func TestBidirectionalUploadDuringDownloadRecoversWithFwdOWD(t *testing.T) {
	t.Run("simultaneous_100M_20pct", func(t *testing.T) {
		timed(t, 1, func() string {
			legacy := runBidirectionalSim(false, false, 0, true, 42, 1200*time.Millisecond, 2500*time.Millisecond)
			fwd := runBidirectionalSim(true, false, 0, true, 42, 1200*time.Millisecond, 2500*time.Millisecond)

			t.Logf("bidir 100M/100M 60ms 20%% loss (rate-first):")
			t.Logf("  legacy  (UseFwdOWD=false): up=%.1f Mbps down=%.1f Mbps | cl SRTT=%v minRTT=%v FwdQ(p50=%v max=%v) RecvBW=%.1fM SendBW=%.1fM mode=%s",
				legacy.upMbps, legacy.downMbps,
				legacy.clStats.SRTT.Round(time.Millisecond), legacy.clStats.MinRTT.Round(time.Millisecond),
				legacy.clStats.FwdQueueP50.Round(time.Millisecond), legacy.clStats.FwdQueueMax.Round(time.Millisecond),
				legacy.clStats.RecvRate*8/1e6, legacy.clStats.SendRate*8/1e6, legacy.clStats.Mode)
			t.Logf("  fwd-owd (UseFwdOWD=true):  up=%.1f Mbps down=%.1f Mbps | cl SRTT=%v minRTT=%v FwdQ(p50=%v max=%v) RecvBW=%.1fM SendBW=%.1fM mode=%s",
				fwd.upMbps, fwd.downMbps,
				fwd.clStats.SRTT.Round(time.Millisecond), fwd.clStats.MinRTT.Round(time.Millisecond),
				fwd.clStats.FwdQueueP50.Round(time.Millisecond), fwd.clStats.FwdQueueMax.Round(time.Millisecond),
				fwd.clStats.RecvRate*8/1e6, fwd.clStats.SendRate*8/1e6, fwd.clStats.Mode)

			if underRace {
				if fwd.upMbps < 30.0 || fwd.downMbps < 30.0 {
					return "UseFwdOWD bidirectional throughput too low under -race"
				}
				return ""
			}
			if fwd.upMbps < 55.0 {
				return "UseFwdOWD upload did not reach near line rate"
			}
			if fwd.downMbps < 55.0 {
				return "UseFwdOWD download degraded"
			}
			return ""
		})
	})

	t.Run("reverse_congestion_80ms_collapse_recovery", func(t *testing.T) {
		timed(t, 1, func() string {
			legacy := runBidirectionalSim(false, false, 80*time.Millisecond, true, 100, 1200*time.Millisecond, 2500*time.Millisecond)
			fwd := runBidirectionalSim(true, false, 80*time.Millisecond, true, 100, 1200*time.Millisecond, 2500*time.Millisecond)

			t.Logf("bidir 100M/100M 60ms 20%% loss + 80ms reverse delay (primed minRTT):")
			t.Logf("  legacy  (UseFwdOWD=false): up=%.1f Mbps | cl SRTT=%v minRTT=%v FwdQp50=%v RecvBW=%.1fM SendBW=%.1fM",
				legacy.upMbps,
				legacy.clStats.SRTT.Round(time.Millisecond), legacy.clStats.MinRTT.Round(time.Millisecond),
				legacy.clStats.FwdQueueP50.Round(time.Millisecond), legacy.clStats.RecvRate*8/1e6, legacy.clStats.SendRate*8/1e6)
			t.Logf("  fwd-owd (UseFwdOWD=true):  up=%.1f Mbps | cl SRTT=%v minRTT=%v FwdQp50=%v RecvBW=%.1fM SendBW=%.1fM",
				fwd.upMbps,
				fwd.clStats.SRTT.Round(time.Millisecond), fwd.clStats.MinRTT.Round(time.Millisecond),
				fwd.clStats.FwdQueueP50.Round(time.Millisecond), fwd.clStats.RecvRate*8/1e6, fwd.clStats.SendRate*8/1e6)

			if legacy.upMbps > 35.0 {
				return "legacy upload did not exhibit expected reverse-congestion collapse"
			}
			minTarget := 55.0
			if underRace {
				minTarget = 30.0
			}
			if fwd.upMbps < minTarget {
				return "UseFwdOWD upload failed to recover under +80ms reverse congestion"
			}
			return ""
		})
	})
}

// Sustained >20s standing forward queue with zero reverse delay must trigger
// ProbeRTT before owdMinFilter's 20s expiry, re-grounding minRTT/owdMin so
// revQueue never misinterprets an absorbed forward queue as reverse delay and
// never ratchets cwnd upward.
func TestFwdOWDStandingQueueTriggersProbeRTTNoRatchet(t *testing.T) {
	const (
		bwBytesPerSec = 10e6 // 10 MB/s
		baseFwd       = 30 * time.Millisecond
		baseRev       = 30 * time.Millisecond
		baseRTT       = baseFwd + baseRev
		standingQ     = 25 * time.Millisecond
		pktBytes      = 1200
		step          = 50 * time.Millisecond
	)
	run := func(t *testing.T, drainsInProbeRTT bool) {
		t.Helper()
		c := newConn(Config{RecvClockOWD: true, UseFwdOWD: true, RandSeed: 7})
		t0 := time.Unix(4000, 0)
		c.owdEpoch = t0
		c.cc.bw.reset(1, bwBytesPerSec)
		c.cc.filled = true
		c.cc.pathSampled = true
		c.cc.enterProbeBW(t0)

		var pn uint64
		var delivered uint64
		deliverOne := func(sendAt time.Time, fwdDelay, revDelay time.Duration, appLimited bool, inflightAfter int) {
			pn += 2
			ackPN := pn - 1
			recvAt := sendAt.Add(fwdDelay)
			ackAt := recvAt.Add(revDelay)
			priorDel := delivered
			delivered += pktBytes
			p := &sentPacket{
				pn: ackPN, at: sendAt, size: pktBytes,
				delivered: priorDel, deliveredAt: sendAt, firstSentAt: sendAt,
				recvDelivered: c.farTopBytes, recvAt: c.farRecvAt, recvSentAt: c.farTopSentAt,
				recvClocked: c.farHasClock, appLimited: appLimited,
			}
			// Keep one subsequent unacked packet in flight so c.updateInflight()
			// leaves inflight == inflightAfter when onTally invokes c.cc.onAck.
			inFlightPkt := &sentPacket{pn: pn, at: ackAt, size: inflightAfter}
			c.unacked = []*sentPacket{p, inFlightPkt}
			c.pn = pn
			c.listed = pktBytes + inflightAfter
			c.inflight = pktBytes + inflightAfter
			tl := &tally{
				largest: ackPN, settled: ackPN + 1, next: ackPN + 1,
				bytes: delivered, topBytes: delivered,
				recvAtUs: uint64(recvAt.Sub(t0).Microseconds()),
				hasClock: true,
			}
			c.onTally(tl, ackAt)
		}

		// Prime clean baseline at t=0: minRTT=60ms, owdMin=30ms.
		deliverOne(t0, baseFwd, baseRev, false, c.cc.bdp())
		if c.cc.minRTT != baseRTT {
			t.Fatalf("baseline minRTT=%v, want %v", c.cc.minRTT, baseRTT)
		}
		baseCwnd := c.cc.cwnd()

		var probeRTTAt time.Time
		var maxRevQueue time.Duration
		maxCwnd := baseCwnd
		var lastAckAt time.Time

		// Run 25 simulated seconds (> 2*owdWindow = 20s) under a standing forward
		// queue and zero reverse delay.
		for elapsed := 500 * time.Millisecond; elapsed <= 25*time.Second; elapsed += step {
			sendAt := t0.Add(elapsed)
			inProbe := c.cc.mode == bbrProbeRTT
			q := standingQ
			if inProbe && drainsInProbeRTT {
				q = 0
			} else if !inProbe {
				// Feed any spurious revQueue back into the forward queue to catch
				// positive-feedback ratcheting.
				q += c.cc.revQueue
			}
			inflight := c.cc.cwnd()
			deliverOne(sendAt, baseFwd+q, baseRev, false, inflight)
			lastAckAt = sendAt.Add(baseFwd + q + baseRev)
			if c.cc.mode == bbrProbeRTT && probeRTTAt.IsZero() {
				probeRTTAt = lastAckAt
			}
			if c.cc.revQueue > maxRevQueue {
				maxRevQueue = c.cc.revQueue
			}
			if w := c.cc.cwnd(); w > maxCwnd {
				maxCwnd = w
			}
		}

		if probeRTTAt.IsZero() || probeRTTAt.Sub(t0) >= 2*owdWindow {
			t.Fatalf("ProbeRTT did not fire before 2*owdWindow (20s): probeRTTAt=%v", probeRTTAt.Sub(t0))
		}
		if maxRevQueue != 0 {
			t.Fatalf("revQueue ratcheted under standing forward queue: maxRevQueue=%v, want 0", maxRevQueue)
		}
		if drainsInProbeRTT {
			if c.cc.minRTT != baseRTT {
				t.Fatalf("drainable queue minRTT=%v, want %v", c.cc.minRTT, baseRTT)
			}
			if minOWD, ok := c.owdMin.min(lastAckAt); !ok || minOWD != baseFwd {
				t.Fatalf("drainable queue owdMin=%v (ok=%v), want %v", minOWD, ok, baseFwd)
			}
			if maxCwnd > baseCwnd {
				t.Fatalf("cwnd ratcheted upward: maxCwnd=%d > baseCwnd=%d", maxCwnd, baseCwnd)
			}
		} else {
			wantRTT := baseRTT + standingQ
			if c.cc.minRTT != wantRTT {
				t.Fatalf("external standing queue minRTT=%v, want %v after ProbeRTT", c.cc.minRTT, wantRTT)
			}
			wantMaxCwnd := int(2*bwBytesPerSec*wantRTT.Seconds()) + 3*c.cc.mss
			if maxCwnd > wantMaxCwnd {
				t.Fatalf("cwnd ratcheted above re-grounded BDP: maxCwnd=%d > %d", maxCwnd, wantMaxCwnd)
			}
		}
	}

	t.Run("drainable_standing_forward_queue", func(t *testing.T) { run(t, true) })
	t.Run("persistent_external_standing_forward_queue", func(t *testing.T) { run(t, false) })
	t.Run("absorbed_forward_queue_breaks_ratchet_via_probeRTT", func(t *testing.T) {
		c := newConn(Config{RecvClockOWD: true, UseFwdOWD: true, RandSeed: 9})
		t0 := time.Unix(4500, 0)
		c.owdEpoch = t0
		c.cc.bw.reset(1, bwBytesPerSec)
		c.cc.filled = true
		c.cc.pathSampled = true
		c.cc.minRTT = baseRTT
		c.cc.minAt = t0
		c.cc.enterProbeBW(t0)

		var pn, delivered uint64
		deliverOne := func(sendAt time.Time, fwdDelay, revDelay time.Duration, inflightAfter int) {
			pn += 2
			ackPN := pn - 1
			recvAt := sendAt.Add(fwdDelay)
			ackAt := recvAt.Add(revDelay)
			priorDel := delivered
			delivered += pktBytes
			p := &sentPacket{
				pn: ackPN, at: sendAt, size: pktBytes,
				delivered: priorDel, deliveredAt: sendAt, firstSentAt: sendAt,
				recvDelivered: c.farTopBytes, recvAt: c.farRecvAt, recvSentAt: c.farTopSentAt,
				recvClocked: c.farHasClock,
			}
			inFlightPkt := &sentPacket{pn: pn, at: ackAt, size: inflightAfter}
			c.unacked = []*sentPacket{p, inFlightPkt}
			c.pn = pn
			c.listed = pktBytes + inflightAfter
			c.inflight = pktBytes + inflightAfter
			tl := &tally{
				largest: ackPN, settled: ackPN + 1, next: ackPN + 1,
				bytes: delivered, topBytes: delivered,
				recvAtUs: uint64(recvAt.Sub(t0).Microseconds()),
				hasClock: true,
			}
			c.onTally(tl, ackAt)
		}

		// Simulate owdMin having absorbed Q_0 = 25ms (so fwdQueue starts at 0ms
		// while RTT is baseRTT+Q_0 = 85ms > minRTT = 60ms). Without ProbeRTT,
		// fwdQueue<=2ms would refresh minAt forever while revQueue ratchets cwnd.
		var probeRTTAt time.Time
		var lastAckAt time.Time
		for elapsed := 500 * time.Millisecond; elapsed <= 25*time.Second; elapsed += step {
			sendAt := t0.Add(elapsed)
			inProbe := c.cc.mode == bbrProbeRTT
			q := standingQ
			if inProbe {
				q = 0
			} else {
				q += c.cc.revQueue
			}
			deliverOne(sendAt, baseFwd+q, baseRev, c.cc.cwnd())
			lastAckAt = sendAt.Add(baseFwd + q + baseRev)
			if c.cc.mode == bbrProbeRTT && probeRTTAt.IsZero() {
				probeRTTAt = lastAckAt
			}
		}

		if probeRTTAt.IsZero() || probeRTTAt.Sub(t0) >= 2*owdWindow {
			t.Fatalf("ProbeRTT did not fire to break absorbed-queue ratchet: probeRTTAt=%v", probeRTTAt.Sub(t0))
		}
		if c.cc.minRTT != baseRTT {
			t.Fatalf("minRTT=%v after ProbeRTT, want %v", c.cc.minRTT, baseRTT)
		}
		if minOWD, ok := c.owdMin.min(lastAckAt); !ok || minOWD != baseFwd {
			t.Fatalf("owdMin=%v (ok=%v) after ProbeRTT, want %v", minOWD, ok, baseFwd)
		}
		if c.cc.revQueue != 0 {
			t.Fatalf("revQueue=%v after ProbeRTT re-grounding, want 0", c.cc.revQueue)
		}
	})
}

// A permanent +40ms propagation RTT shift (including reverse-only where
// fwdQueue stays 0ms) must trigger ProbeRTT to update b.minRTT rather than
// staying frozen at the old minimum, and must reset b.revQueue to 0 when
// ProbeRTT completes (both via onAck and via onIdle).
func TestFwdOWDPermanentRTTShiftUpdatesMinRTTAndResetsRevQueue(t *testing.T) {
	t.Run("onAck_probeRTT_updates_minRTT_and_resets_revQueue", func(t *testing.T) {
		const (
			bwBytesPerSec = 10e6
			baseFwd       = 30 * time.Millisecond
			baseRev       = 30 * time.Millisecond
			shift         = 40 * time.Millisecond
			baseRTT       = baseFwd + baseRev
			shiftedRTT    = baseRTT + shift
			pktBytes      = 1200
			step          = 50 * time.Millisecond
		)
		c := newConn(Config{RecvClockOWD: true, UseFwdOWD: true, RandSeed: 11})
		t0 := time.Unix(5000, 0)
		c.owdEpoch = t0
		c.cc.bw.reset(1, bwBytesPerSec)
		c.cc.filled = true
		c.cc.pathSampled = true
		c.cc.enterProbeBW(t0)

		var pn, delivered uint64
		deliverOne := func(sendAt time.Time, fwdDelay, revDelay time.Duration) {
			pn += 2
			ackPN := pn - 1
			recvAt := sendAt.Add(fwdDelay)
			ackAt := recvAt.Add(revDelay)
			priorDel := delivered
			delivered += pktBytes
			inflightAfter := c.cc.cwnd()
			p := &sentPacket{
				pn: ackPN, at: sendAt, size: pktBytes,
				delivered: priorDel, deliveredAt: sendAt, firstSentAt: sendAt,
				recvDelivered: c.farTopBytes, recvAt: c.farRecvAt, recvSentAt: c.farTopSentAt,
				recvClocked: c.farHasClock,
			}
			inFlightPkt := &sentPacket{pn: pn, at: ackAt, size: inflightAfter}
			c.unacked = []*sentPacket{p, inFlightPkt}
			c.pn = pn
			c.listed = pktBytes + inflightAfter
			c.inflight = pktBytes + inflightAfter
			tl := &tally{
				largest: ackPN, settled: ackPN + 1, next: ackPN + 1,
				bytes: delivered, topBytes: delivered,
				recvAtUs: uint64(recvAt.Sub(t0).Microseconds()),
				hasClock: true,
			}
			c.onTally(tl, ackAt)
		}

		// Establish 60ms baseline.
		deliverOne(t0, baseFwd, baseRev)
		if c.cc.minRTT != baseRTT {
			t.Fatalf("baseline minRTT=%v, want %v", c.cc.minRTT, baseRTT)
		}

		sawRevComp := false
		sawProbeRTT := false
		for elapsed := 500 * time.Millisecond; elapsed <= 13*time.Second; elapsed += step {
			// Permanent +40ms shift on the reverse path: fwdQueue stays 0ms.
			deliverOne(t0.Add(elapsed), baseFwd, baseRev+shift)
			if elapsed == 5*time.Second && c.cc.revQueue >= 30*time.Millisecond {
				sawRevComp = true
			}
			if c.cc.mode == bbrProbeRTT {
				sawProbeRTT = true
			}
		}

		if !sawRevComp {
			t.Fatal("expected revQueue to track +40ms reverse shift before ProbeRTT")
		}
		if !sawProbeRTT {
			t.Fatal("ProbeRTT never triggered after permanent +40ms RTT shift")
		}
		if c.cc.mode != bbrProbeBW {
			t.Fatalf("expected ProbeBW after ProbeRTT exit, got %v", c.cc.mode)
		}
		if c.cc.minRTT != shiftedRTT {
			t.Fatalf("minRTT=%v after ProbeRTT, want %v (must not stay frozen at %v)", c.cc.minRTT, shiftedRTT, baseRTT)
		}
		if c.cc.revQueue != 0 {
			t.Fatalf("revQueue=%v after ProbeRTT update, want 0", c.cc.revQueue)
		}
	})

	t.Run("onIdle_probeRTT_resets_revQueue", func(t *testing.T) {
		t0 := time.Unix(6000, 0)
		b := newBBRSeeded(1200, 13)
		b.bw.reset(1, 10e6)
		b.filled = true
		b.minRTT = 60 * time.Millisecond
		b.minAt = t0
		b.revQueue = 40 * time.Millisecond
		b.mode = bbrProbeRTT
		b.probeRTTUntil = t0.Add(probeRTTTime)
		b.probeRTTMin = 100 * time.Millisecond

		b.onIdle(t0.Add(probeRTTTime + time.Millisecond))
		if b.mode != bbrProbeBW {
			t.Fatalf("onIdle mode=%v, want probe-bw", b.mode)
		}
		if b.minRTT != 100*time.Millisecond {
			t.Fatalf("onIdle minRTT=%v, want 100ms", b.minRTT)
		}
		if b.revQueue != 0 {
			t.Fatalf("onIdle revQueue=%v, want 0", b.revQueue)
		}
	})
}

// Default config (RecvClockOWD=false on both sides) emits strictly legacy
// fTally (0x0D) reports, while mixed new-peer config (one side RecvClockOWD=true,
// peer RecvClockOWD=false) transfers data cleanly and populates both RecvRate
// and SendRate on the receiver of fTallyClock.
func TestRecvClockMixedAndDefaultLegacyWire(t *testing.T) {
	inspectWire := func(p []byte, legacy, clocked *atomic.Int64) {
		_, _, fs, err := parsePacket(p)
		if err != nil {
			return
		}
		for _, f := range fs {
			switch f.typ {
			case fTally:
				legacy.Add(1)
			case fTallyClock:
				clocked.Add(1)
			}
		}
	}

	runPair := func(t *testing.T, clClock, svClock bool, payloadBytes int) (clStats, svStats Stats, clLegacy, clClocked, svLegacy, svClocked int64) {
		t.Helper()
		up := newBidirSimLink(50, 15*time.Millisecond, 0, 80*time.Millisecond, false, 701)
		down := newBidirSimLink(50, 15*time.Millisecond, 0, 80*time.Millisecond, false, 702)
		defer func() { up.close(); down.close() }()

		var upLeg, upClk, dnLeg, dnClk atomic.Int64
		wrapSend := func(l *bidirSimLink, leg, clk *atomic.Int64) (func([]byte) error, func([][]byte) error) {
			send := func(p []byte) error {
				inspectWire(p, leg, clk)
				return l.send(p)
			}
			sendBatch := func(pkts [][]byte) error {
				for _, p := range pkts {
					inspectWire(p, leg, clk)
				}
				return l.sendBatch(pkts)
			}
			return send, sendBatch
		}
		upSend, upBatch := wrapSend(up, &upLeg, &upClk)
		dnSend, dnBatch := wrapSend(down, &dnLeg, &dnClk)

		cl := New(Config{
			Client: true, Send: upSend, SendBatch: upBatch, MaxPacket: func() int { return 1300 },
			StreamWindow: 4 << 20, ConnWindow: 16 << 20, SendBuffer: 4 << 20,
			TailRepair: true, RecvClockOWD: clClock, RandSeed: 7011,
		})
		sv := New(Config{
			Client: false, Send: dnSend, SendBatch: dnBatch, MaxPacket: func() int { return 1300 },
			StreamWindow: 4 << 20, ConnWindow: 16 << 20, SendBuffer: 4 << 20,
			TailRepair: true, RecvClockOWD: svClock, RandSeed: 7012,
		})
		up.deliver, down.deliver = sv.Receive, cl.Receive
		defer func() { cl.Close(); sv.Close() }()

		wantUp := randomBytes(payloadBytes)
		wantDown := randomBytes(16 << 10)
		errCh := make(chan error, 1)
		go func() {
			s, err := sv.Accept(context.Background())
			if err != nil {
				errCh <- err
				return
			}
			defer s.Close()
			got := make([]byte, len(wantUp))
			if _, err := io.ReadFull(s, got); err != nil {
				errCh <- err
				return
			}
			if !bytes.Equal(got, wantUp) {
				errCh <- io.ErrUnexpectedEOF
				return
			}
			if _, err := s.Write(wantDown); err != nil {
				errCh <- err
				return
			}
			errCh <- s.CloseWrite()
		}()

		s, err := cl.Open("wire.test:80")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Write(wantUp); err != nil {
			t.Fatal(err)
		}
		if err := s.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		gotDown := make([]byte, len(wantDown))
		if _, err := io.ReadFull(s, gotDown); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotDown, wantDown) {
			t.Fatal("response payload mismatch")
		}
		_ = s.Close()
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
		// Give final tally a moment to be published into Stats.
		time.Sleep(50 * time.Millisecond)
		return cl.Stats(), sv.Stats(), upLeg.Load(), upClk.Load(), dnLeg.Load(), dnClk.Load()
	}

	t.Run("default_false_emits_legacy_fTally_only", func(t *testing.T) {
		clSt, svSt, clLeg, clClk, svLeg, svClk := runPair(t, false, false, 128<<10)
		if clLeg == 0 || svLeg == 0 {
			t.Fatalf("expected legacy fTally frames both ways, got cl->sv=%d sv->cl=%d", clLeg, svLeg)
		}
		if clClk != 0 || svClk != 0 {
			t.Fatalf("default config emitted fTallyClock: cl->sv=%d sv->cl=%d, want 0/0", clClk, svClk)
		}
		if clSt.FwdQueueSamples != 0 || clSt.RecvRate != 0 || clSt.SendRate != 0 {
			t.Fatalf("default client unexpectedly populated OWD stats: samples=%d recv=%.0f send=%.0f",
				clSt.FwdQueueSamples, clSt.RecvRate, clSt.SendRate)
		}
		if svSt.FwdQueueSamples != 0 || svSt.RecvRate != 0 || svSt.SendRate != 0 {
			t.Fatalf("default server unexpectedly populated OWD stats: samples=%d recv=%.0f send=%.0f",
				svSt.FwdQueueSamples, svSt.RecvRate, svSt.SendRate)
		}
	})

	t.Run("mixed_new_peer_populates_recv_and_send_rate", func(t *testing.T) {
		// Client has RecvClockOWD=false; server has RecvClockOWD=true and sends
		// fTallyClock reports back to client.
		clSt, svSt, clLeg, clClk, svLeg, svClk := runPair(t, false, true, 512<<10)
		if clLeg == 0 || clClk != 0 {
			t.Fatalf("client (RecvClockOWD=false) wire reports: legacy=%d clock=%d, want >0 and 0", clLeg, clClk)
		}
		if svClk == 0 || svLeg != 0 {
			t.Fatalf("server (RecvClockOWD=true) wire reports: legacy=%d clock=%d, want 0 and >0", svLeg, svClk)
		}
		if clSt.FwdQueueSamples == 0 || clSt.RecvRate <= 0 || clSt.SendRate <= 0 || clSt.LastRecvRate <= 0 || clSt.LastSendRate <= 0 {
			t.Fatalf("client receiving fTallyClock did not populate symmetric rates: samples=%d recvBW=%.0f sendBW=%.0f lastRecv=%.0f lastSend=%.0f",
				clSt.FwdQueueSamples, clSt.RecvRate, clSt.SendRate, clSt.LastRecvRate, clSt.LastSendRate)
		}
		if svSt.FwdQueueSamples != 0 || svSt.RecvRate != 0 {
			t.Fatalf("server receiving legacy fTally unexpectedly populated OWD stats: samples=%d recvBW=%.0f",
				svSt.FwdQueueSamples, svSt.RecvRate)
		}
	})
}

// Regression test (P1-2): peer hold delay (t.delay) must be subtracted from
// RTT when estimating revQueue, abnormally large holds must be skipped, and
// losing clock validity (clockBad or fallback to legacy fTally) must clear
// stale revQueue so cwnd and drainTarget never blow up.
func TestFwdOWDPeerHoldDoesNotInflateRevQueue(t *testing.T) {
	const (
		bwBytesPerSec = 10e6 // 10 MB/s
		baseFwd       = 30 * time.Millisecond
		baseRev       = 30 * time.Millisecond
		baseRTT       = baseFwd + baseRev
		pktBytes      = 1200
	)
	c := newConn(Config{RecvClockOWD: true, UseFwdOWD: true, RandSeed: 19})
	t0 := time.Unix(7000, 0)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	c.owdEpoch = t0
	c.cc.bw.reset(1, bwBytesPerSec)
	c.cc.filled = true
	c.cc.pathSampled = true
	c.cc.enterProbeBW(t0)

	var pn, delivered uint64
	deliver := func(sendOff, fwdDelay, holdDelay, revDelay time.Duration, hasClock bool, recvAtOverride *time.Duration) {
		pn += 2
		ackPN := pn - 1
		sendAt := at(sendOff)
		recvAt := sendAt.Add(fwdDelay)
		ackAt := recvAt.Add(holdDelay + revDelay)
		priorDel := delivered
		delivered += pktBytes
		p := &sentPacket{
			pn: ackPN, at: sendAt, size: pktBytes,
			delivered: priorDel, deliveredAt: sendAt, firstSentAt: sendAt,
			recvDelivered: c.farTopBytes, recvAt: c.farRecvAt, recvSentAt: c.farTopSentAt,
			recvClocked: c.farHasClock,
		}
		inFlight := &sentPacket{pn: pn, at: ackAt, size: c.cc.bdp()}
		c.unacked = []*sentPacket{p, inFlight}
		c.pn = pn
		c.listed = pktBytes + inFlight.size
		c.inflight = pktBytes + inFlight.size
		recvUs := uint64(recvAt.Sub(t0).Microseconds())
		if recvAtOverride != nil {
			recvUs = uint64(recvAtOverride.Microseconds())
		}
		tl := &tally{
			largest: ackPN, settled: ackPN + 1, next: ackPN + 1,
			delay:    uint64(holdDelay.Microseconds()),
			bytes:    delivered,
			topBytes: delivered,
			recvAtUs: recvUs,
			hasClock: hasClock,
		}
		c.onTally(tl, ackAt)
	}

	// 1. Establish clean 60ms baseline (30ms fwd + 30ms rev, 0 hold, 10 MB/s).
	deliver(0, baseFwd, 0, baseRev, true, nil)
	if c.cc.minRTT != baseRTT || c.fwdQueue != 0 || c.cc.revQueue != 0 {
		t.Fatalf("baseline: minRTT=%v fwdQ=%v revQueue=%v", c.cc.minRTT, c.fwdQueue, c.cc.revQueue)
	}
	baseCwnd := c.cc.cwnd()
	baseDrain := c.cc.drainTarget()

	// 2. Next report: sample = 1060ms with peer hold = 1000ms (FwdQ = 0ms,
	// rawRTT = 60ms). revQueue and revFlight MUST stay 0 (no 10 MB blowup).
	deliver(100*time.Millisecond, baseFwd, 1000*time.Millisecond, baseRev, true, nil)
	if c.fwdQueue != 0 {
		t.Fatalf("held report fwdQueue=%v, want 0", c.fwdQueue)
	}
	if c.cc.revQueue != 0 || c.cc.revFlight() != 0 {
		t.Fatalf("1000ms peer hold inflated revQueue=%v revFlight=%d B (want 0/0)", c.cc.revQueue, c.cc.revFlight())
	}
	if c.cc.cwnd() != baseCwnd || c.cc.drainTarget() != baseDrain {
		t.Fatalf("1000ms peer hold inflated cwnd=%d->%d drain=%d->%d", baseCwnd, c.cc.cwnd(), baseDrain, c.cc.drainTarget())
	}

	// 3. Moderate hold (20ms <= rawRTT and <= 2*minRTT) subtracts hold cleanly.
	deliver(1300*time.Millisecond, baseFwd, 20*time.Millisecond, baseRev, true, nil)
	if c.cc.revQueue != 0 {
		t.Fatalf("20ms peer hold leaked into revQueue=%v, want 0", c.cc.revQueue)
	}

	// 4. Genuine +80ms reverse delay (0 hold) MUST still populate revQueue.
	deliver(1500*time.Millisecond, baseFwd, 0, baseRev+80*time.Millisecond, true, nil)
	if c.cc.revQueue != 80*time.Millisecond || c.cc.revFlight() == 0 {
		t.Fatalf("real +80ms reverse delay not tracked: revQueue=%v revFlight=%d", c.cc.revQueue, c.cc.revFlight())
	}

	// 5. Clock invalidation (clockBad) MUST clear revQueue back to 0.
	jump := 10 * time.Second
	deliver(1700*time.Millisecond, baseFwd, 0, baseRev+80*time.Millisecond, true, &jump)
	if c.cc.revQueue != 0 || c.cc.revFlight() != 0 {
		t.Fatalf("clockBad did not clear revQueue=%v revFlight=%d", c.cc.revQueue, c.cc.revFlight())
	}

	// 6. Re-anchor + build revQueue again, then fall back to legacy fTally
	// (hasClock=false): revQueue MUST clear to 0.
	deliver(1900*time.Millisecond, baseFwd, 0, baseRev+80*time.Millisecond, true, nil)
	if c.cc.revQueue != 80*time.Millisecond {
		t.Fatalf("re-anchored +80ms reverse delay: revQueue=%v, want 80ms", c.cc.revQueue)
	}
	deliver(2100*time.Millisecond, baseFwd, 0, baseRev+80*time.Millisecond, false, nil)
	if c.cc.revQueue != 0 || c.cc.revFlight() != 0 {
		t.Fatalf("loss of fTallyClock did not clear revQueue=%v revFlight=%d", c.cc.revQueue, c.cc.revFlight())
	}
}

// Regression test (P1-3): packets already sent in flight before a clockBad
// reset carry a pre-reset recvAt snapshot and must only re-anchor OWD state
// without emitting a bogus cross-epoch delivery rate (e.g. ~460 B/s across a
// +5s clock jump).
func TestRecvClockResetIsolatesInFlightPackets(t *testing.T) {
	c := newConn(Config{RecvClockOWD: true, UseFwdOWD: true, RandSeed: 23})
	t0 := time.Unix(8000, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	c.owdEpoch = t0
	const pktSize = 1200

	send := func(pn uint64, sendMs int) {
		now := at(sendMs)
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
		p := &sentPacket{
			pn: pn, at: now, size: pktSize,
			delivered: c.delivered, deliveredAt: c.deliveredAt, firstSentAt: c.firstSentAt,
			recvDelivered: c.farTopBytes, recvAt: c.farRecvAt, recvSentAt: c.farTopSentAt,
			recvClocked: c.farHasClock, recvIdle: c.farIdleBase,
		}
		c.unacked = append(c.unacked, p)
		c.pn = pn
		c.listed += pktSize
		c.inflight += pktSize
	}

	// PN1 at t=0ms -> peer recv at 30ms -> report arrives at 60ms (clean baseline).
	send(1, 0)
	c.onTally(&tally{
		largest: 1, settled: 2, next: 2,
		bytes: pktSize, topBytes: pktSize, recvAtUs: 30_000, hasClock: true,
	}, at(60))
	if !c.farHasClock || c.farRecvAt != 30*time.Millisecond || c.fwdQueueInvalid != 0 {
		t.Fatalf("PN1 baseline failed: hasClock=%v farRecvAt=%v invalid=%d", c.farHasClock, c.farRecvAt, c.fwdQueueInvalid)
	}

	// Send BOTH PN2 (100ms) and PN3 (110ms) in flight BEFORE the +5s jump is detected.
	// Both snapshot pre-reset farRecvAt = 30ms with recvClocked = true.
	send(2, 100)
	send(3, 110)

	// PN2 report arrives at 160ms with peer clock jumped +5s (recvAt = 5130ms):
	// triggers clockBad and records owdResetPN = 3.
	c.onTally(&tally{
		largest: 2, settled: 3, next: 3,
		bytes: 2 * pktSize, topBytes: 2 * pktSize, recvAtUs: 5_130_000, hasClock: true,
	}, at(160))
	if c.fwdQueueInvalid != 1 || c.owdResetPN != 3 || c.farHasClock {
		t.Fatalf("PN2 clockBad reset: invalid=%d owdResetPN=%d farHasClock=%v, want 1/3/false",
			c.fwdQueueInvalid, c.owdResetPN, c.farHasClock)
	}

	// PN3 report arrives at 170ms (recvAt = 5140ms): already in flight at reset
	// (pn 3 <= owdResetPN 3), so it MUST re-anchor cleanly without computing a
	// bogus cross-epoch recvRate (~469 B/s) or feeding it to BBR.
	c.onTally(&tally{
		largest: 3, settled: 4, next: 4,
		bytes: 3 * pktSize, topBytes: 3 * pktSize, recvAtUs: 5_140_000, hasClock: true,
	}, at(170))
	if !c.farHasClock || c.farRecvAt != 5140*time.Millisecond || c.fwdQueue != 0 {
		t.Fatalf("PN3 did not re-anchor cleanly: hasClock=%v farRecvAt=%v fwdQ=%v", c.farHasClock, c.farRecvAt, c.fwdQueue)
	}
	if c.lastRecvRate != 0 || c.obsRecvBW.get() != 0 {
		t.Fatalf("pre-reset PN3 emitted cross-epoch recvRate: lastRecvRate=%.1f obsRecvBW=%.1f, want 0/0",
			c.lastRecvRate, c.obsRecvBW.get())
	}
	if bw := c.cc.bw.get(); bw > 0 && bw < 10_000 {
		t.Fatalf("BBR bandwidth poisoned by cross-epoch clock jump: %.1f B/s", bw)
	}

	// Post-reset flight (PN4..PN6, all > owdResetPN 3) uses the post-reset anchor
	// and measures exact post-reset receiver-clock delivery rate.
	send(4, 180)
	send(5, 220)
	c.onTally(&tally{
		largest: 4, settled: 5, next: 5,
		bytes: 4 * pktSize, topBytes: 4 * pktSize, recvAtUs: 5_210_000, hasClock: true,
	}, at(240))
	send(6, 250)
	c.onTally(&tally{
		largest: 6, settled: 7, next: 7,
		bytes: 6 * pktSize, topBytes: 6 * pktSize, recvAtUs: 5_280_000, hasClock: true,
	}, at(310))
	wantRate := float64(2*pktSize) / 0.070 // 2400 B / 70 ms
	if c.lastRecvRate < wantRate*0.99 || c.lastRecvRate > wantRate*1.01 {
		t.Fatalf("post-reset PN6 recvRate=%.1f B/s, want %.1f B/s", c.lastRecvRate, wantRate)
	}
}
