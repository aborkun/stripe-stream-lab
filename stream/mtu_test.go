// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestStreamMaxDataVarintBoundaries(t *testing.T) {
	ids := []uint64{1, 127, 128, 16383, 16384, 1<<32 + 7}
	offs := []uint64{0, 127, 128, 16383, 16384, 1<<28 + 3, 1<<49 + 9}
	// Check small values and exact varint boundaries 127/128, 16383/16384.
	deltas := []int{0, 1, 2, 3, 126, 127, 128, 129, 130, 131, 16382, 16383, 16384, 16385, 16386, 16387, 16388}
	for _, id := range ids {
		for _, off := range offs {
			base := 2 + uvLen(id) + uvLen(off)
			for _, d := range deltas {
				avail := base + d
				got := streamMaxData(avail, id, off)
				if d == 0 {
					if got != -1 {
						t.Fatalf("id=%d off=%d avail=%d: got %d, want -1", id, off, avail, got)
					}
					continue
				}
				if got < 0 {
					t.Fatalf("id=%d off=%d avail=%d: got %d, want >= 0", id, off, avail, got)
				}
				hdr := appendStreamHeader(nil, id, off, uint64(got), true)
				if len(hdr)+got > avail {
					t.Fatalf("id=%d off=%d avail=%d: got n=%d needs %d bytes > %d", id, off, avail, got, len(hdr)+got, avail)
				}
				// Verify maximality: got+1 must NOT fit.
				hdrNext := appendStreamHeader(nil, id, off, uint64(got+1), true)
				if len(hdrNext)+(got+1) <= avail {
					t.Fatalf("id=%d off=%d avail=%d: got n=%d not maximal, %d fits in %d bytes", id, off, avail, got, got+1, len(hdrNext)+(got+1))
				}
			}
		}
	}
}

func TestAckNowDoesNotWasteRepairRow(t *testing.T) {
	var sent [][]byte
	const mtu = 1200
	c := newConn(Config{
		Client:    true,
		MaxPacket: func() int { return mtu },
		Send: func(p []byte) error {
			if len(p) > mtu {
				t.Errorf("emitted packet %d > mtu %d", len(p), mtu)
			}
			sent = append(sent, append([]byte(nil), p...))
			return nil
		},
	})
	now := time.Now()
	// Build a closed stripe with maxOwn near maxOwn budget so its repair is large.
	s := &stripe{first: 1, k: 1, closed: true, must: 1, aim: sure}
	own := make([]byte, mtu-repairOwnReserve)
	s.members = []*sentPacket{{pn: 1, b: own, must: true}}
	s.size = len(own)
	s.maxOwn = len(own)
	s.poke = 1
	c.stripes = []*stripe{s}
	c.live = 1
	c.stripeQueue(s)
	c.pn = 10

	// Build a large report (many stripes with multi-byte gaps/counts) that
	// cannot fit beside the repair on mtu=1200.
	for i := 0; i < 128; i++ {
		first := uint64(1 + i*20000)
		set := c.setOf(first)
		set.got = 200
		set.repairs = make([]recvRepair, 200)
		c.arr.add(first, 100, now, true)
	}
	c.ackNow = true

	// Turn 1: ackNow must emit report-only WITHOUT building s.enc or bumping s.nextR.
	ok, eliciting := c.sendPacket(now, mtu, true, false)
	if !ok || eliciting {
		t.Fatalf("turn 1: ok=%v eliciting=%v, want true/false (report-only)", ok, eliciting)
	}
	if s.nextR != 0 || s.enc != nil {
		t.Fatalf("ackNow preemption wasted repair work: nextR=%d enc=%v", s.nextR, s.enc)
	}
	if len(sent) != 1 || len(sent[0]) > mtu {
		t.Fatalf("turn 1 sent=%d len=%d", len(sent), len(sent[0]))
	}
	if pn, _, fs, err := parsePacket(sent[0]); err != nil || pn != 0 || len(fs) == 0 || fs[0].typ != fTally {
		t.Fatalf("turn 1 packet invalid: pn=%d frames=%d err=%v", pn, len(fs), err)
	}

	// Turn 2: now the repair is committed and emitted cleanly at nextR=0 -> 1.
	ok, eliciting = c.sendPacket(now, mtu, true, false)
	if !ok || !eliciting {
		t.Fatalf("turn 2: ok=%v eliciting=%v, want true/true (repair)", ok, eliciting)
	}
	if s.nextR != 1 || s.enc == nil {
		t.Fatalf("turn 2 repair did not commit: nextR=%d enc=%v", s.nextR, s.enc)
	}
	if len(sent) != 2 || len(sent[1]) > mtu {
		t.Fatalf("turn 2 sent=%d len=%d", len(sent), len(sent[1]))
	}
	if _, _, fs, err := parsePacket(sent[1]); err != nil || len(fs) != 1 || !isRepairFrame(fs[0].typ) {
		t.Fatalf("turn 2 packet not repair: fs=%+v err=%v", fs, err)
	}
}

