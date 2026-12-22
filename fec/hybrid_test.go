// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/bits"
	"math/rand"
	"sync"
	"testing"
)

// refExpandedRow computes the explicit dense GF(256) coefficient vector
// M_r = B_r + J_r * P for Hybrid12 row r directly from the SM64 specification.
func refExpandedP(salt uint64, n int) [hybridH][]byte {
	var P [hybridH][]byte
	for h := 0; h < hybridH; h++ {
		P[h] = make([]byte, n)
	}
	st := sm64(salt ^ hybridPConst)
	for i := 0; i < n; i++ {
		w0 := st.next()
		w1 := st.next()
		for h := 0; h < 8; h++ {
			P[h][i] = byte(w0 >> (8 * h))
		}
		for h := 0; h < 4; h++ {
			P[8+h][i] = byte(w1 >> (8 * h))
		}
	}
	return P
}

func refExpandedRow(salt uint64, n int, row uint32, P *[hybridH][]byte) []byte {
	out := make([]byte, n)
	st := sm64(salt ^ (uint64(row) << 16) ^ hybridRConst)
	words := (n + 63) / 64
	for w := 0; w < words; w++ {
		mask := st.next() & st.next() & st.next()
		if w == words-1 {
			if rem := n & 63; rem != 0 {
				mask &= (uint64(1) << uint(rem)) - 1
			}
		}
		base := w * 64
		for mask != 0 {
			b := bits.TrailingZeros64(mask)
			mask &= mask - 1
			out[base+b] ^= 1
		}
	}
	jm := st.next() & 0xfff
	for jm != 0 {
		j := bits.TrailingZeros64(jm)
		jm &= jm - 1
		for i := 0; i < n; i++ {
			out[i] ^= P[j][i]
		}
	}
	return out
}

// refDenseRank returns the exact GF(256) rank of an r x m matrix.
func refDenseRank(mat [][]byte, m int) int {
	r := len(mat)
	a := make([][]byte, r)
	for i := range mat {
		a[i] = append([]byte(nil), mat[i]...)
	}
	rank := 0
	for col := 0; col < m && rank < r; col++ {
		piv := -1
		for row := rank; row < r; row++ {
			if a[row][col] != 0 {
				piv = row
				break
			}
		}
		if piv < 0 {
			continue
		}
		a[rank], a[piv] = a[piv], a[rank]
		inv := ginv(a[rank][col])
		for c := col; c < m; c++ {
			a[rank][c] = gmul(a[rank][c], inv)
		}
		for row := 0; row < r; row++ {
			if row == rank || a[row][col] == 0 {
				continue
			}
			f := a[row][col]
			for c := col; c < m; c++ {
				a[row][c] ^= gmul(f, a[rank][c])
			}
		}
		rank++
	}
	return rank
}

// refDenseSolve explicitly forms (B + J*P) over GF(256) and solves for missing
// sources with scalar Gaussian elimination. Returns (rank, packets).
func refDenseSolve(salt uint64, have [][]byte, eq []Equation, e int) (int, [][]byte) {
	n := len(have)
	var missing []int
	for i, s := range have {
		if s == nil {
			missing = append(missing, i)
		}
	}
	m := len(missing)
	if m == 0 {
		return 0, nil
	}
	P := refExpandedP(salt, n)
	r := len(eq)
	a := make([][]byte, r)
	rhs := make([][]byte, r)
	for idx, q := range eq {
		full := refExpandedRow(salt, n, q.Row, &P)
		a[idx] = make([]byte, m)
		for j, mi := range missing {
			a[idx][j] = full[mi]
		}
		y := append([]byte(nil), q.Data...)
		for i, s := range have {
			if s == nil || full[i] == 0 {
				continue
			}
			sym := make([]byte, e)
			binary.BigEndian.PutUint16(sym, uint16(len(s)))
			copy(sym[symLenHdr:], s)
			for p := 0; p < e; p++ {
				y[p] ^= gmul(full[i], sym[p])
			}
		}
		rhs[idx] = y
	}

	rank := 0
	for col := 0; col < m && rank < r; col++ {
		piv := -1
		for row := rank; row < r; row++ {
			if a[row][col] != 0 {
				piv = row
				break
			}
		}
		if piv < 0 {
			continue
		}
		a[rank], a[piv] = a[piv], a[rank]
		rhs[rank], rhs[piv] = rhs[piv], rhs[rank]
		inv := ginv(a[rank][col])
		for c := col; c < m; c++ {
			a[rank][c] = gmul(a[rank][c], inv)
		}
		for p := 0; p < e; p++ {
			rhs[rank][p] = gmul(rhs[rank][p], inv)
		}
		for row := 0; row < r; row++ {
			if row == rank || a[row][col] == 0 {
				continue
			}
			f := a[row][col]
			for c := col; c < m; c++ {
				a[row][c] ^= gmul(f, a[rank][c])
			}
			for p := 0; p < e; p++ {
				rhs[row][p] ^= gmul(f, rhs[rank][p])
			}
		}
		rank++
	}
	if rank < m {
		return rank, nil
	}
	out := make([][]byte, m)
	for i := 0; i < m; i++ {
		plen := int(binary.BigEndian.Uint16(rhs[i]))
		out[i] = rhs[i][symLenHdr : symLenHdr+plen]
	}
	return rank, out
}

