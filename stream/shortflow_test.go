// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"context"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Wave 6C: A tiny cold-start stripe (k <= 4, size <= small) on unseen loss
// escalates PTO #1/#2 poke to 8 so dropping the original OPEN and the first 4
// repairs still lets repairs #5 and #6 rebuild and open the stream before
// PTO #2. Non-tiny stripes and dead-link PTO #3+ stay at minimal 2*f probes.
func TestColdStartTinyStripePTOPoke(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode FECMode
		f    int
	}{
		{"auto_F1", FECAuto, 1},
		{"half_F2", FECHalf, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Unit check of stripeProbe poke rules.
			c := newConn(Config{Client: true, FECMode: tc.mode, TailRepair: true})
			mkTiny := func(pn uint64, k, sz int) *stripe {
				ms := make([]*sentPacket, k)
				for i := range ms {
					ms[i] = &sentPacket{pn: pn + uint64(i), b: make([]byte, sz/k)}
				}
				return &stripe{
					first: pn, span: uint64(k - 1), k: k, size: sz, maxOwn: sz / k,
					members: ms, must: k, fly: k, closed: true, symPerPkt: tc.f, profileFrozen: true,
				}
			}

			// Unseen loss (seen == 0): tiny stripe escalates on PTO #1 and #2, reverts on PTO #3.
			for _, pto := range []struct {
				count int
				want  int
			}{
				{1, 8},
				{2, 8},
				{3, 2 * tc.f},
			} {
				s := mkTiny(1, 1, 32)
				c.stripes = []*stripe{s}
				c.supply = nil
				c.ptoCount = pto.count
				c.loss = lossShare{}
				if got := c.stripeProbe(time.Now(), 2, 1300); got != s {
					t.Fatalf("pto#%d: stripeProbe returned %v, want tiny stripe", pto.count, got)
				}
				if s.poke != pto.want {
					t.Fatalf("pto#%d tiny cold-start: poke=%d, want %d", pto.count, s.poke, pto.want)
				}
			}

			// Non-tiny stripe (size > small or k > 4) MUST NOT escalate on unseen loss.
			for _, s := range []*stripe{mkTiny(1, 1, small+1), mkTiny(1, 5, 200)} {
				c.stripes = []*stripe{s}
				c.supply = nil
				c.ptoCount = 1
				c.loss = lossShare{}
				c.stripeProbe(time.Now(), 2, 1300)
				if s.poke != 2*tc.f {
					t.Fatalf("non-tiny (k=%d size=%d) cold-start: poke=%d, want %d", s.k, s.size, s.poke, 2*tc.f)
				}
			}

			// Known 70% loss (seen > 0): tiny stripe raises maxPoke to 16*f; bulk stays capped at 8*f.
			c.loss = lossShare{share: 0.70, seen: lossSpan}
			c.ptoCount = 1
			tiny := mkTiny(1, 1, 32)
			c.stripes = []*stripe{tiny}
			c.supply = nil
			c.stripeProbe(time.Now(), 2, 1300)
			if tiny.poke <= 8*tc.f || tiny.poke > 16*tc.f {
				t.Fatalf("70%% loss tiny stripe poke=%d, want in (%d, %d]", tiny.poke, 8*tc.f, 16*tc.f)
			}
			bulkSt := mkTiny(10, 1, small+100)
			c.stripes = []*stripe{bulkSt}
			c.supply = nil
			c.stripeProbe(time.Now(), 2, 1300)
			if bulkSt.poke != 8*tc.f {
				t.Fatalf("70%% loss non-tiny stripe poke=%d, want %d", bulkSt.poke, 8*tc.f)
			}

			// End-to-end deterministic drop: drop original OPEN + first 4 PTO #1
			// repairs, let repairs #5 and #6 arrive -> peer MUST Accept before PTO #2.
			var dropped atomic.Int32
			cl, sv, up, _ := pair(t, pathSpec{delay: 10 * time.Millisecond}, func(cfg *Config) {
				cfg.FECMode = tc.mode
				cfg.TailRepair = true
				cfg.InitialRTT = 60 * time.Millisecond
			})
			up.mu.Lock()
			up.drop = func(p []byte) bool {
				return dropped.Add(1) <= 5 // original OPEN (1) + first 4 PTO#1 repairs
			}
			up.mu.Unlock()

			s, err := cl.Open("cold:70")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			// PTO #1 fires at ~185ms (60 + 4*30 + 5); PTO #2 would fire at ~555ms.
			ctx, cancel := context.WithTimeout(context.Background(), 450*time.Millisecond)
			defer cancel()
			acc, err := sv.Accept(ctx)
			if err != nil {
				t.Fatalf("peer did not accept before PTO #2 (dropped=%d, cl.PTOs=%d): %v", dropped.Load(), cl.Stats().PTOs, err)
			}
			_ = acc.Close()
			if ptos := cl.Stats().PTOs; ptos != 1 {
				t.Fatalf("expected exactly 1 PTO before accept, got %d", ptos)
			}
		})
	}
}

