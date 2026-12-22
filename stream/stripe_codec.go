// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"errors"
	"strings"

	"github.com/aborkun/stripe-stream-lab/fec"
)

// FECMode selects the FEC stripe coding scheme on Config.
type FECMode string

const (
	// FECAuto adaptively selects Hybrid12 (F=1, fRepairH12) for large stripes
	// with substantial repair demand (k >= 64, wantReps >= 24, poke == 0) and
	// full-packet dense GF(256) (F=1, fRepairFull) otherwise.
	FECAuto FECMode = "auto"
	// FECFull uses full-packet dense GF(256) stripes (F=1, fRepairFull).
	FECFull FECMode = "full"
	// FECHalf uses legacy two-half dense GF(256) stripes (F=2, fRepair).
	FECHalf FECMode = "half"
	// FECH12 selects full-packet Hybrid12 stripes (F=1, fRepairH12) for
	// multi-packet stripes (k >= 2; single-packet stripes use full-packet dense).
	FECH12 FECMode = "h12"
)

func normalizeFECMode(m FECMode) FECMode {
	switch FECMode(strings.ToLower(strings.TrimSpace(string(m)))) {
	case "", FECAuto:
		return FECAuto
	case FECFull:
		return FECFull
	case FECHalf:
		return FECHalf
	case FECH12:
		return FECH12
	default:
		return FECAuto
	}
}

// stripeProfile identifies the wire frame type and FEC coding layout for one
// stripe. Frozen per stripe before its first repair is emitted.
type stripeProfile uint8

const (
	profileHalfDense stripeProfile = iota // F=2, fRepair, seed:u32
	profileFullDense                      // F=1, fRepairFull, seed:u32
	profileH12                            // F=1, fRepairH12, rowID:u32
	numStripeProfiles
)

func (p stripeProfile) symPerPkt() int {
	if p == profileHalfDense {
		return 2
	}
	return 1
}

func (p stripeProfile) mode() FECMode {
	switch p {
	case profileHalfDense:
		return FECHalf
	case profileH12:
		return FECH12
	default:
		return FECFull
	}
}

func (p stripeProfile) frameType() byte {
	switch p {
	case profileHalfDense:
		return fRepair
	case profileFullDense:
		return fRepairFull
	case profileH12:
		return fRepairH12
	default:
		return fRepair
	}
}

func profileForFrame(typ byte) (stripeProfile, bool) {
	switch typ {
	case fRepair:
		return profileHalfDense, true
	case fRepairFull:
		return profileFullDense, true
	case fRepairH12:
		return profileH12, true
	default:
		return 0, false
	}
}

const (
	// defaultH12ConnSalt is the fixed v1 connection salt constant for deriving
	// deterministic per-stripe Hybrid12 salts on both ends.
	defaultH12ConnSalt uint64 = 0x7374726970653132
)

