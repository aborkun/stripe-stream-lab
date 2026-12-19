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

// The adding kernel where the processor adds three values at once (EOR3, of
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