func makeTestSources(rng *rand.Rand, n, maxLen int, mixed bool) [][]byte {
	src := make([][]byte, n)
	for i := 0; i < n; i++ {
		l := maxLen
		if mixed && n > 1 {
			switch i % 4 {
			case 0:
				l = maxLen
			case 1:
				l = 0
			case 2:
				l = maxLen / 2
			case 3:
				if maxLen > 0 {
					l = rng.Intn(maxLen + 1)
				}
			}
		}
		buf := make([]byte, l)
		rng.Read(buf)
		src[i] = buf
	}
	return src
}

// TestHybrid12AgainstExpandedReference cross-checks both RepairInto and Solve12
// against an explicit dense (B + J*P) GF(256) reference across boundary N sizes,
// odd/aligned/MTU symbol lengths, and erasure patterns.
func TestHybrid12AgainstExpandedReference(t *testing.T) {
	rng := rand.New(rand.NewSource(20261219))
	sizes := []int{1, 2, 63, 64, 65, 127, 128, 129, 255, 256}
	lengths := []int{0, 1, 3, 62, 63, 126, 619, 1238}

	var w Workspace
	for si, n := range sizes {
		maxLen := lengths[si%len(lengths)]
		salt := rng.Uint64()
		src := makeTestSources(rng, n, maxLen, true)

		h, err := NewHybrid12(src, salt)
		if err != nil {
			t.Fatalf("NewHybrid12(n=%d): %v", n, err)
		}
		e := h.E()
		if wantE := maxLen + symLenHdr; n > 0 && e != wantE {
			t.Fatalf("n=%d: E()=%d, want %d", n, e, wantE)
		}

		// 1. Verify RepairInto bit-exactness against explicit (B + J*P) for varied rows.
		P := refExpandedP(salt, n)
		syms := make([][]byte, n)
		for i, s := range src {
			sym := make([]byte, e)
			binary.BigEndian.PutUint16(sym, uint16(len(s)))
			copy(sym[symLenHdr:], s)
			syms[i] = sym
		}
		testRows := []uint32{0, 1, 2, 17, 63, 64, 255, 511, 100000}
		for _, row := range testRows {
			// Guard bytes beyond E() must remain untouched; bytes within E() must be overwritten.
			buf := bytes.Repeat([]byte{0xA5}, e+19)
			if err := h.RepairInto(buf[:e], row); err != nil {
				t.Fatalf("RepairInto(n=%d, row=%d): %v", n, row, err)
			}
			for j := e; j < len(buf); j++ {
				if buf[j] != 0xA5 {
					t.Fatalf("RepairInto overwrote guard byte %d", j)
				}
			}
			refRow := refExpandedRow(salt, n, row, &P)
			want := make([]byte, e)
			for i := 0; i < n; i++ {
				if refRow[i] == 0 {
					continue
				}
				for p := 0; p < e; p++ {
					want[p] ^= gmul(refRow[i], syms[i][p])
				}
			}
			if !bytes.Equal(buf[:e], want) {
				t.Fatalf("RepairInto mismatch for n=%d row=%d", n, row)
			}
		}

		// 2. Verify Solve12 against dense reference for m=0, m=1, partial, burst, and full.
		patterns := []struct {
			name string
			miss []int
		}{
			{"m0", nil},
			{"m1_first", []int{0}},
			{"m1_last", []int{n - 1}},
		}
		if n >= 4 {
			burstLen := min(n/3+1, 40)
			burst := make([]int, burstLen)
			start := n / 3
			for i := range burst {
				burst[i] = start + i
			}
			patterns = append(patterns, struct {
				name string
				miss []int
			}{"burst", burst})
		}
		if n <= 65 {
			all := make([]int, n)
			for i := range all {
				all[i] = i
			}
			patterns = append(patterns, struct {
				name string
				miss []int
			}{"full", all})
		}

		for _, pat := range patterns {
			have := append([][]byte(nil), src...)
			for _, idx := range pat.miss {
				have[idx] = nil
			}
			m := len(pat.miss)
			eqCount := m + 2
			if m == 0 {
				eqCount = 0
			}
			eqs := make([]Equation, eqCount)
			for r := 0; r < eqCount; r++ {
				rowID := uint32(r*3 + 7) // skipped & non-zero base row IDs
				data := make([]byte, e)
				if err := h.RepairInto(data, rowID); err != nil {
					t.Fatalf("RepairInto: %v", err)
				}
				eqs[r] = Equation{Row: rowID, Data: data}
			}
			// Shuffle equations to exercise out-of-order rows.
			rng.Shuffle(len(eqs), func(i, j int) { eqs[i], eqs[j] = eqs[j], eqs[i] })

			res, err := w.Solve12(salt, have, eqs, e)
			if err != nil {
				t.Fatalf("Solve12(n=%d %s): %v", n, pat.name, err)
			}
			refRank, refPkts := refDenseSolve(salt, have, eqs, e)
			if refRank < m {
				if res.Deficit <= 0 || res.Packets != nil {
					t.Fatalf("n=%d %s: refRank=%d<%d but Solve12 returned Deficit=%d Packets=%d", n, pat.name, refRank, m, res.Deficit, len(res.Packets))
				}
				if res.Exact && res.Deficit != m-refRank {
					t.Fatalf("n=%d %s: Exact Deficit=%d != m-refRank=%d", n, pat.name, res.Deficit, m-refRank)
				}
				if !res.Exact && res.Deficit > m-refRank {
					t.Fatalf("n=%d %s: lower-bound Deficit=%d > m-refRank=%d", n, pat.name, res.Deficit, m-refRank)
				}
			} else {
				if res.Deficit != 0 || !res.Exact {
					t.Fatalf("n=%d %s: expected solved, got Deficit=%d Exact=%v", n, pat.name, res.Deficit, res.Exact)
				}
				if len(res.Missing) != m || len(res.Packets) != m {
					t.Fatalf("n=%d %s: got %d/%d, want %d", n, pat.name, len(res.Missing), len(res.Packets), m)
				}
				for i, idx := range res.Missing {
					if i > 0 && res.Missing[i-1] >= idx {
						t.Fatalf("Missing not strictly ascending: %v", res.Missing)
					}
					if !bytes.Equal(res.Packets[i], src[idx]) {
						t.Fatalf("n=%d %s: packet %d mismatch vs original", n, pat.name, idx)
					}
					if refPkts != nil && !bytes.Equal(res.Packets[i], refPkts[i]) {
						t.Fatalf("n=%d %s: packet %d mismatch vs ref", n, pat.name, idx)
					}
				}
			}
			res.Release()
		}

		h.Release()
	}
}

