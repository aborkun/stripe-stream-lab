// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"math/rand"
	"sort"
	"testing"
)

func TestKeepSegmentHeap(t *testing.T) {
	// 1. Reverse-order and duplicate-spam delivery across 2000 segments.
	const nSegs = 2000
	const segSize = 1200
	payload := make([]byte, nSegs*segSize)
	for i := range payload {
		payload[i] = byte(i*31 + 7)
	}
	c := newConn(Config{Send: func([]byte) error { return nil }, StreamWindow: 16 << 20, ConnWindow: 32 << 20})
	s := newStream(c, 2, "x:1", false)

	for base := nSegs - 1; base >= 1; base-- {
		off := uint64(base * segSize)
		c.onStreamData(s, off, payload[off:off+segSize], base == nSegs-1)
	}
	if s.segCount != nSegs-1 {
		t.Fatalf("queued segments = %d, want %d", s.segCount, nSegs-1)
	}
	// Duplicate spam at an existing offset must not grow the queue.
	dupOff := uint64(500 * segSize)
	for i := 0; i < 5000; i++ {
		c.onStreamData(s, dupOff, payload[dupOff:dupOff+segSize], false)
	}
	if s.segCount != nSegs-1 {
		t.Fatalf("duplicate spam grew queue to %d, want %d", s.segCount, nSegs-1)
	}
	c.onStreamData(s, 0, payload[:segSize], false)
	if s.segCount != 0 || len(s.segBlocks) != 0 {
		t.Fatalf("after drain: segCount=%d blocks=%d, want 0/0", s.segCount, len(s.segBlocks))
	}
	got := s.readQ.appendAt(nil, 0, s.readQ.len())
	if !bytes.Equal(got, payload) {
		t.Fatalf("reassembled %d bytes, content mismatch (want %d)", len(got), len(payload))
	}

	// 2. Duplicate offsets with shorter->longer and longer->shorter across block splits.
	c2 := newConn(Config{Send: func([]byte) error { return nil }, StreamWindow: 16 << 20, ConnWindow: 32 << 20})
	s2 := newStream(c2, 2, "x:1", false)
	data := randomBytes(200 * 1000)
	for i := 1; i < 200; i++ {
		off := i * 1000
		c2.onStreamData(s2, uint64(off), data[off:off+500], false)
		c2.onStreamData(s2, uint64(off), data[off:off+1000], off+1000 == len(data))
		c2.onStreamData(s2, uint64(off), data[off:off+300], false)
	}
	c2.onStreamData(s2, 0, data[:1000], false)
	got2 := s2.readQ.appendAt(nil, 0, s2.readQ.len())
	if !bytes.Equal(got2, data) || s2.segCount != 0 {
		t.Fatalf("duplicate-length test failed: got %d of %d bytes, segs=%d", len(got2), len(data), s2.segCount)
	}

	// 3. Interleaved stripe-rebuild pattern (ascending 60% wire, then ascending 40% rebuilt)
	// with ref-counted stripeDecodeResult ownership verifying exact release on drain.
	s3 := newStream(c2, 4, "x:1", false)
	released := 0
	owner := (&stripeDecodeResult{release: func() { released++ }}).hold()
	rng := rand.New(rand.NewSource(99))
	var rebuilt []int
	for i := 1; i < 400; i++ {
		if rng.Intn(10) < 4 {
			rebuilt = append(rebuilt, i)
			continue
		}
		off := uint64(i * segSize)
		c2.onStreamDataCopy(s3, off, payload[off:off+segSize], i == 399, nil)
	}
	for _, i := range rebuilt {
		off := uint64(i * segSize)
		c2.onStreamDataCopy(s3, off, payload[off:off+segSize], i == 399, owner)
	}
	owner.put() // release caller's initial ref; segments still hold owner alive
	if released != 0 {
		t.Fatalf("owner released prematurely while %d segments buffered", s3.segCount)
	}
	c2.onStreamDataCopy(s3, 0, payload[:segSize], false, nil)
	if released != 1 || s3.segCount != 0 {
		t.Fatalf("after drain: released=%d segCount=%d, want 1/0", released, s3.segCount)
	}
	got3 := s3.readQ.appendAt(nil, 0, s3.readQ.len())
	if !bytes.Equal(got3, payload[:400*segSize]) {
		t.Fatalf("interleaved reassembly mismatch: got %d bytes", len(got3))
	}

	// 4. Random insertion order + writeOffLocked releases ref-counted owners and clears blocks.
	s4 := newStream(c2, 6, "x:1", false)
	released4 := 0
	owner4 := (&stripeDecodeResult{release: func() { released4++ }}).hold()
	perm := rng.Perm(300)
	for _, k := range perm {
		off := uint64((k + 1) * segSize)
		s4.keepSegment(off, payload[off:off+segSize], owner4)
	}
	owner4.put()
	if released4 != 0 || s4.segCount != 300 {
		t.Fatalf("before writeOff: released=%d segCount=%d", released4, s4.segCount)
	}
	s4.mu.Lock()
	s4.writeOffLocked()
	s4.mu.Unlock()
	if released4 != 1 || s4.segBlocks != nil || s4.segCount != 0 {
		t.Fatalf("writeOffLocked did not clear blocks/release owner: released=%d blocks=%d count=%d",
			released4, len(s4.segBlocks), s4.segCount)
	}
}

