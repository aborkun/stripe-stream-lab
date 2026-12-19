// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	mrand "math/rand"
	"testing"
)

func refInflightFullScan(c *Conn) int {
	doneAbove, need := 0, 0
	for _, p := range c.unacked {
		if p.repair && p.st != nil && p.st.done {
			if p.pn > c.far.largest {
				doneAbove += p.size
			}
			continue
		}
		if p.pn != c.far.largest {
			need += p.size
		}
	}
	return min(max(c.listed-int(c.far.ahead)-doneAbove, 0), need)
}

func TestInflightMatchesFullScan(t *testing.T) {
	rng := mrand.New(mrand.NewSource(42))
	c := newConn(Config{Client: true, Send: func([]byte) error { return nil }})

	var stripes []*stripe
	nextPN := uint64(1)
	check := func(step int, op string) {
		t.Helper()
		c.updateInflight()
		want := refInflightFullScan(c)
		if c.inflight != want {
			t.Fatalf("step %d (%s): incremental inflight=%d, full-scan=%d (listed=%d ahead=%d largest=%d doneRepBytes=%d doneRepAbove=%d unacked=%d)",
				step, op, c.inflight, want, c.listed, c.far.ahead, c.far.largest, c.doneRepBytes, c.doneRepAbove, len(c.unacked))
		}
	}

	for step := 0; step < 5000; step++ {
		switch rng.Intn(5) {
		case 0, 1:
			// Send either a new stripe member or a repair of a live stripe.
			var st *stripe
			live := stripes[:0]
			for _, s := range stripes {
				if !s.done {
					live = append(live, s)
				}
			}
			stripes = live
			isRepair := len(stripes) > 0 && rng.Intn(3) == 0
			if isRepair {
				st = stripes[rng.Intn(len(stripes))]
			} else if len(stripes) == 0 || rng.Intn(4) == 0 {
				st = &stripe{first: nextPN}
				stripes = append(stripes, st)
				c.live++
			} else {
				st = stripes[len(stripes)-1]
			}
			sz := 600 + rng.Intn(700)
			p := &sentPacket{pn: nextPN, size: sz, st: st, repair: isRepair}
			nextPN++
			if isRepair {
				st.reps = append(st.reps, p)
			} else {
				st.members = append(st.members, p)
			}
			c.unacked = append(c.unacked, p)
			c.listed += sz
			c.inflight += sz
			check(step, "send")

		case 2:
			// Advance far.largest / far.ahead (out-of-order arrivals above settled).
			if len(c.unacked) == 0 {
				continue
			}
			idx := rng.Intn(len(c.unacked))
			p := c.unacked[idx]
			if p.pn >= c.far.largest {
				c.far.largest = p.pn
				c.far.ahead = uint64(rng.Intn(max(c.listed, 1)))
			}
			check(step, "advance-largest")

		case 3:
			// Settle a prefix of c.unacked.
			if len(c.unacked) == 0 {
				continue
			}
			cut := 1 + rng.Intn(min(len(c.unacked), 8))
			settledPN := c.unacked[cut-1].pn + 1
			was := c.far
			if settledPN-1 > c.far.largest {
				c.far.largest = settledPN - 1
			}
			c.far.settled = settledPN
			c.far.ahead = uint64(rng.Intn(max(c.listed, 1)))
			tly := &tally{
				largest: c.far.largest,
				settled: settledPN,
				bytes:   was.bytes + uint64(cut*800),
				ahead:   c.far.ahead,
				missing: was.missing,
			}
			c.settle(tly, &was)
			check(step, "settle")

		case 4:
			// Mark a random live stripe done (may have unacked repairs below and above far.largest).
			if len(stripes) == 0 {
				continue
			}
			st := stripes[rng.Intn(len(stripes))]
			if !st.done {
				c.stripeDone(st)
				check(step, "stripeDone")
			}
		}
	}
}