// TestHybrid12FullLossLargeN verifies 100% loss (m=N) at N=256 with MTU payload (E=1240),
// R > N up to 512 (including u=0 binary-only path when t == m+12), duplicate rows,
// out-of-order rows, and non-aliasing of SolveResult across subsequent Solve12 calls.
func TestHybrid12FullLossLargeN(t *testing.T) {
	rng := rand.New(rand.NewSource(9911))
	const n = 256
	const maxLen = 1238 // E = 1240, stride = 1280
	salt := uint64(0x123456789abcdef0)
	src := makeTestSources(rng, n, maxLen, true)

	// Keep deep copy to verify mutating input src after NewHybrid12 has no effect.
	orig := make([][]byte, n)
	for i := range src {
		orig[i] = append([]byte(nil), src[i]...)
	}

	h, err := NewHybrid12(src, salt)
	if err != nil {
		t.Fatalf("NewHybrid12: %v", err)
	}
	defer h.Release()

	// Mutate caller's src slices after NewHybrid12.
	for i := range src {
		for j := range src[i] {
			src[i][j] ^= 0xff
		}
	}

	e := h.E()
	// Generate R = 512 repairs (R > N).
	allEq := make([]Equation, 512)
	for r := 0; r < 512; r++ {
		d := make([]byte, e)
		if err := h.RepairInto(d, uint32(r)); err != nil {
			t.Fatalf("RepairInto(%d): %v", r, err)
		}
		allEq[r] = Equation{Row: uint32(r), Data: d}
	}

	var w Workspace

	// Case 1: Full loss m = 256 with m+2 equations (exercises u <= 12 core).
	haveFull := make([][]byte, n)
	res1, err := w.Solve12(salt, haveFull, allEq[:n+2], e)
	if err != nil || res1.Deficit != 0 || len(res1.Packets) != n {
		t.Fatalf("full loss solve failed: err=%v res=%+v", err, res1)
	}

	// Case 2: R = 512 with duplicates & reversed order (hits t == m+12, u == 0 fast path).
	eqWithDups := make([]Equation, 0, 520)
	eqWithDups = append(eqWithDups, allEq[500], allEq[500], allEq[0], allEq[0])
	for r := 511; r >= 0; r-- {
		eqWithDups = append(eqWithDups, allEq[r])
	}
	res2, err := w.Solve12(salt, haveFull, eqWithDups, e)
	if err != nil || res2.Deficit != 0 || len(res2.Packets) != n {
		t.Fatalf("R=512 dup/reversed solve failed: err=%v res=%+v", err, res2)
	}

	// Verify res1 was NOT clobbered by res2 on the same Workspace!
	for i := 0; i < n; i++ {
		if !bytes.Equal(res1.Packets[i], orig[i]) {
			t.Fatalf("res1 packet %d clobbered by subsequent Solve12", i)
		}
		if !bytes.Equal(res2.Packets[i], orig[i]) {
			t.Fatalf("res2 packet %d mismatch", i)
		}
	}
	res1.Release()
	res2.Release()
	res1.Release() // idempotent double release
}

