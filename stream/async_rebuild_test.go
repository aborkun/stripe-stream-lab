// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"crypto/sha256"
	"io"
	mrand "math/rand"
	"runtime"
	"testing"
	"time"
)

func TestAsyncRebuildHeavyLoss(t *testing.T) {
	for _, tc := range []struct {
		name      string
		loss      float64
		size      int
		maxStripe int
	}{
		{"20pct_default", 0.20, 2 << 20, 0},
		{"40pct_default", 0.40, 2 << 20, 0},
		{"20pct_stripe64", 0.20, 1 << 20, 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl, sv, _, _ := pair(t, pathSpec{
				rate:       100e6 / 8,
				delay:      20 * time.Millisecond,
				loss:       tc.loss,
				queueLimit: 80 * time.Millisecond,
			}, func(c *Config) {
				c.TailRepair = true
				c.AsyncRebuild = true
				c.MaxStripe = tc.maxStripe
			})
			defer cl.Close()
			defer sv.Close()

			payload := make([]byte, tc.size)
			rng := mrand.New(mrand.NewSource(99))
			rng.Read(payload)
			wantSum := sha256.Sum256(payload)

			s, err := cl.Open("async:1")
			if err != nil {
				t.Fatal(err)
			}
			errCh := make(chan error, 1)
			go func() {
				_, err := s.Write(payload)
				if err == nil {
					err = s.CloseWrite()
				}
				errCh <- err
			}()

			ss := accept(t, sv, 5*time.Second)
			h := sha256.New()
			n, err := io.Copy(h, ss)
			if err != nil {
				t.Fatalf("read failed after %d/%d bytes: %v", n, len(payload), err)
			}
			if n != int64(len(payload)) {
				t.Fatalf("short read: %d/%d", n, len(payload))
			}
			if err := <-errCh; err != nil {
				t.Fatalf("write failed: %v", err)
			}
			if !bytes.Equal(h.Sum(nil), wantSum[:]) {
				t.Fatal("sha256 mismatch on async rebuilt stream")
			}
			if st := sv.Stats(); st.Rebuilt == 0 {
				t.Fatalf("expected async rebuilds > 0 under %.0f%% loss, got 0", tc.loss*100)
			}
		})
	}

	// Abrupt Close() mid-transfer under 40% loss: zero race, zero deadlock, zero goroutine leak.
	t.Run("AbruptCloseNoLeak", func(t *testing.T) {
		runtime.GC()
		time.Sleep(20 * time.Millisecond)
		baseG := runtime.NumGoroutine()

		for round := 0; round < 5; round++ {
			rngUp := mrand.New(mrand.NewSource(int64(100 + round*2)))
			rngDown := mrand.New(mrand.NewSource(int64(101 + round*2)))
			var cl, sv *Conn
			cl = New(Config{
				Client:       true,
				TailRepair:   true,
				AsyncRebuild: true,
				MaxPacket:    func() int { return 1300 },
				Send: func(p []byte) error {
					if rngUp.Float64() < 0.40 {
						return nil
					}
					cp := append([]byte(nil), p...)
					sv.Receive(cp)
					return nil
				},
			})
			sv = New(Config{
				TailRepair:   true,
				AsyncRebuild: true,
				MaxPacket:    func() int { return 1300 },
				Send: func(p []byte) error {
					if rngDown.Float64() < 0.10 {
						return nil
					}
					cp := append([]byte(nil), p...)
					cl.Receive(cp)
					return nil
				},
			})
			s, err := cl.Open("abrupt:1")
			if err != nil {
				t.Fatal(err)
			}
			doneW := make(chan struct{})
			go func() {
				defer close(doneW)
				buf := make([]byte, 256<<10)
				for i := 0; i < 8; i++ {
					if _, err := s.Write(buf); err != nil {
						return
					}
				}
			}()
			ss := accept(t, sv, 3*time.Second)
			buf := make([]byte, 32<<10)
			_, _ = ss.Read(buf)
			sv.Close()
			cl.Close()
			<-doneW
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			runtime.GC()
			if runtime.NumGoroutine() <= baseG {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("goroutine leak after abrupt Close: baseline=%d now=%d", baseG, runtime.NumGoroutine())
	})

	// Edge cases: stale result after late original completed stripe, and retry
	// when submitted repairs were not independent (rebuilt == nil).
	t.Run("StaleAndRetry", func(t *testing.T) {
		c := newConn(Config{TailRepair: true, AsyncRebuild: true, Send: func([]byte) error { return nil }})
		now := time.Now()
		set1 := c.setOf(10)
		set1.k, set1.span, set1.e, set1.hasMeta = 4, 3, 16, true
		set1.whole = true
		set1.rebuilding = true
		c.rebuildInflight = 1
		released := false
		c.onAsyncRebuilt(rebuildResult{
			first:   10,
			profile: set1.profile,
			missing: 1,
			usedRep: 2,
			res:     &stripeDecodeResult{Missing: []int{0}, Packets: [][]byte{{1, 2, 3}}, release: func() { released = true }},
		}, now)
		if c.rebuildInflight != 0 || set1.rebuilding || c.rebuilt != 0 || !released {
			t.Fatalf("stale result mishandled: inflight=%d rebuilding=%v rebuilt=%d released=%v", c.rebuildInflight, set1.rebuilding, c.rebuilt, released)
		}

		set2 := c.setOf(20)
		set2.k, set2.span, set2.e, set2.hasMeta = 4, 3, 16, true
		set2.rebuilding = true
		c.rebuildInflight = 1
		c.onAsyncRebuilt(rebuildResult{first: 20, profile: set2.profile, missing: 1, usedRep: 2, res: &stripeDecodeResult{Deficit: 1}}, now)
		if c.rebuildInflight != 0 || set2.rebuilding {
			t.Fatalf("nil result did not clear rebuilding: inflight=%d rebuilding=%v", c.rebuildInflight, set2.rebuilding)
		}
	})
}

func TestMultiWorkerAsyncRebuild(t *testing.T) {
	for _, workers := range []int{2, 4} {
		t.Run("workers_"+string(rune('0'+workers)), func(t *testing.T) {
			cl, sv, _, _ := pair(t, pathSpec{
				rate:       200e6 / 8,
				delay:      25 * time.Millisecond,
				loss:       0.40,
				queueLimit: 80 * time.Millisecond,
			}, func(c *Config) {
				c.TailRepair = true
				c.RebuildWorkers = workers
			})
			defer cl.Close()
			defer sv.Close()

			const size = 3 << 20
			payload := make([]byte, size)
			rng := mrand.New(mrand.NewSource(int64(700 + workers)))
			rng.Read(payload)
			wantSum := sha256.Sum256(payload)

			s, err := cl.Open("mw:1")
			if err != nil {
				t.Fatal(err)
			}
			errCh := make(chan error, 1)
			go func() {
				_, err := s.Write(payload)
				if err == nil {
					err = s.CloseWrite()
				}
				errCh <- err
			}()

			ss := accept(t, sv, 5*time.Second)
			h := sha256.New()
			n, err := io.Copy(h, ss)
			if err != nil {
				t.Fatalf("read failed after %d/%d bytes: %v", n, size, err)
			}
			if n != size {
				t.Fatalf("short read: %d/%d", n, size)
			}
			if err := <-errCh; err != nil {
				t.Fatalf("write failed: %v", err)
			}
			if !bytes.Equal(h.Sum(nil), wantSum[:]) {
				t.Fatal("sha256 mismatch on multi-worker async rebuilt stream")
			}
			if st := sv.Stats(); st.Rebuilt == 0 {
				t.Fatal("expected async rebuilds > 0")
			}
		})
	}

	// Abrupt Close() mid-transfer with 4 workers under 40% loss: zero leak, zero race.
	t.Run("AbruptCloseNoLeak4Workers", func(t *testing.T) {
		runtime.GC()
		time.Sleep(20 * time.Millisecond)
		baseG := runtime.NumGoroutine()

		for round := 0; round < 4; round++ {
			rngUp := mrand.New(mrand.NewSource(int64(500 + round*2)))
			rngDown := mrand.New(mrand.NewSource(int64(501 + round*2)))
			var cl, sv *Conn
			cl = New(Config{
				Client:         true,
				TailRepair:     true,
				RebuildWorkers: 4,
				MaxPacket:      func() int { return 1300 },
				Send: func(p []byte) error {
					if rngUp.Float64() < 0.40 {
						return nil
					}
					cp := make([]byte, len(p))
					copy(cp, p)
					sv.Receive(cp)
					return nil
				},
			})
			sv = New(Config{
				TailRepair:     true,
				RebuildWorkers: 4,
				MaxPacket:      func() int { return 1300 },
				Send: func(p []byte) error {
					if rngDown.Float64() < 0.10 {
						return nil
					}
					cp := make([]byte, len(p))
					copy(cp, p)
					cl.Receive(cp)
					return nil
				},
			})
			s, err := cl.Open("mw-abrupt:1")
			if err != nil {
				t.Fatal(err)
			}
			doneW := make(chan struct{})
			go func() {
				defer close(doneW)
				buf := make([]byte, 256<<10)
				for i := 0; i < 12; i++ {
					if _, err := s.Write(buf); err != nil {
						return
					}
				}
			}()
			ss := accept(t, sv, 3*time.Second)
			buf := make([]byte, 64<<10)
			_, _ = ss.Read(buf)
			sv.Close()
			cl.Close()
			<-doneW
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			runtime.GC()
			if runtime.NumGoroutine() <= baseG {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("goroutine leak after multi-worker abrupt Close: baseline=%d now=%d", baseG, runtime.NumGoroutine())
	})
}
