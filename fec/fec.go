// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"encoding/binary"
	"math"
	"sync"
	"time"
)

// symLenHdr is the per-symbol length prefix used inside the coded representation
// so the decoder can strip padding after recovery.
const symLenHdr = 2

// SymOverhead is the bytes a repair symbol adds over the largest source it
// covers; callers use it to reserve MTU headroom so repairs never fragment.
const SymOverhead = symLenHdr

// Defensive bounds on the dimensions a decoder will accept from the wire. The
// real generation size (link maxGen) is tiny (default 8) and a coded symbol can
// never exceed a datagram, so these only ever reject malformed/hostile metadata
// that would otherwise index out of range or force a pathological solve.
const (
	// MaxGenK is the largest generation source count the decoder accepts.
	MaxGenK = 1024
	// MaxSymE is the largest coded-symbol byte length the decoder accepts.
	MaxSymE = 65535
)

// RepairMeta travels with every repair symbol so the decoder can reconstruct the
// generation's coefficients and dimensions without them being transmitted.
type RepairMeta struct {
	Gen  uint32
	K    uint16 // number of source symbols in the generation
	E    uint16 // coded symbol size (bytes)
	Seed uint32 // coefficient seed
	// Mixed says the coefficients come from genCoeffsMixed, not genCoeffs:
	// not carried on the wire, so both ends must have agreed on it.
	Mixed bool
}

// Recovered is a source datagram emitted by the decoder. Reconstructed is true
// when it was rebuilt from repairs (i.e. it was lost on the wire), false when it
// arrived directly — letting callers measure how much loss FEC actually masked.
type Recovered struct {
	Gen           uint32
	Idx           int
	Payload       []byte
	Reconstructed bool
}

// ---- Encoder --------------------------------------------------------------

// Encoder groups source datagrams into generations and produces repair symbols.
// It is single-goroutine (one per send direction). With retention on it also keeps
// the sources of recently sealed generations, so a receiver still short of
// symbols can be answered with fresh repairs (MoreRepairs).
type Encoder struct {
	gen             uint32
	curSlab         []byte // contiguous length-prefixed sources padded to curStride
	curStride       int    // 64B-aligned stride per source in curSlab
	curCount        int    // number of sources currently in curSlab
	curMaxLen       int    // max (symLenHdr + len(payload)) in the open generation
	curPayloadBytes int    // sum of len(payload) in the open generation
	coeffs          []byte // reusable 4*k coefficient buffer for encodeRepairs

	keepGens, keepBytes int           // retention bounds; keepGens 0 turns retention off
	keepAge             time.Duration // and how long a sealed generation stays of use (0: no limit)
	kept                []sealedGen   // kept generations, live from keptHead on, ids consecutive
	keptHead, keptBytes int
	now                 func() time.Time // clock; tests replace it
	// Mixed makes repairs with genCoeffsMixed coefficients, for peers that
	// decode them so (RepairMeta.Mixed).
	Mixed bool
}

// sealedGen is a closed generation kept to answer requests for more repairs.
type sealedGen struct {
	gen    uint32
	slab   []byte
	k      int       // source count
	stride int       // 64B-aligned row stride in slab
	e      int       // coded symbol size
	nextR  int       // repair index the next fresh repair takes
	bytes  int       // source payload bytes held
	at     time.Time // when it was sealed
}

func NewEncoder() *Encoder { return &Encoder{now: time.Now} }

// SetRetention keeps the sources of up to gens recently sealed generations, no
// more than maxBytes of their payload (<= 0: no byte limit), and none sealed more
// than maxAge ago (<= 0: no age limit), so MoreRepairs can answer for them. gens
// <= 0 turns retention off and drops what is kept.
func (e *Encoder) SetRetention(gens, maxBytes int, maxAge time.Duration) {
	if gens <= 0 {
		e.keepGens, e.keepBytes, e.keepAge, e.kept, e.keptHead, e.keptBytes = 0, 0, 0, nil, 0, 0
		return
	}
	e.keepGens, e.keepBytes, e.keepAge = gens, maxBytes, maxAge
	e.trimKept()
}

// Expire lets go of the kept generations past the age limit, even while nothing is
// sealed to prompt it.
func (e *Encoder) Expire() { e.trimKept() }

// KeptBytes reports the source payload bytes held for kept generations.
func (e *Encoder) KeptBytes() int { return e.keptBytes }

func (e *Encoder) clock() time.Time {
	if e.now == nil {
		return time.Now()
	}
	return e.now()
}

// AddSource records a source datagram in the open generation and returns its
// (generation, index). The caller transmits the payload verbatim with this tag.
func (e *Encoder) AddSource(payload []byte) (gen uint32, idx int) {
	gen, idx = e.gen, e.curCount
	need := symLenHdr + len(payload)
	if e.curStride == 0 {
		e.curStride = rowStride(need)
	} else if need > e.curStride {
		newStride := rowStride(need)
		oldStride := e.curStride
		needBytes := (idx + 1) * newStride
		if cap(e.curSlab) >= needBytes {
			e.curSlab = e.curSlab[:needBytes]
			for i := idx - 1; i >= 0; i-- {
				dst := e.curSlab[i*newStride : (i+1)*newStride]
				src := e.curSlab[i*oldStride : (i+1)*oldStride]
				copy(dst[:oldStride], src)
				clear(dst[oldStride:])
			}
		} else {
			newCap := max(needBytes, cap(e.curSlab)*2)
			next := make([]byte, needBytes, newCap)
			for i := 0; i < idx; i++ {
				copy(next[i*newStride:i*newStride+oldStride], e.curSlab[i*oldStride:(i+1)*oldStride])
			}
			e.curSlab = next
		}
		e.curStride = newStride
	}
	stride := e.curStride
	needBytes := (idx + 1) * stride
	if cap(e.curSlab) < needBytes {
		newCap := max(needBytes, cap(e.curSlab)*2)
		if newCap < 8*stride {
			newCap = 8 * stride
		}
		next := make([]byte, needBytes, newCap)
		copy(next, e.curSlab[:idx*stride])
		e.curSlab = next
	} else {
		e.curSlab = e.curSlab[:needBytes]
	}
	dst := e.curSlab[idx*stride : needBytes]
	binary.BigEndian.PutUint16(dst[:symLenHdr], uint16(len(payload)))
	copy(dst[symLenHdr:need], payload)
	clear(dst[need:])
	e.curCount++
	if need > e.curMaxLen {
		e.curMaxLen = need
	}
	e.curPayloadBytes += len(payload)
	return gen, idx
}

