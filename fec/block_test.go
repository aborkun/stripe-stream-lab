// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"bytes"
	"math/rand"
	"testing"
)

// A block's repairs rebuild whatever sources are missing, whichever repairs
// they are: the first few, or ones made long after.
func TestBlockRepairsRebuildWhateverIsMissing(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for trial := 0; trial < 200; trial++ {
		k := 1 + rng.Intn(128)
		src := make([][]byte, k)
		for i := range src {
			src[i] = make([]byte, 1+rng.Intn(700))
			rng.Read(src[i])
		}
		blk := NewBlock(src)
		if blk.K() != k {
			t.Fatalf("K %d of %d sources", blk.K(), k)
		}
		lost := map[int]bool{}
		for n := 1 + rng.Intn(k); len(lost) < n; {
			lost[rng.Intn(k)] = true
		}
		dec := NewDecoder(1)
		for i, s := range src {
			if !lost[i] {
				dec.AddSource(0, i, s)
			}
		}
		// Repairs from anywhere in the sequence, as a sender topping up
		// round after round would send them, two more than are needed.
		from := rng.Intn(1000)
		got := map[int][]byte{}
		for r := from; r < from+len(lost)+2 && len(got) < len(lost); r++ {
			seed, coded := blk.Repair(r)
			for _, rec := range dec.AddRepair(RepairMeta{K: uint16(k), E: uint16(blk.E()), Seed: seed, Mixed: true}, coded) {
				if !rec.Reconstructed || !lost[rec.Idx] {
					t.Fatalf("trial %d: source %d handed up, rebuilt %v, lost %v", trial, rec.Idx, rec.Reconstructed, lost[rec.Idx])
				}
				got[rec.Idx] = rec.Payload
			}
		}
		if len(got) != len(lost) {
			t.Fatalf("trial %d: %d of %d lost sources rebuilt from %d repairs", trial, len(got), len(lost), len(lost)+2)
		}
		for i, p := range got {
			if !bytes.Equal(p, src[i]) {
				t.Fatalf("trial %d: source %d rebuilt wrong", trial, i)
			}
		}
	}
}

// A block's repair is the encoder's for the same sources: what a Decoder is
// told of one holds of the other.
func TestBlockRepairIsTheEncoders(t *testing.T) {
	src := [][]byte{[]byte("one"), []byte("the second"), []byte("3")}
	enc := NewEncoder()
	enc.Mixed = true
	for _, s := range src {
		enc.AddSource(s)
	}
	metas, coded := enc.Seal(4)
	blk := NewBlock(src)
	for r := range metas {
		seed, c := blk.Repair(r)
		if seed != metas[r].Seed || !bytes.Equal(c, coded[r]) || blk.E() != int(metas[r].E) {
			t.Fatalf("repair %d differs from the encoder's", r)
		}
	}
}

// Rebuild rebuilds what is missing from as many independent repairs as there
// are sources missing, whatever else it is given -- more repairs than that,
// one of them twice -- and with fewer, or with one given twice in place of
// the last, rebuilds nothing. What it is given stays as it was.
func TestRebuildTakesWhatItNeeds(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for trial := 0; trial < 200; trial++ {
		k := 2 + rng.Intn(511)
		src := make([][]byte, k)
		for i := range src {
			src[i] = make([]byte, 1+rng.Intn(700))
			rng.Read(src[i])
		}
		blk := NewBlock(src)
		have := append([][]byte(nil), src...)
		lost := 0
		for n := 1 + rng.Intn(min(k, 40)); lost < n; {
			if i := rng.Intn(k); have[i] != nil {
				have[i] = nil
				lost++
			}
		}
		from := rng.Intn(1000)
		var reps []Repair
		for r := from; r <= from+lost; r++ {
			seed, coded := blk.Repair(r)
			reps = append(reps, Repair{Seed: seed, Coded: coded})
		}
		if Rebuild(have, reps[:lost-1], blk.E()) != nil {
			t.Fatalf("trial %d: rebuilt %d sources from %d repairs", trial, lost, lost-1)
		}
		if lost > 1 && Rebuild(have, append(append([]Repair(nil), reps[:lost-1]...), reps[0]), blk.E()) != nil {
			t.Fatalf("trial %d: rebuilt with a repair given twice in place of another", trial)
		}
		got := Rebuild(have, append([]Repair{reps[0]}, reps...), blk.E())
		if len(got) != lost {
			t.Fatalf("trial %d: %d of %d missing sources rebuilt", trial, len(got), lost)
		}
		for i, p := range got {
			if have[i] != nil || !bytes.Equal(p, src[i]) {
				t.Fatalf("trial %d: source %d rebuilt wrong", trial, i)
			}
		}
		if _, coded := blk.Repair(from); !bytes.Equal(coded, reps[0].Coded) {
			t.Fatalf("trial %d: a repair was changed", trial)
		}
	}
}