// Wave 6C: repFlyLimitFor leaves bulk stripes untouched at all loss rates and
// leaves tiny stripes untouched at loss <= 50%, while allowing tiny control
// stripes (k <= 4, size <= small) at > 50% loss to reach certain (99.9%).
func TestTinyStripeHighLossFlyCap(t *testing.T) {
	c := newConn(Config{Client: true, TailRepair: true})
	mk := func(f, k, sz int) *stripe {
		return &stripe{
			first: 1, k: k, size: sz, maxOwn: sz / k,
			members: make([]*sentPacket, k), symPerPkt: f,
		}
	}
	for _, f := range []int{1, 2} {
		tiny := mk(f, 1, 40)
		tiny4 := mk(f, 4, small)
		bigK := mk(f, 5, 250)
		bigSz := mk(f, 1, 1200)
		bulk256 := mk(f, 256, 256*1200)

		for _, p := range []float64{0, 0.20, 0.40, 0.50} {
			for _, s := range []*stripe{tiny, tiny4, bigK, bigSz, bulk256} {
				if got, base := s.repFlyLimitFor(p), s.repFlyLimit(); got != base {
					t.Fatalf("f=%d p=%.2f k=%d sz=%d: repFlyLimitFor=%d != base %d", f, p, s.k, s.size, got, base)
				}
			}
		}
		for _, p := range []float64{0.60, 0.70} {
			// Bulk / non-tiny stripes MUST NEVER exceed base repFlyLimit().
			for _, s := range []*stripe{bigK, bigSz, bulk256} {
				if got, base := s.repFlyLimitFor(p), s.repFlyLimit(); got != base {
					t.Fatalf("f=%d p=%.2f non-tiny k=%d sz=%d: cap raised %d -> %d", f, p, s.k, s.size, base, got)
				}
			}
			// Tiny stripe at 70% loss must have enough headroom to hit certain (99.9%).
			lim := tiny.repFlyLimitFor(p)
			if lim <= tiny.repFlyLimit() {
				t.Fatalf("f=%d p=%.2f tiny stripe cap not raised: %d", f, p, lim)
			}
			want := c.coveredTargetF(p, f, 0, 1, certain, lim)
			if got := coveredF(p, f, 0, 1, want); got < certain {
				t.Fatalf("f=%d p=%.2f tiny k=1 with cap %d only achieved %.4f < %.4f", f, p, lim, got, certain)
			}
		}
	}
}

// Wave 6D: A newly writable short-flow stream gets priority in Conn.fill,
// stays unmixed with bulk frames, closes an open bulk stripe into its own
// isolated short stripe, and flushes proactive short repairs ahead of
// speculative ahead-of-loss bulk repairs. Single-stream transfers never
// activate short preemption.
func TestShortFlowPriorityAndIsolation(t *testing.T) {
	var sent [][]byte
	c := newConn(Config{
		Client: true, TailRepair: true, FECMode: FECFull,
		Send: func(p []byte) error { sent = append(sent, append([]byte(nil), p...)); return nil },
	})
	c.loss = lossShare{share: 0.20, seen: lossSpan}
	now := time.Now()

	// Single stream alone (even below shortFlowBytes) must NOT trigger short preemption.
	bulk, _ := c.Open("bulk")
	bulk.mu.Lock()
	bulk.sendQ.push(make([]byte, 128<<10))
	bulk.mu.Unlock()
	c.queueWindowUpdates(now)
	if c.shortPreemptActive() {
		t.Fatal("single-stream connection unexpectedly activated shortPreemptActive")
	}

	// Advance bulk past shortFlowBytes and open a bulk stripe with 20 packets.
	for i := 0; i < 20; i++ {
		c.queueWindowUpdates(now)
		ok, _ := c.sendPacket(now, 1300, true, false)
		if !ok {
			t.Fatalf("bulk warmup packet %d failed", i)
		}
	}
	if c.open == nil || c.open.short {
		t.Fatalf("expected open non-short bulk stripe, got %+v", c.open)
	}
	bulkStripe := c.open

	// Now open a 1 KiB RPC stream while bulk is saturated.
	rpc, _ := c.Open("rpc")
	rpc.mu.Lock()
	rpc.sendQ.push(make([]byte, 1024))
	rpc.writeClosed = true
	rpc.mu.Unlock()

	c.queueWindowUpdates(now)
	if !c.shortPreemptActive() {
		t.Fatal("expected shortPreemptActive=true when RPC competes with bulk")
	}

	sent = sent[:0]
	ok, _ := c.sendPacket(now, 1300, true, false)
	if !ok || len(sent) != 1 {
		t.Fatalf("expected 1 RPC packet, got ok=%v len=%d", ok, len(sent))
	}
	_, _, fs, err := parsePacket(sent[0])
	if err != nil {
		t.Fatal(err)
	}
	sawRPC := false
	for _, f := range fs {
		if f.typ == fStream && f.id == bulk.id {
			t.Fatalf("bulk stream frames mixed into short-flow RPC packet: %+v", fs)
		}
		if f.typ == fStream && f.id == rpc.id {
			sawRPC = true
		}
	}
	if !sawRPC {
		t.Fatalf("RPC stream did not preempt bulk in Conn.fill: %+v", fs)
	}
	if !bulkStripe.closed {
		t.Fatal("open bulk stripe was not closed before starting isolated RPC stripe")
	}
	if c.open == nil || !c.open.short || c.open.k != 1 {
		t.Fatalf("expected isolated k=1 short stripe open, got %+v", c.open)
	}
	rpcStripe := c.open

	// Next packet must immediately close the finished RPC stripe with certain
	// confidence and emit RPC's proactive repair BEFORE bulkStripe's speculative repairs.
	sent = sent[:0]
	ok, _ = c.sendPacket(now, 1300, true, false)
	if !ok || !rpcStripe.closed || rpcStripe.aim != certain {
		t.Fatalf("expected RPC stripe closed with aim=%.3f, got ok=%v closed=%v aim=%.3f", certain, ok, rpcStripe.closed, rpcStripe.aim)
	}
	_, _, fs, err = parsePacket(sent[0])
	if err != nil || len(fs) != 1 || fs[0].typ != fRepairFull || fs[0].off != rpcStripe.first {
		t.Fatalf("expected proactive repair for RPC stripe %d first, got %+v (err=%v)", rpcStripe.first, fs, err)
	}
}

