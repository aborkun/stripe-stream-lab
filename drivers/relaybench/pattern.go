// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"encoding/binary"
	"fmt"
)

const (
	// dgramMagicNonQUIC clears QUIC's Fixed Bit (0x40) and long-header bit (0x80)
	// in byte 0 (0x12) so >1200B probe datagrams are not mistaken for RFC 9000
	// QUIC packets by v313's relay/streams.go:tooLong() filter.
	dgramMagicNonQUIC uint32 = 0x12424447
	// dgramMagicQUIC ("RBDG") intentionally sets byte 0 bit 6 (0x52 & 0x40 != 0)
	// to exercise QUIC-classified datagram handling and tooLong() MTU filtering.
	dgramMagicQUIC  uint32 = 0x52424447
	dgramHeaderSize        = 4 + 8 + 8 // magic(4) + seq(8) + sendMonoNs(8)
)

func dgramMagicForClass(class string) uint32 {
	if class == "quic" {
		return dgramMagicQUIC
	}
	return dgramMagicNonQUIC
}

// splitmix64 produces a well-mixed 64-bit value from an arbitrary counter input.
func splitmix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// streamKeyMix derives the base state for a (seed, streamID) pair.
func streamKeyMix(seed, streamID uint64) uint64 {
	return splitmix64(seed^0x517cc1b727220a95) ^ splitmix64(streamID+0x94d049bb133111eb)
}

// fillPattern fills dst with deterministic bytes for (seed, streamID) starting
// at byte offset off.
func fillPattern(dst []byte, seed, streamID, off uint64) {
	base := streamKeyMix(seed, streamID)
	i := 0
	// Handle unaligned leading bytes.
	if rem := int(off & 7); rem != 0 {
		word := splitmix64(base ^ (off >> 3))
		var tmp [8]byte
		binary.LittleEndian.PutUint64(tmp[:], word)
		n := copy(dst, tmp[rem:])
		i += n
		off += uint64(n)
	}
	// Fast 8-byte aligned loop.
	for i+8 <= len(dst) {
		word := splitmix64(base ^ (off >> 3))
		binary.LittleEndian.PutUint64(dst[i:i+8], word)
		i += 8
		off += 8
	}
	// Handle trailing bytes.
	if i < len(dst) {
		word := splitmix64(base ^ (off >> 3))
		var tmp [8]byte
		binary.LittleEndian.PutUint64(tmp[:], word)
		copy(dst[i:], tmp[:])
	}
}

// patternVerifier checks incoming bytes incrementally against fillPattern
// without buffering the stream.
type patternVerifier struct {
	seed     uint64
	streamID uint64
	off      uint64
	bad      bool
	badOff   uint64
	expected [4096]byte
}

func newPatternVerifier(seed, streamID uint64) *patternVerifier {
	return &patternVerifier{seed: seed, streamID: streamID}
}

// Verify consumes p and checks every byte against the expected deterministic
// sequence. On mismatch it records the first bad byte offset and returns false.
func (v *patternVerifier) Verify(p []byte) bool {
	if v.bad {
		v.off += uint64(len(p))
		return false
	}
	for len(p) > 0 {
		chunk := min(len(p), len(v.expected))
		fillPattern(v.expected[:chunk], v.seed, v.streamID, v.off)
		for i := range chunk {
			if p[i] != v.expected[i] {
				v.bad = true
				v.badOff = v.off + uint64(i)
				v.off += uint64(len(p))
				return false
			}
		}
		v.off += uint64(chunk)
		p = p[chunk:]
	}
	return true
}

func (v *patternVerifier) OK() bool          { return !v.bad }
func (v *patternVerifier) Bytes() uint64     { return v.off }
func (v *patternVerifier) BadOffset() uint64 { return v.badOff }

// encodeDatagram constructs a sequenced, self-verifying UDP probe datagram with
// the requested class magic in bytes [0:4].
func encodeDatagram(dst []byte, magic uint32, seed, seq uint64, sendMonoNs int64) []byte {
	if len(dst) < dgramHeaderSize {
		panic(fmt.Sprintf("relaybench: datagram buffer %d < %d", len(dst), dgramHeaderSize))
	}
	binary.BigEndian.PutUint32(dst[0:4], magic)
	binary.BigEndian.PutUint64(dst[4:12], seq)
	binary.BigEndian.PutUint64(dst[12:20], uint64(sendMonoNs))
	if len(dst) > dgramHeaderSize {
		fillPattern(dst[dgramHeaderSize:], seed, seq^0xd6e8feb86659fd93, 0)
	}
	return dst
}

// verifyDatagram validates the header (magic, seq, and exact echoed sendMonoNs
// timestamp at [12:20] against lookupSendNs) and every payload byte of an
// echoed datagram. It returns (seq, sendMonoNs, ok).
func verifyDatagram(
	pkt []byte,
	magic uint32,
	expectedLen int,
	seed uint64,
	lookupSendNs func(seq uint64) (int64, bool),
) (uint64, int64, bool) {
	if len(pkt) != expectedLen || len(pkt) < dgramHeaderSize || lookupSendNs == nil {
		return 0, 0, false
	}
	if binary.BigEndian.Uint32(pkt[0:4]) != magic {
		return 0, 0, false
	}
	seq := binary.BigEndian.Uint64(pkt[4:12])
	sendMonoNs := int64(binary.BigEndian.Uint64(pkt[12:20]))
	wantSendNs, known := lookupSendNs(seq)
	if !known || sendMonoNs != wantSendNs {
		return seq, sendMonoNs, false
	}
	if len(pkt) > dgramHeaderSize {
		v := newPatternVerifier(seed, seq^0xd6e8feb86659fd93)
		if !v.Verify(pkt[dgramHeaderSize:]) {
			return seq, sendMonoNs, false
		}
	}
	return seq, sendMonoNs, true
}
