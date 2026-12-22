// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"testing"
	"time"
)

// However low the rate estimate, pacing lets the smallest window through each
// round trip: the samples that correct the estimate keep coming.
// onePacket records what became of one packet.
func (b *bbr) onePacket(phase uint8, bytes int, lost bool) {
	if lost {
		b.fateOf(phase, 0, float64(bytes))
	} else {
		b.fateOf(phase, float64(bytes), 0)
	}
}

func TestPacingNeverStarvesBelowTheSmallestWindow(t *testing.T) {
	b := newBBR(1200)
	b.bw.update(1, 15) // an estimate gone wrong: 15 bytes a second
	b.minRTT = 10 * time.Millisecond
	floor := float64(minCwndPackets*1200) / 0.010
	for _, g := range []float64{bbrHighGain, 1 / bbrHighGain, 1, 0.75, 1.25} {
		b.pacingGain = g
		if r := b.pacingRate(10 * time.Millisecond); r < floor {
			t.Fatalf("gain %.2f: pacing %.0f B/s, under the smallest window per round trip %.0f", g, r, floor)
		}
	}
	b.bw.update(2, 50e6)
	b.pacingGain = 1
	if r := b.pacingRate(10 * time.Millisecond); r != 50e6 {
		t.Fatalf("pacing %.0f B/s at an estimate of 50e6 and gain 1", r)
	}
}

// fold runs n cycles of fates through the controller, packet by packet: per
// cycle a megabyte sent while draining and one while cruising, lost at the
// given rates, interleaved as on a path.
func fold(b *bbr, n int, downLoss, cruiseLoss float64) {
	const pkt = 1200
	var dAcc, cAcc float64
	for i := 0; i < n; i++ {
		for j := 0; j < (1<<20)/pkt; j++ {
			dAcc += downLoss
			b.onePacket(0, pkt, dAcc >= 1)
			if dAcc >= 1 {
				dAcc--
			}
			cAcc += cruiseLoss
			b.onePacket(1, pkt, cAcc >= 1)
			if cAcc >= 1 {
				cAcc--
			}
			b.onePacket(2, pkt, true) // probing above the rate: overflow there is expected, and not counted
		}
	}
}

// Loss that is the same whether the sender drains or cruises is the path's:
// the rate makes up for it. Loss that rises when cruising is not: nothing is
// made up for.
func TestRandomLossIsMadeUpForAndCongestionIsNot(t *testing.T) {
	b := newBBR(1200)
	if f := b.lossFactor(); f != 1 {
		t.Fatalf("factor %.3f before anything was measured", f)
	}
	fold(b, 6, 0.10, 0.10)
	if f := b.lossFactor(); f < 1/(1-0.10)-0.01 || f > 1/(1-0.10)+0.01 {
		t.Fatalf("10%% random loss: factor %.3f, want %.3f", f, 1/(1-0.10))
	}
	c := newBBR(1200)
	fold(c, 6, 0.02, 0.15)
	if f := c.lossFactor(); f != 1 {
		t.Fatalf("loss rising with the rate (2%% draining, 15%% cruising): factor %.3f, want 1", f)
	}
	d := newBBR(1200)
	fold(d, 6, 0.60, 0.60)
	if f := d.lossFactor(); f < 1/(1-0.60)-0.05 || f > 1/(1-0.60)+0.05 {
		t.Fatalf("60%% random loss: factor %.3f, want %.3f: there is no most that is made up for", f, 1/(1-0.60))
	}
	if d.lossDown = 1; d.lossFactor() != 1 {
		t.Fatalf("a path that delivers nothing: factor %.3f, want 1", d.lossFactor())
	}
	e := newBBR(1200)
	fold(e, 6, 0.45, 0.45)
	if f := e.lossFactor(); f < 1/(1-0.45)-0.05 {
		t.Fatalf("45%% random loss: factor %.3f, want %.3f: with less, each round delivers less than the estimate and the estimate follows it down", f, 1/(1-0.45))
	}
	b.bw.update(1, 1e6)
	b.minRTT = 100 * time.Millisecond
	b.pacingGain = 1
	if r := b.pacingRate(100 * time.Millisecond); r < 1e6/(1-0.10)*0.99 {
		t.Fatalf("pacing %.0f under 10%% random loss at an estimate of 1e6", r)
	}
}

// Startup slows to a quarter of its growth on a round that shows a queue,
// resumes full growth if the queue subsides, ends after three such rounds in
// a row, and never on loss alone.
func TestStartupEndsOnAQueueNotOnLoss(t *testing.T) {
	b := newBBR(1200)
	b.minRTT = 100 * time.Millisecond
	round := func(rtt time.Duration) { b.roundMinRTT = rtt; b.checkStartupQueue(false) }
	for i := 0; i < 6; i++ {
		round(101 * time.Millisecond) // no queue, whatever is lost
	}
	if b.filled || b.pacingGain != bbrHighGain {
		t.Fatalf("startup changed with no queue in sight (gain %.2f)", b.pacingGain)
	}
	round(140 * time.Millisecond)
	if b.filled || b.pacingGain != cssGain {
		t.Fatalf("after a round with a queue: filled %v gain %.2f, want gain %.2f", b.filled, b.pacingGain, cssGain)
	}
	round(101 * time.Millisecond)
	if b.pacingGain != bbrHighGain {
		t.Fatalf("a queue that subsided left the gain at %.2f", b.pacingGain)
	}
	round(140 * time.Millisecond)
	round(140 * time.Millisecond)
	if b.filled {
		t.Fatal("startup ended after two rounds with a queue")
	}
	round(140 * time.Millisecond)
	if !b.filled {
		t.Fatal("startup went on after three rounds with a queue")
	}
}