// Wave 6D: Rescue repairs for an incomplete stripe (!ahead, missing > 0, or
// poke > 0) MUST always go before short-flow preemption so the oldest
// incomplete stripe is never starved.
func TestShortFlowNeverStarvesRescueRepairs(t *testing.T) {
	c := newConn(Config{Client: true, TailRepair: true, FECMode: FECFull})
	c.loss = lossShare{share: 0.20, seen: lossSpan}
	now := time.Now()

	mkMembers := func(first uint64, k int) []*sentPacket {
		ms := make([]*sentPacket, k)
		for i := range ms {
			ms[i] = &sentPacket{pn: first + uint64(i)}
		}
		return ms
	}
	// Older incomplete stripe needing rescue repairs (missing = 5, ahead = false).
	rescue := &stripe{
		first: 10, span: 63, k: 64, size: 64 * 1200, maxOwn: 1200,
		members: mkMembers(10, 64), must: 64, fly: 0, got: 59,
		closed: true, aim: sure, ahead: false, symPerPkt: 1, profileFrozen: true,
	}
	// Newer bulk stripe with only speculative ahead-of-loss repairs (missing = 0, ahead = true).
	specBulk := &stripe{
		first: 100, span: 63, k: 64, size: 64 * 1200, maxOwn: 1200,
		members: mkMembers(100, 64), must: 64, fly: 64, got: 0,
		closed: true, aim: bulk, ahead: true, symPerPkt: 1, profileFrozen: true,
	}
	c.stripeQueue(rescue)
	c.stripeQueue(specBulk)
	c.shortWaiting = true
	c.bulkWaiting = true

	// Rescue stripe MUST win over short-flow preemption.
	if got := c.stripeOwingFor(now, 4, 1300, false); got != rescue {
		t.Fatalf("stripeOwingFor returned %v, want rescue stripe %d first", got, rescue.first)
	}

	// Once rescue is done, speculative bulk repair yields to short-flow data (returns nil).
	c.stripeDone(rescue)
	if got := c.stripeOwingFor(now, 4, 1300, false); got != nil {
		t.Fatalf("expected nil (yield to short flow) when only speculative bulk repairs remain, got stripe %d", got.first)
	}

	// Once short-flow finishes, speculative bulk repairs resume immediately.
	c.shortWaiting = false
	if got := c.stripeOwingFor(now, 4, 1300, false); got != specBulk {
		t.Fatalf("expected speculative bulk stripe %d after short flow finished, got %v", specBulk.first, got)
	}
}

// Wave 6D: A flood of simultaneous new short streams cannot starve a bulk
// stream thanks to shortFlowBurst / shortHold fairness bounds.
func TestShortFlowFloodDoesNotStarveBulk(t *testing.T) {
	var sent [][]byte
	c := newConn(Config{
		Client: true, TailRepair: false, FECMode: FECFull,
		Send: func(p []byte) error { sent = append(sent, append([]byte(nil), p...)); return nil },
	})
	now := time.Now()

	bulk, _ := c.Open("bulk")
	bulk.mu.Lock()
	bulk.openSent = true
	bulk.sendNext = 64 << 10
	bulk.sendQ.push(make([]byte, 512<<10))
	bulk.mu.Unlock()

	// 8 short streams each queueing 16 KiB (= 128 KiB > 100 packets) would
	// give bulk 0 bytes for the first 100 packets without shortFlowBurst/shortHold.
	for i := 0; i < 8; i++ {
		st, _ := c.Open("flood")
		st.mu.Lock()
		st.sendQ.push(make([]byte, shortFlowBytes))
		st.writeClosed = true
		st.mu.Unlock()
	}

	var bulkBytes, shortBytes uint64
	sawHold := false
	for i := 0; i < 120; i++ {
		c.queueWindowUpdates(now)
		sent = sent[:0]
		ok, _ := c.sendPacket(now, 1300, true, false)
		if !ok {
			t.Fatalf("packet %d failed to send", i)
		}
		if c.shortHold > 0 {
			sawHold = true
		}
		_, _, fs, err := parsePacket(sent[0])
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fs {
			if f.typ == fStream {
				if f.id == bulk.id {
					bulkBytes += uint64(len(f.data))
				} else {
					shortBytes += uint64(len(f.data))
				}
			}
		}
	}
	if !sawHold {
		t.Fatal("shortHold cooldown never activated under short-flow flood")
	}
	if bulkBytes == 0 || shortBytes < 50<<10 {
		t.Fatalf("unfair split under short-flow flood: bulkBytes=%d shortBytes=%d", bulkBytes, shortBytes)
	}
}

