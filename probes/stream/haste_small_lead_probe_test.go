// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Same-package probe for AFK-in-RL/tsubasa @ cd4e0bd67906ea1d8189d64017069c6f2850f776 (v313.43).
//
// Reuses surviving internal/stream helpers (pair, way, simLink, fresh, over) to
// verify the v313.42+ (d2890dc) small-lead haste trigger in conn.go:2119:
//
//   rested := c.pv.InFlight == 0 || c.listed-len(b) < c.pv.MSS && c.pv.InFlight < c.pv.First/2
//
// Specifically:
//   - A single small unacked lead (< MSS in flight) still counts as rested once
//     stripeQuiet closes the lead's burst, so a following 100 KiB page starts a
//     fresh haste burst instead of creeping at steady-state pacing.
//   - Two separate small unacked lead packets (len(unacked) >= 2, total listed
//     still < MSS) also trigger haste (exercising d2890dc's replacement of the
//     old len(c.unacked) == 1 rule with c.listed-len(b) < c.pv.MSS).
//   - A lead >= MSS in flight (while still < First/2) sets rested == false and
//     suppresses haste for the following 100 KiB page.
//
// Stage into a temporary checkout of cd4e0bd/internal/stream/ and run:
//   GOWORK=off go test -v -race -count=1 -run TestHasteSmallLeadProbe ./internal/stream

package stream

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
	"time"
)

type hastePacketSnap struct {
	at             time.Time
	wireLen        int
	listedBefore   int
	unackedBefore  int
	inFlightBefore int
	mss            int
	firstWin       int
	pacing         float64
	hasteOn        bool
	hasteOver      bool
	hastePace      float64
	hasteAt        time.Time
	hasteN         int
	hasteBytes     int
}

