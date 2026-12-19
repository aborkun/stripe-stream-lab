// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"sort"
	"testing"
)

func TestKeepSegmentHeap(t *testing.T) {
	// 1. Reverse-order and stripe-rebuild-order delivery across 2000 segments.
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
	if len(s.segs) != nSegs-1 {
		t.Fatalf("queued segments = %d, want %d", len(s.segs), nSegs-1)
	}
	// Duplicate spam at an existing offset must not bloat the heap.
	dupOff := uint64(500 * segSize)
	for i := 0; i < 5000; i++ {
		c.onStreamData(s, dupOff, payload[dupOff:dupOff+segSize], false)
	}
	if len(s.segs) != nSegs-1 {
		t.Fatalf("duplicate spam grew heap to %d, want %d", len(s.segs), nSegs-1)
	}
	c.onStreamData(s, 0, payload[:segSize], false)
	if len(s.segs) != 0 || s.segOffs != nil {
		t.Fatalf("after drain: len(segs)=%d segOffs=%v, want 0/nil", len(s.segs), s.segOffs)
	}
	got := s.readQ.appendAt(nil, 0, s.readQ.len())
	if !bytes.Equal(got, payload) {
		t.Fatalf("reassembled %d bytes, content mismatch (want %d)", len(got), len(payload))
	}

	// 2. Duplicate offsets with shorter->longer and longer->shorter across mapThreshold.
	c2 := newConn(Config{Send: func([]byte) error { return nil }})
	s2 := newStream(c2, 2, "x:1", false)
	data := randomBytes(40000)
	for i := 1; i < 40; i++ {
		off := i * 1000
		c2.onStreamData(s2, uint64(off), data[off:off+500], false)
		c2.onStreamData(s2, uint64(off), data[off:off+1000], off+1000 == len(data))
		c2.onStreamData(s2, uint64(off), data[off:off+300], false)
	}
	c2.onStreamData(s2, 0, data[:1000], false)
	got2 := s2.readQ.appendAt(nil, 0, s2.readQ.len())
	if !bytes.Equal(got2, data) || len(s2.segs) != 0 {
		t.Fatalf("duplicate-length test failed: got %d of %d bytes, segs=%d", len(got2), len(data), len(s2.segs))
	}

	// 3. writeOffLocked clears both segs and segOffs.
	s3 := newStream(c2, 4, "x:1", false)
	for i := 1; i <= 25; i++ {
		s3.keepSegment(uint64(i*100), make([]byte, 100))
	}
	s3.mu.Lock()
	s3.writeOffLocked()
	s3.mu.Unlock()
	if s3.segs != nil || s3.segOffs != nil {
		t.Fatalf("writeOffLocked did not clear segs/segOffs")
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
	s[i] = segment{off, append([]byte(nil), data...)}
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
		offs := make([]uint64, tc.n)
		for i := 0; i < tc.n; i++ {
			offs[i] = uint64((tc.n - i) * sz)
		}
		b.Run("OldSortedSlice_"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for it := 0; it < b.N; it++ {
				var segs []segment
				for _, off := range offs {
					keepSegmentOldSlice(&segs, off, pkt)
				}
				for len(segs) > 0 {
					segs[0] = segment{}
					segs = segs[1:]
				}
			}
		})
		b.Run("NewMinHeap_"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for it := 0; it < b.N; it++ {
				var s Stream
				for _, off := range offs {
					s.keepSegment(off, pkt)
				}
				for len(s.segs) > 0 {
					sg := s.popSegment()
					if s.segOffs != nil {
						delete(s.segOffs, sg.off)
					}
				}
				s.segs = nil
				s.segOffs = nil
			}
		})
	}
}
