// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDynamicMTUShrinkRepair(t *testing.T) {
	t.Run("downgrade_before_first_repair", func(t *testing.T) {
		var curMTU atomic.Int32
		curMTU.Store(1300)
		var droppedPN1 atomic.Bool
		var sawHalfRepair atomic.Bool
		var oversized atomic.Int32

		var a, b *Conn
		a = New(Config{
			Client:     true,
			TailRepair: true,
			FECMode:    FECAuto,
			InitialRTT: 20 * time.Millisecond,
			MaxPacket:  func() int { return int(curMTU.Load()) },
			Send: func(p []byte) error {
				mp := int(curMTU.Load())
				if len(p) > mp {
					oversized.Add(1)
				}
				pn, _, fs, err := parsePacket(p)
				if err == nil {
					for _, f := range fs {
						if f.typ == fRepair {
							sawHalfRepair.Store(true)
						}
					}
					if pn == 1 && droppedPN1.CompareAndSwap(false, true) {
						curMTU.Store(1200)
						return nil
					}
				}
				b.Receive(append([]byte(nil), p...))
				return nil
			},
		})
		b = New(Config{
			TailRepair: true,
			FECMode:    FECAuto,
			InitialRTT: 20 * time.Millisecond,
			MaxPacket:  func() int { return 1200 },
			Send: func(p []byte) error {
				a.Receive(append([]byte(nil), p...))
				return nil
			},
		})
		defer a.Close()
		defer b.Close()

		payload := randomBytes(1400)
		st, err := a.Open("svc:443")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := st.CloseWrite(); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv, err := b.Accept(ctx)
		if err != nil {
			t.Fatalf("accept failed after MTU shrink downgrade: %v", err)
		}
		got, err := io.ReadAll(srv)
		if err != nil {
			t.Fatalf("read failed: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("payload mismatch: got %d want %d", len(got), len(payload))
		}
		_ = srv.Close()
		_ = st.Close()

		time.Sleep(100 * time.Millisecond)
		stats := a.Stats()
		if oversized.Load() != 0 {
			t.Fatalf("emitted %d oversized packets", oversized.Load())
		}
		if !sawHalfRepair.Load() || stats.Repairs == 0 {
			t.Fatalf("expected F=2 half-packet downgrade repair: sawHalf=%v repairs=%d", sawHalfRepair.Load(), stats.Repairs)
		}
		if stats.Turns[1] > 20 {
			t.Fatalf("excessive timer turns after downgrade: %d", stats.Turns[1])
		}
	})

	t.Run("shrink_after_first_f1_repair_and_recovery", func(t *testing.T) {
		var curMTU atomic.Int32
		curMTU.Store(1300)
		var droppedPN1 atomic.Bool
		var droppedFirstRep atomic.Bool
		var oversized atomic.Int32

		var a, b *Conn
		a = New(Config{
			Client:     true,
			TailRepair: true,
			FECMode:    FECFull,
			InitialRTT: 20 * time.Millisecond,
			MaxPacket:  func() int { return int(curMTU.Load()) },
			Send: func(p []byte) error {
				mp := int(curMTU.Load())
				if len(p) > mp {
					oversized.Add(1)
				}
				pn, _, fs, err := parsePacket(p)
				if err == nil {
					if pn == 1 && droppedPN1.CompareAndSwap(false, true) {
						return nil
					}
					for _, f := range fs {
						if f.typ == fRepairFull && droppedFirstRep.CompareAndSwap(false, true) {
							// Shrink MTU right after the first F=1 repair row was emitted & lost.
							curMTU.Store(1200)
							return nil
						}
					}
				}
				b.Receive(append([]byte(nil), p...))
				return nil
			},
		})
		b = New(Config{
			TailRepair: true,
			FECMode:    FECFull,
			InitialRTT: 20 * time.Millisecond,
			MaxPacket:  func() int { return 1300 },
			Send: func(p []byte) error {
				a.Receive(append([]byte(nil), p...))
				return nil
			},
		})
		defer a.Close()
		defer b.Close()

		payload := randomBytes(1400)
		st, err := a.Open("svc:443")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := st.CloseWrite(); err != nil {
			t.Fatal(err)
		}

		// Wait until first F=1 repair was emitted & dropped (MTU now 1200).
		deadline := time.Now().Add(2 * time.Second)
		for !droppedFirstRep.Load() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !droppedFirstRep.Load() {
			t.Fatal("first F=1 repair was never emitted")
		}

		// Hold shrunk MTU for 120ms and verify no timer spin storm.
		beforeTurns := a.Stats().Turns[1]
		time.Sleep(120 * time.Millisecond)
		afterTurns := a.Stats().Turns[1]
		if delta := afterTurns - beforeTurns; delta > 15 {
			t.Fatalf("timer spin storm while F=1 stripe MTU-blocked: %d timer turns in 120ms", delta)
		}
		if oversized.Load() != 0 {
			t.Fatalf("emitted %d oversized packets during shrunk MTU", oversized.Load())
		}

		// Also verify a smaller second stream opened while stripe 1 is MTU-blocked
		// can still make progress and deliver data at MTU=1200.
		stSmall, err := a.Open("small:80")
		if err != nil {
			t.Fatal(err)
		}
		smallData := []byte("small-payload-while-blocked")
		if _, err := stSmall.Write(smallData); err != nil {
			t.Fatal(err)
		}
		_ = stSmall.CloseWrite()

		// Now restore MTU back to 1300 and verify BOTH streams complete cleanly.
		curMTU.Store(1300)

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		gotByAddr := map[string][]byte{}
		for len(gotByAddr) < 2 {
			srv, err := b.Accept(ctx)
			if err != nil {
				t.Fatalf("accept stream %d after MTU recovery failed: %v", len(gotByAddr)+1, err)
			}
			data, err := io.ReadAll(srv)
			if err != nil {
				t.Fatalf("read %s failed: %v", srv.Addr(), err)
			}
			gotByAddr[srv.Addr()] = data
			_ = srv.Close()
		}
		_ = st.Close()
		_ = stSmall.Close()

		if !bytes.Equal(gotByAddr["svc:443"], payload) {
			t.Fatalf("svc:443 payload mismatch after recovery: got %d want %d", len(gotByAddr["svc:443"]), len(payload))
		}
		if !bytes.Equal(gotByAddr["small:80"], smallData) {
			t.Fatalf("small:80 payload mismatch: got %q want %q", gotByAddr["small:80"], smallData)
		}
		if oversized.Load() != 0 {
			t.Fatalf("emitted %d oversized packets overall", oversized.Load())
		}
	})

	t.Run("shrink_below_even_half_no_spin", func(t *testing.T) {
		var curMTU atomic.Int32
		curMTU.Store(1300)
		var droppedPN1 atomic.Bool
		var oversized atomic.Int32

		var a, b *Conn
		a = New(Config{
			Client:     true,
			TailRepair: true,
			FECMode:    FECAuto,
			InitialRTT: 20 * time.Millisecond,
			MaxPacket:  func() int { return int(curMTU.Load()) },
			Send: func(p []byte) error {
				mp := int(curMTU.Load())
				if len(p) > mp {
					oversized.Add(1)
				}
				pn, _, _, err := parsePacket(p)
				if err == nil && pn == 1 && droppedPN1.CompareAndSwap(false, true) {
					// Shrink to 400 B where even F=2 (~640 B) cannot fit.
					curMTU.Store(400)
					return nil
				}
				b.Receive(append([]byte(nil), p...))
				return nil
			},
		})
		b = New(Config{
			TailRepair: true,
			FECMode:    FECAuto,
			InitialRTT: 20 * time.Millisecond,
			MaxPacket:  func() int { return 400 },
			Send: func(p []byte) error {
				a.Receive(append([]byte(nil), p...))
				return nil
			},
		})
		defer a.Close()
		defer b.Close()

		st, err := a.Open("tiny:443")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Write(randomBytes(1400)); err != nil {
			t.Fatal(err)
		}
		_ = st.CloseWrite()

		deadline := time.Now().Add(time.Second)
		for !droppedPN1.Load() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(30 * time.Millisecond)
		beforeTurns := a.Stats().Turns[1]
		time.Sleep(120 * time.Millisecond)
		afterTurns := a.Stats().Turns[1]
		if delta := afterTurns - beforeTurns; delta > 15 {
			t.Fatalf("timer spin storm when even F=2 cannot fit MTU=400: %d turns in 120ms", delta)
		}
		if oversized.Load() != 0 {
			t.Fatalf("emitted %d oversized packets at MTU=400", oversized.Load())
		}
	})
}

