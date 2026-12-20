// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"fmt"
	"io"
	mrand "math/rand"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFECAutoProfileSelectionRules(t *testing.T) {
	check := func(mode FECMode, k, wantReps, poke int, want stripeProfile) {
		t.Helper()
		c := newConn(Config{Client: true, FECMode: mode, Send: func([]byte) error { return nil }})
		prof, frozen := c.initialStripeProfile(false)
		s := &stripe{
			first:         1,
			k:             k,
			wantReps:      wantReps,
			poke:          poke,
			profile:       prof,
			symPerPkt:     prof.symPerPkt(),
			profileFrozen: frozen,
		}
		c.freezeStripeProfile(s)
		if s.profile != want {
			t.Fatalf("mode=%s k=%d wantReps=%d poke=%d: got profile=%d want=%d", mode, k, wantReps, poke, s.profile, want)
		}
		// Freezing is idempotent once locked.
		s.wantReps = 200
		s.poke = 0
		c.freezeStripeProfile(s)
		if s.profile != want {
			t.Fatalf("profile changed after freeze: got %d want %d", s.profile, want)
		}
	}

	// FECAuto rules.
	check(FECAuto, 32, 40, 0, profileFullDense)   // k < 64 -> dense
	check(FECAuto, 63, 40, 0, profileFullDense)   // k < 64 -> dense
	check(FECAuto, 64, 23, 0, profileFullDense)   // wantReps < 24 -> dense
	check(FECAuto, 256, 10, 0, profileFullDense)  // wantReps < 24 -> dense
	check(FECAuto, 256, 64, 2, profileFullDense)  // PTO poke -> dense
	check(FECAuto, 64, 24, 0, profileH12)         // exact threshold -> H12
	check(FECAuto, 256, 64, 0, profileH12)        // bulk 20% -> H12
	check(FECAuto, 256, 170, 0, profileH12)       // bulk 40% -> H12

	// Explicit FECH12 rules: k==1 stays dense, k>=2 uses H12.
	check(FECH12, 1, 2, 0, profileFullDense)
	check(FECH12, 2, 1, 0, profileH12)
	check(FECH12, 16, 4, 0, profileH12)

	// Explicit FECFull / FECHalf.
	check(FECFull, 256, 170, 0, profileFullDense)
	check(FECHalf, 256, 170, 0, profileHalfDense)
}

func TestH12AndAutoIIDLossSuite(t *testing.T) {
	cases := []struct {
		name    string
		mode    FECMode
		workers int
		loss    float64
		delay   time.Duration
		size    int
		wantH12 bool
	}{
		{"h12_sync_0pct", FECH12, 0, 0.0, 15 * time.Millisecond, 128 << 10, false},
		{"h12_sync_10pct", FECH12, 0, 0.10, 15 * time.Millisecond, 256 << 10, true},
		{"h12_async2_20pct", FECH12, 2, 0.20, 15 * time.Millisecond, 384 << 10, true},
		{"auto_sync_20pct", FECAuto, 0, 0.20, 40 * time.Millisecond, 1 << 20, true},
		{"auto_async2_40pct", FECAuto, 2, 0.40, 15 * time.Millisecond, 384 << 10, true},
		{"h12_sync_65pct", FECH12, 0, 0.65, 15 * time.Millisecond, 192 << 10, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const mtu = 1300
			var overMTU, h12Frames, fullFrames atomic.Int64
			payload := randomBytes(tc.size)
			cl, sv, _, _ := pair(t, pathSpec{
				rate:       200e6 / 8,
				delay:      tc.delay,
				loss:       tc.loss,
				queueLimit: 80 * time.Millisecond,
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
							if f.typ == fRepairH12 {
								h12Frames.Add(1)
							} else if f.typ == fRepairFull {
								fullFrames.Add(1)
							}
						}
					}
					return origSend(p)
				}
			})

			s, err := cl.Open("h12-bulk")
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				_, _ = s.Write(payload)
				_ = s.CloseWrite()
			}()
			ss := accept(t, sv, 5*time.Second)
			_ = ss.SetReadDeadline(time.Now().Add(20 * time.Second))
			got, err := io.ReadAll(ss)
			if err != nil {
				t.Fatalf("read failed: %v (got %d/%d)", err, len(got), len(payload))
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("payload mismatch: got %d want %d", len(got), len(payload))
			}
			if overMTU.Load() != 0 {
				t.Fatalf("%d packets exceeded MTU %d", overMTU.Load(), mtu)
			}
			if tc.wantH12 && h12Frames.Load() == 0 {
				t.Fatalf("expected fRepairH12 frames > 0 (got h12=%d full=%d)", h12Frames.Load(), fullFrames.Load())
			}
			if tc.loss > 0 && sv.Stats().Rebuilt == 0 {
				t.Fatalf("expected rebuilt > 0 on %.0f%% loss", tc.loss*100)
			}
		})
	}
}