// Pending reports how many sources are buffered in the open generation.
func (e *Encoder) Pending() int { return e.curCount }

// Seal closes the open generation and returns n repair symbols for it, then
// advances to the next generation. Returns nil if the generation is empty.
func (e *Encoder) Seal(n int) (metas []RepairMeta, coded [][]byte) {
	k := e.curCount
	if k == 0 {
		return nil, nil
	}
	if n < 0 {
		n = 0
	}
	E := e.curMaxLen
	if n > 0 {
		metas, coded = e.encodeRepairs(e.gen, 0, n, e.curSlab, e.curStride, k, E, e.Mixed)
	}
	if e.keepGens > 0 {
		sg := sealedGen{
			gen:    e.gen,
			slab:   e.curSlab[:k*e.curStride],
			k:      k,
			stride: e.curStride,
			e:      E,
			nextR:  n,
			bytes:  e.curPayloadBytes,
			at:     e.clock(),
		}
		e.kept = append(e.kept, sg)
		e.keptBytes += sg.bytes
		e.curSlab = nil // the kept generation owns the slab now
		e.curStride = 0
		e.trimKept()
	}
	e.curCount = 0
	e.curMaxLen = 0
	e.curPayloadBytes = 0
	e.gen++
	return metas, coded
}

// MoreRepairs returns up to n fresh repair symbols for a sealed generation that is
// still kept, continuing the repair index after those already produced so that no
// seed repeats one the receiver may hold. It produces at most k+8 repairs in all
// for a generation -- the most a decoder will take -- and nothing for a generation
// no longer kept.
func (e *Encoder) MoreRepairs(gen uint32, n int) (metas []RepairMeta, coded [][]byte) {
	e.trimKept()
	sg := e.keptGen(gen)
	if sg == nil {
		return nil, nil
	}
	if room := sg.k + 8 - sg.nextR; n > room {
		n = room
	}
	if n <= 0 {
		return nil, nil
	}
	metas, coded = e.encodeRepairs(sg.gen, sg.nextR, n, sg.slab, sg.stride, sg.k, sg.e, e.Mixed)
	sg.nextR += n
	return metas, coded
}

// Kept reports the source count of a sealed generation that is still kept.
func (e *Encoder) Kept(gen uint32) (k int, ok bool) {
	sg := e.keptGen(gen)
	if sg == nil {
		return 0, false
	}
	return sg.k, true
}

// keptGen finds a kept generation by id, if it is still of use. Kept ids are
// consecutive, so it is an offset from the oldest.
func (e *Encoder) keptGen(gen uint32) *sealedGen {
	live := len(e.kept) - e.keptHead
	if live <= 0 {
		return nil
	}
	off := gen - e.kept[e.keptHead].gen
	if off >= uint32(live) {
		return nil
	}
	sg := &e.kept[e.keptHead+int(off)]
	if e.keepAge > 0 && e.clock().Sub(sg.at) > e.keepAge {
		return nil // past the age limit: the receiver has given up on it
	}
	return sg
}

// trimKept drops the oldest kept generations beyond the retention bounds, and
// compacts the slice once the dropped prefix outgrows what is live.
func (e *Encoder) trimKept() {
	var now time.Time
	if e.keepAge > 0 {
		now = e.clock()
	}
	for live := len(e.kept) - e.keptHead; live > 0 && (live > e.keepGens || (e.keepBytes > 0 && e.keptBytes > e.keepBytes) ||
		(e.keepAge > 0 && now.Sub(e.kept[e.keptHead].at) > e.keepAge)); live-- {
		e.keptBytes -= e.kept[e.keptHead].bytes
		e.kept[e.keptHead] = sealedGen{}
		e.keptHead++
	}
	if e.keptHead > 0 && e.keptHead >= len(e.kept)-e.keptHead {
		e.kept = append(e.kept[:0], e.kept[e.keptHead:]...)
		e.keptHead = 0
	}
}

// symbolSize is the coded symbol size for a generation: its largest source plus
// the length prefix.
func symbolSize(src [][]byte) int {
	E := 0
	for _, s := range src {
		if l := len(s) + symLenHdr; l > E {
			E = l
		}
	}
	return E
}

// repairSeed is the coefficient seed of repair r of a generation: a hash of
// the two, distinct for distinct r within a generation but in no arithmetic
// progression, whose members are far from independent over GF(2) -- what
// genCoeffs needs of its seeds (see there). Seeds travel with the repairs, so
// a decoder takes whatever seeds an encoder chose.
func repairSeed(gen uint32, r int) uint32 {
	z := uint64(gen)<<32 | uint64(uint32(r))
	z = (z ^ z>>33) * 0xff51afd7ed558ccd
	z = (z ^ z>>33) * 0xc4ceb9fe1a85ec53
	z ^= z >> 33
	return uint32(z)
}