func TestProbeRTTKeepsHalfThePath(t *testing.T) {
	b := newBBR(1200)
	b.bw.update(1, 5e6)
	b.minRTT = 200 * time.Millisecond
	b.mode = bbrProbeRTT
	if w, want := b.cwnd(), int(0.5*5e6*0.2); w != want {
		t.Fatalf("ProbeRTT window %d, want half the path, %d", w, want)
	}
}

// ProbeRTT ends: 200 ms and a round after what is in flight is down to its
// window, a sender with data to send is back in ProbeBW.
func TestProbeRTTEndsForASenderWithData(t *testing.T) {
	b := probing(5e6)
	b.minRTT = 200 * time.Millisecond
	now := time.Now()
	b.minAt = now.Add(-minRTTWindow - time.Second)
	delivered := uint64(1 << 20)
	b.onAck(now, delivered, rateSample{rate: 5e6, priorDelivered: delivered - 1200}, b.bdp())
	if b.mode != bbrProbeRTT {
		t.Fatalf("ten seconds without a look at the minimum: mode %v, want probe-rtt", b.mode)
	}
	half := b.cwnd()
	for i := 0; i < 60 && b.mode == bbrProbeRTT; i++ { // 600 ms of acknowledgements, the window kept full
		now = now.Add(10 * time.Millisecond)
		prior := delivered
		delivered += 25000
		b.onAck(now, delivered, rateSample{rate: 2.5e6, priorDelivered: prior, rtt: 200 * time.Millisecond}, half)
	}
	if b.mode != bbrProbeBW {
		t.Fatalf("600 ms with the window of ProbeRTT full: mode %v, want probe-bw", b.mode)
	}
}

// A first sample from a packet or two with nothing behind them -- 414 bytes
// a second, as a lone datagram's ACK gave -- is application-limited and
// leaves the window where it started; one that measured the path, however
// small, sets it, down to the smallest window.
func TestAnApplicationLimitedEstimateDoesNotShrinkTheWindow(t *testing.T) {
	b := newBBR(1300)
	b.onAck(time.Now(), 1300, rateSample{rate: 414, appLimited: true, rtt: 46 * time.Millisecond}, 0)
	if w := b.cwnd(); w < b.initCwnd {
		t.Fatalf("window %d after an application-limited 414 B/s sample, under the initial %d", w, b.initCwnd)
	}
	c := newBBR(1300)
	c.onAck(time.Now(), 1300, rateSample{rate: 414, rtt: 46 * time.Millisecond}, 0)
	if w := c.cwnd(); w >= c.initCwnd {
		t.Fatalf("window %d after a 414 B/s sample that measured the path: it should follow the estimate down", w)
	}
}

// probing returns a controller in ProbeBW whose estimate is est.
func probing(est float64) *bbr {
	b := newBBR(1200)
	b.filled = true
	b.enterProbeBW(time.Unix(1000, 0))
	b.minRTT = 100 * time.Millisecond
	b.bw.update(b.round, est)
	return b
}

// rounds feeds n rounds of acknowledgements to b, each a round trip of 100 ms
// that delivers at rate (bytes per second) and loses lost of every hundred
// packets sent.
func rounds(b *bbr, now *time.Time, delivered *uint64, n int, rate float64, lost int) {
	const pkt = 1200
	for r := 0; r < n; r++ {
		prior := *delivered
		acked := int(rate / 10 / pkt)           // what a round of 100 ms delivers
		gone := acked * lost / max(100-lost, 1) // and loses with it
		step := 100 * time.Millisecond / time.Duration(acked)
		for i := 0; i < acked; i++ {
			b.onePacket(phaseUncounted, pkt, false)
			*delivered += pkt
			*now = now.Add(step)
			b.onAck(*now, *delivered, rateSample{rate: rate, priorDelivered: prior, rtt: 100 * time.Millisecond}, 50*pkt)
			if i == 0 {
				for j := 0; j < gone; j++ {
					b.onePacket(phaseUncounted, pkt, true) // after the round's first acknowledgement: counted in this round
				}
			}
		}
	}
}