func TestFECAutoShortRPCStaysDense(t *testing.T) {
	var h12Frames, fullFrames atomic.Int64
	cl, sv, _, _ := pair(t, pathSpec{
		rate:       100e6 / 8,
		delay:      15 * time.Millisecond,
		loss:       0.20,
		queueLimit: 60 * time.Millisecond,
	}, func(c *Config) {
		c.TailRepair = true
		c.FECMode = FECAuto
		origSend := c.Send
		c.Send = func(p []byte) error {
			if _, _, fs, err := parsePacket(p); err == nil {
				for _, f := range fs {
					if f.typ == fRepairH12 {
						h12Frames.Add(1)
					} else if f.typ == fRepairFull {
						fullFrames.Add(1)
					}
				}
			}
			return origSend(p)
		}
	})

	// Run 8 short 16 KiB RPC exchanges (~14 packets/stripe < 64): FECAuto must
	// keep these short stripes on fullDense (zero H12 pre-coding overhead).
	resp := randomBytes(16 << 10)
	go func() {
		for {
			s, err := sv.Accept(t.Context())
			if err != nil {
				return
			}
			go func(st *Stream) {
				defer st.Close()
				var req [1]byte
				if _, err := io.ReadFull(st, req[:]); err != nil {
					return
				}
				_, _ = st.Write(resp)
				_ = st.CloseWrite()
			}(s)
		}
	}()

	for i := 0; i < 8; i++ {
		s, err := cl.Open(fmt.Sprintf("rpc:%d", i))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = s.Write([]byte{byte(i)})
		_ = s.CloseWrite()
		_ = s.SetReadDeadline(time.Now().Add(10 * time.Second))
		got, err := io.ReadAll(s)
		_ = s.Close()
		if err != nil || !bytes.Equal(got, resp) {
			t.Fatalf("rpc %d failed: len=%d err=%v", i, len(got), err)
		}
	}
	if fullFrames.Load() == 0 {
		t.Fatalf("expected fullDense repair frames for short RPCs, got 0")
	}
	if h12Frames.Load() != 0 {
		t.Fatalf("short 16 KiB RPCs unexpectedly used H12 (%d frames)", h12Frames.Load())
	}
}