// Combined Wave 6A + Wave 6C/6D integration test: bidirectional saturated bulk
// upload and download with primed minRTT and +80ms asymmetric reverse delay
// plus concurrent 1 KiB interactive RPC probes. Verifies receiver-clock OWD
// prevents upload collapse while short-flow priority keeps interactive RPCs
// responsive without invalid OWD samples or bulk starvation.
func TestCombinedFwdOWDAndShortFlowBidir(t *testing.T) {
	timed(t, 1, func() string {
		const rateMbps = 100.0
		up := newBidirSimLink(rateMbps, 30*time.Millisecond, 0.20, 80*time.Millisecond, false, 601)
		down := newBidirSimLink(rateMbps, 30*time.Millisecond, 0.20, 80*time.Millisecond, false, 602)
		defer func() { up.close(); down.close() }()

		makeCfg := func(client bool, l *bidirSimLink, seed int64) Config {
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
				UseFwdOWD:    true,
				RandSeed:     seed,
			}
		}
		cl, sv := New(makeCfg(true, up, 6011)), New(makeCfg(false, down, 6012))
		up.deliver, down.deliver = sv.Receive, cl.Receive
		defer func() { cl.Close(); sv.Close() }()

		rpcPayload := make([]byte, 1024)
		for i := range rpcPayload {
			rpcPayload[i] = byte(i)
		}
		var upRx, downRx atomic.Int64
		stop := make(chan struct{})
		var wg sync.WaitGroup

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
						buf := make([]byte, 2048)
						_, _ = s.Read(buf)
						return
					case "rpc":
						var req [1]byte
						if _, err := io.ReadFull(s, req[:]); err != nil {
							return
						}
						_, _ = s.Write(rpcPayload)
						_ = s.CloseWrite()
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

		// Prime baseline 60ms minRTT before injecting +80ms reverse delay.
		ps, err := cl.Open("prime")
		if err != nil {
			return err.Error()
		}
		_, _ = ps.Write(make([]byte, 1024))
		_ = ps.CloseWrite()
		time.Sleep(250 * time.Millisecond)
		_ = ps.Close()

		down.mu.Lock()
		down.delay += 80 * time.Millisecond
		down.mu.Unlock()

		// Start saturated reverse download first, then saturated forward upload.
		dlStream, err := cl.Open("dl")
		if err != nil {
			return err.Error()
		}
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
		time.Sleep(800 * time.Millisecond)

		ulStream, err := cl.Open("ul")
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
				if _, err := ulStream.Write(buf); err != nil {
					return
				}
			}
		}()

		// Warmup bulk transfer, then measure bulk + concurrent 1 KiB RPC probes.
		time.Sleep(1200 * time.Millisecond)
		t0 := time.Now()
		u0, d0 := upRx.Load(), downRx.Load()
		cl0 := cl.Stats()

		var (
			rpcMu   sync.Mutex
			rpcLats []time.Duration
			rpcDone = make(chan struct{})
		)
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, len(rpcPayload))
			for {
				select {
				case <-rpcDone:
					return
				default:
				}
				start := time.Now()
				s, err := cl.Open("rpc")
				if err != nil {
					return
				}
				if _, err := s.Write([]byte{1}); err != nil {
					_ = s.Close()
					return
				}
				_ = s.CloseWrite()
				_, err = io.ReadFull(s, buf)
				_ = s.Close()
				if err != nil {
					return
				}
				lat := time.Since(start)
				rpcMu.Lock()
				rpcLats = append(rpcLats, lat)
				rpcMu.Unlock()
				timer := time.NewTimer(50 * time.Millisecond)
				select {
				case <-rpcDone:
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}()

		time.Sleep(2200 * time.Millisecond)
		wall := time.Since(t0)
		u1, d1 := upRx.Load(), downRx.Load()
		cl1 := cl.Stats()

		close(rpcDone)
		close(stop)
		cl.Close()
		sv.Close()
		wg.Wait()

		upMbps := float64(u1-u0) * 8 / wall.Seconds() / 1e6
		downMbps := float64(d1-d0) * 8 / wall.Seconds() / 1e6
		rpcMu.Lock()
		lats := slices.Clone(rpcLats)
		rpcMu.Unlock()
		slices.Sort(lats)

		var p50, p95 time.Duration
		if len(lats) > 0 {
			p50 = lats[(len(lats)-1)/2]
			p95 = lats[(len(lats)-1)*95/100]
		}
		owdSamples := cl1.FwdQueueSamples - cl0.FwdQueueSamples
		owdInvalid := cl1.FwdQueueInvalid - cl0.FwdQueueInvalid
		t.Logf("combined bidir +80ms rev + 1K RPC: up=%.1f Mbps down=%.1f Mbps | RPC n=%d p50=%v p95=%v | FwdQ(p50=%v n=%d invalid=%d) RecvBW=%.1fM",
			upMbps, downMbps, len(lats), p50.Round(time.Millisecond), p95.Round(time.Millisecond),
			cl1.FwdQueueP50.Round(time.Millisecond), owdSamples, owdInvalid, cl1.RecvRate*8/1e6)

		if owdSamples < 20 || owdInvalid > 0 || cl1.RecvRate <= 0 {
			return "Wave 6A OWD telemetry unhealthy during combined bidir+RPC run"
		}
		minMbps := 45.0
		if underRace {
			minMbps = 25.0
		}
		if upMbps < minMbps {
			return "upload collapsed under +80ms reverse delay + concurrent RPCs"
		}
		if downMbps < minMbps {
			return "download degraded under combined bidir + concurrent RPCs"
		}
		minRPC := 6
		if underRace {
			minRPC = 4
		}
		if len(lats) < minRPC {
			return "too few concurrent interactive RPCs completed"
		}
		maxP95 := 750 * time.Millisecond
		if underRace {
			maxP95 = 1200 * time.Millisecond
		}
		if p95 > maxP95 {
			return "interactive RPC P95 too high under combined bidir +80ms rev: " + p95.String()
		}
		return ""
	})
}