func TestBlockRepairBatchAndNonSequential(t *testing.T) {
	rng := rand.New(rand.NewSource(17))
	srcs := make([][]byte, 37)
	for i := range srcs {
		if i == 5 {
			srcs[i] = []byte{} // empty payload
			continue
		}
		srcs[i] = make([]byte, 1+rng.Intn(620))
		rng.Read(srcs[i])
	}

	// Reference via Encoder (Mixed: true) using table kernel.
	enc := NewEncoder()
	enc.Mixed = true
	for _, s := range srcs {
		enc.AddSource(s)
	}
	refMetas, refCoded := enc.Seal(60)

	with(t, func(name string) {
		blk := NewBlock(srcs)
		// Sequential from 0
		for r := 0; r < 20; r++ {
			seed, coded := blk.Repair(r)
			if seed != refMetas[r].Seed || !bytes.Equal(coded, refCoded[r]) {
				t.Fatalf("%s: sequential Repair(%d) mismatch", name, r)
			}
			if cap(coded) != blk.E() {
				t.Fatalf("%s: Repair(%d) cap=%d, want %d", name, r, cap(coded), blk.E())
			}
			// Mutate returned slice to verify no aliasing with subsequent repairs.
			if len(coded) > 0 {
				coded[0] ^= 0xff
			}
		}
		// Repeated, backward, and forward jumps
		for _, r := range []int{0, 3, 19, 10, 45, 46, 47, 48, 49, 45, 2} {
			seed, coded := blk.Repair(r)
			if seed != refMetas[r].Seed || !bytes.Equal(coded, refCoded[r]) {
				t.Fatalf("%s: non-sequential Repair(%d) mismatch", name, r)
			}
			if cap(coded) != blk.E() {
				t.Fatalf("%s: non-sequential Repair(%d) cap=%d, want %d", name, r, cap(coded), blk.E())
			}
		}
		// Empty block
		empty := NewBlock(nil)
		if empty.K() != 0 || empty.E() != 0 {
			t.Fatalf("%s: empty block K=%d E=%d", name, empty.K(), empty.E())
		}
		if _, c := empty.Repair(0); len(c) != 0 {
			t.Fatalf("%s: empty block Repair(0) len=%d", name, len(c))
		}
	})
}

func TestRebuildLargeAndRankDeficient(t *testing.T) {
	rng := rand.New(rand.NewSource(23))
	const k = 512
	srcs := make([][]byte, k)
	for i := range srcs {
		if i == 0 || i == 255 {
			srcs[i] = []byte{} // empty payloads both known and missing
			continue
		}
		srcs[i] = make([]byte, 618) // E = 620B
		rng.Read(srcs[i])
	}
	blk := NewBlock(srcs)
	if blk.E() != 620 {
		t.Fatalf("E = %d, want 620", blk.E())
	}

	// Test m across single (1), small (2..8), medium (16, 40), and large (52, 104, 205),
	// with every kernel, including rank-deficient streams and extra repairs.
	for _, m := range []int{1, 2, 3, 4, 5, 7, 8, 16, 40, 52, 104, 205} {
		have := append([][]byte(nil), srcs...)
		perm := rng.Perm(k)
		for _, idx := range perm[:m] {
			have[idx] = nil
		}
		var reps []Repair
		// Inject duplicate repairs, wrong-length repairs, and linearly dependent
		// combinations ahead of the genuine independent repairs.
		base := m * 10
		s0, c0 := blk.Repair(base)
		s1, c1 := blk.Repair(base + 1)
		reps = append(reps,
			Repair{Seed: s0, Coded: c0},
			Repair{Seed: s0, Coded: bytes.Clone(c0)}, // duplicate at front
			Repair{Seed: 999999, Coded: []byte("short")},
		)
		for r := 1; r < m+3; r++ {
			s, c := blk.Repair(base + r)
			reps = append(reps, Repair{Seed: s, Coded: c})
			if r == m/2 {
				reps = append(reps, Repair{Seed: s1, Coded: bytes.Clone(c1)}) // duplicate in middle
			}
		}

		// Insufficient rank must return nil without mutating inputs.
		if m > 1 {
			bad := make([]Repair, m)
			for i := range bad {
				bad[i] = Repair{Seed: s0, Coded: bytes.Clone(c0)}
			}
			if got := Rebuild(have, bad, blk.E()); got != nil {
				t.Fatalf("m=%d: rank-1 repairs unexpectedly decoded", m)
			}
		}

		with(t, func(name string) {
			got := Rebuild(have, reps, blk.E())
			if len(got) != m {
				t.Fatalf("%s m=%d: got %d rebuilt, want %d", name, m, len(got), m)
			}
			for _, idx := range perm[:m] {
				if !bytes.Equal(got[idx], srcs[idx]) {
					t.Fatalf("%s m=%d: source %d mismatch", name, m, idx)
				}
			}
		})
	}
}