// Startup doubles what it sends each round. Rounds that lose more than they
// deliver and deliver alike are a path that passes a rate and no more:
// startup is over and the estimate is what they delivered, not the burst
// before them. Rounds whose deliveries double with the sending are a path
// that loses at random, however much; and after startup rounds alone bring
// nothing down.
func TestStartupOverALimiterEndsAtWhatWasDelivered(t *testing.T) {
	start := func() (*bbr, *time.Time, *uint64) {
		b := newBBR(1200)
		now, delivered := time.Unix(1000, 0), uint64(0)
		rounds(b, &now, &delivered, 1, 10e6, 0)
		rounds(b, &now, &delivered, 1, 20e6, 0)
		rounds(b, &now, &delivered, 1, 40e6, 60) // the burst ends in this round
		return b, &now, &delivered
	}
	b, now, delivered := start()
	rounds(b, now, delivered, 2, 9e6, 60)
	if b.filled || !near(b.bw.get(), 40e6) {
		t.Fatalf("two rounds delivering 9e6 after the burst, one of them counted with the burst's: filled %v, estimate %.3g; want startup going on at 4e7", b.filled, b.bw.get())
	}
	rounds(b, now, delivered, 1, 9e6, 60)
	if !b.filled || !near(b.bw.get(), 9e6) {
		t.Errorf("two rounds running that lost more than they delivered and delivered alike: filled %v, estimate %.3g; want startup over at 9e6", b.filled, b.bw.get())
	}

	// What arrives doubles with what is sent: random loss, however much.
	b, now, delivered = start()
	for _, rate := range []float64{80e6, 160e6, 320e6, 640e6} {
		rounds(b, now, delivered, 1, rate, 60)
	}
	if b.filled {
		t.Errorf("rounds losing six in ten whose deliveries doubled with the sending: startup ended at %.3g", b.bw.get())
	}

	// A round that lost little between them: not two running.
	b, now, delivered = start()
	rounds(b, now, delivered, 1, 9e6, 60)
	rounds(b, now, delivered, 1, 9e6, 5)
	rounds(b, now, delivered, 2, 9e6, 60)
	if !near(b.bw.get(), 40e6) {
		t.Errorf("rounds losing more than they delivered, not two running when looked at: estimate %.3g, want it left at 4e7", b.bw.get())
	}

	// Rounds of a few packets, most of them lost: too few to say that.
	b, now, delivered = start()
	for r := 0; r < 5; r++ {
		prior := *delivered
		for i := 0; i < 3; i++ {
			b.onePacket(phaseUncounted, 1200, false)
			*delivered += 1200
			*now = now.Add(time.Millisecond)
			b.onAck(*now, *delivered, rateSample{rate: 9e6, priorDelivered: prior, rtt: 100 * time.Millisecond}, 50*1200)
		}
		for i := 0; i < 9; i++ {
			b.onePacket(phaseUncounted, 1200, true)
		}
	}
	if !near(b.bw.get(), 40e6) {
		t.Errorf("five rounds of twelve packets, nine of them lost: estimate %.3g, want it left at 4e7", b.bw.get())
	}

	// A jump onto a remembered rate is judged by its own rule (Careful
	// Resume), and startup's is held until it has been.
	b, now, delivered = start()
	b.hold = true
	rounds(b, now, delivered, 4, 9e6, 60)
	if b.filled || !near(b.bw.get(), 40e6) {
		t.Errorf("a jump being validated, rounds losing more than they delivered: filled %v, estimate %.3g; want neither touched", b.filled, b.bw.get())
	}

	// After startup, rounds alone bring nothing down: a stretch of loss on a
	// path that was measured is not a new measure of it.
	p := probing(40e6)
	tm, dl := time.Unix(1000, 0), uint64(0)
	rounds(p, &tm, &dl, 6, 9e6, 60)
	if !near(p.bw.get(), 40e6) {
		t.Errorf("after startup, six rounds losing more than they delivered: the estimate went from 4e7 to %.3g", p.bw.get())
	}
}

// near reports whether got is within a hundredth of want.
func near(got, want float64) bool { return got > 0.99*want && got < 1.01*want }

// The shortest round trip is not replaced by whatever a sender that fills the
// path measures when it has gone unconfirmed for its window: that sample has
// the sender's own queue in it. The sender empties its share and measures;
// what it then finds is the path's length, longer than before if the path
// is. A sample of a packet sent with nothing to fill the path with is taken
// as it comes: after a pause there is no queue to empty.
func TestAStaleShortestRoundTripIsMeasuredNotAssumed(t *testing.T) {
	const ms = time.Millisecond
	start := time.Unix(1_700_000_000, 0)
	begin := func() (*bbr, time.Time) {
		b := newBBR(1200)
		b.bw.update(1, 5e6)
		b.filled = true
		b.enterProbeBW(start)
		b.onAck(start, 1200, rateSample{rate: 5e6, rtt: 100 * ms}, 100_000)
		return b, start.Add(minRTTWindow + time.Second)
	}

	b, late := begin()
	b.onAck(late, 2400, rateSample{rate: 5e6, priorDelivered: 1200, rtt: 160 * ms}, 400_000)
	if b.mode != bbrProbeRTT || b.minRTT != 100*ms {
		t.Fatalf("a sample of 160 ms from a sender filling the path, the minimum of 100 ms eleven seconds old: mode %v, minimum %v; want probe-rtt and 100ms", b.mode, b.minRTT)
	}
	// Its share comes out; the path is 130 ms long now.
	delivered := uint64(2400)
	for at := late; b.mode == bbrProbeRTT; at = at.Add(50 * ms) {
		if at.Sub(late) > 3*time.Second {
			t.Fatal("ProbeRTT did not end")
		}
		prior := delivered
		delivered += 1200
		b.onAck(at, delivered, rateSample{rate: 5e6, priorDelivered: prior, rtt: 130 * ms, appLimited: true}, 1200)
	}
	if b.minRTT != 130*ms {
		t.Fatalf("after emptying its share on a path now 130 ms long, the minimum is %v", b.minRTT)
	}

	b, late = begin()
	b.onAck(late, 2400, rateSample{rate: 1e5, priorDelivered: 1200, rtt: 140 * ms, appLimited: true}, 1200)
	if b.mode == bbrProbeRTT || b.minRTT != 140*ms {
		t.Fatalf("the first sample after a pause, 140 ms: mode %v, minimum %v; want it taken, and no ProbeRTT", b.mode, b.minRTT)
	}

	// A sample as short as the minimum confirms it, however old it is.
	b, late = begin()
	b.onAck(late, 2400, rateSample{rate: 5e6, priorDelivered: 1200, rtt: 100 * ms}, 400_000)
	if b.mode == bbrProbeRTT {
		t.Fatal("a sample as short as the minimum, and ProbeRTT all the same")
	}
}

