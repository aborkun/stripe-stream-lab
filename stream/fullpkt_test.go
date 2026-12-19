// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"encoding/binary"
	"math"
	"sync/atomic"
	"testing"
	"time"
)

func coveredSlowF(p float64, f, need, srcs, reps int) float64 {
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
	chance := 0.0
	for y := 0; y <= srcs; y++ {
		for a := 0; a <= reps; a++ {
			if a >= need+f*y {
				chance += pmf(srcs, y, p) * pmf(reps, a, 1-p)
			}
		}
	}
	return chance
}

func TestCoveredF1AgainstDefinition(t *testing.T) {
	c := newConn(Config{Client: true, Send: func([]byte) error { return nil }})
	for _, p := range []float64{0, 0.003, 0.02, 0.1, 0.2, 0.4, 0.65, 0.8, 1} {
		for _, srcs := range []int{0, 1, 8, 64} {
			for _, need := range []int{-4, 0, 1, 5, 25} {
				for _, reps := range []int{0, 1, 5, 20, 64, 140} {
					want := coveredSlowF(p, 1, need, srcs, reps)
					got := coveredF(p, 1, need, srcs, reps)
					if math.Abs(got-want) > 1e-11 {
						t.Fatalf("standalone F=1 p=%v need=%d srcs=%d reps=%d: got %.15g want %.15g", p, need, srcs, reps, got, want)
					}
					gotConn := c.coveredF(p, 1, need, srcs, reps)
					if math.Abs(gotConn-want) > 1e-11 {
						t.Fatalf("conn F=1 p=%v need=%d srcs=%d reps=%d: got %.15g want %.15g", p, need, srcs, reps, gotConn, want)
					}
				}
			}
		}
	}

	// Exact N=256 F=1 targets for bulk (0.50) and sure (0.97) across loss rates.
	for _, tc := range []struct {
		p        float64
		wantBulk int
		wantSure int
	}{
		{0.10, 28, 40},
		{0.20, 64, 81},
		{0.40, 170, 203},
		{0.65, 475, 547},
	} {
		gotBulk := c.coveredTargetF(tc.p, 1, 0, 256, bulk, 1000)
		gotSure := c.coveredTargetF(tc.p, 1, 0, 256, sure, 1000)
		if gotBulk != tc.wantBulk {
			t.Errorf("F=1 N=256 p=%.2f bulk: got %d, want %d", tc.p, gotBulk, tc.wantBulk)
		}
		if gotSure != tc.wantSure {
			t.Errorf("F=1 N=256 p=%.2f sure: got %d, want %d", tc.p, gotSure, tc.wantSure)
		}
	}

	// Verify stripeWants cache invalidates cleanly when F changes.
	c.loss = lossShare{share: 0.20, seen: lossSpan}
	s := &stripe{
		first:     1,
		k:         64,
		size:      64 * 1200,
		maxOwn:    1200,
		members:   make([]*sentPacket, 64),
		fly:       64,
		aim:       sure,
		ahead:     true,
		symPerPkt: 2,
	}
	if !c.stripeWants(s) {
		t.Fatal("expected stripeWants true for F=2")
	}
	wantF2 := s.wantReps
	s.symPerPkt = 1
	if !c.stripeWants(s) {
		t.Fatal("expected stripeWants true for F=1")
	}
	wantF1 := s.wantReps
	if wantF1 >= wantF2 || wantF1 <= 0 {
		t.Fatalf("expected F=1 wantReps (%d) < F=2 wantReps (%d)", wantF1, wantF2)
	}
}

func TestRepFlyLimitDualCap(t *testing.T) {
	mkStripe := func(f, k, maxOwn, avgSize int) *stripe {
		return &stripe{
			first:     1,
			k:         k,
			size:      k * avgSize,
			maxOwn:    maxOwn,
			members:   make([]*sentPacket, k),
			symPerPkt: f,
		}
	}
	sF2 := mkStripe(2, 256, 1256, 1256)
	sF1 := mkStripe(1, 256, 1256, 1256)
	lim2 := sF2.repFlyLimit()
	lim1 := sF1.repFlyLimit()
	// F=1 in-flight bytes must stay roughly equal to F=2, not double.
	bytes2 := lim2 * sF2.repairSymLen()
	bytes1 := lim1 * sF1.repairSymLen()
	if bytes1 > bytes2*11/10 {
		t.Fatalf("F=1 inflight repair bytes (%d) exceeded F=2 (%d)", bytes1, bytes2)
	}
	// Must still allow p=0.65 first batch (475 repairs) without choking.
	if lim1 < 475 {
		t.Fatalf("F=1 N=256 repFlyLimit=%d < 475 (would choke 65%% loss first batch)", lim1)
	}
	// Mixed-size stripe (small avgSize, large maxOwn) is byte-capped tighter than 2*k+8.
	sMixed := mkStripe(1, 256, 1256, 200)
	if sMixed.repFlyLimit() >= lim1/2 {
		t.Fatalf("mixed-size stripe not byte-capped: lim=%d full=%d", sMixed.repFlyLimit(), lim1)
	}
}