// encodeRepairs builds n repairs starting at repair index firstR for a
// generation whose k sources are laid out contiguously in srcSlab at stride
// srcStride (length-prefixed and zero-padded). Groups of four run in a single
// register-blocked addMul4Batch call.
func (e *Encoder) encodeRepairs(gen uint32, firstR, n int, srcSlab []byte, srcStride, k, E int, mixed bool) ([]RepairMeta, [][]byte) {
	rowBytes := rowStride(E)
	metas := make([]RepairMeta, n)
	coded := make([][]byte, n)
	slab := make([]byte, n*rowBytes)

	var coeffs []byte
	if n >= 4 {
		need := 4 * k
		if cap(e.coeffs) < need {
			e.coeffs = make([]byte, need)
		}
		coeffs = e.coeffs[:need]
	}

	r := 0
	for ; r+4 <= n; r += 4 {
		s0 := repairSeed(gen, firstR+r)
		s1 := repairSeed(gen, firstR+r+1)
		s2 := repairSeed(gen, firstR+r+2)
		s3 := repairSeed(gen, firstR+r+3)
		metas[r] = RepairMeta{Gen: gen, K: uint16(k), E: uint16(E), Seed: s0, Mixed: mixed}
		metas[r+1] = RepairMeta{Gen: gen, K: uint16(k), E: uint16(E), Seed: s1, Mixed: mixed}
		metas[r+2] = RepairMeta{Gen: gen, K: uint16(k), E: uint16(E), Seed: s2, Mixed: mixed}
		metas[r+3] = RepairMeta{Gen: gen, K: uint16(k), E: uint16(E), Seed: s3, Mixed: mixed}

		if mixed {
			fillMixedCoeffs4(s0, s1, s2, s3, k, coeffs)
		} else {
			fillXorshiftCoeffs4(s0, s1, s2, s3, k, coeffs)
		}

		base := r * rowBytes
		d0 := slab[base : base+rowBytes]
		d1 := slab[base+rowBytes : base+2*rowBytes]
		d2 := slab[base+2*rowBytes : base+3*rowBytes]
		d3 := slab[base+3*rowBytes : base+4*rowBytes]
		addMul4Batch(d0, d1, d2, d3, srcSlab, srcStride, k, rowBytes, coeffs)

		coded[r] = slab[base : base+E : base+E]
		coded[r+1] = slab[base+rowBytes : base+rowBytes+E : base+rowBytes+E]
		coded[r+2] = slab[base+2*rowBytes : base+2*rowBytes+E : base+2*rowBytes+E]
		coded[r+3] = slab[base+3*rowBytes : base+3*rowBytes+E : base+3*rowBytes+E]
	}
	for ; r < n; r++ {
		seed := repairSeed(gen, firstR+r)
		metas[r] = RepairMeta{Gen: gen, K: uint16(k), E: uint16(E), Seed: seed, Mixed: mixed}
		base := r * rowBytes
		d := slab[base : base+rowBytes]
		if mixed {
			g := newMixedCoeffStream(seed)
			for i, off := 0, 0; i < k; i, off = i+1, off+srcStride {
				addMul(d, srcSlab[off:off+rowBytes], g.next())
			}
		} else {
			g := newXorshiftCoeffStream(seed)
			for i, off := 0, 0; i < k; i, off = i+1, off+srcStride {
				addMul(d, srcSlab[off:off+rowBytes], g.next())
			}
		}
		coded[r] = slab[base : base+E : base+E]
	}
	return metas, coded
}

// ---- Sizing protection for the tail ----------------------------------------

// ResidualLoss is the fraction of source symbols that a generation of k sources
// and r repairs fails to deliver when every symbol is erased independently with
// probability p, decoded as an MDS code would be. (Random linear coding over
// GF(256) decodes from exactly k symbols about 99.6% of the time, so this is a
// touch optimistic right at the margin and accurate elsewhere.) A source is lost
// only if its generation lost more than r symbols and that source was among them.
//
// Redundancy used to be sized to cover the *expected* number of losses. The
// failures that matter live in the binomial tail beyond it, which is why a path
// losing 8% still left several percent unrecovered.
func ResidualLoss(p float64, k, r int) float64 {
	if k <= 0 || p <= 0 {
		return 0
	}
	if r < 0 {
		r = 0
	}
	if p >= 1 {
		return 1
	}
	n := k + r
	lp, lq := math.Log(p), math.Log1p(-p)
	lgN, _ := math.Lgamma(float64(n + 1))
	s := 0.0
	for j := r + 1; j <= n; j++ {
		lgJ, _ := math.Lgamma(float64(j + 1))
		lgR, _ := math.Lgamma(float64(n - j + 1))
		s += math.Exp(lgN-lgJ-lgR+float64(j)*lp+float64(n-j)*lq) * float64(j)
	}
	// Each lost symbol is a source with probability k/n; per source, divide by k.
	return s / float64(n)
}

