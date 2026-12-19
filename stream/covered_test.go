// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"math"
	"testing"
)

func stockBinomRow(n int, q float64) []float64 {
	row := make([]float64, n+1)
	if n == 0 {
		row[0] = 1
		return row
	}
	mode := int(float64(n+1) * q)
	if mode > n {
		mode = n
	}
	lg := func(x int) float64 { v, _ := math.Lgamma(float64(x) + 1); return v }
	row[mode] = math.Exp(lg(n) - lg(mode) - lg(n-mode) + float64(mode)*math.Log(q) + float64(n-mode)*math.Log1p(-q))
	odds := q / (1 - q)
	for i := mode; i < n; i++ {
		row[i+1] = row[i] * float64(n-i) / float64(i+1) * odds
	}
	for i := mode; i > 0; i-- {
		row[i-1] = row[i] * float64(i) / float64(n-i+1) / odds
	}
	return row
}

func stockCovered(p float64, need, srcs, reps int) float64 {
	if need <= 0 && srcs == 0 {
		return 1
	}
	if p <= 0 {
		if reps >= need {
			return 1
		}
		return 0
	}
	if reps < need {
		return 0
	}
	atLeast := stockBinomRow(reps, 1-p)
	sum := 0.0
	for m := reps; m >= 0; m-- {
		sum += atLeast[m]
		atLeast[m] = sum
	}
	at := func(m int) float64 {
		if m <= 0 {
			return 1
		}
		if m > reps {
			return 0
		}
		return atLeast[m]
	}
	if srcs == 0 {
		return at(need)
	}
	chance := 0.0
	for y, py := range stockBinomRow(srcs, p) {
		if py > 0 {
			chance += py * at(need+2*y)
		}
	}
	return chance
}

func TestCoveredAndStripeWantsEquivalence(t *testing.T) {
	c := newConn(Config{Client: true, Send: func([]byte) error { return nil }})

	// 1. Direct covered() float64 accuracy check (< 1e-12 vs stock).
	for _, p := range []float64{0, 0.003, 0.02, 0.1, 0.2, 0.35, 0.5, 0.7, 0.8} {
		for _, srcs := range []int{0, 1, 8, 64, 256} {
			for _, need := range []int{-4, 0, 1, 2, 15, 60} {
				for _, reps := range []int{0, 1, 4, 20, 80, 200, 340} {
					got := c.covered(p, need, srcs, reps)
					want := stockCovered(p, need, srcs, reps)
					if math.Abs(got-want) > 1e-12 {
						t.Fatalf("p=%v need=%d srcs=%d reps=%d: got %.15g want %.15g (diff=%g)",
							p, need, srcs, reps, got, want, math.Abs(got-want))
					}
					gotStandalone := covered(p, need, srcs, reps)
					if math.Abs(gotStandalone-want) > 1e-12 {
						t.Fatalf("standalone p=%v need=%d srcs=%d reps=%d: got %.15g want %.15g",
							p, need, srcs, reps, gotStandalone, want)
					}
				}
			}
		}
	}

	// 2. Exhaustive stripeWants() decision equivalence across repFly = 0..limit.
	for _, p := range []float64{0, 0.01, 0.1, 0.2, 0.4, 0.65, 0.8} {
		c.loss = lossShare{share: p, seen: lossSpan}
		for _, k := range []int{1, 16, 64, 256} {
			limit := 4*k + 8
			for _, aim := range []float64{bulk, sure, certain} {
				for _, ahead := range []bool{false, true} {
					fly := k
					if !ahead {
						fly = 0
					}
					for _, miss := range []int{0, 1, k / 4} {
						if miss > k-fly {
							continue
						}
						members := make([]*sentPacket, k)
						s := &stripe{
							first:   1,
							k:       k,
							size:    k * 1200,
							members: members,
							fly:     fly,
							got:     k - fly - miss,
							aim:     aim,
							ahead:   ahead,
						}
						srcs := 0
						if ahead {
							srcs = fly
						}
						pEff := c.sizing().sized(s.tail || s.size <= small)
						need := s.need()
						for repFly := 0; repFly <= limit+1; repFly++ {
							s.repFly = repFly
							s.aim = aim
							s.ahead = ahead
							got := c.stripeWants(s)
							want := repFly < limit && stockCovered(pEff, need, srcs, repFly) < aim
							if got != want {
								t.Fatalf("stripeWants mismatch: p=%v k=%d aim=%v ahead=%v miss=%d repFly=%d: got %v want %v",
									p, k, aim, ahead, miss, repFly, got, want)
							}
						}
					}
				}
			}
		}
	}

	// 3. Cache invalidation when loss or need changes mid-flight on the same stripe.
	c.loss = lossShare{share: 0.1, seen: lossSpan}
	s := &stripe{
		first:   1,
		k:       64,
		size:    64 * 1200,
		members: make([]*sentPacket, 64),
		fly:     64,
		aim:     bulk,
		ahead:   true,
	}
	if !c.stripeWants(s) {
		t.Fatal("expected initial stripeWants=true at 10% loss")
	}
	firstTarget := s.wantReps
	c.loss = lossShare{share: 0.4, seen: lossSpan}
	if !c.stripeWants(s) {
		t.Fatal("expected stripeWants=true after loss jump to 40%")
	}
	if s.wantReps <= firstTarget {
		t.Fatalf("cache did not invalidate on loss change: wantReps=%d <= %d", s.wantReps, firstTarget)
	}
	s.fly = 0
	s.got = 40
	s.ahead = false
	s.aim = sure
	if !c.stripeWants(s) {
		t.Fatal("expected stripeWants=true after need/aim change")
	}
	wantNeedTarget := 0
	for stockCovered(c.sizing().sized(false), s.need(), 0, wantNeedTarget) < sure {
		wantNeedTarget++
	}
	if s.wantReps != wantNeedTarget {
		t.Fatalf("cache mismatch after state change: got %d want %d", s.wantReps, wantNeedTarget)
	}
}