func TestWireRepairFrameTypesRoundTrip(t *testing.T) {
	p := binary.AppendUvarint(binary.AppendUvarint(nil, 42), 5)
	p = appendRepair(p, 10, 20, 16, 0x11223344, []byte("half"))
	p = appendRepairFull(p, 100, 255, 256, 0x55667788, []byte("full"))
	p = appendRepairH12(p, 500, 300, 128, 7, []byte("h12row"))

	pn, below, fs, err := parsePacket(p)
	if err != nil || pn != 42 || below != 5 || len(fs) != 3 {
		t.Fatalf("parse failed: pn=%d below=%d len=%d err=%v", pn, below, len(fs), err)
	}
	if fs[0].typ != fRepair || fs[0].off != 10 || fs[0].max != 20 || fs[0].id != 16 || fs[0].seed != 0x11223344 || string(fs[0].data) != "half" {
		t.Fatalf("fRepair mismatch: %+v", fs[0])
	}
	if fs[1].typ != fRepairFull || fs[1].off != 100 || fs[1].max != 255 || fs[1].id != 256 || fs[1].seed != 0x55667788 || string(fs[1].data) != "full" {
		t.Fatalf("fRepairFull mismatch: %+v", fs[1])
	}
	if fs[2].typ != fRepairH12 || fs[2].off != 500 || fs[2].max != 300 || fs[2].id != 128 || fs[2].seed != 7 || string(fs[2].data) != "h12row" {
		t.Fatalf("fRepairH12 mismatch: %+v", fs[2])
	}
}

func TestFullPacketAndHalfPacketEndToEnd(t *testing.T) {
	modes := []struct {
		name    string
		mode    FECMode
		workers int
		wantTyp byte
	}{
		{"half_sync", FECHalf, 0, fRepair},
		{"half_async2", FECHalf, 2, fRepair},
		{"full_sync", FECFull, 0, fRepairFull},
		{"full_async2", FECFull, 2, fRepairFull},
		{"h12_sync", FECH12, 0, fRepairH12},
		{"h12_async2", FECH12, 2, fRepairH12},
		{"auto_sync", FECAuto, 0, 0}, // either fRepairFull or fRepairH12 depending on stripe size
	}
	payload := randomBytes(256 << 10)
	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			var sawRepairMask atomic.Uint32
			var overMTU atomic.Int64
			const mtu = 1300
			cl, sv, _, _ := pair(t, pathSpec{
				rate:       100e6 / 8,
				delay:      15 * time.Millisecond,
				loss:       0.25,
				queueLimit: 60 * time.Millisecond,
			}, func(c *Config) {
				c.TailRepair = true
				c.FECMode = tc.mode
				c.RebuildWorkers = tc.workers
				c.MaxPacket = func() int { return mtu }
				origSend := c.Send
				c.Send = func(p []byte) error {
					if len(p) > mtu {
						overMTU.Add(1)
					}
					if _, _, fs, err := parsePacket(p); err == nil {
						for _, f := range fs {
							if isRepairFrame(f.typ) {
								sawRepairMask.Or(1 << uint(f.typ))
							}
						}
					}
					return origSend(p)
				}
			})
			s, err := cl.Open("bench:1")
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				_, _ = s.Write(payload)
				_ = s.CloseWrite()
			}()
			ss := accept(t, sv, 5*time.Second)
			_ = ss.SetReadDeadline(time.Now().Add(15 * time.Second))
			var got bytes.Buffer
			buf := make([]byte, 32<<10)
			for {
				n, err := ss.Read(buf)
				if n > 0 {
					got.Write(buf[:n])
				}
				if err != nil {
					break
				}
			}
			if !bytes.Equal(got.Bytes(), payload) {
				t.Fatalf("payload mismatch: got %d bytes, want %d", got.Len(), len(payload))
			}
			if overMTU.Load() != 0 {
				t.Fatalf("%d packets exceeded MTU %d", overMTU.Load(), mtu)
			}
			mask := sawRepairMask.Load()
			if tc.wantTyp != 0 && mask&(1<<uint(tc.wantTyp)) == 0 {
				t.Fatalf("repair frame mask 0x%x did not include expected type 0x%02x", mask, tc.wantTyp)
			} else if tc.wantTyp == 0 && mask&((1<<fRepairFull)|(1<<fRepairH12)) == 0 {
				t.Fatalf("auto mode repair mask 0x%x included neither fRepairFull nor fRepairH12", mask)
			}
			if sv.Stats().Rebuilt == 0 {
				t.Fatal("expected rebuilt packets > 0 on 25% loss")
			}
		})
	}
}