func TestHasteSmallLeadProbe(t *testing.T) {
	const (
		oneWay    = 80 * time.Millisecond // 160 ms RTT: wide margin between stripeQuiet (2 ms) and ACK
		linkRate  = 100e6 / 8             // 100 Mbps clean link so haste burst is unconstrained by wire rate
		leadGap   = 15 * time.Millisecond // > stripeQuiet (2 ms) so lead haste ends, << 160 ms RTT so lead stays unacked
		pageBytes = 100 << 10             // 100 KiB page (matching small_then_page)
	)

	cases := []struct {
		name           string
		leads          []int // payload sizes written on distinct lead streams before the page
		wantHaste      bool
		wantMinUnacked int
	}{
		{
			name:           "small_lead_60B_triggers_haste",
			leads:          []int{60},
			wantHaste:      true,
			wantMinUnacked: 1,
		},
		{
			name:           "two_small_leads_below_mss_triggers_haste",
			leads:          []int{60, 60},
			wantHaste:      true,
			wantMinUnacked: 2,
		},
		{
			name:           "large_lead_ge_mss_suppresses_haste",
			leads:          []int{2000},
			wantHaste:      false,
			wantMinUnacked: 2,
		},
	}

	pagePayload := randomBytes(pageBytes)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cl, sv, up, _ := pair(t, pathSpec{rate: linkRate, delay: oneWay}, nil)

			pageDone := make(chan error, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// Server accepts warmup (echoes 16 B), lead streams (drains), and page stream (verifies bytes).
			go func() {
				for {
					s, err := sv.Accept(ctx)
					if err != nil {
						return
					}
					go func(s *Stream) {
						switch s.Addr() {
						case "warmup:1":
							_, _ = io.Copy(s, s)
							_ = s.CloseWrite()
						case "page:1":
							got, err := io.ReadAll(s)
							if err != nil {
								pageDone <- err
								return
							}
							if !bytes.Equal(got, pagePayload) {
								pageDone <- io.ErrUnexpectedEOF
								return
							}
							_, _ = s.Write([]byte("ok"))
							_ = s.CloseWrite()
							pageDone <- nil
						default:
							_, _ = io.Copy(io.Discard, s)
							_ = s.CloseWrite()
						}
					}(s)
				}
			}()

			// 1. Warmup echo so cc.Estimator measures the real 160 ms RTT, then let flight drain completely.
			ws, err := cl.Open("warmup:1")
			if err != nil {
				t.Fatalf("open warmup: %v", err)
			}
			if _, err := ws.Write([]byte("0123456789abcdef")); err != nil {
				t.Fatalf("write warmup: %v", err)
			}
			_ = ws.CloseWrite()
			if _, err := io.ReadAll(ws); err != nil {
				t.Fatalf("read warmup: %v", err)
			}
			time.Sleep(2*oneWay + 60*time.Millisecond)
			_ = fresh(t, cl)

			// 2. Attach race-free watch hook (simLink.send executes synchronously on cl's Conn.run goroutine).
			var snapMu sync.Mutex
			var snaps []hastePacketSnap
			up.mu.Lock()
			up.watch = func(p []byte, _ bool) {
				snap := hastePacketSnap{
					at:             time.Now(),
					wireLen:        len(p),
					listedBefore:   cl.listed,
					unackedBefore:  len(cl.unacked),
					inFlightBefore: cl.pv.InFlight,
					mss:            cl.pv.MSS,
					firstWin:       cl.pv.First,
					pacing:         cl.pv.Pacing,
					hasteOn:        cl.haste.on,
					hasteOver:      cl.haste.over,
					hastePace:      cl.haste.pace,
					hasteAt:        cl.haste.at,
					hasteN:         cl.haste.n,
					hasteBytes:     cl.haste.bytes,
				}
				snapMu.Lock()
				snaps = append(snaps, snap)
				snapMu.Unlock()
			}
			up.mu.Unlock()

			// 3. Emit lead stream(s); fresh(t, cl) between leads ensures separate wire packets.
			for i, n := range tc.leads {
				ls, err := cl.Open("lead:1")
				if err != nil {
					t.Fatalf("open lead %d: %v", i, err)
				}
				if _, err := ls.Write(bytes.Repeat([]byte{'a' + byte(i)}, n)); err != nil {
					t.Fatalf("write lead %d: %v", i, err)
				}
				_ = ls.CloseWrite()
				_ = fresh(t, cl)
			}

			// Wait past stripeQuiet (2 ms) so the lead's haste burst ends, while remaining well within 160 ms RTT.
			time.Sleep(leadGap)
			_ = fresh(t, cl)

			// 4. Send the 100 KiB page while the lead packet(s) remain unacked in flight.
			pageStart := time.Now()
			ps, err := cl.Open("page:1")
			if err != nil {
				t.Fatalf("open page: %v", err)
			}
			if _, err := ps.Write(pagePayload); err != nil {
				t.Fatalf("write page: %v", err)
			}
			_ = ps.CloseWrite()

			ackBuf := make([]byte, 2)
			if _, err := io.ReadFull(ps, ackBuf); err != nil {
				t.Fatalf("read page ack: %v", err)
			}
			if err := <-pageDone; err != nil {
				t.Fatalf("server page verify: %v", err)
			}

			cancel()
			over(cl, sv)

			snapMu.Lock()
			all := append([]hastePacketSnap(nil), snaps...)
			snapMu.Unlock()

			var pageSnaps []hastePacketSnap
			for _, s := range all {
				if !s.at.Before(pageStart) {
					pageSnaps = append(pageSnaps, s)
				}
			}
			if len(pageSnaps) < 5 {
				t.Fatalf("expected >=5 page packets observed, got %d (total=%d)", len(pageSnaps), len(all))
			}

			// Precondition checks on the first page packet (before sendPacket updates listed/haste for it).
			first := pageSnaps[0]
			if first.inFlightBefore <= 0 || first.listedBefore <= 0 {
				t.Fatalf("lead already settled before page: listed=%d inFlight=%d", first.listedBefore, first.inFlightBefore)
			}
			if !first.hasteOver {
				t.Fatalf("lead haste burst did not end before page (hasteOn=%v hasteOver=%v)", first.hasteOn, first.hasteOver)
			}
			if first.unackedBefore < tc.wantMinUnacked {
				t.Fatalf("unackedBefore=%d, want >= %d", first.unackedBefore, tc.wantMinUnacked)
			}
			if first.inFlightBefore >= first.firstWin/2 {
				t.Fatalf("inFlightBefore=%d >= First/2=%d (unexpected cwnd condition)", first.inFlightBefore, first.firstWin/2)
			}
			if tc.wantHaste && first.listedBefore >= first.mss {
				t.Fatalf("expected small lead < MSS: listedBefore=%d mss=%d", first.listedBefore, first.mss)
			}
			if !tc.wantHaste && first.listedBefore < first.mss {
				t.Fatalf("expected large lead >= MSS: listedBefore=%d mss=%d", first.listedBefore, first.mss)
			}

			// Observe haste activation on packet #2+ (right after packet #1 ran conn.go:2119-2125).
			var hasteTriggered bool
			var peakHastePace float64
			for _, s := range pageSnaps[1:] {
				if s.hasteOn && !s.hasteOver && !s.hasteAt.Before(pageStart) {
					hasteTriggered = true
					if s.hastePace > peakHastePace {
						peakHastePace = s.hastePace
					}
				}
			}

			emitSpan := pageSnaps[len(pageSnaps)-1].at.Sub(pageSnaps[0].at)
			t.Logf("listedBefore=%d mss=%d unackedBefore=%d inFlightBefore=%d/%d hasteTriggered=%v hastePace=%.2fMB/s pacing=%.2fMB/s pagePkts=%d emitSpan=%v",
				first.listedBefore, first.mss, first.unackedBefore, first.inFlightBefore, first.firstWin/2,
				hasteTriggered, peakHastePace/1e6, first.pacing/1e6, len(pageSnaps), emitSpan.Round(time.Millisecond))

			if hasteTriggered != tc.wantHaste {
				t.Fatalf("hasteTriggered=%v, want %v (listedBefore=%d mss=%d unackedBefore=%d)",
					hasteTriggered, tc.wantHaste, first.listedBefore, first.mss, first.unackedBefore)
			}
			if tc.wantHaste && peakHastePace <= first.pacing {
				t.Fatalf("expected haste burst pace > steady pacing: hastePace=%.2fMB/s pacing=%.2fMB/s",
					peakHastePace/1e6, first.pacing/1e6)
			}
		})
	}
}