func TestBBRDeterministicRandSeed(t *testing.T) {
	const seed int64 = 4242
	start := time.Unix(1_700_000_000, 0)

	collect := func(b *bbr, n int) []int {
		seq := make([]int, n)
		for i := range seq {
			b.enterProbeBW(start.Add(time.Duration(i) * time.Second))
			if b.cycleIdx < 2 || b.cycleIdx >= len(probeBWGains) {
				t.Fatalf("step %d: cycleIdx=%d out of [2, %d)", i, b.cycleIdx, len(probeBWGains))
			}
			seq[i] = b.cycleIdx
		}
		return seq
	}

	b1 := newBBRSeeded(1200, seed)
	b2 := newBBRSeeded(1200, seed)
	seq1 := collect(b1, 32)
	seq2 := collect(b2, 32)
	for i := range seq1 {
		if seq1[i] != seq2[i] {
			t.Fatalf("seeded BBR mismatch at step %d: %d vs %d", i, seq1[i], seq2[i])
		}
	}

	// Verify Config.RandSeed wires identically into Conn.cc.
	c1 := newConn(Config{Client: true, RandSeed: seed})
	c2 := newConn(Config{Client: true, RandSeed: seed})
	cseq1 := collect(c1.cc, 32)
	cseq2 := collect(c2.cc, 32)
	for i := range seq1 {
		if cseq1[i] != seq1[i] || cseq2[i] != seq1[i] {
			t.Fatalf("Config.RandSeed mismatch at step %d: conn1=%d conn2=%d want=%d", i, cseq1[i], cseq2[i], seq1[i])
		}
	}

	// Different non-zero seed produces a different cycle sequence.
	bOther := newBBRSeeded(1200, seed+99991)
	other := collect(bOther, 32)
	same := true
	for i := range seq1 {
		if seq1[i] != other[i] {
			same = false
			break
		}
	}
	if same {
		t.Fatalf("distinct seeds produced identical 32-step ProbeBW cycleIdx sequence: %v", seq1)
	}

	// Zero seed falls back to wall-clock seeding and produces valid indices.
	cZero := newConn(Config{Client: true, RandSeed: 0})
	_ = collect(cZero.cc, 8)
}

func TestAgainOnLineRandomLossRestartsStartup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lossPct int
	}{
		{"loss_50pct", 50},
		{"loss_65pct", 65},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const pkt = 1200
			b := newBBRSeeded(pkt, 7)
			now, delivered := time.Unix(2000, 0), uint64(0)
			// Feed rounds delivering alike (2 MB/s at 100ms RTT -> bdp=200KB) with
			// inflight above BDP until startup ends (via fullBwRounds at 50% or
			// overrun at 65%) and enters bbrDrain with topOpen=true, drained=false.
			for r := 0; r < 6 && b.mode == bbrStartup; r++ {
				prior := delivered
				acked := 2_000_000 / 10 / pkt
				gone := acked * tc.lossPct / (100 - tc.lossPct)
				step := 100 * time.Millisecond / time.Duration(acked)
				for i := 0; i < acked && b.mode == bbrStartup; i++ {
					b.onePacket(phaseUncounted, pkt, false)
					delivered += pkt
					now = now.Add(step)
					b.onAck(now, delivered, rateSample{rate: 2e6, priorDelivered: prior, rtt: 100 * time.Millisecond}, 400_000)
					if i == 0 {
						for j := 0; j < gone; j++ {
							b.onePacket(phaseUncounted, pkt, true)
						}
					}
				}
			}
			if b.mode != bbrDrain || !b.topOpen || b.drained {
				t.Fatalf("after stalled %d%% startup: mode=%v topOpen=%v drained=%v, want drain/true/false",
					tc.lossPct, b.mode, b.topOpen, b.drained)
			}
			// While draining startup's queue, both normal and app-limited packets
			// are uncounted so they do not pollute lossDown before the queue empties.
			if ph := b.phase(false); ph != phaseUncounted {
				t.Fatalf("undrained phase(false)=%d, want phaseUncounted (%d)", ph, phaseUncounted)
			}
			if ph := b.phase(true); ph != phaseUncounted {
				t.Fatalf("undrained phase(true)=%d, want phaseUncounted (%d)", ph, phaseUncounted)
			}
			// Inflight falls to drainTarget*lossFactor -> drained=true, stay in drain at 0.75x.
			prior := delivered
			delivered += pkt
			now = now.Add(10 * time.Millisecond)
			b.onAck(now, delivered, rateSample{rate: 2e6, priorDelivered: prior, rtt: 100 * time.Millisecond}, b.bdp()/2)
			if b.mode != bbrDrain || !b.drained || !b.topOpen || b.pacingGain != probeBWGains[1] {
				t.Fatalf("after drain emptied: mode=%v drained=%v topOpen=%v gain=%.2f", b.mode, b.drained, b.topOpen, b.pacingGain)
			}
			if ph := b.phase(false); ph != 0 {
				t.Fatalf("drained phase(false)=%d, want 0", ph)
			}
			if ph := b.phase(true); ph != 0 {
				t.Fatalf("drained phase(true)=%d, want 0", ph)
			}
			// Feed drain packets at the same random loss rate until foldFate triggers againOnLine.
			var acc float64
			p := float64(tc.lossPct) / 100.0
			for i := 0; i < lossRoundPackets+4 && b.topOpen; i++ {
				acc += p
				lost := acc >= 1
				if lost {
					acc--
				}
				b.onePacket(0, pkt, lost)
			}
			if b.mode != bbrStartup || b.filled || b.topOpen {
				t.Fatalf("random %d%% loss should restart startup: mode=%v filled=%v topOpen=%v knee=%.0f",
					tc.lossPct, b.mode, b.filled, b.topOpen, b.knee)
			}
			if b.knee != 0 {
				t.Fatalf("random %d%% loss set spurious knee=%.0f", tc.lossPct, b.knee)
			}
			wantLF := 1 / (1 - p)
			if got := b.lossFactor(); got < wantLF*0.85 || got > wantLF*1.15 {
				t.Fatalf("restarted startup lossFactor=%.3f, want ~%.3f", got, wantLF)
			}
			// pastLine now tests against measured lossDown: same random loss stays on line,
			// while a sharp policer jump above lossDown is caught.
			same := phaseFate{delivered: float64(100-tc.lossPct) * pkt, lost: float64(tc.lossPct) * pkt}
			if b.pastLine(same) {
				t.Fatalf("pastLine fired on steady %d%% random loss (lossDown=%.3f)", tc.lossPct, b.lossDown)
			}
			jump := phaseFate{delivered: 5 * pkt, lost: 95 * pkt}
			if !b.pastLine(jump) {
				t.Fatalf("pastLine missed 95%% overrun above lossDown=%.3f", b.lossDown)
			}
		})
	}
}