func TestRecvSetDedupAndMetadataValidation(t *testing.T) {
	c := newConn(Config{Client: false, Send: func([]byte) error { return nil }})
	now := time.Now()
	c.store.put(1, []byte("p1"), 1, 0, true)
	c.setOf(1).got = 1

	// First repair sets profile=FullDense, k=4, span=3, e=16.
	f := &frame{typ: fRepairFull, off: 1, max: 3, id: 4, seed: 100, data: make([]byte, 16)}
	c.onRepair(f, now, false)
	set := c.setOf(1)
	if len(set.repairs) != 1 || set.profile != profileFullDense || set.F() != 1 {
		t.Fatalf("unexpected set after first repair: len=%d profile=%d F=%d", len(set.repairs), set.profile, set.F())
	}

	// Duplicate same (first, profile, id) must be ignored even if repeated many times.
	for i := 0; i < 100; i++ {
		c.onRepair(f, now, false)
	}
	if len(set.repairs) != 1 {
		t.Fatalf("duplicates were not deduplicated: len=%d", len(set.repairs))
	}

	// Mismatched profile / k / span / e must be rejected.
	c.onRepair(&frame{typ: fRepair, off: 1, max: 3, id: 4, seed: 101, data: make([]byte, 16)}, now, false)
	c.onRepair(&frame{typ: fRepairFull, off: 1, max: 4, id: 4, seed: 102, data: make([]byte, 16)}, now, false)
	c.onRepair(&frame{typ: fRepairFull, off: 1, max: 3, id: 5, seed: 103, data: make([]byte, 16)}, now, false)
	c.onRepair(&frame{typ: fRepairFull, off: 1, max: 3, id: 4, seed: 104, data: make([]byte, 17)}, now, false)
	if len(set.repairs) != 1 {
		t.Fatalf("mismatched metadata repairs accepted: len=%d", len(set.repairs))
	}
}

// mockH12SeedCodec records rowID -> Block seed so mockH12SeedEnc sends
// sequential rowIDs (0, 1, 2, ...) on the wire while decoding via fullDenseCodec,
// with optional rank-deficiency and packet-corruption injection.
type mockH12SeedCodec struct {
	failUntilEqs  int // return Deficit=1 when len(eqs) < failUntilEqs
	corruptMode   string
	releases      atomic.Int64
	decodeCalls   atomic.Int64
	seeds         [256]uint32
	seedRecorded  [256]atomic.Bool
}

func (m *mockH12SeedCodec) NewEncoder(first uint64, members [][]byte) (stripeEncoder, error) {
	inner, err := fullDenseCodec{}.NewEncoder(first, members)
	if err != nil {
		return nil, err
	}
	return &mockH12SeedEnc{m: m, inner: inner}, nil
}

func (m *mockH12SeedCodec) NewDecoder() stripeDecoder {
	return &mockH12SeedDec{m: m, inner: fullDenseCodec{}.NewDecoder()}
}

type mockH12SeedEnc struct {
	m     *mockH12SeedCodec
	inner stripeEncoder
}

func (e *mockH12SeedEnc) E() int { return e.inner.E() }
func (e *mockH12SeedEnc) Repair(r int) (uint32, []byte) {
	seed, coded := e.inner.Repair(r)
	if r >= 0 && r < len(e.m.seeds) {
		e.m.seeds[r] = seed
		e.m.seedRecorded[r].Store(true)
	}
	return uint32(r), coded
}
func (e *mockH12SeedEnc) RepairInto(dst []byte, r int) (uint32, error) {
	id, coded := e.Repair(r)
	copy(dst, coded)
	return id, nil
}
func (e *mockH12SeedEnc) Release() { e.inner.Release() }