// Regression test for tail-stripe 2*cwnd window leak: when c.inflight >= cwnd
// and a tail stripe is in c.supply (including right after sending its final
// wanted repair before pruning, or when MTU-blocked), ZERO new short-flow or
// bulk data packets, ZERO fPing frames, and ZERO non-tail repairs may be
// emitted above cwnd, and c.open must not be closed.
func TestTailStripe2xCwndNeverLeaksDataOrNonTailRepairs(t *testing.T) {
	mkStripe := func(first uint64, payloadLen int, short, tail bool) *stripe {
		buf := make([]byte, payloadLen)
		for i := range buf {
			buf[i] = byte(first + uint64(i))
		}
		p := &sentPacket{pn: first, b: buf, must: true}
		return &stripe{
			first: first, span: 0, k: 1, size: payloadLen, maxOwn: payloadLen,
			members: []*sentPacket{p}, must: 1, fly: 1, closed: true,
			symPerPkt: 1, profile: profileFullDense, profileFrozen: true,
			short: short, tail: tail,
		}
	}

	t.Run("final_tail_repair_then_satisfied_with_ready_short_and_bulk", func(t *testing.T) {
		var sent [][]byte
		c := newConn(Config{
			Client: true, TailRepair: true, FECMode: FECFull,
			MaxPacket: func() int { return 1300 },
			Send:      func(p []byte) error { sent = append(sent, append([]byte(nil), p...)); return nil },
		})
		c.loss = lossShare{share: 0.20, seen: lossSpan}
		now := time.Now()

		// Open a short stripe as c.open with shortHold > 0 so line 1635 would
		// close it if tailOnly failed to skip open-stripe closing.
		openShort := &stripe{
			first: 100, span: 0, k: 1, size: 64, maxOwn: 64,
			members: []*sentPacket{{pn: 100, b: make([]byte, 64), must: true}},
			must: 1, fly: 1, symPerPkt: 1, profile: profileFullDense, profileFrozen: true,
			short: true,
		}
		c.open = openShort
		c.shortHold = 4

		// Older non-tail short stripe in c.supply ahead of the tail stripe:
		// must NEVER be selected when sending above normal cwnd.
		nonTailShort := mkStripe(10, 120, true, false)
		nonTailShort.aim, nonTailShort.ahead = certain, true
		// Tail stripe wanting exactly ONE final repair (poke = 1).
		tailStripe := mkStripe(20, 120, false, true)
		tailStripe.poke = 1

		c.stripes = []*stripe{nonTailShort, tailStripe, openShort}
		c.live = 3
		c.pn = 100
		c.stripeQueue(nonTailShort)
		c.stripeQueue(tailStripe)

		// Queue BOTH a saturated bulk stream and a brand-new 1 KiB short-flow RPC stream.
		bulk, _ := c.Open("bulk")
		bulk.mu.Lock()
		bulk.openSent = true
		bulk.sendNext = 64 << 10
		bulk.sendQ.push(make([]byte, 64<<10))
		bulk.mu.Unlock()

		rpc, _ := c.Open("rpc")
		rpc.mu.Lock()
		rpc.sendQ.push(make([]byte, 1024))
		rpc.writeClosed = true
		rpc.mu.Unlock()

		// Saturate normal cwnd (inflight >= cwnd, but inflight+1300 <= 2*cwnd).
		c.inflight = c.cc.cwnd()
		c.nextSend = now.Add(-time.Millisecond)

		c.sendAll(now)

		// Exactly 1 packet may go out: tailStripe's final wanted repair.
		if len(sent) != 1 {
			t.Fatalf("emitted %d packets above cwnd, want exactly 1 tail repair", len(sent))
		}
		_, _, fs, err := parsePacket(sent[0])
		if err != nil || len(fs) != 1 || fs[0].typ != fRepairFull || fs[0].off != tailStripe.first {
			t.Fatalf("emitted unexpected packet above cwnd: fs=%+v err=%v (want repair for tailStripe %d)", fs, err, tailStripe.first)
		}
		if openShort.closed {
			t.Fatal("tailOnly unexpectedly closed c.open short stripe above cwnd")
		}
		if nonTailShort.repFly != 0 {
			t.Fatalf("non-tail short stripe emitted %d repairs above cwnd", nonTailShort.repFly)
		}
		if rpc.openSent || rpc.sendNext != 0 {
			t.Fatalf("short-flow RPC leaked above cwnd: openSent=%v sendNext=%d", rpc.openSent, rpc.sendNext)
		}
		if bulk.sendNext != 64<<10 {
			t.Fatalf("bulk stream leaked above cwnd: sendNext=%d", bulk.sendNext)
		}
		// tailStripe is still in c.supply (not yet pruned) and already satisfied:
		// windowOpen MUST now be false and another sendAll MUST emit 0 packets.
		if !tailStripe.queued {
			t.Fatal("expected satisfied tailStripe to remain queued in c.supply before pruning")
		}
		if c.windowOpen(1300) {
			t.Fatal("windowOpen returned true for already-satisfied tail stripe above cwnd")
		}
		sent = sent[:0]
		c.nextSend = now.Add(-time.Millisecond)
		c.sendAll(now)
		if len(sent) != 0 {
			t.Fatalf("second sendAll leaked %d packets above cwnd after tail stripe satisfied", len(sent))
		}
	})

	t.Run("mtu_blocked_tail_stripe_blocks_window_and_tailOnly_never_fills_or_pings", func(t *testing.T) {
		var sent [][]byte
		c := newConn(Config{
			Client: true, TailRepair: true, FECMode: FECHalf,
			MaxPacket: func() int { return 400 },
			Send:      func(p []byte) error { sent = append(sent, append([]byte(nil), p...)); return nil },
		})
		now := time.Now()

		// Tail stripe already at F=2 (cannot downgrade) with repairFrameLen > 400.
		tailBlocked := mkStripe(10, 1000, false, true)
		tailBlocked.symPerPkt = 2
		tailBlocked.profile = profileHalfDense
		tailBlocked.poke = 2

		nonTail := mkStripe(5, 80, true, false)
		nonTail.poke = 2

		openShort := &stripe{
			first: 50, span: 0, k: 1, size: 64, maxOwn: 64,
			members: []*sentPacket{{pn: 50, b: make([]byte, 64), must: true}},
			must: 1, fly: 1, symPerPkt: 2, profile: profileHalfDense, profileFrozen: true,
			short: true,
		}
		c.open = openShort
		c.shortHold = 2
		c.stripes = []*stripe{nonTail, tailBlocked, openShort}
		c.live = 3
		c.pn = 50
		c.stripeQueue(nonTail)
		c.stripeQueue(tailBlocked)

		rpc, _ := c.Open("rpc")
		rpc.mu.Lock()
		rpc.sendQ.push(make([]byte, 512))
		rpc.writeClosed = true
		rpc.mu.Unlock()

		c.inflight = c.cc.cwnd()
		c.pingDue = true
		c.nextSend = now.Add(-time.Millisecond)

		if c.windowOpen(400) {
			t.Fatal("windowOpen returned true for MTU-blocked tail stripe")
		}
		c.sendAll(now)
		if len(sent) != 0 {
			t.Fatalf("sendAll leaked %d packets when tail stripe was MTU-blocked", len(sent))
		}

		// Direct tailOnly sendPacket call without ackNow must return (false, false)
		// without falling through to c.fill(), fPing, or closing c.open.
		ok, eliciting := c.sendPacket(now, 400, true, true)
		if ok || eliciting || len(sent) != 0 {
			t.Fatalf("tailOnly with rep==nil and !ackNow: ok=%v eliciting=%v sent=%d, want false/false/0", ok, eliciting, len(sent))
		}
		if openShort.closed || rpc.openSent || nonTail.repFly != 0 {
			t.Fatalf("tailOnly mutated state: openClosed=%v rpcOpen=%v nonTailRepFly=%d", openShort.closed, rpc.openSent, nonTail.repFly)
		}

		// With ackNow=true and an arrival, tailOnly emits ONLY a standalone report.
		c.arr.add(1, 100, now, true)
		c.ackNow = true
		ok, eliciting = c.sendPacket(now, 400, true, true)
		if !ok || eliciting || len(sent) != 1 {
			t.Fatalf("tailOnly with ackNow: ok=%v eliciting=%v sent=%d, want true/false/1", ok, eliciting, len(sent))
		}
		if pn, _, fs, err := parsePacket(sent[0]); err != nil || pn != 0 || len(fs) != 1 || fs[0].typ != fTally {
			t.Fatalf("tailOnly ackNow did not emit standalone report: pn=%d fs=%+v err=%v", pn, fs, err)
		}
	})

	t.Run("mtu_retry_backoff_advances_without_busyspin_at_full_cwnd", func(t *testing.T) {
		curMTU := 1200
		var sent [][]byte
		c := newConn(Config{
			Client: true, TailRepair: true, FECMode: FECFull,
			MaxPacket: func() int { return curMTU },
			SendBatch: func(pkts [][]byte) error {
				for _, p := range pkts {
					if len(p) > curMTU {
						t.Errorf("emitted packet %d > curMTU %d", len(p), curMTU)
					}
					sent = append(sent, append([]byte(nil), p...))
					if len(sent) == 33 {
						curMTU = 400
					}
				}
				return nil
			},
		})
		c.loss = lossShare{share: 0.40, seen: lossSpan}
		now := time.Now()

		// Fill cwnd with continuous bulk at MTU 1200 and no ACKs.
		bulk, err := c.Open("bulk")
		if err != nil {
			t.Fatal(err)
		}
		bulk.mu.Lock()
		bulk.sendQ.push(make([]byte, 256<<10))
		bulk.mu.Unlock()

		for step := 0; step < 64 && curMTU == 1200; step++ {
			c.onTimers(now)
			c.sendAll(now)
			if curMTU == 400 {
				break
			}
			now = now.Add(time.Millisecond)
		}
		if curMTU != 400 {
			t.Fatalf("failed to fill cwnd and shrink MTU: inflight=%d cwnd=%d sent=%d", c.inflight, c.cc.cwnd(), len(sent))
		}

		// Advance past quietTimer so the open stripe enters c.supply as an oversized tail stripe.
		now = now.Add(stripeQuiet + time.Millisecond)
		c.onTimers(now)
		c.sendAll(now)
		if len(c.supply) == 0 || !c.supply[0].tail {
			t.Fatalf("expected tail stripe in c.supply after quietTimer, got len=%d", len(c.supply))
		}
		tail := c.supply[0]
		ptoWait := c.nextDeadline(now)
		if ptoWait < 500*time.Millisecond {
			t.Fatalf("initial post-quiet nextDeadline=%v, want PTO wait >= 500ms", ptoWait)
		}

		// Advance to PTO #1: stripeOwingFor defers tail with mtuBlockCount=1 (25ms backoff).
		now = now.Add(ptoWait)
		c.onTimers(now)
		c.sendAll(now)
		if c.ptoTotal != 1 || tail.mtuBlockCount != 1 || tail.mtuBlockedUntil.IsZero() {
			t.Fatalf("after PTO #1: ptoTotal=%d blockCount=%d blockedUntil=%v", c.ptoTotal, tail.mtuBlockCount, tail.mtuBlockedUntil)
		}
		if d := c.nextDeadline(now); d <= 0 {
			t.Fatalf("after PTO #1 nextDeadline=%v, want > 0", d)
		}

		// Step across quietTimer and the 25ms, 50ms, 100ms MTU retry points
		// (well before PTO #2): backoff count MUST advance and nextDeadline MUST
		// stay strictly > 0 with zero busy-spin.
		prevCount := tail.mtuBlockCount
		for step := 0; step < 8 && tail.mtuBlockCount < 4; step++ {
			d := c.nextDeadline(now)
			if d <= 0 {
				t.Fatalf("step %d: busy-spin nextDeadline=%v", step, d)
			}
			now = now.Add(d)
			c.onTimers(now)
			c.sendAll(now)
			if next := c.nextDeadline(now); next <= 0 {
				t.Fatalf("step %d: post-step busy-spin nextDeadline=%v", step, next)
			}
			if tail.mtuBlockCount > prevCount {
				prevCount = tail.mtuBlockCount
			}
		}
		if tail.mtuBlockCount < 4 {
			t.Fatalf("mtuBlockCount did not advance across retries: got %d, want >= 4", tail.mtuBlockCount)
		}
		if c.ptoTotal != 1 {
			t.Fatalf("unexpected PTO during retry backoff check: ptoTotal=%d, want 1", c.ptoTotal)
		}

		// If MTU recovers on a non-tail blocked stripe while cwnd is still full,
		// refreshSupplyMTU clears mtuBlockedUntil so nextDeadline waits for PTO (not 0).
		tail.tail = false
		curMTU = 1200
		now = tail.mtuBlockedUntil
		c.onTimers(now)
		c.sendAll(now)
		if !tail.mtuBlockedUntil.IsZero() || tail.mtuBlockCount != 0 {
			t.Fatalf("non-tail stripe did not clear mtuBlockedUntil on MTU recovery: until=%v count=%d",
				tail.mtuBlockedUntil, tail.mtuBlockCount)
		}
		if d := c.nextDeadline(now); d < 500*time.Millisecond {
			t.Fatalf("after non-tail MTU recovery at full cwnd, nextDeadline=%v (want PTO wait >= 500ms, no spin)", d)
		}
	})
}