func TestAgainOnLinePolicerKneeCaught(t *testing.T) {
	const pkt = 1200
	b := newBBRSeeded(pkt, 11)
	now, delivered := time.Unix(3000, 0), uint64(0)
	// Below the policer: 2 rounds at 0% loss; then 3 rounds hitting a 9 MB/s policer
	// with 70% loss (first round ends burst at 40 MB/s, next two deliver 9 MB/s alike).
	rounds(b, &now, &delivered, 1, 10e6, 0)
	rounds(b, &now, &delivered, 1, 20e6, 0)
	rounds(b, &now, &delivered, 1, 40e6, 70)
	rounds(b, &now, &delivered, 3, 9e6, 70)
	if b.mode != bbrDrain || !b.filled || !b.topOpen {
		t.Fatalf("after policer overrun: mode=%v filled=%v topOpen=%v", b.mode, b.filled, b.topOpen)
	}
	if !near(b.bw.get(), 9e6) {
		t.Fatalf("overrun estimate=%.3g, want ~9e6", b.bw.get())
	}
	// Drain below BDP -> drained=true, collecting clean below-rate sample.
	prior := delivered
	delivered += pkt
	now = now.Add(10 * time.Millisecond)
	b.onAck(now, delivered, rateSample{rate: 9e6, priorDelivered: prior, rtt: 100 * time.Millisecond}, b.bdp()/2)
	if !b.drained || b.mode != bbrDrain {
		t.Fatalf("expected drained in bbrDrain, got mode=%v drained=%v", b.mode, b.drained)
	}
	// 32 clean packets below the policer rate -> Fisher test catches knee immediately.
	for i := 0; i < lossRoundPackets; i++ {
		b.onePacket(0, pkt, false)
	}
	if b.topOpen {
		t.Fatal("topOpen still set after lossRoundPackets settled")
	}
	if !b.filled || !near(b.knee, 9e6) {
		t.Fatalf("policer knee not locked: filled=%v knee=%.3g (want ~9e6)", b.filled, b.knee)
	}
	if b.lossDown != 0 {
		t.Fatalf("clean policer drain polluted lossDown=%.3f, want 0", b.lossDown)
	}
	// Next ACK transitions cleanly into ProbeBW with knee held.
	prior = delivered
	delivered += pkt
	now = now.Add(10 * time.Millisecond)
	b.onAck(now, delivered, rateSample{rate: 9e6, priorDelivered: prior, rtt: 100 * time.Millisecond}, b.bdp()/2)
	if b.mode != bbrProbeBW || !near(b.knee, 9e6) {
		t.Fatalf("after knee locked: mode=%v knee=%.3g, want probe-bw and ~9e6", b.mode, b.knee)
	}
}

func TestLossyQueueFilledStartupMeasuresLossDownBeforeProbeBW(t *testing.T) {
	const pkt = 1200
	b := newBBRSeeded(pkt, 19)
	now, delivered := time.Unix(3500, 0), uint64(0)
	b.minRTT, b.minAt = 100*time.Millisecond, now
	b.bw.update(1, 10e6)
	b.pathSampled = true
	b.nextRoundAt = 1
	b.topFate = phaseFate{delivered: 60 * pkt, lost: 40 * pkt}
	b.inflatedRound = startupQueueRounds
	b.filled = true
	// Transition startup -> drain (inflatedRound > 0 => topOpen is false).
	b.onAck(now, delivered, rateSample{rate: 10e6, rtt: 140 * time.Millisecond}, 2*b.bdp())
	if b.mode != bbrDrain || b.topOpen || b.drained {
		t.Fatalf("expected drain/topOpen=false/drained=false, got mode=%v topOpen=%v drained=%v", b.mode, b.topOpen, b.drained)
	}
	// Once drained, stays in drain at 0.75x until one clean lossDown sample settles.
	now = now.Add(100 * time.Millisecond)
	b.onAck(now, delivered, rateSample{rate: 10e6, rtt: 100 * time.Millisecond}, b.bdp()/2)
	if b.mode != bbrDrain || !b.drained || b.pacingGain != probeBWGains[1] {
		t.Fatalf("expected drained 0.75x sampling in bbrDrain, got mode=%v drained=%v gain=%.2f", b.mode, b.drained, b.pacingGain)
	}
	for i := 0; i < lossRoundPackets; i++ {
		b.onePacket(0, pkt, i%5 < 2) // 40% loss
	}
	if b.mode != bbrDrain || b.fateRuns != 1 || b.lossDown < 0.35 || b.lossDown > 0.45 {
		t.Fatalf("lossy queue-filled drain should measure lossDown without restarting startup: mode=%v fateRuns=%d lossDown=%.3f",
			b.mode, b.fateRuns, b.lossDown)
	}
	now = now.Add(10 * time.Millisecond)
	b.onAck(now, delivered, rateSample{rate: 10e6, rtt: 100 * time.Millisecond}, b.bdp()/2)
	if b.mode != bbrProbeBW || b.knee != 0 {
		t.Fatalf("expected ProbeBW with knee=0 and lossFactor>1, got mode=%v knee=%.0f lf=%.2f", b.mode, b.knee, b.lossFactor())
	}
}

