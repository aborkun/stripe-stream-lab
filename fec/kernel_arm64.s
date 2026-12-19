// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build arm64 && !purego

#include "textflag.h"

// The NEON kernels: a byte's product is the low half's plus the high half's,
// each found by a table lookup (TBL) in its table of sixteen. Destination
// loads are hoisted ahead of the nibble split and table lookups to hide memory
// latency on in-order cores. n is a positive multiple of 16.

// func mulAddNEON(tab *[32]byte, dst, src *byte, n int)
TEXT ·mulAddNEON(SB), NOSPLIT, $0-32
	MOVD  tab+0(FP), R0
	MOVD  dst+8(FP), R1
	MOVD  src+16(FP), R2
	MOVD  n+24(FP), R3
	VLD1  (R0), [V0.B16, V1.B16]
	VMOVI $15, V2.B16
	CMP   $32, R3
	BLT   addtail

addloop:
	VLD1.P 32(R2), [V3.B16, V4.B16]
	VLD1   (R1), [V5.B16, V6.B16]
	VUSHR  $4, V3.B16, V7.B16
	VUSHR  $4, V4.B16, V8.B16
	VAND   V2.B16, V3.B16, V3.B16
	VAND   V2.B16, V4.B16, V4.B16
	VTBL   V3.B16, [V0.B16], V3.B16
	VTBL   V7.B16, [V1.B16], V7.B16
	VTBL   V4.B16, [V0.B16], V4.B16
	VTBL   V8.B16, [V1.B16], V8.B16
	VEOR   V3.B16, V5.B16, V5.B16
	VEOR   V4.B16, V6.B16, V6.B16
	VEOR   V7.B16, V5.B16, V5.B16
	VEOR   V8.B16, V6.B16, V6.B16
	VST1.P [V5.B16, V6.B16], 32(R1)
	SUB    $32, R3
	CMP    $32, R3
	BGE    addloop

addtail:
	CBZ   R3, adddone
	VLD1  (R2), [V3.B16]
	VLD1  (R1), [V5.B16]
	VUSHR $4, V3.B16, V4.B16
	VAND  V2.B16, V3.B16, V3.B16
	VTBL  V3.B16, [V0.B16], V3.B16
	VTBL  V4.B16, [V1.B16], V4.B16
	VEOR  V3.B16, V5.B16, V5.B16
	VEOR  V4.B16, V5.B16, V5.B16
	VST1  [V5.B16], (R1)

adddone:
	RET

// func mulNEON(tab *[32]byte, dst, src *byte, n int)
TEXT ·mulNEON(SB), NOSPLIT, $0-32
	MOVD  tab+0(FP), R0
	MOVD  dst+8(FP), R1
	MOVD  src+16(FP), R2
	MOVD  n+24(FP), R3
	VLD1  (R0), [V0.B16, V1.B16]
	VMOVI $15, V2.B16
	CMP   $32, R3
	BLT   multail

mulloop:
	VLD1.P 32(R2), [V3.B16, V4.B16]
	VUSHR  $4, V3.B16, V7.B16
	VUSHR  $4, V4.B16, V8.B16
	VAND   V2.B16, V3.B16, V3.B16
	VAND   V2.B16, V4.B16, V4.B16
	VTBL   V3.B16, [V0.B16], V3.B16
	VTBL   V7.B16, [V1.B16], V7.B16
	VTBL   V4.B16, [V0.B16], V4.B16
	VTBL   V8.B16, [V1.B16], V8.B16
	VEOR   V3.B16, V7.B16, V3.B16
	VEOR   V4.B16, V8.B16, V4.B16
	VST1.P [V3.B16, V4.B16], 32(R1)
	SUB    $32, R3
	CMP    $32, R3
	BGE    mulloop

multail:
	CBZ   R3, muldone
	VLD1  (R2), [V3.B16]
	VUSHR $4, V3.B16, V4.B16
	VAND  V2.B16, V3.B16, V3.B16
	VTBL  V3.B16, [V0.B16], V3.B16
	VTBL  V4.B16, [V1.B16], V4.B16
	VEOR  V3.B16, V4.B16, V3.B16
	VST1  [V3.B16], (R1)

muldone:
	RET

// Four independent destinations, one shared source (NEON).
// func mulAdd4NEON(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)
TEXT ·mulAdd4NEON(SB), NOSPLIT, $0-52
	MOVD  d0+0(FP), R0
	MOVD  d1+8(FP), R1
	MOVD  d2+16(FP), R2
	MOVD  d3+24(FP), R3
	MOVD  src+32(FP), R4
	MOVD  n+40(FP), R5
	MOVD  $·nibbles(SB), R6
	MOVBU c0+48(FP), R7
	ADD   R7<<5, R6, R8
	VLD1  (R8), [V0.B16, V1.B16]
	MOVBU c1+49(FP), R7
	ADD   R7<<5, R6, R8
	VLD1  (R8), [V2.B16, V3.B16]
	MOVBU c2+50(FP), R7
	ADD   R7<<5, R6, R8
	VLD1  (R8), [V4.B16, V5.B16]
	MOVBU c3+51(FP), R7
	ADD   R7<<5, R6, R8
	VLD1  (R8), [V6.B16, V7.B16]
	VMOVI $15, V8.B16

