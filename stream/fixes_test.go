// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"testing"
	"time"
)

func TestDrainExitsUnderHeavyLoss(t *testing.T) {
	b := newBBR(1200)
	t0 := time.Now()
	b.minRTT, b.minAt = 100*time.Millisecond, t0
	b.bw.update(1, 10e6) // 10 MB/s -> BDP = 1 MB
	b.filled = true
	b.fateRuns = 4
	b.lossDown = 0.70 // lossFactor = 1/0.30 = 3.333
	b.mode, b.pacingGain, b.cwndGain = bbrDrain, 1/bbrHighGain, bbrHighGain

	// At 70% loss, drain steady-state inflight is ~1.155 * BDP (> BDP, < BDP * lossFactor).
	inflight := int(float64(b.bdp()) * 1.2)
	b.onAck(t0.Add(200*time.Millisecond), 1<<20, rateSample{rtt: 100 * time.Millisecond}, inflight)
	if b.mode != bbrProbeBW {
		t.Fatalf("bbrDrain did not exit at 70%% loss: mode=%v (inflight=%d bdp=%d target=%d)",
			b.mode, inflight, b.bdp(), int(float64(b.bdp())*b.lossFactor()))
	}
}

func TestResumeValidatesWhenAlreadySettled(t *testing.T) {
	// 1. All unvalidated packets settled before crCheck transitions to crValidating.
	c := newConn(Config{
		Client: true,
		Send:   func([]byte) error { return nil },
		Resume: &Resume{Bandwidth: 10e6, MinRTT: 100 * time.Millisecond},
	})
	t0 := time.Now()
	c.minRTT = 100 * time.Millisecond
	c.backlog = 256 << 10
	c.crCheck(t0)
	if c.cr.state != crUnvalidated || !c.cc.hold {
		t.Fatalf("expected crUnvalidated+hold, got state=%d hold=%v", c.cr.state, c.cc.hold)
	}
	c.cr.sent = 60000
	c.crFate(&sentPacket{phase: crPhase}, 60000, 0)
	if c.cr.state != crUnvalidated {
		t.Fatalf("expected still crUnvalidated before 1 RTT, got %d", c.cr.state)
	}
	// Now 1 RTT elapses and crCheck runs after all packets already settled.
	c.crCheck(t0.Add(100 * time.Millisecond))
	if c.cr.state != crDone || c.cc.hold || c.cr.outcome != "validated" {
		t.Fatalf("careful resume stuck: state=%d hold=%v outcome=%q", c.cr.state, c.cc.hold, c.cr.outcome)
	}

	// 2. Zero packets sent during unvalidated period -> retreats cleanly.
	c2 := newConn(Config{
		Client: true,
		Send:   func([]byte) error { return nil },
		Resume: &Resume{Bandwidth: 10e6, MinRTT: 100 * time.Millisecond},
	})
	c2.minRTT = 100 * time.Millisecond
	c2.backlog = 256 << 10
	c2.crCheck(t0)
	c2.crCheck(t0.Add(100 * time.Millisecond))
	if c2.cr.state != crDone || c2.cc.hold {
		t.Fatalf("zero-sent careful resume stuck: state=%d hold=%v outcome=%q", c2.cr.state, c2.cc.hold, c2.cr.outcome)
	}
}

func TestStripeDoneClearsTailRepairInflight(t *testing.T) {
	c := newConn(Config{Client: true, Send: func([]byte) error { return nil }})
	st := &stripe{first: 1, k: 2, closed: true}
	c.live = 1
	p1 := &sentPacket{pn: 1, size: 1200, st: st}
	p2 := &sentPacket{pn: 2, size: 1200, st: st}
	r1 := &sentPacket{pn: 3, size: 650, st: st, repair: true}
	r2 := &sentPacket{pn: 4, size: 650, st: st, repair: true}
	st.members = []*sentPacket{p1, p2}
	st.reps = []*sentPacket{r1, r2}
	c.unacked = []*sentPacket{r2}
	c.listed = 650
	c.far.largest = 3
	c.inflight = 650

	c.stripeDone(st)
	if c.inflight != 0 {
		t.Fatalf("stripeDone left stale repair inflight=%d, want 0", c.inflight)
	}
}

func TestRebuiltPacketDoesNotMaskLateness(t *testing.T) {
	h := newHand(t, true)
	h.a.loss = lossShare{share: 0.25, seen: lossSpan}
	t0 := time.Now()
	s, _ := h.a.Open("x:1")
	_, _ = s.Write(randomBytes(8000))
	for step := 0; step < 60; step++ {
		h.a.sendAll(t0.Add(time.Duration(step) * time.Millisecond))
		if h.a.backlog == 0 && !h.a.quietDue.IsZero() {
			break
		}
	}
	if len(h.ab) < 4 {
		t.Fatalf("need at least 4 packets, got %d", len(h.ab))
	}
	// Close stripe and emit tail repairs.
	tClose := h.a.quietDue.Add(time.Millisecond)
	h.a.quietTimer(tClose)
	for step := 0; step < 60; step++ {
		h.a.sendAll(tClose.Add(time.Duration(step) * time.Millisecond))
	}

	// Hold back packet 0 (slow path), deliver all other packets + repairs on fast path (t+20ms).
	slowPkt := h.ab[0]
	for _, p := range h.ab[1:] {
		h.b.onPacket(p, tClose.Add(20*time.Millisecond))
	}
	if h.b.rebuilt == 0 {
		t.Fatalf("expected slow packet to be rebuilt from tail repairs (sent %d pkts, repairsSent %d)", len(h.ab), h.a.repairsSent)
	}
	// Now the slow original arrives 10ms later on the wire.
	h.b.onPacket(slowPkt, tClose.Add(30*time.Millisecond))
	if h.b.arr.lateness() <= 0 {
		t.Fatalf("rebuilt packet masked reordering lateness: lateness=%v, want >0", h.b.arr.lateness())
	}
}

func TestProbeRTTNotArmedOnIdle(t *testing.T) {
	b := newBBR(1200)
	t0 := time.Now()
	b.minRTT, b.minAt = 50*time.Millisecond, t0
	b.bw.update(1, 10e6)
	b.filled = true
	b.enterProbeBW(t0)

	// Last packet ACK arrives with inflight == 0 after minRTTWindow -> must not arm ProbeRTT.
	b.onAck(t0.Add(minRTTWindow+time.Second), 100000, rateSample{rtt: 60 * time.Millisecond}, 0)
	if b.mode == bbrProbeRTT {
		t.Fatal("ProbeRTT was armed with inflight == 0")
	}

	// If ProbeRTT was entered while inflight > 0 and elapsed during silence, onIdle exits it.
	b.onAck(t0.Add(minRTTWindow+2*time.Second), 200000, rateSample{rtt: 60 * time.Millisecond}, 10000)
	if b.mode != bbrProbeRTT {
		t.Fatalf("expected ProbeRTT when inflight > 0, got %v", b.mode)
	}
	b.onAck(t0.Add(minRTTWindow+2*time.Second+10*time.Millisecond), 210000, rateSample{rtt: 55 * time.Millisecond}, 0)
	b.onIdle(t0.Add(minRTTWindow + 3*time.Second))
	if b.mode != bbrProbeBW {
		t.Fatalf("onIdle did not exit elapsed ProbeRTT, mode=%v", b.mode)
	}
}