func TestKeepCruiseMicroQueueAndDriftOnlyProbeRTT(t *testing.T) {
	const (
		ms  = time.Millisecond
		pkt = 1200
	)
	t.Run("clean_cruise_suppresses_spurious_10s_probeRTT", func(t *testing.T) {
		t0 := time.Unix(4000, 0)
		b := newBBRSeeded(pkt, 13)
		b.bw.update(1, 12.5e6) // 100 Mbps
		b.filled = true
		b.pathSampled = true
		b.enterProbeBW(t0)
		for i := 0; i < 16; i++ {
			b.gap(2 * ms)
		}
		if k := b.keep(); k < 2*ms || k > 4*ms {
			t.Fatalf("keep()=%v after steady 2ms gaps, want in [2ms, 4ms]", k)
		}
		var delivered uint64
		// Prime minRTT = 60ms at t0.
		delivered += pkt
		b.onAck(t0, delivered, rateSample{rate: 12.5e6, rtt: 60 * ms}, b.bdp())
		if b.minRTT != 60*ms {
			t.Fatalf("baseline minRTT=%v, want 60ms", b.minRTT)
		}
		// Cruise 15s (> minRTTWindow) with RTT = 61.5ms <= minRTT + keep().
		for el := 100 * ms; el <= 15*time.Second; el += 100 * ms {
			prior := delivered
			delivered += pkt
			b.onAck(t0.Add(el), delivered, rateSample{rate: 12.5e6, priorDelivered: prior, rtt: 61*ms + 500*time.Microsecond}, b.bdp())
			if b.mode == bbrProbeRTT {
				t.Fatalf("spurious ProbeRTT at %v during clean cruise (rtt=61.5ms <= minRTT 60ms + keep %v)", el, b.keep())
			}
		}
		if b.minRTT != 60*ms {
			t.Fatalf("minRTT drifted to %v during clean cruise, want 60ms", b.minRTT)
		}
	})

	t.Run("standing_queue_above_keep_still_triggers_probeRTT", func(t *testing.T) {
		t0 := time.Unix(4100, 0)
		b := newBBRSeeded(pkt, 17)
		b.bw.update(1, 12.5e6)
		b.filled = true
		b.pathSampled = true
		b.enterProbeBW(t0)
		for i := 0; i < 16; i++ {
			b.gap(2 * ms) // keep() ~ 2ms
		}
		var delivered uint64
		delivered += pkt
		b.onAck(t0, delivered, rateSample{rate: 12.5e6, rtt: 60 * ms, out: 60 * ms, fwdQueue: 0, useFwdOWD: true}, b.bdp())

		// Even with fwdQueue == 0 (simulating an absorbed forward queue or reverse shift),
		// total rs.rtt = 75ms > minRTT + keep() MUST still trigger ProbeRTT after 10s.
		triggered := false
		for el := 100 * ms; el <= 12*time.Second; el += 100 * ms {
			prior := delivered
			delivered += pkt
			b.onAck(t0.Add(el), delivered, rateSample{
				rate: 12.5e6, priorDelivered: prior,
				rtt: 75 * ms, out: 60 * ms, fwdQueue: 0, useFwdOWD: true,
			}, b.bdp())
			if b.mode == bbrProbeRTT {
				triggered = true
				break
			}
		}
		if !triggered {
			t.Fatalf("ProbeRTT did not trigger with total rtt=75ms > minRTT 60ms + keep %v", b.keep())
		}
	})

	t.Run("gain_micro_queue_only_on_queueing_path_without_knee", func(t *testing.T) {
		b := probing(12.5e6)
		b.minRTT = 60 * ms
		b.pacingGain = 1
		for i := 0; i < 16; i++ {
			b.gap(3 * ms)
		}
		b.qLast = 0
		if g := b.gain(); g != 1 {
			t.Fatalf("non-queueing path gain=%.4f, want 1", g)
		}
		b.queues = true
		if g := b.gain(); g <= 1.04 || g > 1.25 {
			t.Fatalf("queueing path with qLast=0: gain=%.4f, want >1.04 and <=1.25", g)
		}
		b.qLast = b.keep()
		if g := b.gain(); g != 1 {
			t.Fatalf("queueing path with qLast==keep: gain=%.4f, want 1", g)
		}
		b.qLast = 0
		b.knee = 10e6
		if g := b.gain(); g != 1 {
			t.Fatalf("knee-held policer path: gain=%.4f, want 1", g)
		}
	})

	t.Run("conn_pacing_hold_feeds_bbr_gap", func(t *testing.T) {
		c := newConn(Config{Client: true, Send: func([]byte) error { return nil }, MaxPacket: func() int { return 1300 }})
		s, err := c.Open("x:1")
		if err != nil {
			t.Fatal(err)
		}
		s.openSent = true
		s.sendQ.push(make([]byte, 64<<10))
		t0 := time.Now()
		c.nextSend = t0.Add(10 * ms)
		c.sendAll(t0)
		if c.heldAt.IsZero() {
			t.Fatal("expected heldAt to be set when pacing holds back sendable data")
		}
		c.sendAll(t0.Add(12 * ms))
		if k := c.cc.keep(); k < 12*ms {
			t.Fatalf("keep()=%v after 12ms pacing hold, want >= 12ms", k)
		}
		// When the remaining backlog is drained, heldAt clears so idle spells
		// are never misattributed as pacing gaps.
		s.sendQ = byteQueue{}
		c.sendAll(t0.Add(15 * ms))
		if !c.heldAt.IsZero() {
			t.Fatal("expected heldAt to clear when no sendable data remains")
		}
	})

	t.Run("heldAt_cleared_across_disconnect_and_probe", func(t *testing.T) {
		curMTU := 1300
		c := newConn(Config{
			Client:    true,
			Send:      func([]byte) error { return nil },
			MaxPacket: func() int { return curMTU },
		})
		s, err := c.Open("x:1")
		if err != nil {
			t.Fatal(err)
		}
		s.openSent = true
		s.sendQ.push(make([]byte, 128<<10))
		t0 := time.Now()

		// 1. 10ms pacing wait -> MaxPacket=0 for 2s -> recover: heldAt must be
		// cleared on disconnect so keep() does NOT inflate to ~4s and mask RTT drift.
		c.nextSend = t0.Add(10 * ms)
		c.sendAll(t0)
		if c.heldAt.IsZero() {
			t.Fatal("expected heldAt set during initial pacing wait")
		}
		curMTU = 0
		c.sendAll(t0.Add(5 * ms))
		if !c.heldAt.IsZero() {
			t.Fatal("expected heldAt cleared when MaxPacket < minPacketBytes")
		}
		curMTU = 1300
		c.nextSend = t0.Add(2 * time.Second)
		c.sendAll(t0.Add(2 * time.Second))
		if k := c.cc.keep(); k != 0 {
			t.Fatalf("disconnect gap leaked into keep()=%v, want 0", k)
		}
		// With 60ms minRTT baseline and uninflated keep()==0, an un-appLimited
		// 100ms RTT sample at 11s MUST still trigger ProbeRTT.
		b := c.cc
		b.bw.update(1, 12.5e6)
		b.filled = true
		b.pathSampled = true
		b.enterProbeBW(t0)
		b.onAck(t0, pkt, rateSample{rate: 12.5e6, rtt: 60 * ms}, b.bdp())
		b.onAck(t0.Add(11*time.Second), 2*pkt, rateSample{rate: 12.5e6, priorDelivered: pkt, rtt: 100 * ms}, b.bdp())
		if b.mode != bbrProbeRTT {
			t.Fatalf("expected ProbeRTT at 11s with 100ms RTT vs 60ms baseline (keep=%v), got mode=%v", b.keep(), b.mode)
		}

		// 2. PTO probe bypassing pacing must discard stale heldAt without feeding
		// the stale hold duration into bbr.gap().
		c2 := newConn(Config{Client: true, Send: func([]byte) error { return nil }, MaxPacket: func() int { return 1300 }})
		s2, _ := c2.Open("x:2")
		s2.openSent = true
		s2.sendQ.push(make([]byte, 64<<10))
		c2.nextSend = t0.Add(10 * ms)
		c2.sendAll(t0)
		if c2.heldAt.IsZero() {
			t.Fatal("expected heldAt set before PTO probe")
		}
		c2.probesDue = 1
		c2.nextSend = t0.Add(2 * time.Second) // pacing still far in future so only probe sends
		c2.sendAll(t0.Add(500 * ms))
		if c2.cc.keep() != 0 {
			t.Fatalf("PTO probe leaked stale heldAt into keep=%v, want 0", c2.cc.keep())
		}
		if c2.heldAt.Equal(t0) {
			t.Fatal("PTO probe did not discard pre-probe heldAt")
		}

		// 3. Peer-window-blocked !sent exit clears heldAt.
		c3 := newConn(Config{Client: true, Send: func([]byte) error { return nil }, MaxPacket: func() int { return 1300 }})
		s3, _ := c3.Open("x:3")
		s3.openSent = true
		s3.sendQ.push(make([]byte, 4096))
		c3.heldAt = t0
		c3.connSent = c3.connPeerMax // peer window closed -> sendPacket returns !sent
		c3.nextSend = t0
		c3.sendAll(t0.Add(200 * ms))
		if !c3.heldAt.IsZero() || c3.cc.keep() != 0 {
			t.Fatalf("!sent exit leaked heldAt: heldAt=%v keep=%v", c3.heldAt, c3.cc.keep())
		}

		// 4. Standalone report exit (!eliciting && !wantSendAt) clears heldAt.
		c4 := newConn(Config{Client: true, Send: func([]byte) error { return nil }, MaxPacket: func() int { return 1300 }})
		c4.arr.add(1, 100, t0, true)
		c4.ackNow = true
		c4.heldAt = t0
		c4.nextSend = t0
		c4.sendAll(t0.Add(200 * ms))
		if !c4.heldAt.IsZero() || c4.cc.keep() != 0 {
			t.Fatalf("report-only exit leaked heldAt: heldAt=%v keep=%v", c4.heldAt, c4.cc.keep())
		}
	})

	t.Run("skipped_probe_queue_does_not_pollute_next_cruise", func(t *testing.T) {
		t0 := time.Unix(4200, 0)
		b := newBBRSeeded(pkt, 29)
		b.bw.update(1, 12.5e6)
		b.minRTT, b.minAt = 60*ms, t0
		b.filled = true
		b.pathSampled = true
		b.mode, b.cwndGain = bbrProbeBW, 2
		for i := 0; i < 16; i++ {
			b.gap(2 * ms) // keep() == 2ms
		}
		// Force a skipped probe cycle (fruitless=1 skips odd cycles).
		b.fruitless = 1
		b.cycles = 0
		b.cycleIdx = 7
		b.pacingGain = 1
		b.cycleAt = t0

		var delivered uint64
		now := t0
		stepAck := func(dt, rtt time.Duration, inflight int) {
			now = now.Add(dt)
			prior := delivered
			delivered += pkt
			b.onAck(now, delivered, rateSample{rate: 12.5e6, priorDelivered: prior, rtt: rtt}, inflight)
		}

		// Advance into cycle 1 (odd -> skip == true, cycleIdx == 0): feed 20ms queue
		// during skipped probe/drain windows (cycleIdx 0 and 1).
		stepAck(70*ms, 60*ms, b.bdp())
		if !b.skip || b.cycleIdx != 0 {
			t.Fatalf("expected skipped cycle at idx 0, got skip=%v idx=%d", b.skip, b.cycleIdx)
		}
		stepAck(10*ms, 80*ms, b.bdp()) // +20ms queue during skipped cycleIdx 0
		if b.qProbe != 20*ms {
			t.Fatalf("expected qProbe=20ms during skipped cycle, got %v", b.qProbe)
		}
		// Walk through the rest of skipped cycle 1 (idx 1..7) -> queues must stay false.
		for b.cycleIdx != 7 {
			stepAck(70*ms, 60*ms, b.bdp())
		}
		if b.queues {
			t.Fatal("skipped cycle unexpectedly set queues=true")
		}

		// Advance into cycle 2 (even -> skip == false, cycleIdx == 0): beginCycle
		// must reset qProbe=0 so a clean 0ms probe/drain leaves queues=false.
		stepAck(70*ms, 60*ms, b.bdp())
		if b.skip || b.cycleIdx != 0 || b.qProbe != 0 {
			t.Fatalf("real cycle start: skip=%v idx=%d qProbe=%v, want false/0/0", b.skip, b.cycleIdx, b.qProbe)
		}
		// Clean 0ms queue through probe (idx 0 -> 1) and drain (idx 1 -> 2).
		stepAck(70*ms, 60*ms, b.bdpGain(1.25))
		if b.cycleIdx != 1 {
			t.Fatalf("expected drain idx 1, got %d", b.cycleIdx)
		}
		stepAck(70*ms, 60*ms, b.bdp()/2)
		if b.cycleIdx != 2 {
			t.Fatalf("expected cruise idx 2, got %d", b.cycleIdx)
		}
		if b.queues {
			t.Fatal("stale skipped-cycle qProbe polluted queues=true on clean real probe")
		}
		if g := b.gain(); g != 1 {
			t.Fatalf("cruise gain()=%.4f after clean real probe, want 1.0", g)
		}

		// ProbeRTT interrupting a 20ms-queue probe must also clear qProbe on re-entry.
		b.qProbe = 20 * ms
		b.enterProbeBW(now)
		if b.qProbe != 0 {
			t.Fatalf("enterProbeBW did not clear qProbe=%v", b.qProbe)
		}
	})
}