func TestH12BurstLossGE8AndConsecutive16(t *testing.T) {
	for _, kind := range []string{"ge8", "burst16"} {
		for _, workers := range []int{0, 2} {
			name := fmt.Sprintf("%s_w%d", kind, workers)
			t.Run(name, func(t *testing.T) {
				payload := randomBytes(384 << 10)
				rng := mrand.New(mrand.NewSource(77))
				bad := false
				pktIdx := 0

				cl, sv, up, _ := pair(t, pathSpec{
					rate:       200e6 / 8,
					delay:      15 * time.Millisecond,
					loss:       0,
					queueLimit: 80 * time.Millisecond,
				}, func(c *Config) {
					c.TailRepair = true
					c.FECMode = FECH12
					c.RebuildWorkers = workers
				})

				up.mu.Lock()
				up.drop = func(p []byte) bool {
					pktIdx++
					if kind == "ge8" {
						// GE8 stationary Markov burst channel: mean bad burst = 8, p = 0.20.
						// P(bad->good) = 1/8 = 0.125; P(good->bad) = 0.2/(8*0.8) = 0.03125.
						drop := bad
						if bad {
							if rng.Float64() < 0.125 {
								bad = false
							}
						} else {
							if rng.Float64() < 0.03125 {
								bad = true
							}
						}
						return drop
					}
					// Deterministic consecutive 16-packet burst drop every 80 packets.
					return pktIdx >= 20 && (pktIdx%80) < 16
				}
				up.mu.Unlock()

				s, err := cl.Open("burst:" + name)
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					_, _ = s.Write(payload)
					_ = s.CloseWrite()
				}()
				ss := accept(t, sv, 5*time.Second)
				_ = ss.SetReadDeadline(time.Now().Add(20 * time.Second))
				got, err := io.ReadAll(ss)
				if err != nil || !bytes.Equal(got, payload) {
					t.Fatalf("%s mismatch: got %d/%d err=%v", name, len(got), len(payload), err)
				}
				if sv.Stats().Rebuilt == 0 {
					t.Fatalf("%s: expected rebuilt > 0", name)
				}
			})
		}
	}
}

func TestH12AbruptCloseNoLeak(t *testing.T) {
	runtime.GC()
	baseG := runtime.NumGoroutine()

	rngUp := mrand.New(mrand.NewSource(101))
	rngDown := mrand.New(mrand.NewSource(202))
	var cl, sv *Conn
	cl = New(Config{
		Client:         true,
		TailRepair:     true,
		FECMode:        FECH12,
		RebuildWorkers: 2,
		MaxPacket:      func() int { return 1300 },
		Send: func(p []byte) error {
			if rngUp.Float64() >= 0.40 {
				sv.Receive(append([]byte(nil), p...))
			}
			return nil
		},
	})
	sv = New(Config{
		Client:         false,
		TailRepair:     true,
		FECMode:        FECH12,
		RebuildWorkers: 2,
		MaxPacket:      func() int { return 1300 },
		Send: func(p []byte) error {
			if rngDown.Float64() >= 0.40 {
				cl.Receive(append([]byte(nil), p...))
			}
			return nil
		},
	})
	s, err := cl.Open("abrupt-h12")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = s.Write(randomBytes(512 << 10)) }()
	time.Sleep(150 * time.Millisecond)
	cl.Close()
	sv.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseG {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("goroutine leak after H12 abrupt Close: base=%d now=%d", baseG, runtime.NumGoroutine())
}

func TestH12WireOverheadWithinTarget(t *testing.T) {
	const transfer = 2 << 20 // 2 MiB (~6.5 stripes of N=256)
	payload := randomBytes(transfer)

	measure := func(mode FECMode, loss float64) float64 {
		cl, sv, _, _ := pair(t, pathSpec{
			rate:       400e6 / 8,
			delay:      20 * time.Millisecond,
			loss:       loss,
			queueLimit: 80 * time.Millisecond,
		}, func(c *Config) {
			c.TailRepair = true
			c.FECMode = mode
		})
		s, err := cl.Open("overhead")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, _ = s.Write(payload)
			_ = s.CloseWrite()
		}()
		ss := accept(t, sv, 5*time.Second)
		_ = ss.SetReadDeadline(time.Now().Add(20 * time.Second))
		got, err := io.ReadAll(ss)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("mode=%s loss=%.2f transfer failed: len=%d err=%v", mode, loss, len(got), err)
		}
		cs, vs := cl.Stats(), sv.Stats()
		bidirIP := float64(cs.SentBytes+28*cs.SentPackets+vs.SentBytes+28*vs.SentPackets) / float64(len(payload))
		return bidirIP
	}

	for _, loss := range []float64{0.10, 0.20, 0.40} {
		// Average 2 runs per loss point to dampen small-sample IID variance.
		fullRatio := (measure(FECFull, loss) + measure(FECFull, loss)) / 2
		h12Ratio := (measure(FECH12, loss) + measure(FECH12, loss)) / 2
		deltaPct := (h12Ratio/fullRatio - 1) * 100
		t.Logf("loss=%.0f%%: full bidirIP=%.4f h12 bidirIP=%.4f (delta=%+.2f%%)", loss*100, fullRatio, h12Ratio, deltaPct)
		if deltaPct > 3.0 {
			t.Fatalf("loss=%.0f%%: H12 bidirIP %.4f exceeded full %.4f by +%.2f%% (> 3%% hard limit)", loss*100, h12Ratio, fullRatio, deltaPct)
		}
	}
}