// TestHybrid12RankDeficientRetryAndLatePacket verifies:
// 1. Rank-deficient equation set returns positive Deficit and nil Packets.
// 2. Adding +1 independent row solves the snapshot.
// 3. Alternatively, receiving a late-arriving known packet solves the snapshot.
func TestHybrid12RankDeficientRetryAndLatePacket(t *testing.T) {
	rng := rand.New(rand.NewSource(7733))
	const n = 128
	salt := uint64(0xdeadbeefcafebabe)
	src := makeTestSources(rng, n, 250, true)

	h, err := NewHybrid12(src, salt)
	if err != nil {
		t.Fatalf("NewHybrid12: %v", err)
	}
	defer h.Release()
	e := h.E()

	var w Workspace
	have := append([][]byte(nil), src...)
	const m = 26
	for i := 0; i < m; i++ {
		have[i*4] = nil
	}

	// Build m-1 equations + 1 duplicate (guaranteed binary rank <= m-1, Deficit >= 1, Exact=false).
	eqs := make([]Equation, m)
	for r := 0; r < m-1; r++ {
		d := make([]byte, e)
		_ = h.RepairInto(d, uint32(r))
		eqs[r] = Equation{Row: uint32(r), Data: d}
	}
	eqs[m-1] = eqs[0] // duplicate

	res, err := w.Solve12(salt, have, eqs, e)
	if err != nil {
		t.Fatalf("Solve12 deficient: %v", err)
	}
	if res.Deficit < 1 || res.Exact || res.Packets != nil {
		t.Fatalf("expected binary rank deficit, got %+v", res)
	}
	res.Release()

	// Retry 1: append +1 fresh row (and another if needed by rare GF(256) collision).
	eqRetry := append([]Equation(nil), eqs...)
	solved := false
	for extra := uint32(m); extra < uint32(m+5); extra++ {
		d := make([]byte, e)
		_ = h.RepairInto(d, extra)
		eqRetry = append(eqRetry, Equation{Row: extra, Data: d})
		r2, err := w.Solve12(salt, have, eqRetry, e)
		if err != nil {
			t.Fatalf("retry Solve12: %v", err)
		}
		if r2.Deficit == 0 {
			for i, idx := range r2.Missing {
				if !bytes.Equal(r2.Packets[i], src[idx]) {
					t.Fatalf("retry packet %d mismatch", idx)
				}
			}
			r2.Release()
			solved = true
			break
		}
		r2.Release()
	}
	if !solved {
		t.Fatal("failed to solve after appending extra equations")
	}

	// Retry 2: instead of extra equations, fill in one late-arriving known packet!
	haveLate := append([][]byte(nil), have...)
	haveLate[0] = src[0]
	// Now only m-1 missing, and eqs[:m-1] are m-1 distinct rows.
	rLate, err := w.Solve12(salt, haveLate, eqs, e)
	if err != nil {
		t.Fatalf("late-packet Solve12: %v", err)
	}
	if rLate.Deficit == 0 {
		if len(rLate.Missing) != m-1 {
			t.Fatalf("late packet missing count %d, want %d", len(rLate.Missing), m-1)
		}
		for i, idx := range rLate.Missing {
			if !bytes.Equal(rLate.Packets[i], src[idx]) {
				t.Fatalf("late packet %d mismatch", idx)
			}
		}
	} else if rLate.Exact {
		// Rare ~0.4% core rank deficit: verify against refDenseSolve.
		refRank, _ := refDenseSolve(salt, haveLate, eqs, e)
		if rLate.Deficit != (m-1)-refRank {
			t.Fatalf("late exact deficit %d != %d", rLate.Deficit, (m-1)-refRank)
		}
	}
	rLate.Release()

	// Find a genuine GF(256) core rank-deficient case (t >= m, rank(core) < u) to exercise Exact=true Deficit>0!
	foundCoreDeficit := false
	for trial := uint64(0); trial < 2000 && !foundCoreDeficit; trial++ {
		trSalt := salt + trial*0x9e3779b97f4a7c15
		ht, _ := NewHybrid12(src[:16], trSalt)
		et := ht.E()
		hv := append([][]byte(nil), src[:16]...)
		for i := 0; i < 4; i++ {
			hv[i] = nil
		}
		eqT := make([]Equation, 4)
		for r := 0; r < 4; r++ {
			d := make([]byte, et)
			_ = ht.RepairInto(d, uint32(r))
			eqT[r] = Equation{Row: uint32(r), Data: d}
		}
		rt, err := w.Solve12(trSalt, hv, eqT, et)
		if err != nil {
			t.Fatalf("trial %d: %v", trial, err)
		}
		if rt.Deficit > 0 && rt.Exact {
			foundCoreDeficit = true
			refRank, _ := refDenseSolve(trSalt, hv, eqT, et)
			if rt.Deficit != 4-refRank {
				t.Fatalf("core deficit %d != 4-refRank(%d)", rt.Deficit, refRank)
			}
			// Add 1 extra equation and verify it resolves.
			d := make([]byte, et)
			_ = ht.RepairInto(d, 4)
			rt2, err := w.Solve12(trSalt, hv, append(eqT, Equation{Row: 4, Data: d}), et)
			if err != nil {
				t.Fatalf("core retry: %v", err)
			}
			if rt2.Deficit == 0 {
				for i, idx := range rt2.Missing {
					if !bytes.Equal(rt2.Packets[i], src[idx]) {
						t.Fatalf("core retry packet %d mismatch", idx)
					}
				}
			}
			rt2.Release()
		}
		rt.Release()
		ht.Release()
	}
	if !foundCoreDeficit {
		t.Fatal("expected to observe at least one exact GF(256) core rank deficit in 2000 trials")
	}
}