// Regression test (P2-1): isolated 1-2 packet short-flow stripes (> small = 512 B)
// closed via quietTimer (quietHeld=false) or soloHalf receive certain (99.9%)
// confidence, while normal non-short bulk stripes > 512 B stay at sure (97%).
func TestShortFlowCloseConfidenceQuietAndSoloHalf(t *testing.T) {
	c := newConn(Config{Client: true, TailRepair: true, FECMode: FECFull})
	c.loss = lossShare{share: 0.20, seen: lossSpan}
	now := time.Now()

	// 1. quietHeld=false: short k=1 size=1041 gets certain (0.999); bulk k=1 size=1041 gets sure (0.97).
	shortSt := &stripe{
		first: 1, span: 0, k: 1, size: 1041, maxOwn: 1041,
		members: []*sentPacket{{pn: 1, b: make([]byte, 1041), must: true}},
		must: 1, fly: 1, symPerPkt: 1, profile: profileFullDense, profileFrozen: true,
		short: true,
	}
	bulkSt := &stripe{
		first: 2, span: 0, k: 1, size: 1041, maxOwn: 1041,
		members: []*sentPacket{{pn: 2, b: make([]byte, 1041), must: true}},
		must: 1, fly: 1, closed: true, symPerPkt: 1, profile: profileFullDense, profileFrozen: true,
		short: false,
	}
	c.stripes = []*stripe{bulkSt, shortSt}
	c.open = shortSt
	c.live = 2
	c.quietDue = now
	c.quietHeld = false

	c.quietTimer(now)
	if !shortSt.closed || shortSt.aim != certain {
		t.Fatalf("short k=1 size=1041 quietHeld=false: closed=%v aim=%.4f, want true/%.4f", shortSt.closed, shortSt.aim, certain)
	}
	if bulkSt.aim != sure {
		t.Fatalf("bulk k=1 size=1041 quietHeld=false: aim=%.4f, want %.4f", bulkSt.aim, sure)
	}

	// 2. soloHalf closing an existing open short stripe AND closing its own
	// short soloHalf stripe both use openCloseConf -> certain (not bulk aheadConf).
	c2 := newConn(Config{
		Client: true, TailRepair: true, FECMode: FECFull,
		MaxPacket: func() int { return 1240 },
		Send:      func([]byte) error { return nil },
	})
	c2.loss = lossShare{share: 0.20, seen: lossSpan}
	c2.appLimitedUntil = 0 // aheadConf() would return bulk (0.5), openCloseConf returns certain (0.999)
	dgStream, _ := c2.Open("dg")
	dgStream.mu.Lock()
	dgStream.openSent, dgStream.openAcked = true, true
	dgStream.mu.Unlock()
	rpcStream, _ := c2.Open("rpc")
	rpcStream.mu.Lock()
	rpcStream.openSent, rpcStream.openAcked = true, true
	rpcStream.sendQ.push(make([]byte, 8))
	rpcStream.writeClosed = true
	rpcStream.mu.Unlock()
	// Enqueue an oversized datagram triggering soloHalf (fits 1240-memberRoom, > maxOwn-memberRoom)
	// while leaving ~30 bytes so the short RPC frame shares the soloHalf packet (pktShort=true).
	c2.mu.Lock()
	c2.dgOut = append(c2.dgOut, outDatagram{s: dgStream, b: make([]byte, 1192), at: now})
	c2.mu.Unlock()
	c2.queueWindowUpdates(now)
	// Put a 1-packet short stripe open beforehand to verify it also closes with certain.
	prevShort := &stripe{
		first: 1, span: 0, k: 1, size: 1041, maxOwn: 1041,
		members: []*sentPacket{{pn: 1, b: make([]byte, 1041), must: true}},
		must: 1, fly: 1, symPerPkt: 1, profile: profileFullDense, profileFrozen: true,
		short: true,
	}
	c2.stripes = []*stripe{prevShort}
	c2.open = prevShort
	c2.live = 1
	c2.pn = 1
	ok, _ := c2.sendPacket(now, 1240, true, false)
	if !ok {
		t.Fatal("soloHalf packet did not send")
	}
	if !prevShort.closed || prevShort.aim != certain {
		t.Fatalf("prev short stripe before soloHalf: closed=%v aim=%.4f, want true/%.4f", prevShort.closed, prevShort.aim, certain)
	}
	if c2.open != nil || len(c2.stripes) != 2 {
		t.Fatalf("soloHalf stripe state: open=%v stripes=%d, want nil/2", c2.open, len(c2.stripes))
	}
	solo := c2.stripes[1]
	if !solo.short || !solo.closed || solo.aim != certain {
		t.Fatalf("soloHalf short stripe close: short=%v closed=%v aim=%.4f, want true/true/%.4f", solo.short, solo.closed, solo.aim, certain)
	}
}

// Regression test: when shortOnly is true in fillStream and appendOpen exceeds
// maxPacket (because b already carries an earlier short stream's frames),
// fillStream must return stillShort=true so c.shortWaiting is not prematurely
// cleared.
func TestFillStreamOpenOverflowPreservesShortWaiting(t *testing.T) {
	c := newConn(Config{Client: true, TailRepair: false, MaxPacket: func() int { return 1300 }})
	c.headLen = 2
	s, err := c.Open("short-service.example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	// Buffer has only 10 bytes left before maxPacket: appendOpen does not fit in
	// this packet, but easily fits in a standalone packet (ownLimit = 1200).
	const maxPacket = 1200
	b := make([]byte, maxPacket-10)
	_, frames, stillShort := c.fillStream(s, b, maxPacket, maxPacket, nil, true)
	if len(frames) != 0 {
		t.Fatalf("expected 0 frames when OPEN overflows remaining room, got %+v", frames)
	}
	if !stillShort {
		t.Fatal("fillStream returned stillShort=false on shortOnly OPEN overflow, would prematurely clear c.shortWaiting")
	}
	if s.resetSent {
		t.Fatal("stream was unexpectedly reset when OPEN fits in ownLimit")
	}
}