func TestReportOnlyByteBoundedTruncation(t *testing.T) {
	for _, mtu := range []int{256, 400, 1200} {
		var sent [][]byte
		c := newConn(Config{
			Client:    true,
			MaxPacket: func() int { return mtu },
			Arrived:   func() (uint64, uint64) { return 400, 500 },
			Send: func(p []byte) error {
				sent = append(sent, append([]byte(nil), p...))
				return nil
			},
		})
		now := time.Now()
		const testStripes = 128
		for i := 0; i < testStripes; i++ {
			first := uint64(1 + i*500)
			set := c.setOf(first)
			set.got = 100
			set.repairs = make([]recvRepair, 40)
			c.arr.add(first, 100, now, true)
		}
		c.ackNow = true
		ok, eliciting := c.sendPacket(now, mtu, false, false)
		if !ok || eliciting {
			t.Fatalf("mtu=%d: ok=%v eliciting=%v", mtu, ok, eliciting)
		}
		if len(sent) != 1 {
			t.Fatalf("mtu=%d: sent %d packets", mtu, len(sent))
		}
		pkt := sent[0]
		if len(pkt) > mtu {
			t.Fatalf("mtu=%d: report packet len %d > mtu", mtu, len(pkt))
		}
		pn, _, fs, err := parsePacket(pkt)
		if err != nil || pn != 0 || len(fs) == 0 || fs[0].typ != fTally {
			t.Fatalf("mtu=%d: parse failed: pn=%d fs=%+v err=%v", mtu, pn, fs, err)
		}
		tl := fs[0].tally
		if mtu <= 400 {
			if !tl.more {
				t.Fatalf("mtu=%d: expected t.more=true for truncated 128-stripe report (stripes=%d)", mtu, len(tl.stripes))
			}
			if len(tl.stripes) == 0 || len(tl.stripes) >= testStripes {
				t.Fatalf("mtu=%d: unexpected truncated stripe count %d", mtu, len(tl.stripes))
			}
		} else if tl.more {
			t.Fatalf("mtu=%d: unexpected truncation with 128 stripes (got %d)", mtu, len(tl.stripes))
		}
	}
}

func TestStrictMTUInvariantAcrossSizes(t *testing.T) {
	for _, mtu := range []int{300, 512, 1200, 1300} {
		var aPkts, bPkts [][]byte
		var a, b *Conn
		a = newConn(Config{
			Client:     true,
			TailRepair: true,
			MaxPacket:  func() int { return mtu },
			Send: func(p []byte) error {
				if len(p) > mtu {
					t.Errorf("mtu=%d client emitted %d > %d", mtu, len(p), mtu)
				}
				aPkts = append(aPkts, append([]byte(nil), p...))
				return nil
			},
		})
		b = newConn(Config{
			Client:     false,
			TailRepair: true,
			MaxPacket:  func() int { return mtu },
			Send: func(p []byte) error {
				if len(p) > mtu {
					t.Errorf("mtu=%d server emitted %d > %d", mtu, len(p), mtu)
				}
				bPkts = append(bPkts, append([]byte(nil), p...))
				return nil
			},
		})
		now := time.Now()
		s, err := a.Open("svc.example.test:443")
		if err != nil {
			t.Fatalf("mtu=%d open: %v", mtu, err)
		}
		payload := make([]byte, 32<<10)
		for i := range payload {
			payload[i] = byte(i*31 + 7)
		}
		_, _ = s.Write(payload)
		_ = s.CloseWrite()

		// Drive packets with ~20% deterministic drop to exercise repairs + tallies.
		for round := 0; round < 30; round++ {
			a.sendAll(now)
			for i, p := range aPkts {
				if own := ownPart(p); len(own) > 0 {
					_, _, fs, err := parsePacket(p)
					if err != nil {
						t.Fatalf("mtu=%d parse client pkt: %v", mtu, err)
					}
					if first, _ := memberOf(1, fs); first != 0 || hasMemberFrame(fs) {
						if len(own) > mtu-repairOwnReserve {
							t.Fatalf("mtu=%d source ownPart %d > maxOwn %d", mtu, len(own), mtu-repairOwnReserve)
						}
					}
				}
				if i%5 != 2 {
					b.onPacket(p, now)
				}
			}
			aPkts = aPkts[:0]
			now = now.Add(5 * time.Millisecond)
			b.sendAll(now)
			for _, p := range bPkts {
				a.onPacket(p, now)
			}
			bPkts = bPkts[:0]
			now = now.Add(5 * time.Millisecond)
			a.quietTimer(now)
			b.quietTimer(now)
		}
	}
}

func hasMemberFrame(fs []frame) bool {
	for _, f := range fs {
		if f.typ == fMember {
			return true
		}
	}
	return false
}