type mockH12SeedDec struct {
	m     *mockH12SeedCodec
	inner stripeDecoder
}

func (d *mockH12SeedDec) Decode(first uint64, k, e int, have [][]byte, eqs []stripeEquation) (*stripeDecodeResult, error) {
	d.m.decodeCalls.Add(1)
	if len(eqs) < d.m.failUntilEqs {
		return &stripeDecodeResult{
			Deficit: d.m.failUntilEqs - len(eqs),
			Exact:   true,
			release: func() { d.m.releases.Add(1) },
		}, nil
	}
	mapped := make([]stripeEquation, len(eqs))
	for i, eq := range eqs {
		seed := eq.ID
		if int(eq.ID) < len(d.m.seeds) && d.m.seedRecorded[eq.ID].Load() {
			seed = d.m.seeds[eq.ID]
		}
		mapped[i] = stripeEquation{ID: seed, Coded: eq.Coded}
	}
	res, err := d.inner.Decode(first, k, e, have, mapped)
	if err != nil || res == nil {
		return res, err
	}
	res.release = func() { d.m.releases.Add(1) }
	switch d.m.corruptMode {
	case "badparse":
		res.Packets[0] = []byte{0x00, 0xff, 0xff} // truncated report header
	case "wrongindex":
		// Rewrite MEMBER frame to claim a different stripe index.
		bad := binary.AppendUvarint(binary.AppendUvarint(nil, first), 0)
		bad = appendMember(bad, k-1, 0)
		res.Packets[0] = bad
	case "wrongfirst":
		bad := binary.AppendUvarint(binary.AppendUvarint(nil, first+1000), 0)
		bad = appendMember(bad, res.Missing[0], 0)
		res.Packets[0] = bad
	}
	return res, nil
}

func TestH12MockRankDeficientRetryAndLateOriginal(t *testing.T) {
	for _, async := range []bool{false, true} {
		name := "sync"
		if async {
			name = "async"
		}
		t.Run(name+"_ExtraRepair", func(t *testing.T) {
			mock := &mockH12SeedCodec{failUntilEqs: 3} // 2 missing, so 2 eqs -> rank-deficient; 3rd eq -> solves!
			h := newHand(t, false)
			h.a.cfg.FECMode = FECH12
			h.b.cfg.FECMode = FECH12
			h.a.codecs[profileH12] = mock
			h.b.codecs[profileH12] = mock
			if async {
				h.b.cfg.AsyncRebuild = true
				h.b.cfg.RebuildWorkers = 2
			}
			defer h.b.Close()

			data := randomBytes(6000) // ~5 packets
			s, _ := h.a.Open("h12:1")
			_, _ = s.Write(data)
			h.turn(h.a)
			if len(h.ab) < 4 {
				t.Fatalf("expected >=4 source packets, got %d", len(h.ab))
			}
			// Drop 2 source packets (indices 1 and 2).
			h.wait(20 * time.Millisecond)
			h.deliver(h.b, func(i int, p []byte) bool { return i == 1 || i == 2 })

			// Close stripe on sender and generate 3 H12 repairs manually into receiver.
			st := h.a.stripes[0]
			h.a.stripeClose(st, h.now, 0)
			var repFrames [3]frame
			for r := 0; r < 3; r++ {
				typ, rowID, sym := h.a.stripeRepair(st)
				if typ != fRepairH12 || rowID != uint32(r) {
					t.Fatalf("repair %d: typ=0x%02x rowID=%d, want fRepairH12/%d", r, typ, rowID, r)
				}
				repFrames[r] = frame{typ: typ, off: st.first, max: st.span, id: uint64(st.k), seed: rowID, data: sym}
			}

			// Feed first 2 repairs (equal to missing=2): mock returns Deficit=1!
			h.b.onRepair(&repFrames[0], h.now, false)
			h.b.onRepair(&repFrames[1], h.now, false)
			if async {
				res := <-h.b.rebuildRes
				h.b.onAsyncRebuilt(res, h.now)
			}
			set := h.b.setOf(st.first)
			if set.whole {
				t.Fatal("stripe marked whole despite rank-deficient decode")
			}
			if h.b.rebuilt != 0 {
				t.Fatalf("expected 0 rebuilt after rank-deficient attempt, got %d", h.b.rebuilt)
			}

			// Feed 3rd repair (m+1): must retry and succeed cleanly!
			h.b.onRepair(&repFrames[2], h.now, false)
			if async {
				res := <-h.b.rebuildRes
				h.b.onAsyncRebuilt(res, h.now)
			}
			if !set.whole {
				t.Fatal("stripe not whole after m+1 repair retry")
			}
			if h.b.rebuilt != 2 {
				t.Fatalf("rebuilt=%d, want 2", h.b.rebuilt)
			}
			if got := taken(h.peer()); !bytes.Equal(got, data) {
				t.Fatalf("payload mismatch: got %d want %d", len(got), len(data))
			}
			if mock.releases.Load() < 2 {
				t.Fatalf("expected Release() called on both rank-deficient and solved results, got %d", mock.releases.Load())
			}
		})

		t.Run(name+"_LateOriginalRetry", func(t *testing.T) {
			mock := &mockH12SeedCodec{failUntilEqs: 2} // fails at 1 eq (when 1 missing), then late original completes stripe!
			h := newHand(t, false)
			h.a.cfg.FECMode = FECH12
			h.b.cfg.FECMode = FECH12
			h.a.codecs[profileH12] = mock
			h.b.codecs[profileH12] = mock
			if async {
				h.b.cfg.AsyncRebuild = true
				h.b.cfg.RebuildWorkers = 1
			}
			defer h.b.Close()

			data := randomBytes(4000)
			s, _ := h.a.Open("h12:2")
			_, _ = s.Write(data)
			h.turn(h.a)
			held := append([]byte(nil), h.ab[1]...)
			h.wait(20 * time.Millisecond)
			h.deliver(h.b, func(i int, p []byte) bool { return i == 1 })

			st := h.a.stripes[0]
			h.a.stripeClose(st, h.now, 0)
			typ, rowID, sym := h.a.stripeRepair(st)
			h.b.onRepair(&frame{typ: typ, off: st.first, max: st.span, id: uint64(st.k), seed: rowID, data: sym}, h.now, false)
			if async {
				res := <-h.b.rebuildRes
				h.b.onAsyncRebuilt(res, h.now)
			}
			set := h.b.setOf(st.first)
			if set.whole {
				t.Fatal("stripe marked whole on rank-deficient decode")
			}
			// Now the delayed original packet arrives -> stripe becomes whole cleanly!
			h.b.onPacket(held, h.now)
			if !set.whole {
				t.Fatal("stripe not marked whole after late original arrived")
			}
			if got := taken(h.peer()); !bytes.Equal(got, data) {
				t.Fatalf("payload mismatch after late original: got %d want %d", len(got), len(data))
			}
		})
	}
}

