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
	// FECAuto selects the default coding profile (full-packet dense F=1).
	FECAuto FECMode = "auto"
	// FECFull uses full-packet dense GF(256) stripes (F=1, fRepairFull).
	FECFull FECMode = "full"
	// FECHalf uses legacy two-half dense GF(256) stripes (F=2, fRepair).
	FECHalf FECMode = "half"
	// FECH12 selects full-packet H12 hybrid stripes (F=1, fRepairH12) when an
	// H12 backend is registered, falling back to full-packet dense otherwise.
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
	// dense profiles, rowID for H12) and coded bytes of exact length E().
	Repair(r int) (id uint32, coded []byte)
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
	profileH12:       nil, // Phase 3B plugs in fec.Hybrid12 / Workspace.Solve12 here.
}

// ---- F=2 legacy half-packet dense GF(256) codec ----

type halfDenseCodec struct{}

type blockEncoder struct {
	block *fec.Block
}

func (e *blockEncoder) E() int                           { return e.block.E() }
func (e *blockEncoder) Repair(r int) (uint32, []byte)    { return e.block.Repair(r) }
func (e *blockEncoder) Release()                         { e.block = nil }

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
	return &blockEncoder{block: fec.NewBlock(members)}, nil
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