// Regression test (P1-1): app-limited or control packets sent while bbrDrain
// has not yet emptied startup's queue (drained=false) must stay phaseUncounted
// and never populate phase 0 lossDown or trigger premature Startup restart.
func TestUndrainedAppLimitedDoesNotRestartStartup(t *testing.T) {
	const (
		bw  = 3e6 // 3 MB/s
		rtt = 100 * time.Millisecond
		mss = 1200
	)
	c := newConn(Config{
		Client:    true,
		MaxPacket: func() int { return 1300 },
		Send:      func([]byte) error { return nil },
	})
	now := time.Unix(5000, 0)
	b := c.cc
	b.mss = mss
	b.bw.reset(1, bw)
	b.minRTT, b.minAt = rtt, now
	b.pathSampled = true
	b.filled = true
	b.topFate = phaseFate{delivered: 75 * mss, lost: 25 * mss}
	b.startFate = b.topFate
	b.mode, b.pacingGain, b.cwndGain = bbrDrain, 1/bbrHighGain, bbrHighGain
	b.topOpen = true
	b.drained = false

	// Seed 364,739 B already in flight above drainTarget (300,000 B) before sending
	// a ~53 KB app-limited burst while still undrained.
	const baseInflight = 364_739
	c.unacked = append(c.unacked, &sentPacket{
		pn: 1, at: now, size: baseInflight, phase: phaseUncounted,
	})
	c.pn = 1
	c.listed = baseInflight
	c.inflight = baseInflight

	// Force appLimitedUntil so sendAll marks the burst appLimited=true.
	c.appLimitedUntil = 1 << 30
	s, err := c.Open("drain-app-lim")
	if err != nil {
		t.Fatal(err)
	}
	s.openSent = true
	const burstBytes = 53_038
	s.sendQ.push(make([]byte, burstBytes))
	c.cc.cwndGain = 3 // allow sending the app-limited burst while still above BDP
	for step := 0; step < 64 && s.sendQ.len() > 0; step++ {
		c.nextSend = now
		c.sendAll(now)
		now = now.Add(time.Millisecond)
	}
	if len(c.unacked) <= 1 {
		t.Fatalf("expected app-limited burst sent in drain, got unacked=%d", len(c.unacked))
	}

	// Verify every packet sent while undrained was tagged phaseUncounted (not phase 0).
	for _, p := range c.unacked[1:] {
		if !p.appLimited {
			t.Fatalf("expected burst packet pn=%d to be appLimited=true", p.pn)
		}
		if p.phase != phaseUncounted {
			t.Fatalf("undrained app-limited packet pn=%d got phase=%d, want phaseUncounted (%d)", p.pn, p.phase, phaseUncounted)
		}
	}

	// Keep one trailing packet in flight above 300,000 B so Drain stays undrained,
	// and settle the burst via onTally with 25% loss (3/4 of burst bytes arrived).
	lastBurstPN := c.pn
	var burstWire uint64
	for _, p := range c.unacked[1:] {
		burstWire += uint64(p.size)
	}
	c.pn++
	tailPN := c.pn
	c.unacked = append(c.unacked, &sentPacket{pn: tailPN, at: now, size: baseInflight, phase: phaseUncounted})
	c.listed += baseInflight
	c.inflight += baseInflight

	arrivedBytes := burstWire * 3 / 4
	c.onTally(&tally{
		largest: lastBurstPN,
		settled: lastBurstPN + 1,
		next:    lastBurstPN + 1,
		bytes:   arrivedBytes,
	}, now.Add(rtt))

	if b.drained {
		t.Fatalf("expected drained=false while inflight=%d > drainTarget=%d", c.inflight, b.drainTarget())
	}
	if b.fateRuns != 0 {
		t.Fatalf("undrained app-limited burst bumped fateRuns=%d, want 0", b.fateRuns)
	}
	if b.mode != bbrDrain || !b.topOpen {
		t.Fatalf("undrained app-limited burst prematurely exited Drain: mode=%v topOpen=%v lossFactor=%.3f",
			b.mode, b.topOpen, b.lossFactor())
	}
	if lf := b.lossFactor(); lf != 1 {
		t.Fatalf("undrained app-limited burst inflated lossFactor=%.3f, want 1.0", lf)
	}
}