func TestPreCommitRebuildValidationRejectsCorruptPackets(t *testing.T) {
	for _, mode := range []string{"badparse", "wrongindex", "wrongfirst"} {
		for _, async := range []bool{false, true} {
			t.Run(mode, func(t *testing.T) {
				mock := &mockH12SeedCodec{corruptMode: mode}
				h := newHand(t, false)
				h.a.cfg.FECMode = FECH12
				h.b.cfg.FECMode = FECH12
				h.a.codecs[profileH12] = mock
				h.b.codecs[profileH12] = mock
				if async {
					h.b.cfg.AsyncRebuild = true
					h.b.cfg.RebuildWorkers = 1
				}
				defer h.b.Close()

				s, _ := h.a.Open("h12:corrupt")
				_, _ = s.Write(randomBytes(4000))
				h.turn(h.a)
				h.wait(20 * time.Millisecond)
				h.deliver(h.b, func(i int, p []byte) bool { return i == 1 })

				st := h.a.stripes[0]
				h.a.stripeClose(st, h.now, 0)
				typ, rowID, sym := h.a.stripeRepair(st)
				h.b.onRepair(&frame{typ: typ, off: st.first, max: st.span, id: uint64(st.k), seed: rowID, data: sym}, h.now, false)
				if async {
					res := <-h.b.rebuildRes
					h.b.onAsyncRebuilt(res, h.now)
				}
				set := h.b.setOf(st.first)
				if set.whole {
					t.Fatalf("mode=%s async=%v: corrupt rebuild was committed as whole!", mode, async)
				}
				if h.b.rebuilt != 0 {
					t.Fatalf("mode=%s async=%v: rebuilt=%d, want 0", mode, async, h.b.rebuilt)
				}
				if mock.releases.Load() != 1 {
					t.Fatalf("mode=%s async=%v: expected Release() called once, got %d", mode, async, mock.releases.Load())
				}
			})
		}
	}
}