loop4neon:
	VLD1.P 16(R4), [V9.B16]
	VLD1   (R0), [V16.B16]
	VLD1   (R1), [V17.B16]
	VLD1   (R2), [V18.B16]
	VLD1   (R3), [V19.B16]
	VUSHR  $4, V9.B16, V10.B16
	VAND   V8.B16, V9.B16, V9.B16
	VTBL   V9.B16, [V0.B16], V20.B16
	VTBL   V10.B16, [V1.B16], V21.B16
	VTBL   V9.B16, [V2.B16], V22.B16
	VTBL   V10.B16, [V3.B16], V23.B16
	VTBL   V9.B16, [V4.B16], V24.B16
	VTBL   V10.B16, [V5.B16], V25.B16
	VTBL   V9.B16, [V6.B16], V26.B16
	VTBL   V10.B16, [V7.B16], V27.B16
	VEOR   V20.B16, V16.B16, V16.B16
	VEOR   V22.B16, V17.B16, V17.B16
	VEOR   V24.B16, V18.B16, V18.B16
	VEOR   V26.B16, V19.B16, V19.B16
	VEOR   V21.B16, V16.B16, V16.B16
	VEOR   V23.B16, V17.B16, V17.B16
	VEOR   V25.B16, V18.B16, V18.B16
	VEOR   V27.B16, V19.B16, V19.B16
	VST1.P [V16.B16], 16(R0)
	VST1.P [V17.B16], 16(R1)
	VST1.P [V18.B16], 16(R2)
	VST1.P [V19.B16], 16(R3)
	SUBS   $16, R5
	BNE    loop4neon
	RET

// The adding kernels where the processor adds three values at once (EOR3, of
// the SHA-3 instructions).

// func mulAddEOR3(tab *[32]byte, dst, src *byte, n int)
TEXT ·mulAddEOR3(SB), NOSPLIT, $0-32
	MOVD  tab+0(FP), R0
	MOVD  dst+8(FP), R1
	MOVD  src+16(FP), R2
	MOVD  n+24(FP), R3
	VLD1  (R0), [V0.B16, V1.B16]
	VMOVI $15, V2.B16
	CMP   $32, R3
	BLT   eor3tail

eor3loop:
	VLD1.P 32(R2), [V3.B16, V4.B16]
	VLD1   (R1), [V5.B16, V6.B16]
	VUSHR  $4, V3.B16, V7.B16
	VUSHR  $4, V4.B16, V8.B16
	VAND   V2.B16, V3.B16, V3.B16
	VAND   V2.B16, V4.B16, V4.B16
	VTBL   V3.B16, [V0.B16], V3.B16
	VTBL   V7.B16, [V1.B16], V7.B16
	VTBL   V4.B16, [V0.B16], V4.B16
	VTBL   V8.B16, [V1.B16], V8.B16
	VEOR3  V3.B16, V7.B16, V5.B16, V5.B16
	VEOR3  V4.B16, V8.B16, V6.B16, V6.B16
	VST1.P [V5.B16, V6.B16], 32(R1)
	SUB    $32, R3
	CMP    $32, R3
	BGE    eor3loop

eor3tail:
	CBZ   R3, eor3done
	VLD1  (R2), [V3.B16]
	VLD1  (R1), [V5.B16]
	VUSHR $4, V3.B16, V4.B16
	VAND  V2.B16, V3.B16, V3.B16
	VTBL  V3.B16, [V0.B16], V3.B16
	VTBL  V4.B16, [V1.B16], V4.B16
	VEOR3 V3.B16, V4.B16, V5.B16, V3.B16
	VST1  [V3.B16], (R1)

eor3done:
	RET

// Four independent destinations, one shared source (NEON + SHA-3 EOR3).
// func mulAdd4EOR3(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)
TEXT ·mulAdd4EOR3(SB), NOSPLIT, $0-52
	MOVD  d0+0(FP), R0
	MOVD  d1+8(FP), R1
	MOVD  d2+16(FP), R2
	MOVD  d3+24(FP), R3
	MOVD  src+32(FP), R4
	MOVD  n+40(FP), R5
	MOVD  $·nibbles(SB), R6
	MOVBU c0+48(FP), R7
	ADD   R7<<5, R6, R8
	VLD1  (R8), [V0.B16, V1.B16]
	MOVBU c1+49(FP), R7
	ADD   R7<<5, R6, R8
	VLD1  (R8), [V2.B16, V3.B16]
	MOVBU c2+50(FP), R7
	ADD   R7<<5, R6, R8
	VLD1  (R8), [V4.B16, V5.B16]
	MOVBU c3+51(FP), R7
	ADD   R7<<5, R6, R8
	VLD1  (R8), [V6.B16, V7.B16]
	VMOVI $15, V8.B16

loop4eor3:
	VLD1.P 16(R4), [V9.B16]
	VLD1   (R0), [V16.B16]
	VLD1   (R1), [V17.B16]
	VLD1   (R2), [V18.B16]
	VLD1   (R3), [V19.B16]
	VUSHR  $4, V9.B16, V10.B16
	VAND   V8.B16, V9.B16, V9.B16
	VTBL   V9.B16, [V0.B16], V20.B16
	VTBL   V10.B16, [V1.B16], V21.B16
	VTBL   V9.B16, [V2.B16], V22.B16
	VTBL   V10.B16, [V3.B16], V23.B16
	VTBL   V9.B16, [V4.B16], V24.B16
	VTBL   V10.B16, [V5.B16], V25.B16
	VTBL   V9.B16, [V6.B16], V26.B16
	VTBL   V10.B16, [V7.B16], V27.B16
	VEOR3  V20.B16, V21.B16, V16.B16, V16.B16
	VEOR3  V22.B16, V23.B16, V17.B16, V17.B16
	VEOR3  V24.B16, V25.B16, V18.B16, V18.B16
	VEOR3  V26.B16, V27.B16, V19.B16, V19.B16
	VST1.P [V16.B16], 16(R0)
	VST1.P [V17.B16], 16(R1)
	VST1.P [V18.B16], 16(R2)
	VST1.P [V19.B16], 16(R3)
	SUBS   $16, R5
	BNE    loop4eor3
	RET