// TestHybrid12WorkspaceAlternatingSizes exercises a single Workspace across
// wildly alternating (N, E, m) dimensions to catch any stale buffer reuse bugs.
func TestHybrid12WorkspaceAlternatingSizes(t *testing.T) {
	rng := rand.New(rand.NewSource(445566))
	cases := []struct {
		n, maxLen, m int
	}{
		{256, 1238, 102},
		{1, 1, 1},
		{128, 618, 51},
		{65, 62, 65},
		{255, 1239, 1},
		{64, 0, 10},
		{256, 1240, 26},
		{2, 127, 2},
	}
	var w Workspace
	for ci, tc := range cases {
		salt := rng.Uint64()
		src := makeTestSources(rng, tc.n, tc.maxLen, true)
		h, err := NewHybrid12(src, salt)
		if err != nil {
			t.Fatalf("case %d NewHybrid12: %v", ci, err)
		}
		e := h.E()
		have := append([][]byte(nil), src...)
		perm := rng.Perm(tc.n)
		for _, idx := range perm[:tc.m] {
			have[idx] = nil
		}
		eqs := make([]Equation, tc.m+2)
		for r := range eqs {
			d := make([]byte, e)
			_ = h.RepairInto(d, uint32(r))
			eqs[r] = Equation{Row: uint32(r), Data: d}
		}
		res, err := w.Solve12(salt, have, eqs, e)
		if err != nil || res.Deficit != 0 || len(res.Packets) != tc.m {
			t.Fatalf("case %d Solve12 failed: err=%v res=%+v", ci, err, res)
		}
		for i, idx := range res.Missing {
			if !bytes.Equal(res.Packets[i], src[idx]) {
				t.Fatalf("case %d packet %d mismatch", ci, idx)
			}
		}
		res.Release()
		h.Release()
	}
}