func TestStripeDoneConfirmsFramesWhenGotEqualsK(t *testing.T) {
	t.Run("stepped_tally_with_earlier_hole", func(t *testing.T) {
		c := newConn(Config{
			Client:     true,
			TailRepair: true,
			FECMode:    FECAuto,
			MaxStripe:  64,
			MaxPacket:  func() int { return 1200 },
			Send:       func(p []byte) error { return nil },
		})
		now := time.Now()
		s, err := c.Open("hole:443")
		if err != nil {
			t.Fatal(err)
		}
		// Send PN1 (OPEN) and close stripe 1 immediately.
		c.sendAll(now)
		if len(c.stripes) != 1 {
			t.Fatalf("expected 1 stripe after OPEN, got %d", len(c.stripes))
		}
		c.stripeClose(c.stripes[0], now, 0)

		// Write 2400 B + FIN into stripe 2, advancing pacing clock until FIN is sent.
		s.mu.Lock()
		s.sendQ.push(randomBytes(2400))
		s.writeClosed = true
		s.mu.Unlock()
		for i := 0; i < 16; i++ {
			now = now.Add(time.Millisecond)
			if c.nextSend.After(now) {
				now = c.nextSend
			}
			c.sendAll(now)
			s.mu.Lock()
			finSent := s.finSent
			s.mu.Unlock()
			if finSent {
				break
			}
		}
		s.mu.Lock()
		if !s.finSent || s.unacked != 2400 || s.finAcked {
			t.Fatalf("setup failed: finSent=%v unacked=%d finAcked=%v", s.finSent, s.unacked, s.finAcked)
		}
		s.mu.Unlock()
		if len(c.stripes) < 2 {
			t.Fatalf("expected >= 2 stripes, got %d", len(c.stripes))
		}
		s2 := c.stripes[1]
		c.stripeClose(s2, now, 0)

		// Deliver a TALLY where PN1 is still missing (t.next=1), settled is past
		// stripe 2, and stripe 2 reports got==k with whole==false.
		lastPN := s2.first + s2.span
		c.onTally(&tally{
			largest: lastPN,
			next:    1,
			settled: lastPN + 1,
			stripes: []heldStripe{
				{first: s2.first, packets: s2.k, repairs: 0, whole: false},
			},
		}, now.Add(10*time.Millisecond))
		c.stripesReview(now.Add(10 * time.Millisecond))

		if !s2.done {
			t.Fatal("expected stripe 2 to be done after got==k and fly==0")
		}
		s.mu.Lock()
		unacked, finAcked := s.unacked, s.finAcked
		s.mu.Unlock()
		if unacked != 0 || !finAcked {
			t.Fatalf("stripeDone leaked frame confirmations: unacked=%d finAcked=%v", unacked, finAcked)
		}

		// Also verify an abandoned incomplete datagram-only stripe (got < k) does
		// NOT falsely mark its lost member packets as p.in.
		dgs := &stripe{first: 999, k: 2, must: 0, closed: true, got: 1, fly: 0}
		p0 := &sentPacket{pn: 999}
		p1 := &sentPacket{pn: 1000}
		dgs.members = []*sentPacket{p0, p1}
		c.live++
		c.stripeDone(dgs)
		if p0.in || p1.in {
			t.Fatalf("incomplete datagram stripe falsely confirmed memberIn: p0.in=%v p1.in=%v", p0.in, p1.in)
		}
	})

	t.Run("live_delayed_reverse_feedback", func(t *testing.T) {
		var droppedPN1 atomic.Bool
		var a, b *Conn
		a = New(Config{
			Client:     true,
			TailRepair: true,
			FECMode:    FECAuto,
			MaxStripe:  256,
			InitialRTT: 25 * time.Millisecond,
			MaxPacket:  func() int { return 1200 },
			Send: func(p []byte) error {
				pn, _, _, err := parsePacket(p)
				if err == nil && pn == 1 && droppedPN1.CompareAndSwap(false, true) {
					return nil
				}
				b.Receive(append([]byte(nil), p...))
				return nil
			},
		})
		b = New(Config{
			TailRepair: true,
			FECMode:    FECAuto,
			MaxStripe:  256,
			InitialRTT: 25 * time.Millisecond,
			MaxPacket:  func() int { return 1200 },
			Send: func(p []byte) error {
				cp := append([]byte(nil), p...)
				time.AfterFunc(12*time.Millisecond, func() {
					a.Receive(cp)
				})
				return nil
			},
		})
		defer a.Close()
		defer b.Close()

		st, err := a.Open("delayed:443")
		if err != nil {
			t.Fatal(err)
		}
		// Let PN1 (OPEN) be sent, dropped, and closed as its own stripe.
		time.Sleep(25 * time.Millisecond)

		payload := randomBytes(1400)
		if _, err := st.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := st.CloseWrite(); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv, err := b.Accept(ctx)
		if err != nil {
			t.Fatalf("accept failed: %v", err)
		}
		got, err := io.ReadAll(srv)
		if err != nil {
			t.Fatalf("server read failed: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("payload mismatch: got %d want %d", len(got), len(payload))
		}
		_ = srv.CloseWrite()
		_ = srv.Close()
		_, _ = io.ReadAll(st)
		_ = st.Close()

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if a.Stats().Streams == 0 && b.Stats().Streams == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		st.mu.Lock()
		unacked, finAcked := st.unacked, st.finAcked
		st.mu.Unlock()
		if a.Stats().Streams != 0 || unacked != 0 || !finAcked {
			t.Fatalf("stream not cleanly confirmed/reaped: a.Streams=%d b.Streams=%d unacked=%d finAcked=%v",
				a.Stats().Streams, b.Stats().Streams, unacked, finAcked)
		}
	})
}

func TestGoneWithSendBatchOnly(t *testing.T) {
	var mu sync.Mutex
	var batchPkts [][]byte
	c := newConn(Config{
		Client:    true,
		Send:      nil,
		MaxPacket: func() int { return 1200 },
		SendBatch: func(pkts [][]byte) error {
			mu.Lock()
			for _, p := range pkts {
				batchPkts = append(batchPkts, append([]byte(nil), p...))
			}
			mu.Unlock()
			return nil
		},
	})
	// Feed a TALLY whose largest > c.pn (c.pn == 0) to trigger c.gone().
	c.onTally(&tally{largest: 42, next: 43, settled: 43}, time.Now())

	select {
	case <-c.Done():
	default:
		t.Fatal("expected Conn to be closed after gone()")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(batchPkts) != 1 {
		t.Fatalf("expected 1 GONE packet via SendBatch, got %d", len(batchPkts))
	}
	_, _, fs, err := parsePacket(batchPkts[0])
	if err != nil || len(fs) != 1 || fs[0].typ != fGone {
		t.Fatalf("unexpected GONE packet: err=%v frames=%+v", err, fs)
	}
}

func TestDynamicMTUOpenReapLockOrderAndSecondDatagram(t *testing.T) {
	t.Run("unsendable_open_reaped_and_sendq_freed", func(t *testing.T) {
		curMTU := 0
		c := newConn(Config{
			Client:    true,
			MaxPacket: func() int { return curMTU },
			Send:      func(p []byte) error { return nil },
		})
		const numStreams = 10
		streams := make([]*Stream, 0, numStreams)
		for i := 0; i < numStreams; i++ {
			s, err := c.Open(strings.Repeat("x", 250))
			if err != nil {
				t.Fatalf("open %d at MTU=0 failed: %v", i, err)
			}
			if _, err := s.Write(make([]byte, 8192)); err != nil {
				t.Fatalf("write %d failed: %v", i, err)
			}
			streams = append(streams, s)
		}

		curMTU = minPacketBytes
		c.sendAll(time.Now())
		c.reap()
		c.publish()

		if st := c.Stats(); st.Streams != 0 {
			t.Fatalf("unsendable OPEN streams leaked: Streams=%d want 0", st.Streams)
		}
		if c.wantSend() {
			t.Fatal("wantSend still true after failing unsendable OPEN streams")
		}
		for i, s := range streams {
			s.mu.Lock()
			qlen := s.sendQ.len()
			serr := s.err
			s.mu.Unlock()
			if qlen != 0 {
				t.Fatalf("stream %d sendQ leaked %d bytes", i, qlen)
			}
			if serr == nil {
				t.Fatalf("stream %d missing error", i)
			}
		}
	})

	t.Run("open_maxpacket_callback_calls_stats_no_deadlock", func(t *testing.T) {
		var c *Conn
		c = newConn(Config{
			Client: true,
			MaxPacket: func() int {
				if c != nil {
					_ = c.Stats()
				}
				return 1200
			},
			Send: func(p []byte) error { return nil },
		})
		done := make(chan error, 1)
		go func() {
			_, err := c.Open("reentrant:443")
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Open failed: %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("deadlock: MaxPacket calling Stats() inside Open() hung")
		}
	})

	t.Run("second_datagram_uses_solo_half", func(t *testing.T) {
		curMTU := 1300
		var wire [][]byte
		c := newConn(Config{
			Client:    true,
			MaxPacket: func() int { return curMTU },
			Send: func(p []byte) error {
				if len(p) > curMTU {
					t.Errorf("emitted %d > curMTU %d", len(p), curMTU)
				}
				wire = append(wire, append([]byte(nil), p...))
				return nil
			},
		})
		srv := newConn(Config{
			MaxPacket: func() int { return 1240 },
			Send:      func(p []byte) error { return nil },
		})
		s, err := c.Open("udp:peer:443")
		if err != nil {
			t.Fatal(err)
		}
		// Send OPEN first so both datagrams compete in the same sendAll call.
		c.sendAll(time.Now())
		for _, p := range wire {
			srv.onPacket(p, time.Now())
		}
		wire = nil

		d1 := []byte{0x42}
		d2 := randomBytes(c.MaxDatagram()) // 1216 B at MTU=1300
		if err := s.SendDatagram(d1); err != nil {
			t.Fatal(err)
		}
		if err := s.SendDatagram(d2); err != nil {
			t.Fatal(err)
		}

		// Shrink MTU to 1240: ownLimit = 1190, soloHalf limit = 1234.
		curMTU = 1240
		c.sendAll(time.Now())
		c.publish()

		if st := c.Stats(); st.DatagramsSent != 2 || st.DatagramsDropped != 0 {
			t.Fatalf("second datagram dropped on MTU shrink: sent=%d dropped=%d", st.DatagramsSent, st.DatagramsDropped)
		}
		for _, p := range wire {
			srv.onPacket(p, time.Now())
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		peerStream, err := srv.Accept(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got1, err := peerStream.ReadDatagram()
		if err != nil || !bytes.Equal(got1, d1) {
			t.Fatalf("first datagram mismatch: err=%v len=%d", err, len(got1))
		}
		got2, err := peerStream.ReadDatagram()
		if err != nil || !bytes.Equal(got2, d2) {
			t.Fatalf("second datagram mismatch: err=%v len=%d want=%d", err, len(got2), len(d2))
		}
	})
}

type slowCountingCodec struct {
	inner    stripeCodec
	delay    time.Duration
	created  *atomic.Int64
	released *atomic.Int64
}

func (sc slowCountingCodec) NewEncoder(first uint64, members [][]byte) (stripeEncoder, error) {
	return sc.inner.NewEncoder(first, members)
}

func (sc slowCountingCodec) NewDecoder() stripeDecoder {
	return &slowCountingDecoder{
		inner:    sc.inner.NewDecoder(),
		delay:    sc.delay,
		created:  sc.created,
		released: sc.released,
	}
}

type slowCountingDecoder struct {
	inner    stripeDecoder
	delay    time.Duration
	created  *atomic.Int64
	released *atomic.Int64
}

func (d *slowCountingDecoder) Decode(first uint64, k, e int, have [][]byte, eqs []stripeEquation) (*stripeDecodeResult, error) {
	time.Sleep(d.delay)
	res, err := d.inner.Decode(first, k, e, have, eqs)
	if res != nil {
		d.created.Add(1)
		orig := res.release
		var once sync.Once
		res.release = func() {
			once.Do(func() {
				if orig != nil {
					orig()
				}
				d.released.Add(1)
			})
		}
	}
	return res, err
}

type failingRepairEncoder struct {
	e int
}

func (f *failingRepairEncoder) E() int                     { return f.e }
func (f *failingRepairEncoder) Repair(int) (uint32, []byte) { return 0, nil }
func (f *failingRepairEncoder) RepairInto([]byte, int) (uint32, error) {
	return 0, errors.New("injected repair failure")
}
func (f *failingRepairEncoder) Release() {}

func TestAsyncWorkerCleanShutdownAndValidation(t *testing.T) {
	t.Run("async_close_releases_all_results", func(t *testing.T) {
		var created, released atomic.Int64
		c := newConn(Config{
			AsyncRebuild:   true,
			RebuildWorkers: 4,
			MaxPacket:      func() int { return 1200 },
			Send:           func(p []byte) error { return nil },
		})
		c.codecs[profileH12] = slowCountingCodec{
			inner:    h12StripeCodec{},
			delay:    5 * time.Millisecond,
			created:  &created,
			released: &released,
		}

		// Build 8 valid H12 stripes and enqueue async rebuild jobs for all of them.
		const k = 4
		members := make([][]byte, k)
		for i := 0; i < k; i++ {
			pn := uint64(i + 1)
			b := putUv(putUv(nil, pn), 0)
			b = appendStreamHeader(b, 1, uint64(i*64), 64, false)
			b = append(b, randomBytes(64)...)
			b = appendMember(b, i, pn-1)
			members[i] = b
		}
		enc, err := h12StripeCodec{}.NewEncoder(1, members)
		if err != nil {
			t.Fatal(err)
		}
		defer enc.Release()
		id0, sym0 := enc.Repair(0)

		for s := 0; s < 8; s++ {
			first := uint64(1 + s*10)
			set := c.setOf(first)
			set.hasMeta, set.k, set.span, set.e, set.profile, set.rebuilding = true, k, k-1, enc.E(), profileH12, true
			have := make([][]byte, k)
			copy(have[1:], members[1:])
			c.enqueueRebuild(rebuildJob{
				first:   first,
				k:       k,
				e:       enc.E(),
				profile: profileH12,
				missing: 1,
				usedRep: 1,
				have:    have,
				eqs:     []stripeEquation{{ID: id0, Coded: sym0}},
			})
		}

		// Let workers pick up jobs, then close and run releaseStripeResources.
		time.Sleep(2 * time.Millisecond)
		c.Close()
		c.releaseStripeResources()

		if gotC, gotR := created.Load(), released.Load(); gotC != gotR {
			t.Fatalf("leaked async decode results on Close: created=%d released=%d", gotC, gotR)
		}
		if len(c.sets) != 0 || len(c.gatherHave) != 0 || c.store.slots != nil {
			t.Fatalf("retained receiver buffers after releaseStripeResources")
		}
	})

	t.Run("validate_rebuilt_strict_checks", func(t *testing.T) {
		c := newConn(Config{MaxPacket: func() int { return 1200 }, Send: func(p []byte) error { return nil }})
		set := &recvSet{first: 10, span: 5, k: 4}

		makeValid := func(pn, below uint64, idx int) []byte {
			b := putUv(putUv(nil, pn), below)
			b = append(b, fPing)
			b = appendMember(b, idx, pn-set.first)
			return b
		}

		// 1. Valid packet passes.
		if !c.validateRebuilt(set, []int{1}, [][]byte{makeValid(11, 1, 1)}) {
			t.Fatal("valid rebuilt packet rejected")
		}

		// 2. Leading report prefix (pkt[0] == 0) rejected.
		withReport := reportPart(nil, []byte{fSeen, 0, 1})
		withReport = append(withReport, makeValid(11, 1, 1)...)
		if c.validateRebuilt(set, []int{1}, [][]byte{withReport}) {
			t.Fatal("rebuilt packet with leading report prefix accepted")
		}

		// 3. below > pn rejected.
		if c.validateRebuilt(set, []int{1}, [][]byte{makeValid(11, 12, 1)}) {
			t.Fatal("rebuilt packet with below > pn accepted")
		}

		// 4. Non-trailing fMember rejected.
		nonTrailing := putUv(putUv(nil, 11), 1)
		nonTrailing = appendMember(nonTrailing, 1, 1)
		nonTrailing = append(nonTrailing, fPing)
		if c.validateRebuilt(set, []int{1}, [][]byte{nonTrailing}) {
			t.Fatal("rebuilt packet with non-trailing MEMBER accepted")
		}

		// 5. Duplicate fMember rejected.
		dupMember := makeValid(11, 1, 1)
		dupMember = appendMember(dupMember, 1, 1)
		if c.validateRebuilt(set, []int{1}, [][]byte{dupMember}) {
			t.Fatal("rebuilt packet with duplicate MEMBER accepted")
		}

		// 6. Store conflict with another member at pn rejected, while identical
		// late original (same first, same index) is allowed.
		c.store.put(11, []byte("other"), 10, 2, true)
		if c.validateRebuilt(set, []int{1}, [][]byte{makeValid(11, 1, 1)}) {
			t.Fatal("rebuilt packet conflicting with existing store member accepted")
		}
		c.store.put(12, []byte("same"), 10, 1, true)
		if !c.validateRebuilt(set, []int{1}, [][]byte{makeValid(12, 1, 1)}) {
			t.Fatal("late original with matching (first, index) rejected")
		}
	})

	t.Run("failed_repair_into_does_not_corrupt_counters", func(t *testing.T) {
		var sentCount int
		c := newConn(Config{
			Client:    true,
			MaxPacket: func() int { return 1200 },
			Send: func(p []byte) error {
				sentCount++
				return nil
			},
		})
		s := &stripe{
			first:         1,
			k:             2,
			span:          1,
			maxOwn:        500,
			closed:        true,
			profile:       profileH12,
			symPerPkt:     1,
			profileFrozen: true,
			enc:           &failingRepairEncoder{e: 502},
			poke:          1,
		}
		c.stripes = append(c.stripes, s)
		c.live = 1
		c.stripeQueue(s)

		sent, eliciting := c.sendPacket(time.Now(), 1200, true, false)
		if sent || eliciting || sentCount != 0 {
			t.Fatalf("failed RepairInto emitted packet: sent=%v eliciting=%v sentCount=%d", sent, eliciting, sentCount)
		}
		if s.nextR != 0 || s.repFly != 0 || c.repairsSent != 0 {
			t.Fatalf("failed RepairInto corrupted counters: nextR=%d repFly=%d repairsSent=%d", s.nextR, s.repFly, c.repairsSent)
		}
	})
}

func TestOutOfSpanRescueRepairUnblocksBase(t *testing.T) {
	var emitted [][]byte
	cl := newConn(Config{
		Client:    true,
		MaxPacket: func() int { return 1200 },
		FECMode:   FECFull,
		Send: func(p []byte) error {
			emitted = append(emitted, append([]byte(nil), p...))
			return nil
		},
	})
	sv := newConn(Config{
		Client:    false,
		MaxPacket: func() int { return 1200 },
		Send:      func(p []byte) error { return nil },
	})

	st, err := cl.Open("rescue")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	payload := make([]byte, 2000)
	for i := range payload {
		payload[i] = byte(i*31 + 7)
	}
	if _, err := st.Write(payload); err != nil {
		t.Fatalf("Write: %v", err)
	}
	now := time.Now()
	for len(emitted) < 2 {
		ok, _ := cl.sendPacket(now, 1200, true, false)
		if !ok {
			t.Fatalf("expected 2 data packets, got %d", len(emitted))
		}
	}
	// Close the 2-packet stripe and generate one F=1 full-packet repair.
	cl.stripeClose(cl.stripes[0], now, 0)
	cl.stripes[0].poke = 1
	cl.stripeQueue(cl.stripes[0])
	if ok, _ := cl.sendPacket(now, 1200, true, false); !ok || len(emitted) < 3 {
		t.Fatalf("expected repair packet, got %d emitted", len(emitted))
	}

	// Deliver only packet 2 (idx=1) of stripe 1 so packet 1 (idx=0) is missing
	// and pins sv.store.base at 1.
	sv.onPacket(emitted[1], now)
	set, ok := sv.findSet(1)
	if !ok || sv.sets[set].whole {
		t.Fatalf("expected incomplete stripe 1 on receiver (ok=%v)", ok)
	}
	sv.ackNow = false

	// Rewrite the repair packet's packet number to sit beyond maxRecvSpan above
	// base (simulating a high-BDP sender whose pn outran base+maxRecvSpan before
	// sending rescue repairs for the pinned oldest stripe).
	_, _, frames, err := parsePacket(emitted[2])
	if err != nil {
		t.Fatalf("parse repair: %v", err)
	}
	var repFrame *frame
	for i := range frames {
		if frames[i].typ == fRepairFull || frames[i].typ == fRepair || frames[i].typ == fRepairH12 {
			repFrame = &frames[i]
			break
		}
	}
	if repFrame == nil {
		t.Fatalf("no repair frame found in %+v", frames)
	}
	farPN := uint64(1) + maxRecvSpan + 100
	rescuePkt := putUv(putUv(nil, farPN), farPN-1) // pn=farPN, below=farPN-1 => watermark=1
	rescuePkt = appendRepairFrame(rescuePkt, repFrame.typ, repFrame.off, repFrame.max, int(repFrame.id), repFrame.seed, repFrame.data)

	sv.onPacket(rescuePkt, now)

	idx, ok := sv.findSet(1)
	if !ok || !sv.sets[idx].whole {
		t.Fatalf("out-of-span rescue repair failed to rebuild pinned stripe 1 (ok=%v)", ok)
	}
	if !sv.ackNow {
		t.Fatal("expected sv.ackNow=true after out-of-span rescue repair")
	}
}