func keepSegmentOldSlice(segs *[]segment, off uint64, data []byte) {
	s := *segs
	i := sort.Search(len(s), func(i int) bool { return s[i].off >= off })
	if i < len(s) && s[i].off == off {
		if len(s[i].b) < len(data) {
			s[i].b = append([]byte(nil), data...)
		}
		return
	}
	s = append(s, segment{})
	copy(s[i+1:], s[i:])
	s[i] = segment{off: off, b: append([]byte(nil), data...)}
	*segs = s
}

func BenchmarkKeepSegment(b *testing.B) {
	const sz = 1200
	pkt := make([]byte, sz)
	for _, tc := range []struct {
		name string
		n    int
	}{
		{"N2000", 2000},
		{"N6000", 6000},
	} {
		revOffs := make([]uint64, tc.n)
		ascOffs := make([]uint64, tc.n)
		interOffs := make([]uint64, 0, tc.n)
		for i := 0; i < tc.n; i++ {
			revOffs[i] = uint64((tc.n - i) * sz)
			ascOffs[i] = uint64((i + 1) * sz)
		}
		// 60% ascending wire arrivals followed by 40% ascending rebuilt inserts.
		for i := 0; i < tc.n; i++ {
			if i%5 != 0 && i%5 != 3 {
				interOffs = append(interOffs, uint64((i+1)*sz))
			}
		}
		for i := 0; i < tc.n; i++ {
			if i%5 == 0 || i%5 == 3 {
				interOffs = append(interOffs, uint64((i+1)*sz))
			}
		}
		b.Run("OldSortedSlice_Rev_"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for it := 0; it < b.N; it++ {
				var segs []segment
				for _, off := range revOffs {
					keepSegmentOldSlice(&segs, off, pkt)
				}
				for len(segs) > 0 {
					segs[0] = segment{}
					segs = segs[1:]
				}
			}
		})
		b.Run("SegBlocks_Rev_"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for it := 0; it < b.N; it++ {
				var s Stream
				for _, off := range revOffs {
					s.keepSegment(off, pkt, nil)
				}
				for s.segCount > 0 {
					_ = s.popSegment()
				}
			}
		})
		b.Run("SegBlocks_Asc_"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for it := 0; it < b.N; it++ {
				var s Stream
				for _, off := range ascOffs {
					s.keepSegment(off, pkt, nil)
				}
				for s.segCount > 0 {
					_ = s.popSegment()
				}
			}
		})
		b.Run("SegBlocks_Interleaved40_"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for it := 0; it < b.N; it++ {
				var s Stream
				for _, off := range interOffs {
					s.keepSegment(off, pkt, nil)
				}
				for s.segCount > 0 {
					_ = s.popSegment()
				}
			}
		})
	}
}