// stripeSalt derives a deterministic per-stripe salt for H12 coding from the
// connection constant and stripe first packet number using SplitMix64.
func stripeSalt(connConst, first uint64) uint64 {
	x := connConst ^ first ^ 0x4831320000000001
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// stripeEncoder produces coded repair symbols on demand for one closed stripe.
type stripeEncoder interface {
	E() int
	// Repair generates repair index r, returning its wire identifier (seed for
	// dense profiles, rowID for H12) and a fresh coded slice of exact length E().
	Repair(r int) (id uint32, coded []byte)
	// RepairInto writes the E-byte coded repair symbol for r directly into
	// dst[:E()] and returns its wire identifier.
	RepairInto(dst []byte, r int) (id uint32, err error)
	Release()
}

// stripeEquation is one received repair symbol in a decode snapshot.
type stripeEquation struct {
	ID    uint32 // seed (dense) or rowID (H12)
	Coded []byte
}

// stripeDecodeResult is the outcome of a stripe decode attempt.
type stripeDecodeResult struct {
	// Missing holds sorted missing source packet indices (0..k-1) aligned 1:1
	// with Packets. Empty when Deficit > 0 (rank-deficient).
	Missing []int
	Packets [][]byte
	Deficit int  // >0 when rank-deficient; 0 when solved
	Exact   bool // true when solved or Deficit is exact
	release func()
	refs    int // Conn.run-only refcount for zero-copy segment retention
}

// hold starts ref-counted ownership on Conn.run when release is non-nil;
// returns nil when Packets are already independently heap-owned.
func (r *stripeDecodeResult) hold() *stripeDecodeResult {
	if r == nil || r.release == nil {
		return nil
	}
	r.refs = 1
	return r
}

// put decrements a Conn.run-owned reference and releases backing memory on zero.
func (r *stripeDecodeResult) put() {
	if r == nil {
		return
	}
	r.refs--
	if r.refs <= 0 {
		r.Release()
	}
}

// Release frees any pooled backing memory held by r. Safe to call on nil or
// multiple times.
func (r *stripeDecodeResult) Release() {
	if r != nil && r.release != nil {
		r.release()
		r.release = nil
	}
}

// stripeDecoder decodes missing packets for one stripe profile. Each instance
// is owned exclusively by one goroutine (Conn.run or one async rebuild worker)
// so it can reuse scratch memory without locking.
type stripeDecoder interface {
	Decode(first uint64, k, e int, have [][]byte, eqs []stripeEquation) (*stripeDecodeResult, error)
}

// stripeCodec binds encoder and per-worker decoder creation for a stripeProfile.
type stripeCodec interface {
	NewEncoder(first uint64, members [][]byte) (stripeEncoder, error)
	NewDecoder() stripeDecoder
}

var errNoStripeCodec = errors.New("stream: no codec registered for stripe profile")

var defaultCodecs = [numStripeProfiles]stripeCodec{
	profileHalfDense: halfDenseCodec{},
	profileFullDense: fullDenseCodec{},
	profileH12:       h12StripeCodec{},
}

// ---- F=2 legacy half-packet dense GF(256) codec ----

type halfDenseCodec struct{}

type blockEncoder struct {
	block *fec.Block
}

func (e *blockEncoder) E() int                        { return e.block.E() }
func (e *blockEncoder) InPlace() bool                 { return e.block != nil && e.block.InPlace() }
func (e *blockEncoder) Repair(r int) (uint32, []byte) { return e.block.Repair(r) }
func (e *blockEncoder) Repairs(r0, n int) []fec.Repair {
	return e.block.Repairs(r0, n)
}
func (e *blockEncoder) RepairInto(dst []byte, r int) (uint32, error) {
	seed, coded := e.block.Repair(r)
	copy(dst, coded)
	return seed, nil
}
func (e *blockEncoder) Release() { e.block = nil }

func (halfDenseCodec) NewEncoder(_ uint64, members [][]byte) (stripeEncoder, error) {
	src := make([][]byte, 0, 2*len(members))
	for _, b := range members {
		h := (len(b) + 1) / 2
		src = append(src, b[:h], b[h:])
	}
	return &blockEncoder{block: fec.NewBlock(src)}, nil
}

func (halfDenseCodec) NewDecoder() stripeDecoder {
	return &halfDenseDecoder{}
}

type halfDenseDecoder struct {
	halves [][]byte
	reps   []fec.Repair
}

func (d *halfDenseDecoder) Decode(_ uint64, k, e int, have [][]byte, eqs []stripeEquation) (*stripeDecodeResult, error) {
	if cap(d.halves) < 2*k {
		d.halves = make([][]byte, 2*k)
	}
	halves := d.halves[:2*k]
	clear(halves)
	missingCount := 0
	for i, b := range have {
		if b != nil {
			h := (len(b) + 1) / 2
			halves[2*i], halves[2*i+1] = b[:h], b[h:]
		} else {
			missingCount++
		}
	}
	if cap(d.reps) < len(eqs) {
		d.reps = make([]fec.Repair, len(eqs))
	}
	reps := d.reps[:len(eqs)]
	for i, eq := range eqs {
		reps[i] = fec.Repair{Seed: eq.ID, Coded: eq.Coded}
	}
	got := fec.Rebuild(halves, reps, e)
	clear(halves)
	clear(reps)
	if got == nil {
		return &stripeDecodeResult{Deficit: 1, Exact: false}, nil
	}
	missingIdx := make([]int, 0, missingCount)
	pkts := make([][]byte, 0, missingCount)
	for i, b := range have {
		if b == nil {
			h0, h1 := got[2*i], got[2*i+1]
			pkt := make([]byte, len(h0)+len(h1))
			copy(pkt, h0)
			copy(pkt[len(h0):], h1)
			missingIdx = append(missingIdx, i)
			pkts = append(pkts, pkt)
		}
	}
	return &stripeDecodeResult{
		Missing: missingIdx,
		Packets: pkts,
		Deficit: 0,
		Exact:   true,
	}, nil
}

// ---- F=1 full-packet dense GF(256) codec ----

type fullDenseCodec struct{}

func (fullDenseCodec) NewEncoder(_ uint64, members [][]byte) (stripeEncoder, error) {
	// Clone the outer slice header so NewBlock may retain sources in-place even
	// after the caller reuses or clears its temporary members scratch slice.
	src := append([][]byte(nil), members...)
	return &blockEncoder{block: fec.NewBlock(src)}, nil
}

func (fullDenseCodec) NewDecoder() stripeDecoder {
	return &fullDenseDecoder{}
}

type fullDenseDecoder struct {
	reps []fec.Repair
}

func (d *fullDenseDecoder) Decode(_ uint64, _ int, e int, have [][]byte, eqs []stripeEquation) (*stripeDecodeResult, error) {
	if cap(d.reps) < len(eqs) {
		d.reps = make([]fec.Repair, len(eqs))
	}
	reps := d.reps[:len(eqs)]
	for i, eq := range eqs {
		reps[i] = fec.Repair{Seed: eq.ID, Coded: eq.Coded}
	}
	got := fec.Rebuild(have, reps, e)
	clear(reps)
	if got == nil {
		return &stripeDecodeResult{Deficit: 1, Exact: false}, nil
	}
	missingIdx := make([]int, 0, len(got))
	pkts := make([][]byte, 0, len(got))
	for i, b := range have {
		if b == nil {
			missingIdx = append(missingIdx, i)
			pkts = append(pkts, got[i])
		}
	}
	return &stripeDecodeResult{
		Missing: missingIdx,
		Packets: pkts,
		Deficit: 0,
		Exact:   true,
	}, nil
}

// ---- F=1 Hybrid12 pre-coded sparse-XOR + GF(256) codec ----

type h12StripeCodec struct{}

type h12Encoder struct {
	h *fec.Hybrid12
}

func (e *h12Encoder) E() int {
	if e.h == nil {
		return 0
	}
	return e.h.E()
}

func (e *h12Encoder) Repair(r int) (uint32, []byte) {
	if e.h == nil {
		return 0, nil
	}
	buf := make([]byte, e.h.E())
	if err := e.h.RepairInto(buf, uint32(r)); err != nil {
		return 0, nil
	}
	return uint32(r), buf
}

func (e *h12Encoder) RepairInto(dst []byte, r int) (uint32, error) {
	if e.h == nil {
		return 0, errors.New("stream: h12 encoder released")
	}
	if err := e.h.RepairInto(dst, uint32(r)); err != nil {
		return 0, err
	}
	return uint32(r), nil
}

func (e *h12Encoder) Release() {
	if e.h != nil {
		e.h.Release()
		e.h = nil
	}
}

func (h12StripeCodec) NewEncoder(first uint64, members [][]byte) (stripeEncoder, error) {
	h, err := fec.NewHybrid12(members, stripeSalt(defaultH12ConnSalt, first))
	if err != nil {
		return nil, err
	}
	return &h12Encoder{h: h}, nil
}

func (h12StripeCodec) NewDecoder() stripeDecoder {
	return &h12Decoder{}
}

type h12Decoder struct {
	ws  fec.Workspace
	eqs []fec.Equation
}

func (d *h12Decoder) Decode(first uint64, _ int, e int, have [][]byte, eqs []stripeEquation) (*stripeDecodeResult, error) {
	if cap(d.eqs) < len(eqs) {
		d.eqs = make([]fec.Equation, len(eqs))
	}
	feqs := d.eqs[:len(eqs)]
	for i, eq := range eqs {
		feqs[i] = fec.Equation{Row: eq.ID, Data: eq.Coded}
	}
	sr, err := d.ws.Solve12(stripeSalt(defaultH12ConnSalt, first), have, feqs, e)
	clear(feqs)
	if err != nil || sr == nil {
		return nil, err
	}
	return &stripeDecodeResult{
		Missing: sr.Missing,
		Packets: sr.Packets,
		Deficit: sr.Deficit,
		Exact:   sr.Exact,
		release: sr.Release,
	}, nil
}