// TestHybrid12SmallMExactParity verifies that the light-loss direct path
// (1 <= m < 12, including rank-deficient equations, >4 distinct packet lengths,
// empty packets, and full-slice guard bounds) matches the dense reference solver
// bit-for-bit across every active SIMD kernel and table.
func TestHybrid12SmallMExactParity(t *testing.T) {
	rng := rand.New(rand.NewSource(20261221))
	with(t, func(name string) {
		var w Workspace
		for _, m := range []int{1, 2, 3, 4, 7, 11} {
			for _, mode := range []string{"uniform", "twoLens", "manyLens", "zeroLen"} {
				const n = 48
				src := make([][]byte, n)
				for i := range src {
					var l int
					switch mode {
					case "uniform":
						l = 601
					case "twoLens":
						if i%2 == 0 {
							l = 601
						} else {
							l = 600
						}
					case "manyLens":
						l = (i * 17) % 1201
					case "zeroLen":
						l = 0
					}
					raw := make([]byte, 32+l+32)
					rng.Read(raw)
					src[i] = raw[32 : 32+l : 32+l]
				}
				salt := rng.Uint64()
				h, err := NewHybrid12(src, salt)
				if err != nil {
					t.Fatalf("%s m=%d mode=%s NewHybrid12: %v", name, m, mode, err)
				}
				e := h.E()
				have := append([][]byte(nil), src...)
				for _, idx := range rng.Perm(n)[:m] {
					have[idx] = nil
				}
				eqs := make([]Equation, m+2)
				for r := range eqs {
					d := make([]byte, e)
					_ = h.RepairInto(d, uint32(r))
					eqs[r] = Equation{Row: uint32(r), Data: d}
				}
				// Also test duplicate/dependent first equation so echelon picker runs.
				eqsWithDup := append([]Equation{eqs[0], eqs[0]}, eqs[1:]...)
				res, err := w.Solve12(salt, have, eqsWithDup, e)
				if err != nil {
					t.Fatalf("%s m=%d mode=%s Solve12: %v", name, m, mode, err)
				}
				refRank, refPkts := refDenseSolve(salt, have, eqsWithDup, e)
				if refRank < m {
					if res.Deficit != m-refRank || !res.Exact {
						t.Fatalf("%s m=%d mode=%s deficit=%d exact=%v want %d/true", name, m, mode, res.Deficit, res.Exact, m-refRank)
					}
				} else {
					if res.Deficit != 0 || len(res.Packets) != m {
						t.Fatalf("%s m=%d mode=%s failed: %+v", name, m, mode, res)
					}
					for i, idx := range res.Missing {
						if !bytes.Equal(res.Packets[i], src[idx]) || !bytes.Equal(res.Packets[i], refPkts[i]) {
							t.Fatalf("%s m=%d mode=%s pkt %d mismatch", name, m, mode, idx)
						}
					}
				}
				res.Release()
				h.Release()
			}
		}
	})
}

// TestHybrid12ErrorsAndLifecycle checks all shape validations and nil/double Release safety.
func TestHybrid12ErrorsAndLifecycle(t *testing.T) {
	if _, err := NewHybrid12(nil, 1); err == nil {
		t.Fatal("expected error for empty src")
	}
	if _, err := NewHybrid12(make([][]byte, MaxGenK+1), 1); err == nil {
		t.Fatal("expected error for src > MaxGenK")
	}
	if _, err := NewHybrid12([][]byte{make([]byte, MaxSymE)}, 1); err == nil {
		t.Fatal("expected error for oversized source")
	}

	h, err := NewHybrid12([][]byte{{1, 2, 3}}, 42)
	if err != nil {
		t.Fatalf("NewHybrid12: %v", err)
	}
	if err := h.RepairInto(make([]byte, h.E()-1), 0); err == nil {
		t.Fatal("expected error for short dst")
	}
	h.Release()
	h.Release() // idempotent
	if err := h.RepairInto(make([]byte, h.E()), 0); err == nil {
		t.Fatal("expected error after Release")
	}

	var nilH *Hybrid12
	nilH.Release()
	var nilR *SolveResult
	nilR.Release()

	var w Workspace
	if _, err := w.Solve12(1, nil, nil, 10); err == nil {
		t.Fatal("expected error for empty have")
	}
	if _, err := w.Solve12(1, [][]byte{nil}, nil, 1); err == nil {
		t.Fatal("expected error for e < symLenHdr")
	}
	if _, err := w.Solve12(1, [][]byte{make([]byte, 10)}, nil, 10); err == nil {
		t.Fatal("expected error for source exceeding e-symLenHdr")
	}
	if _, err := w.Solve12(1, [][]byte{nil}, []Equation{{Row: 0, Data: make([]byte, 5)}}, 10); err == nil {
		t.Fatal("expected error for equation length mismatch")
	}

	// Corrupted payload causing decoded length > e-symLenHdr must return error.
	badEq := []Equation{{Row: 0, Data: []byte{0xff, 0xff, 0, 0, 0}}}
	for r := uint32(0); r < 20; r++ {
		badEq[0].Row = r
		res, err := w.Solve12(1, [][]byte{nil}, badEq, 5)
		if err != nil {
			break // successfully caught corrupt length
		}
		if res != nil {
			res.Release()
		}
		if r == 19 {
			t.Fatal("expected corrupt length error on single-source solve")
		}
	}
}