func TestOversizedDatagramAndOpenBudget(t *testing.T) {
	// 1. Accepted MaxDatagram() fits even at huge PN and stream ID.
	const mtu = 1200
	var sent [][]byte
	c := newConn(Config{
		Client:    true,
		MaxPacket: func() int { return mtu },
		Send: func(p []byte) error {
			if len(p) > mtu {
				t.Errorf("emitted %d > %d", len(p), mtu)
			}
			sent = append(sent, append([]byte(nil), p...))
			return nil
		},
	})
	c.pn = 1 << 50
	c.nextID = 1<<40 + 1
	s, err := c.Open("udp:x:1")
	if err != nil {
		t.Fatal(err)
	}
	s.openSent, s.openAcked = true, true
	if err := s.SendDatagram(make([]byte, c.MaxDatagram()+1)); !errors.Is(err, ErrDatagramTooLarge) {
		t.Fatalf("oversized datagram: got %v, want ErrDatagramTooLarge", err)
	}
	if err := s.SendDatagram(make([]byte, c.MaxDatagram())); err != nil {
		t.Fatalf("max datagram rejected: %v", err)
	}
	c.sendAll(time.Now())
	c.publish()
	if st := c.Stats(); st.DatagramsSent != 1 || st.DatagramsDropped != 0 {
		t.Fatalf("large-PN max datagram: sent=%d dropped=%d", st.DatagramsSent, st.DatagramsDropped)
	}

	// 2. Dynamic MTU shrink after SendDatagram accepted: falls back to solo stripe
	// instead of silently dropping, while staying <= new MTU.
	curMTU := 1300
	sent = nil
	c2 := newConn(Config{
		Client:    true,
		MaxPacket: func() int { return curMTU },
		Send: func(p []byte) error {
			if len(p) > curMTU {
				t.Errorf("emitted %d > curMTU %d", len(p), curMTU)
			}
			sent = append(sent, append([]byte(nil), p...))
			return nil
		},
	})
	s2, err := c2.Open("udp:x:1")
	if err != nil {
		t.Fatal(err)
	}
	s2.openSent, s2.openAcked = true, true
	// Accepted at 1300 (MaxDatagram = 1216); shrink MTU to 1240 where 1216 > maxOwn-memberRoom (1190)
	// yet fits in curMTU - memberRoom (1234).
	if err := s2.SendDatagram(make([]byte, c2.MaxDatagram())); err != nil {
		t.Fatal(err)
	}
	curMTU = 1240
	c2.sendAll(time.Now())
	c2.publish()
	if st := c2.Stats(); st.DatagramsSent != 1 || st.DatagramsDropped != 0 {
		t.Fatalf("shrunk-MTU datagram: sent=%d dropped=%d", st.DatagramsSent, st.DatagramsDropped)
	}
	if len(sent) != 1 || len(sent[0]) > curMTU {
		t.Fatalf("shrunk-MTU datagram packet: count=%d len=%d", len(sent), len(sent[0]))
	}

	// 3. Long OPEN on small MTU returns error immediately instead of spinning wantSend.
	c3 := newConn(Config{
		Client:    true,
		MaxPacket: func() int { return minPacketBytes },
		Send:      func(p []byte) error { return nil },
	})
	if _, err := c3.Open(strings.Repeat("a", 250)); err == nil {
		t.Fatal("expected error for 250-byte OPEN address on 256-byte MTU")
	}

	// 4. Long OPEN queued while MTU=0, then MTU rises to 256: fails cleanly without spinning.
	curMTU4 := 0
	c4 := newConn(Config{
		Client:    true,
		MaxPacket: func() int { return curMTU4 },
		Send:      func(p []byte) error { return nil },
	})
	s4, err := c4.Open(strings.Repeat("b", 250))
	if err != nil {
		t.Fatalf("open while MTU=0 failed: %v", err)
	}
	curMTU4 = minPacketBytes
	c4.sendAll(time.Now())
	if c4.wantSend() {
		t.Fatal("wantSend still true after unsendable OPEN at small MTU")
	}
	if _, err := s4.Write([]byte("hi")); err == nil {
		t.Fatal("expected stream error after unsendable OPEN")
	}
}

func TestQueueAckFrequencyBelowMinPacket(t *testing.T) {
	curMTU := 0
	var sent int
	c := newConn(Config{
		Client:    true,
		MaxPacket: func() int { return curMTU },
		Send: func(p []byte) error {
			sent++
			return nil
		},
	})
	c.updateRTT(40*time.Millisecond, 0)
	if c.srtt == 0 {
		t.Fatal("expected non-zero srtt")
	}

	for _, mp := range []int{0, minPacketBytes - 1} {
		curMTU = mp
		c.queueAckFrequency()
		c.sendAll(time.Now())
		if c.afSeq != 0 || len(c.ctrl) != 0 || sent != 0 {
			t.Fatalf("mp=%d: unexpected ack-frequency or send: afSeq=%d ctrl=%d sent=%d", mp, c.afSeq, len(c.ctrl), sent)
		}
	}

	curMTU = 1200
	c.queueAckFrequency()
	if c.afSeq != 1 || len(c.ctrl) != 1 || c.ctrl[0].typ != fAckFreq {
		t.Fatalf("after MTU recovery: afSeq=%d ctrl=%+v", c.afSeq, c.ctrl)
	}
}