func BenchmarkCovered(b *testing.B) {
	cases := []struct {
		name             string
		p                float64
		need, srcs, reps int
	}{
		{"20pct_256srcs_128reps", 0.20, 0, 256, 128},
		{"40pct_256srcs_340reps", 0.40, 0, 256, 340},
	}
	for _, tc := range cases {
		b.Run("Stock_"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var sink float64
			for i := 0; i < b.N; i++ {
				sink += stockCovered(tc.p, tc.need, tc.srcs, tc.reps)
			}
			if sink < 0 {
				b.Fatal(sink)
			}
		})
		b.Run("Fast_"+tc.name, func(b *testing.B) {
			c := newConn(Config{Client: true, Send: func([]byte) error { return nil }})
			b.ReportAllocs()
			b.ResetTimer()
			var sink float64
			for i := 0; i < b.N; i++ {
				sink += c.covered(tc.p, tc.need, tc.srcs, tc.reps)
			}
			if sink < 0 {
				b.Fatal(sink)
			}
		})
	}
}

func BenchmarkStripeWants(b *testing.B) {
	for _, tc := range []struct {
		name string
		p    float64
	}{
		{"20pct_k256", 0.20},
		{"40pct_k256", 0.40},
	} {
		members := make([]*sentPacket, 256)
		b.Run("Stock_"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				for repFly := 0; repFly < 4*256+8; repFly++ {
					if stockCovered(tc.p, 0, 256, repFly) >= bulk {
						break
					}
				}
			}
		})
		b.Run("Cached_"+tc.name, func(b *testing.B) {
			c := newConn(Config{Client: true, Send: func([]byte) error { return nil }})
			c.loss = lossShare{share: tc.p, seen: lossSpan}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				s := &stripe{
					first:   1,
					k:       256,
					size:    256 * 1200,
					members: members,
					fly:     256,
					aim:     bulk,
					ahead:   true,
				}
				for c.stripeWants(s) {
					s.repFly++
				}
			}
		})
	}
}