func TestEncoderReuseAndRetentionBitExact(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		for _, retain := range []int{0, 4} {
			var baseline [][][]byte
			with(t, func(name string) {
				enc := NewEncoder()
				enc.Mixed = mixed
				if retain > 0 {
					enc.SetRetention(retain, 1<<20, 0)
				}
				var all [][][]byte
				// Exercise varying k and growing/shrinking/empty payloads across generations.
				genLens := [][]int{
					{1200, 1200, 1200, 1200, 1200, 1200},
					{10, 0, 77, 1300, 5},
					{618, 618, 618, 618, 618, 618, 618, 618},
					{1, 2, 3},
				}
				rLocal := rand.New(rand.NewSource(777))
				for g, lens := range genLens {
					for _, l := range lens {
						p := make([]byte, l)
						rLocal.Read(p)
						enc.AddSource(p)
					}
					_, coded := enc.Seal(5 + g)
					if retain > 0 {
						_, more := enc.MoreRepairs(uint32(g), 3)
						coded = append(coded, more...)
					}
					all = append(all, coded)
				}
				if baseline == nil {
					baseline = all
					return
				}
				for g := range all {
					for r := range all[g] {
						if !bytes.Equal(all[g][r], baseline[g][r]) {
							t.Fatalf("kernel=%s mixed=%v retain=%d gen=%d r=%d mismatch vs table", name, mixed, retain, g, r)
						}
					}
				}
			})
		}
	}
}

// Repairs made together are the repairs made one by one, whatever the count.
func TestBlockRepairsTogetherAreTheRepairsOneByOne(t *testing.T) {
	rng := rand.New(rand.NewSource(14))
	src := make([][]byte, 40)
	for i := range src {
		src[i] = make([]byte, 1+rng.Intn(700))
		rng.Read(src[i])
	}
	with(t, func(name string) {
		b := NewBlock(src)
		for _, n := range []int{1, 2, 3, 4, 5, 9} {
			for i, rep := range b.Repairs(3, n) {
				seed, coded := b.Repair(3 + i)
				if rep.Seed != seed || !bytes.Equal(rep.Coded, coded) {
					t.Fatalf("%s: repair %d of %d made together differs from the one made alone", name, i, n)
				}
			}
		}
	})
}

// A block of sources of few lengths, as a stripe's halves or full packets are,
// is kept in-place by every SIMD sum kernel and makes the exact repairs the
// field does.
func TestBlockOfFewLengthsRepairsAsTheFieldDoes(t *testing.T) {
	rng := rand.New(rand.NewSource(15))
	with(t, func(name string) {
		for _, sizes := range [][]int{{1}, {601, 600}, {64, 63, 1, 0}, {1454, 1453, 700, 62}, {5, 6, 7, 8, 9}} {
			src := make([][]byte, 2+rng.Intn(300))
			for i := range src {
				b := make([]byte, sizes[rng.Intn(len(sizes))]+64)
				rng.Read(b)
				off := rng.Intn(64)
				src[i] = b[off : off+len(b)-64 : off+len(b)-64]
			}
			blk := NewBlock(src)
			if inPlace := blk.InPlace(); inPlace != (best != nil && best.sum && len(sizes) <= 4) {
				t.Fatalf("%s, sources of %v bytes: kept in-place %v", name, sizes, inPlace)
			}
			for i, rep := range blk.Repairs(5, 6) {
				c := genCoeffsMixed(repairSeed(0, 5+i), len(src))
				want := make([]byte, blk.E())
				for s, sym := range padded(src, blk.E()) {
					for x := range want {
						want[x] ^= product(c[s], sym[x])
					}
				}
				if !bytes.Equal(rep.Coded, want) {
					t.Fatalf("%s, sources of %v bytes: repair %d differs", name, sizes, 5+i)
				}
			}
		}
	})
}