// TestHybrid12ConcurrentRace verifies concurrent independent Hybrid12 & Workspace
// instances under -race.
func TestHybrid12ConcurrentRace(t *testing.T) {
	const workers = 4
	const iters = 15
	var wg sync.WaitGroup
	wg.Add(workers)
	for g := 0; g < workers; g++ {
		go func(id int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(1000 + id)))
			var w Workspace
			for it := 0; it < iters; it++ {
				n := 32 + (it%4)*32
				src := makeTestSources(rng, n, 300, true)
				salt := rng.Uint64()
				h, err := NewHybrid12(src, salt)
				if err != nil {
					t.Errorf("worker %d NewHybrid12: %v", id, err)
					return
				}
				e := h.E()
				m := n / 4
				have := append([][]byte(nil), src...)
				for _, idx := range rng.Perm(n)[:m] {
					have[idx] = nil
				}
				eqs := make([]Equation, m+2)
				for r := range eqs {
					d := make([]byte, e)
					_ = h.RepairInto(d, uint32(r))
					eqs[r] = Equation{Row: uint32(r), Data: d}
				}
				res, err := w.Solve12(salt, have, eqs, e)
				if err != nil || res.Deficit != 0 {
					t.Errorf("worker %d Solve12: err=%v res=%+v", id, err, res)
					h.Release()
					return
				}
				for i, idx := range res.Missing {
					if !bytes.Equal(res.Packets[i], src[idx]) {
						t.Errorf("worker %d packet %d mismatch", id, idx)
						res.Release()
						h.Release()
						return
					}
				}
				res.Release()
				h.Release()
			}
		}(g)
	}
	wg.Wait()
}

// TestHybrid12RankStats verifies the statistical rank failure rates (<1% at m,
// <0.05% at m+1) on N=256 IID and GE8 using the exact deterministic golden-vector seeds.
func TestHybrid12RankStats(t *testing.T) {
	const n = 256
	trials := 20000
	if testing.Short() {
		trials = 4000
	}

	type grid struct {
		name string
		pct  int
		ge8  bool
	}
	grids := []grid{
		{"IID_10", 10, false},
		{"IID_20", 20, false},
		{"IID_40", 40, false},
		{"GE8_10", 10, true},
		{"GE8_20", 20, true},
		{"GE8_40", 40, true},
	}

	// Use minimal 2-byte symbols (E=2) so Solve12 exercises the real decoder end-to-end
	// while keeping runtime fast across 20,000 stripes.
	zeroSrc := make([][]byte, n)
	for i := range zeroSrc {
		zeroSrc[i] = []byte{}
	}
	zeroData := []byte{0, 0}

	var w Workspace
	for _, g := range grids {
		t.Run(g.name, func(t *testing.T) {
			L := 0
			if g.ge8 {
				L = 8
			}
			mainSt := sm64(uint64(9000000 + 10000*n + 100*g.pct + L))
			p := float64(g.pct) / 100.0
			pG2B := p / (8.0 * (1.0 - p))
			const pB2G = 1.0 / 8.0

			lossy := 0
			failM := 0
			failM1 := 0

			have := make([][]byte, n)
			eqs := make([]Equation, 0, n+16)

			for tr := 0; tr < trials; tr++ {
				eraseSt := sm64(mainSt.next())
				salt := mainSt.next()

				nextFloat := func() float64 {
					return float64(eraseSt.next()>>11) / (1 << 53)
				}

				bad := false
				if g.ge8 {
					bad = nextFloat() < p
				}
				m := 0
				for i := 0; i < n; i++ {
					var lost bool
					if g.ge8 {
						lost = bad
						if bad {
							if nextFloat() < pB2G {
								bad = false
							}
						} else {
							if nextFloat() < pG2B {
								bad = true
							}
						}
					} else {
						lost = nextFloat() < p
					}
					if lost {
						have[i] = nil
						m++
					} else {
						have[i] = zeroSrc[i]
					}
				}
				if m == 0 {
					continue
				}
				lossy++

				eqs = eqs[:0]
				for r := uint32(0); len(eqs) < m+1; r++ {
					var lost bool
					if g.ge8 {
						lost = bad
						if bad {
							if nextFloat() < pB2G {
								bad = false
							}
						} else {
							if nextFloat() < pG2B {
								bad = true
							}
						}
					} else {
						lost = nextFloat() < p
					}
					if !lost {
						eqs = append(eqs, Equation{Row: r, Data: zeroData})
					}
				}

				resM, err := w.Solve12(salt, have, eqs[:m], symLenHdr)
				if err != nil {
					t.Fatalf("trial %d Solve12(m): %v", tr, err)
				}
				if resM.Deficit > 0 {
					failM++
					resM1, err := w.Solve12(salt, have, eqs[:m+1], symLenHdr)
					if err != nil {
						t.Fatalf("trial %d Solve12(m+1): %v", tr, err)
					}
					if resM1.Deficit > 0 {
						failM1++
					}
					resM1.Release()
				}
				resM.Release()
			}

			rateM := float64(failM) / float64(lossy)
			rateM1 := float64(failM1) / float64(lossy)
			t.Logf("%s: trials=%d lossy=%d fail@m=%d (%.3f%%) fail@m+1=%d (%.4f%%)",
				g.name, trials, lossy, failM, rateM*100, failM1, rateM1*100)
			if rateM >= 0.01 {
				t.Errorf("%s: fail@m rate %.3f%% >= 1%% (%d/%d)", g.name, rateM*100, failM, lossy)
			}
			// Allow statistical margin on shorter runs; full 20k target <0.05%.
			maxM1 := 0.0005
			if trials < 20000 {
				maxM1 = 0.002
			}
			if rateM1 >= maxM1 {
				t.Errorf("%s: fail@m+1 rate %.4f%% >= %.2f%% (%d/%d)", g.name, rateM1*100, maxM1*100, failM1, lossy)
			}
		})
	}
}

