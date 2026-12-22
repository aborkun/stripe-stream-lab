// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build go1.25

package stream

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Live Conn.run() synctest regression for P1-1: FECFull + TailRepair + 40% loss
// + continuous bulk + no ACKs, shrinking MTU 1200 -> 400 right after filling cwnd
// (33 packets). After PTO #1 sets the 25ms MTU backoff on the oversized tail
// stripe, advancing across the 25ms/50ms/100ms retry points must advance
// mtuBlockCount with nextDeadline > 0 and zero busy-spin.
func TestTailStripeMTURetryBackoffNoBusySpinSynctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var curMTU atomic.Int32
		curMTU.Store(1200)
		var sentCount atomic.Int64

		c := New(Config{
			Client:     true,
			TailRepair: true,
			FECMode:    FECFull,
			MaxPacket:  func() int { return int(curMTU.Load()) },
			Arrived:    func() (uint64, uint64) { return 600, 1000 }, // 40% loss hint
			Send: func(p []byte) error {
				if len(p) > int(curMTU.Load()) {
					t.Errorf("emitted packet %d > curMTU %d", len(p), curMTU.Load())
				}
				if sentCount.Add(1) == 33 {
					curMTU.Store(400)
				}
				return nil
			},
		})
		defer c.Close()

		bulk, err := c.Open("bulk")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bulk.Write(make([]byte, 256<<10)); err != nil {
			t.Fatal(err)
		}

		// Let Conn.run() fill cwnd (33 packets, then shrink MTU 1200 -> 400) and
		// run quietTimer (5ms) so stripe 1 enters c.supply as an oversized tail stripe.
		time.Sleep(50 * time.Millisecond)
		synctest.Wait()
		if got := curMTU.Load(); got != 400 {
			t.Fatalf("expected MTU shrunk to 400 after 33 packets, got %d (sent=%d)", got, sentCount.Load())
		}
		stPre := c.Stats()
		if stPre.PTOs != 0 {
			t.Fatalf("unexpected PTO before 50ms: %d", stPre.PTOs)
		}

		// Advance just past PTO #1 (~905ms from last packet, so ~920ms total).
		// PTO #1 defers stripe 1 with mtuBlockCount=1 (25ms backoff).
		time.Sleep(880 * time.Millisecond)
		synctest.Wait()
		stPTO1 := c.Stats()
		if stPTO1.PTOs != 1 {
			t.Fatalf("expected PTO #1 by 930ms, got PTOs=%d\n%s", stPTO1.PTOs, c.Dump())
		}
		turnsAtPTO1 := stPTO1.Turns[1]

		// Advance across the 25ms, 50ms, and 100ms+ retry points (still well before
		// PTO #2 at ~1.8s after PTO #1). If nextDeadline busy-spun on 0, synctest.Wait()
		// would deadlock or timer wakes would explode.
		for _, step := range []time.Duration{30 * time.Millisecond, 60 * time.Millisecond, 120 * time.Millisecond, 800 * time.Millisecond} {
			time.Sleep(step)
			synctest.Wait()
		}
		stAfter := c.Stats()
		if stAfter.PTOs != 1 {
			t.Fatalf("expected still at PTO #1 before PTO #2, got PTOs=%d", stAfter.PTOs)
		}
		timerDelta := stAfter.Turns[1] - turnsAtPTO1
		// Expect ~10-12 backed-off retry wakes across 1.01s (25ms, 50ms, then 100ms cap).
		if timerDelta < 6 || timerDelta > 20 {
			t.Fatalf("unexpected timer wakes across 1.01s MTU retry window: delta=%d (want in [6, 20])", timerDelta)
		}
	})

	// Also verify direct nextDeadline and mtuBlockCount progression inside a
	// synctest bubble (where time.Now() inside sendAll matches the fake clock).
	synctest.Test(t, func(t *testing.T) {
		curMTU := 1200
		sent := 0
		c := newConn(Config{
			Client:     true,
			TailRepair: true,
			FECMode:    FECFull,
			MaxPacket:  func() int { return curMTU },
			Send: func(p []byte) error {
				if len(p) > curMTU {
					t.Errorf("emitted packet %d > curMTU %d", len(p), curMTU)
				}
				sent++
				if sent == 33 {
					curMTU = 400
				}
				return nil
			},
		})
		c.loss = lossShare{share: 0.40, seen: lossSpan}

		bulk, err := c.Open("bulk")
		if err != nil {
			t.Fatal(err)
		}
		bulk.mu.Lock()
		bulk.sendQ.push(make([]byte, 256<<10))
		bulk.mu.Unlock()

		// Drive loop ticks until cwnd is filled and MTU shrinks to 400.
		for i := 0; i < 64 && curMTU == 1200; i++ {
			now := time.Now()
			c.onTimers(now)
			c.sendAll(now)
			if curMTU == 400 {
				break
			}
			d := c.nextDeadline(time.Now())
			if d <= 0 {
				d = time.Millisecond
			}
			time.Sleep(d)
		}
		if curMTU != 400 {
			t.Fatalf("did not reach 33 packets / MTU 400 (sent=%d)", sent)
		}

		// Fire quietTimer (5ms): stripe 1 becomes an oversized tail stripe in c.supply.
		time.Sleep(stripeQuiet + time.Millisecond)
		now := time.Now()
		c.onTimers(now)
		c.sendAll(now)
		if len(c.supply) == 0 || !c.supply[0].tail {
			t.Fatalf("expected tail stripe in c.supply, got len=%d", len(c.supply))
		}
		tail := c.supply[0]
		firstWait := c.nextDeadline(time.Now())
		if firstWait < 500*time.Millisecond {
			t.Fatalf("expected initial wait for PTO (~903ms), got %v", firstWait)
		}

		// Advance to PTO #1: stripe 1 gets deferred with mtuBlockCount=1 (25ms).
		time.Sleep(firstWait)
		now = time.Now()
		c.onTimers(now)
		c.sendAll(now)
		if c.ptoTotal != 1 || tail.mtuBlockCount != 1 || tail.mtuBlockedUntil.IsZero() {
			t.Fatalf("after PTO #1: pto=%d blockCount=%d until=%v", c.ptoTotal, tail.mtuBlockCount, tail.mtuBlockedUntil)
		}

		// Advance through quietTimer (5ms) and then across the 25ms, 50ms, 100ms
		// retry points: nextDeadline MUST stay > 0 and mtuBlockCount MUST advance.
		prevCount := tail.mtuBlockCount
		for step := 0; step < 8 && tail.mtuBlockCount < 4; step++ {
			d := c.nextDeadline(time.Now())
			if d <= 0 {
				t.Fatalf("step %d: busy-spin nextDeadline=%v (blockCount=%d)", step, d, tail.mtuBlockCount)
			}
			time.Sleep(d)
			now = time.Now()
			c.onTimers(now)
			c.sendAll(now)
			if next := c.nextDeadline(time.Now()); next <= 0 {
				t.Fatalf("step %d: post-step busy-spin nextDeadline=%v (blockCount=%d)", step, next, tail.mtuBlockCount)
			}
			if tail.mtuBlockCount > prevCount {
				prevCount = tail.mtuBlockCount
			}
		}
		if tail.mtuBlockCount < 4 {
			t.Fatalf("mtuBlockCount did not advance across retries: got %d, want >= 4", tail.mtuBlockCount)
		}
		if c.ptoTotal != 1 {
			t.Fatalf("unexpected PTO #2 during retry steps: ptoTotal=%d", c.ptoTotal)
		}
	})
}