func TestStripeRecoveryMetrics(t *testing.T) {
	for _, async := range []bool{false, true} {
		name := "sync"
		if async {
			name = "async"
		}
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var events []StripeRecovery
			cl, sv, _, _ := pair(t, pathSpec{
				rate:       200e6 / 8,
				delay:      10 * time.Millisecond,
				loss:       0.20,
				queueLimit: 80 * time.Millisecond,
			}, func(c *Config) {
				c.TailRepair = true
				c.FECMode = FECAuto
				c.AsyncRebuild = async
				if async {
					c.RebuildWorkers = 2
				}
				if !c.Client {
					c.OnStripeRecovered = func(ev StripeRecovery) {
						mu.Lock()
						events = append(events, ev)
						mu.Unlock()
					}
				}
			})
			payload := randomBytes(1 << 20)
			s, err := cl.Open("metrics")
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				_, _ = s.Write(payload)
				_ = s.CloseWrite()
			}()
			ss := accept(t, sv, 5*time.Second)
			_ = ss.SetReadDeadline(time.Now().Add(15 * time.Second))
			got, err := io.ReadAll(ss)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("transfer failed: len=%d err=%v", len(got), err)
			}
			st := sv.Stats()
			mu.Lock()
			n := len(events)
			var h12Count int
			for _, ev := range events {
				if ev.Missing <= 0 || ev.UsedRepairs < ev.NeedSyms {
					t.Fatalf("invalid recovery event: %+v", ev)
				}
				if ev.Profile == FECH12 {
					h12Count++
				}
			}
			mu.Unlock()
			if n == 0 || uint64(n) != st.StripesRebuilt {
				t.Fatalf("events=%d StripesRebuilt=%d (want >0 and equal)", n, st.StripesRebuilt)
			}
			if h12Count == 0 {
				t.Fatalf("expected H12 stripes in 1 MiB 20%% loss transfer, got 0/%d", n)
			}
		})
	}
}

// TestPooledSendBatchAndZeroCopyLifetime exercises pooled txBuf (SendBatch),
// sentPacket recycling, and zero-copy keepSegment/onRepair under 40% loss in
// both sync and 2-worker async modes, verifying bit-exact delivery and zero
// buffer aliasing across flush/stripeClose boundaries.
func TestPooledSendBatchAndZeroCopyLifetime(t *testing.T) {
	payload := randomBytes(1 << 20)
	for _, workers := range []int{0, 2} {
		t.Run(fmt.Sprintf("w%d", workers), func(t *testing.T) {
			cl, sv, _, _ := pair(t, pathSpec{
				rate:       200e6 / 8,
				delay:      20 * time.Millisecond,
				loss:       0.40,
				queueLimit: 80 * time.Millisecond,
			}, func(c *Config) {
				c.TailRepair = true
				c.FECMode = FECAuto
				c.RebuildWorkers = workers
				send := c.Send
				c.SendBatch = func(pkts [][]byte) error {
					for _, p := range pkts {
						if err := send(p); err != nil {
							return err
						}
					}
					return nil
				}
			})
			s, err := cl.Open("pooled-batch")
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				_, _ = s.Write(payload)
				_ = s.CloseWrite()
			}()
			ss := accept(t, sv, 5*time.Second)
			_ = ss.SetReadDeadline(time.Now().Add(20 * time.Second))
			got, err := io.ReadAll(ss)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("w%d mismatch: got %d/%d err=%v", workers, len(got), len(payload), err)
			}
			if sv.Stats().Rebuilt == 0 {
				t.Fatalf("w%d expected rebuilt > 0", workers)
			}
		})
	}
}