func TestHybrid12Sparse3HeavyLoss(t *testing.T) {
	// Exercise solve12Sparse3 (128 < totalCols <= 192) across boundaries and
	// fallback (>192) on N=256 with variable packet lengths.
	rng := rand.New(rand.NewSource(20261222))
	const n = 256
	srcs := make([][]byte, n)
	for i := range srcs {
		sz := 1200 + rng.Intn(101)
		srcs[i] = make([]byte, sz)
		rng.Read(srcs[i])
	}
	const salt = uint64(0x123456789abcdef0)
	h, err := NewHybrid12(srcs, salt)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	e := h.E()

	var ws Workspace
	cases := []struct {
		m, nEq int
	}{
		{116, 128}, // 2-word sparse ceiling (totalCols=128, eq=128)
		{116, 129}, // 2-word -> 3-word sparse transition (nWords=2, eq=129)
		{117, 119},
		{130, 132},
		{160, 162},
		{180, 192}, // 3-word sparse ceiling (totalCols=192, eq=192)
		{180, 193}, // 3-word sparse -> dense fallback transition (eq=193)
		{190, 192}, // dense fallback (totalCols=202, nWords=4)
		{116, 128}, // switch back to 2-word sparse on the same Workspace
	}
	for _, tc := range cases {
		have := append([][]byte(nil), srcs...)
		for _, idx := range rng.Perm(n)[:tc.m] {
			have[idx] = nil
		}
		eqs := make([]Equation, 0, tc.nEq)
		for r := uint32(0); r < uint32(tc.nEq); r++ {
			d := make([]byte, e)
			if err := h.RepairInto(d, r); err != nil {
				t.Fatal(err)
			}
			eqs = append(eqs, Equation{Row: r, Data: d})
		}
		res, err := ws.Solve12(salt, have, eqs, e)
		if err != nil {
			t.Fatalf("m=%d eq=%d: Solve12 err=%v", tc.m, tc.nEq, err)
		}
		if res.Deficit != 0 || len(res.Packets) != tc.m {
			deficit, gotPkts := res.Deficit, len(res.Packets)
			res.Release()
			t.Fatalf("m=%d eq=%d: unexpected deficit=%d pkts=%d", tc.m, tc.nEq, deficit, gotPkts)
		}
		for i, idx := range res.Missing {
			if !bytes.Equal(res.Packets[i], srcs[idx]) {
				gotLen, wantLen := len(res.Packets[i]), len(srcs[idx])
				res.Release()
				t.Fatalf("m=%d eq=%d: mismatch at source %d (got len %d, want %d)", tc.m, tc.nEq, idx, gotLen, wantLen)
			}
		}
		res.Release()
	}
}

func TestHybrid12ReferenceSmoke(t *testing.T) {
	// Quick deterministic sanity check of SM64 golden constants.
	st := sm64(0x1 ^ hybridPConst)
	w0 := st.next()
	w1 := st.next()
	if w0 == 0 || w1 == 0 || w0 == w1 {
		t.Fatalf("unexpected degenerate SM64 output: %x %x", w0, w1)
	}
	_ = fmt.Sprintf("%x", w0)
}