// RepairsFor returns the fewest repairs per generation of k sources that keep
// ResidualLoss at or below target when symbols are erased with probability p,
// never fewer than minR and never more than maxR.
func RepairsFor(p float64, k int, target float64, minR, maxR int) int {
	if maxR < 0 {
		maxR = 0
	}
	if minR > maxR {
		minR = maxR
	}
	if minR < 0 {
		minR = 0
	}
	// ResidualLoss never rises with r -- an extra repair can only turn a failed
	// generation into a decoded one -- so bisect: for generations of hundreds of
	// sources a linear scan would sum hundreds of tails on every adapt tick.
	lo, hi := minR, maxR
	for lo < hi {
		mid := lo + (hi-lo)/2
		if ResidualLoss(p, k, mid) <= target {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

// ---- Decoder --------------------------------------------------------------

// Decoder reconstructs lost source datagrams from the repairs of each
// generation. It bounds memory by retiring generations: the oldest while too many
// are open and, when an age limit is set, any older than that. Retired ids are
// remembered for a while with the sources each handed up: a repair arriving after
// its generation was given up on is dropped rather than starting it over -- which
// would deliver a datagram a second time, and charge the generation to the loss
// estimate again -- but a source arriving late is real data and is delivered, once.
type Decoder struct {
	gens    map[uint32]*genState
	order   []uint32
	maxGens int
	maxAge  time.Duration    // retire generations older than this (0: no age limit)
	now     func() time.Time // clock; tests replace it

	retired     map[uint32]*retiredGen // recently retired generations
	retiredList []uint32               // their ids, oldest first, bounding the set
	newest      uint32                 // highest generation id seen
	seen        bool                   // whether any generation has been seen

	lmu              sync.Mutex // guards the loss counters and generation-size means (read on other goroutines)
	lossExp, lossRcv int
	avgK, avgK2      float64 // running means of the peer's generation size and of its square, learned from repairs

	genHook func(GenReport) // diagnostics; set once before use

	rebuilt []*genState // rebuilt from repairs and not yet counted, oldest first
}

type genState struct {
	k, e      int
	known     bool                // k/e learned (from any repair)
	have      map[int][]byte      // received source payloads, by index
	repairs   []repairRow         // received repair equations
	repairIDs map[uint32]struct{} // seeds already accepted (deduplicates equations)
	delivered map[int]bool        // indices already emitted (dedup across recv/recover)
	solved    bool
	recovered bool // solving it needed a repair, i.e. the wire lost something
	counted   bool // already folded into loss stats
	// arrived counts the sources that came as themselves, and seen says which:
	// kept after the generation is solved and its symbols released, because a
	// source that arrives after its generation was rebuilt without it was not
	// lost -- it was late, behind a repair that took a quicker path.
	arrived  int
	seen     []uint64
	nRepairs int       // repairs held when it was solved, for the report
	solvedAt time.Time // when it was rebuilt from repairs
	opened   time.Time // first symbol of this generation seen
	last     time.Time // latest symbol of this generation seen
}

// GenReport is how one generation ended, for diagnostics: enough to tell a
// generation that was rebuilt from one that was abandoned, and by how much the
// abandoned one fell short. Only generations whose dimensions were learned (a
// repair arrived) can be reported — without a repair there is nothing to compare
// the received count against.
type GenReport struct {
	K, Sources, Repairs int
	Solved, Recovered   bool
	Age                 time.Duration // first symbol seen -> resolved or abandoned
}

// SetGenHook installs a callback invoked once per generation when it resolves or
// is retired. Diagnostics only; it must not block. Set it before use.
func (d *Decoder) SetGenHook(fn func(GenReport)) { d.genHook = fn }

// finalize folds a generation into the rolling loss estimate, once.
// arrive notes that source idx came as itself, once.
func (gs *genState) arrive(idx int) {
	w := idx / 64
	for len(gs.seen) <= w {
		gs.seen = append(gs.seen, 0)
	}
	if bit := uint64(1) << (idx % 64); gs.seen[w]&bit == 0 {
		gs.seen[w] |= bit
		gs.arrived++
	}
}

// lateGrace is how long after a generation was rebuilt its own sources may
// still arrive and count as arrived. It has to cover how far apart two packets
// sent together can land: the difference between the paths of a session that
// has several (at most 25 ms by the sender's choice), and the reordering of one
// path (some 20 ms was measured on a long one).
const lateGrace = 200 * time.Millisecond

// sweep counts the rebuilt generations whose grace has run out.
func (d *Decoder) sweep(now time.Time) {
	for len(d.rebuilt) > 0 && now.Sub(d.rebuilt[0].solvedAt) >= lateGrace {
		d.finalize(d.rebuilt[0])
		d.rebuilt[0] = nil
		d.rebuilt = d.rebuilt[1:]
	}
}

// finalize folds a generation into the loss estimate: its sources against
// those that arrived. That is done when nothing more is expected for it -- at
// once if every source arrived, a little after it was rebuilt if not, or when
// it is retired unsolved. Not at the moment it is rebuilt: on a path that
// reorders, or over several paths, a generation is often rebuilt from a repair
// while one of its sources is still on its way, and counting that source as
// lost made the estimate, and with it the repairs asked for, several times
// what the path lost.
func (d *Decoder) finalize(gs *genState) {
	if gs.counted {
		return
	}
	if !gs.known {
		// No repair for this generation ever arrived, so its dimensions were
		// never learned and it cannot be scored against k. Report it as its own
		// category rather than dropping it: a generation whose repair was itself
		// lost is invisible to any shortfall statistic, and on a bursty path
		// that is precisely the generation that failed.
		gs.counted = true
		// Charge it to the loss estimate at the recent generation size. Leaving it
		// out biased the estimate low on exactly the generations that fared worst
		// -- when loss comes in bursts, the repair goes down with the sources --
		// and the redundancy the peer is asked for is sized from that estimate.
		d.lmu.Lock()
		if k := int(d.avgK + 0.5); k > 0 {
			charge := k
			if gs.arrived > charge {
				charge = gs.arrived
			}
			d.lossExp += charge // lost-repair generation
			d.lossRcv += gs.arrived
			d.decayLocked()
		}
		d.lmu.Unlock()
		if d.genHook != nil {
			d.genHook(GenReport{Sources: gs.arrived, Age: d.now().Sub(gs.opened)})
		}
		return
	}
	gs.counted = true
	d.lmu.Lock()
	d.lossExp += gs.k
	d.lossRcv += min(gs.arrived, gs.k)
	d.decayLocked()
	d.lmu.Unlock()
	if d.genHook != nil {
		d.genHook(GenReport{
			K: gs.k, Sources: gs.arrived, Repairs: max(gs.nRepairs, len(gs.repairs)),
			Solved: gs.solved, Recovered: gs.recovered, Age: d.now().Sub(gs.opened),
		})
	}
}

// Loss returns a rolling estimate (0..1) of the fraction of source datagrams
// that did not arrive directly (i.e. were lost on the wire).
func (d *Decoder) Loss() float64 {
	d.lmu.Lock()
	defer d.lmu.Unlock()
	if d.lossExp == 0 {
		return 0
	}
	l := 1 - float64(d.lossRcv)/float64(d.lossExp)
	if l < 0 {
		l = 0
	}
	return l
}

// LossSample is Loss together with how many source symbols the estimate rests on,
// so protection can be sized from a confidence bound instead of a thin sample.
func (d *Decoder) LossSample() (loss float64, symbols int) {
	d.lmu.Lock()
	defer d.lmu.Unlock()
	if d.lossExp == 0 {
		return 0, 0
	}
	l := 1 - float64(d.lossRcv)/float64(d.lossExp)
	if l < 0 {
		l = 0
	}
	return l, d.lossExp
}

// AvgK is the recent mean size of the generations the peer sends, learned from
// the dimensions its repairs carry (0 until a repair has arrived).
func (d *Decoder) AvgK() float64 {
	d.lmu.Lock()
	defer d.lmu.Unlock()
	return d.avgK
}

// SourceK is the size of the generation a typical source travels in -- the mean
// of k weighted by k over recent generations (0 until a repair has arrived) --
// which is what the residual loss per source depends on. It parts from AvgK
// whenever generation sizes are mixed: a flush timer that closes a two-source
// remnant after every three full generations of 16 leaves 96% of sources in full
// generations, yet pulls the plain mean down to 12.5. Weighting by sources also
// keeps it near the bulk size through idle spells of tiny generations.
func (d *Decoder) SourceK() float64 {
	d.lmu.Lock()
	defer d.lmu.Unlock()
	if d.avgK == 0 {
		return 0
	}
	return d.avgK2 / d.avgK
}

// decayLocked halves the loss counters once they span enough symbols, so the
// estimate tracks recent conditions. Caller holds lmu.
func (d *Decoder) decayLocked() {
	if d.lossExp > 4096 {
		d.lossExp /= 2
		d.lossRcv /= 2
	}
}

// observeK folds one generation's size into the running means. They span about
// 64 generations: enough that a moment of flush-timer remnants does not stand in
// for the traffic, few enough to follow a change within a second at bulk rates.
func (d *Decoder) observeK(k int) {
	kf := float64(k)
	d.lmu.Lock()
	if d.avgK == 0 {
		d.avgK, d.avgK2 = kf, kf*kf
	} else {
		d.avgK += (kf - d.avgK) / 64
		d.avgK2 += (kf*kf - d.avgK2) / 64
	}
	d.lmu.Unlock()
}

type repairRow struct {
	seed  uint32
	coded []byte
	mixed bool
}

// NewDecoder bounds the decoder to maxGens concurrent generations (<=0 -> 64).
func NewDecoder(maxGens int) *Decoder {
	if maxGens <= 0 {
		maxGens = 64
	}
	return &Decoder{
		gens: make(map[uint32]*genState), maxGens: maxGens,
		retired: make(map[uint32]*retiredGen), now: time.Now,
	}
}

// SetRetention bounds the open generations to maxGens (<=0 -> 64) and, when
// maxAge > 0, retires any older than maxAge. Waiting for retransmitted repairs
// needs generations to outlive a round trip whatever the packet rate, which a
// count alone cannot promise.
func (d *Decoder) SetRetention(maxGens int, maxAge time.Duration) {
	if maxGens <= 0 {
		maxGens = 64
	}
	d.maxGens, d.maxAge = maxGens, maxAge
	d.retireOld(d.now())
}

// Expire retires the generations past the age limit even while no new symbol
// arrives to prompt it.
func (d *Decoder) Expire() {
	now := d.now()
	d.sweep(now)
	d.retireOld(now)
}

// Newest reports the highest generation id seen, and whether any has been.
func (d *Decoder) Newest() (uint32, bool) { return d.newest, d.seen }

// gen returns the state of generation g, opening it if new, or nil if g was
// already retired.
func (d *Decoder) gen(g uint32) *genState {
	if gs := d.gens[g]; gs != nil {
		return gs
	}
	if _, gone := d.retired[g]; gone {
		return nil
	}
	now := d.now()
	gs := &genState{
		have: make(map[int][]byte), repairIDs: make(map[uint32]struct{}),
		delivered: make(map[int]bool), opened: now, last: now,
	}
	d.gens[g] = gs
	d.order = append(d.order, g)
	if !d.seen || g > d.newest {
		d.newest, d.seen = g, true
	}
	d.retireOld(now)
	return gs
}

// retireOld retires generations from the oldest: while too many are open, and
// while the oldest is past the age limit.
func (d *Decoder) retireOld(now time.Time) {
	for len(d.order) > 0 {
		old := d.order[0]
		gs := d.gens[old]
		stale := d.maxAge > 0 && gs != nil && now.Sub(gs.opened) > d.maxAge
		if len(d.order) <= d.maxGens && !stale {
			return
		}
		d.order = d.order[1:]
		if gs != nil {
			d.finalize(gs)
			delete(d.gens, old)
		}
		d.retired[old] = retire(gs)
		d.retiredList = append(d.retiredList, old)
		if len(d.retiredList) > 4*d.maxGens {
			delete(d.retired, d.retiredList[0])
			d.retiredList = d.retiredList[1:]
		}
	}
}

// Shortfall is a generation the decoder cannot decode yet.
type Shortfall struct {
	Gen  uint32
	Have int           // symbols held: distinct sources plus repairs
	K    int           // source count; 0 while no repair has shown it
	Age  time.Duration // since the generation's first symbol
	Idle time.Duration // since its latest symbol
	// Unseen marks a generation no symbol of which has arrived, known only from the
	// ids on either side of it; Have, K, Age and Idle are then zero.
	Unseen bool
}

// Shortfalls lists up to max generations that cannot be decoded yet, in id order:
// open generations still short of symbols, and ids never seen at all between the
// lowest open generation and the newest seen.
func (d *Decoder) Shortfalls(max int) []Shortfall {
	if max <= 0 || len(d.order) == 0 {
		return nil
	}
	now := d.now()
	low := d.newest
	for _, g := range d.order {
		if g < low {
			low = g
		}
	}
	if span := uint32(4 * d.maxGens); d.newest-low > span {
		low = d.newest - span // a wild id must not make the walk unbounded
	}
	var out []Shortfall
	for g := low; len(out) < max; g++ {
		if gs := d.gens[g]; gs != nil {
			if !gs.solved {
				out = append(out, Shortfall{Gen: g, Have: len(gs.have) + len(gs.repairs), K: gs.k,
					Age: now.Sub(gs.opened), Idle: now.Sub(gs.last)})
			}
		} else if _, gone := d.retired[g]; !gone {
			out = append(out, Shortfall{Gen: g, Unseen: true})
		}
		if g == d.newest {
			break
		}
	}
	return out
}

// AddSource records a received source datagram and returns the datagrams to
// deliver now: this source (unless a repair already reconstructed it) plus any
// others its arrival lets the decoder solve. The decoder is the single delivery
// authority, so each source is emitted exactly once regardless of ordering.
func (d *Decoder) AddSource(gen uint32, idx int, payload []byte) []Recovered {
	if idx < 0 || idx >= MaxGenK {
		return nil // index outside any plausible generation (malformed/hostile peer)
	}
	d.sweep(d.now())
	gs := d.gen(gen)
	if gs == nil {
		// Retired. Its repairs are dropped, but a source still arriving -- the rest of a
		// generation that a stalled receiver finds waiting in its socket after the age
		// limit retired it -- is delivered unless it already was.
		if rg := d.retired[gen]; rg != nil && rg.take(idx) {
			return []Recovered{{Gen: gen, Idx: idx, Payload: append([]byte(nil), payload...)}}
		}
		return nil
	}
	if gs.known && idx >= gs.k {
		return nil // index beyond this generation's declared source count
	}
	if gs.solved {
		gs.arrive(idx) // everything in it is delivered already; this one was late, not lost
		return nil
	}
	gs.last = d.now()
	var out []Recovered
	if !gs.delivered[idx] {
		gs.arrive(idx)
		gs.have[idx] = append([]byte(nil), payload...)
		gs.delivered[idx] = true
		out = append(out, Recovered{Gen: gen, Idx: idx, Payload: append([]byte(nil), payload...)})
	}
	return append(out, d.trySolve(gen, gs)...)
}

// AddRepair records a received repair symbol and returns any source datagrams it
// lets the decoder reconstruct (only those not already received).
func (d *Decoder) AddRepair(m RepairMeta, coded []byte) []Recovered {
	k, e := int(m.K), int(m.E)
	if k <= 0 || k > MaxGenK || e <= 0 || e > MaxSymE || len(coded) != e {
		return nil // implausible dimensions or coded size mismatch (malformed/hostile peer)
	}
	d.sweep(d.now())
	gs := d.gen(m.Gen) // only once it is valid: opening a generation can retire a live one
	if gs == nil || gs.solved {
		return nil
	}
	if gs.known && (k != gs.k || e != gs.e) {
		return nil // inconsistent with the generation's established dimensions
	}
	if _, duplicate := gs.repairIDs[m.Seed]; duplicate {
		return nil // the same equation cannot add rank; do not grow/solve repeatedly
	}
	// A well-behaved encoder emits at most k repairs. Permit a small amount of
	// rank-recovery headroom, but keep a hostile peer from growing one generation
	// without bound with unique, linearly-dependent equations.
	if len(gs.repairs) >= k+8 {
		return nil
	}
	if !gs.known {
		d.observeK(k)
	}
	gs.known, gs.k, gs.e = true, k, e
	for i := range gs.have { // drop any earlier sources tagged beyond the now-known k
		if i >= gs.k {
			delete(gs.have, i)
		}
	}
	gs.repairIDs[m.Seed] = struct{}{}
	gs.repairs = append(gs.repairs, repairRow{seed: m.Seed, coded: append([]byte(nil), coded...), mixed: m.Mixed})
	gs.last = d.now()
	return d.trySolve(m.Gen, gs)
}

func (d *Decoder) trySolve(gen uint32, gs *genState) []Recovered {
	if !gs.known || gs.solved {
		return nil
	}
	if len(gs.have) >= gs.k { // nothing lost in this generation
		gs.solved = true
		d.finalize(gs)
		gs.release()
		return nil
	}
	if len(gs.have)+len(gs.repairs) < gs.k {
		return nil // not enough symbols to solve yet
	}

	have := make([][]byte, gs.k)
	for idx, payload := range gs.have {
		if idx < gs.k {
			have[idx] = payload
		}
	}
	sol := rebuild(have, gs.repairs, gs.e)
	if sol == nil {
		return nil // not full rank yet
	}
	gs.solved, gs.recovered = true, true
	gs.nRepairs, gs.solvedAt = len(gs.repairs), d.now()
	d.rebuilt = append(d.rebuilt, gs) // counted after lateGrace: its other sources may yet arrive
	var out []Recovered
	for idx := 0; idx < gs.k; idx++ {
		p, ok := sol[idx]
		if !ok || gs.delivered[idx] {
			continue
		}
		gs.delivered[idx] = true
		out = append(out, Recovered{Gen: gen, Idx: idx, Reconstructed: true, Payload: append([]byte(nil), p...)})
	}
	gs.release()
	return out
}

// release drops a solved generation's symbols: nothing more can be delivered from
// it, and any later symbol for it is dropped on arrival.
func (gs *genState) release() {
	gs.have, gs.repairs, gs.repairIDs, gs.delivered = nil, nil, nil, nil
}

// retiredGen is what a retired generation leaves behind: which of its sources were
// handed up, so that a source turning up after retirement is delivered exactly once.
type retiredGen struct {
	k         int      // source count, if a repair showed it (0: unknown)
	all       bool     // every source was handed up: the generation was solved
	delivered []uint64 // otherwise, a bitset of the indices handed up
}

// retiredSolved stands for every solved generation; take never writes to it.
var retiredSolved = &retiredGen{all: true}

// retire records what generation state gs had handed up, as it is retired.
func retire(gs *genState) *retiredGen {
	if gs == nil {
		return &retiredGen{}
	}
	if gs.solved {
		return retiredSolved
	}
	rg := &retiredGen{}
	if gs.known {
		rg.k = gs.k
	}
	for idx, done := range gs.delivered {
		if done {
			rg.take(idx)
		}
	}
	return rg
}

// take marks source idx handed up and reports whether it had not been yet.
func (rg *retiredGen) take(idx int) bool {
	if rg.all || idx < 0 || (rg.k > 0 && idx >= rg.k) {
		return false
	}
	w := idx / 64
	for len(rg.delivered) <= w {
		rg.delivered = append(rg.delivered, 0)
	}
	bit := uint64(1) << (idx % 64)
	if rg.delivered[w]&bit != 0 {
		return false
	}
	rg.delivered[w] |= bit
	return true
}

// rebuild returns the sources missing from have (nil where missing), by
// index, or nil while the repairs do not determine them. It factors the
// missing-column submatrix once via column-by-column LU with lazy repair
// selection, then replays known-source subtraction and triangular solves over
// 64-byte padded rows four destinations at a time.
func rebuild(have [][]byte, reps []repairRow, e int) map[int][]byte {
	k := len(have)
	if k == 0 || e < symLenHdr {
		return nil
	}
	var missing []int
	for i, p := range have {
		if p == nil {
			missing = append(missing, i)
		}
	}
	m := len(missing)
	if m == 0 || len(reps) < m {
		return nil
	}

	stride := rowStride(e)
	var symStack [1536]byte
	var symBuf []byte
	if stride <= len(symStack) {
		symBuf = symStack[:stride]
	} else {
		symBuf = make([]byte, stride)
	}

	// Fast path for a single missing source: no matrix factorization needed.
	if m == 1 {
		missIdx := missing[0]
		var cStack [MaxGenK]byte
		var c []byte
		if k <= len(cStack) {
			c = cStack[:k]
		} else {
			c = make([]byte, k)
		}
		for _, rp := range reps {
			if len(rp.coded) != e {
				continue
			}
			fillCoeffsFor(rp.seed, c, rp.mixed)
			if c[missIdx] == 0 {
				continue
			}
			rhs := make([]byte, stride)
			copy(rhs[:e], rp.coded)
			for i, p := range have {
				if p == nil || len(p) == 0 {
					continue
				}
				f := c[i]
				if f == 0 {
					continue
				}
				n := min(len(p), e-symLenHdr)
				need := symLenHdr + n
				w := rowStride(need)
				binary.BigEndian.PutUint16(symBuf[:symLenHdr], uint16(len(p)))
				copy(symBuf[symLenHdr:need], p[:n])
				clear(symBuf[need:w])
				addMul(rhs[:w], symBuf[:w], f)
			}
			scale(rhs, ginv(c[missIdx]))
			n := int(binary.BigEndian.Uint16(rhs[:symLenHdr]))
			if symLenHdr+n > e {
				return nil
			}
			return map[int][]byte{missIdx: rhs[symLenHdr : symLenHdr+n : symLenHdr+n]}
		}
		return nil
	}

	var validStack [64]int
	var valid []int
	if len(reps) <= len(validStack) {
		valid = validStack[:0]
	} else {
		valid = make([]int, 0, len(reps))
	}
	for i, rp := range reps {
		if len(rp.coded) == e {
			valid = append(valid, i)
		}
	}
	if len(valid) < m {
		return nil
	}

	// Phase 1: single-pass column-by-column LU factorization over the m missing
	// columns. Load the first m valid repairs eagerly; pull extra repairs
	// lazily only if a zero pivot is hit. Each row is zero-padded by 64 bytes
	// so shrinking-suffix addMul4 calls stay SIMD-aligned without scalar tails.
	luStride := m + 64
	lu := make([]byte, m*luStride)
	fullCoeffs := make([]byte, m*k)
	picked := make([]repairRow, m)
	order := make([]int, m)
	for r := 0; r < m; r++ {
		rp := reps[valid[r]]
		picked[r] = rp
		order[r] = r
		fc := fullCoeffs[r*k : (r+1)*k]
		fillCoeffsFor(rp.seed, fc, rp.mixed)
		row := lu[r*luStride : r*luStride+m]
		for t, idx := range missing {
			row[t] = fc[idx]
		}
	}
	nextCand := m

	var candFull []byte
	var candRow []byte
	luAlign := 1
	if kr := best; kr != nil && kr.block4 > 1 {
		luAlign = kr.block4
	}

	for col := 0; col < m; col++ {
		p := col
		for p < len(order) && lu[order[p]*luStride+col] == 0 {
			p++
		}
		for p == len(order) {
			if nextCand >= len(valid) {
				return nil // not full rank
			}
			rp := reps[valid[nextCand]]
			nextCand++
			if candFull == nil {
				candFull = make([]byte, k)
				candRow = make([]byte, luStride)
			} else {
				clear(candRow[m:])
			}
			fillCoeffsFor(rp.seed, candFull, rp.mixed)
			for t, idx := range missing {
				candRow[t] = candFull[idx]
			}
			// Replay columns 0..col-1 on candRow; multipliers stay in candRow[:col].
			for j := 0; j < col; j++ {
				if f := candRow[j]; f != 0 {
					piv := order[j]
					addMul(candRow[j+1:m], lu[piv*luStride+j+1:piv*luStride+m], f)
				}
			}
			if candRow[col] != 0 {
				idx := len(picked)
				picked = append(picked, rp)
				fullCoeffs = append(fullCoeffs, candFull...)
				lu = append(lu, candRow...)
				order = append(order, idx)
				p = len(order) - 1
				break
			}
			nonZero := false
			for t := col + 1; t < m; t++ {
				if candRow[t] != 0 {
					nonZero = true
					break
				}
			}
			if nonZero {
				idx := len(picked)
				picked = append(picked, rp)
				fullCoeffs = append(fullCoeffs, candFull...)
				lu = append(lu, candRow...)
				order = append(order, idx)
			}
		}

		order[col], order[p] = order[p], order[col]
		piv := order[col]
		inv := ginv(lu[piv*luStride+col])
		lu[piv*luStride+col] = inv
		if col+1 < m {
			rem := m - 1 - col
			scale(lu[piv*luStride+col+1:piv*luStride+m], inv)
			remPad := (rem + luAlign - 1) &^ (luAlign - 1)
			pivTail := lu[piv*luStride+col+1 : piv*luStride+col+1+remPad]
			var rows [4][]byte
			var cf [4]byte
			cnt := 0
			for _, r := range order[col+1:] {
				if f := lu[r*luStride+col]; f != 0 {
					rows[cnt] = lu[r*luStride+col+1 : r*luStride+col+1+remPad]
					cf[cnt] = f
					cnt++
					if cnt == 4 {
						addMul4(rows[0], rows[1], rows[2], rows[3], pivTail, cf[0], cf[1], cf[2], cf[3])
						cnt = 0
					}
				}
			}
			for t := 0; t < cnt; t++ {
				addMul(rows[t], pivTail, cf[t])
			}
		}
	}

	// Phase 2 + Phase 3 (forward L): allocate one padded RHS slab and keep
	// groups of four target rows live in SIMD registers via addMul4Batch across
	// known-source subtraction and forward elimination.
	pivots := order[:m]
	bSlab := make([]byte, m*stride)
	b := make([][]byte, m)
	for t := 0; t < m; t++ {
		b[t] = bSlab[t*stride : (t+1)*stride]
	}

	var coeffsBuf []byte
	if m >= 4 {
		coeffsRef := getSlab(4 * max(k-m, m))
		defer putSlab(coeffsRef)
		coeffsBuf = coeffsRef.buf
	}
	coeffBuf := func(n int) []byte {
		return coeffsBuf[:4*n]
	}

	if m >= 4 {
		knownIdx := make([]int, 0, k-m)
		for i, p := range have {
			if p != nil && len(p) > 0 {
				knownIdx = append(knownIdx, i)
			}
		}
		var knownSlab []byte
		var knownW []int
		maxKnownW := 0
		if len(knownIdx) > 0 {
			knownRef := getSlab(len(knownIdx) * stride)
			defer putSlab(knownRef)
			knownSlab = knownRef.buf
			knownW = make([]int, len(knownIdx))
			for ki, i := range knownIdx {
				p := have[i]
				n := min(len(p), e-symLenHdr)
				need := symLenHdr + n
				w := rowStride(need)
				knownW[ki] = w
				if w > maxKnownW {
					maxKnownW = w
				}
				row := knownSlab[ki*stride : (ki+1)*stride]
				binary.BigEndian.PutUint16(row[:symLenHdr], uint16(len(p)))
				copy(row[symLenHdr:], p[:n])
				clear(row[need:])
			}
		}

		for t0 := 0; t0 < m; t0 += 4 {
			tEnd := min(t0+4, m)
			for t := t0; t < tEnd; t++ {
				copy(b[t][:e], picked[pivots[t]].coded)
			}
			if tEnd-t0 == 4 {
				d0, d1, d2, d3 := b[t0], b[t0+1], b[t0+2], b[t0+3]
				if len(knownIdx) > 0 {
					fc0 := fullCoeffs[pivots[t0]*k:]
					fc1 := fullCoeffs[pivots[t0+1]*k:]
					fc2 := fullCoeffs[pivots[t0+2]*k:]
					fc3 := fullCoeffs[pivots[t0+3]*k:]
					coeffs := coeffBuf(len(knownIdx))
					for ki, i := range knownIdx {
						co := 4 * ki
						coeffs[co] = fc0[i]
						coeffs[co+1] = fc1[i]
						coeffs[co+2] = fc2[i]
						coeffs[co+3] = fc3[i]
					}
					addMul4Batch(d0, d1, d2, d3, knownSlab, stride, len(knownIdx), maxKnownW, coeffs)
				}
				if t0 > 0 {
					l0 := lu[pivots[t0]*luStride:]
					l1 := lu[pivots[t0+1]*luStride:]
					l2 := lu[pivots[t0+2]*luStride:]
					l3 := lu[pivots[t0+3]*luStride:]
					coeffs := coeffBuf(t0)
					for col := 0; col < t0; col++ {
						co := 4 * col
						coeffs[co] = l0[col]
						coeffs[co+1] = l1[col]
						coeffs[co+2] = l2[col]
						coeffs[co+3] = l3[col]
					}
					addMul4Batch(d0, d1, d2, d3, bSlab, stride, t0, stride, coeffs)
				}
			} else {
				for t := t0; t < tEnd; t++ {
					dt := b[t]
					if len(knownIdx) > 0 {
						fct := fullCoeffs[pivots[t]*k:]
						for ki, i := range knownIdx {
							w := knownW[ki]
							addMul(dt[:w], knownSlab[ki*stride:ki*stride+w], fct[i])
						}
					}
					if t0 > 0 {
						lt := lu[pivots[t]*luStride:]
						for col := 0; col < t0; col++ {
							addMul(dt, b[col], lt[col])
						}
					}
				}
			}
			for t := t0; t < tEnd; t++ {
				scale(b[t], lu[pivots[t]*luStride+t])
				for r := t + 1; r < tEnd; r++ {
					addMul(b[r], b[t], lu[pivots[r]*luStride+t])
				}
			}
		}
	} else {
		for t, r := range pivots {
			copy(b[t][:e], picked[r].coded)
		}
		for i, p := range have {
			if p == nil || len(p) == 0 {
				continue
			}
			n := min(len(p), e-symLenHdr)
			need := symLenHdr + n
			w := rowStride(need)
			binary.BigEndian.PutUint16(symBuf[:symLenHdr], uint16(len(p)))
			copy(symBuf[symLenHdr:need], p[:n])
			clear(symBuf[need:w])
			sym := symBuf[:w]
			for t := 0; t < m; t++ {
				addMul(b[t][:w], sym, fullCoeffs[pivots[t]*k+i])
			}
		}
		for col := 0; col < m; col++ {
			scale(b[col], lu[pivots[col]*luStride+col])
			for t := col + 1; t < m; t++ {
				addMul(b[t], b[col], lu[pivots[t]*luStride+col])
			}
		}
	}

	// Phase 3 (backward U): 4-row register-blocked back-substitution via addMul4Batch.
	for tEnd := m; tEnd > 0; {
		t0 := tEnd - 4
		if t0 < 0 {
			t0 = 0
		}
		if tEnd-t0 == 4 {
			if remCols := m - tEnd; remCols > 0 {
				d0, d1, d2, d3 := b[t0], b[t0+1], b[t0+2], b[t0+3]
				u0 := lu[pivots[t0]*luStride+tEnd:]
				u1 := lu[pivots[t0+1]*luStride+tEnd:]
				u2 := lu[pivots[t0+2]*luStride+tEnd:]
				u3 := lu[pivots[t0+3]*luStride+tEnd:]
				coeffs := coeffBuf(remCols)
				for c := 0; c < remCols; c++ {
					co := 4 * c
					coeffs[co] = u0[c]
					coeffs[co+1] = u1[c]
					coeffs[co+2] = u2[c]
					coeffs[co+3] = u3[c]
				}
				addMul4Batch(d0, d1, d2, d3, bSlab[tEnd*stride:], stride, remCols, stride, coeffs)
			}
		} else {
			for t := t0; t < tEnd; t++ {
				ut := lu[pivots[t]*luStride:]
				for col := tEnd; col < m; col++ {
					addMul(b[t], b[col], ut[col])
				}
			}
		}
		for col := tEnd - 1; col > t0; col-- {
			for r := t0; r < col; r++ {
				addMul(b[r], b[col], lu[pivots[r]*luStride+col])
			}
		}
		tEnd = t0
	}

	out := make(map[int][]byte, m)
	for t, i := range missing {
		n := int(binary.BigEndian.Uint16(b[t][:symLenHdr]))
		if symLenHdr+n > e {
			return nil // corrupt (cannot happen with consistent peers)
		}
		out[i] = b[t][symLenHdr : symLenHdr+n : symLenHdr+n]
	}
	return out
}
