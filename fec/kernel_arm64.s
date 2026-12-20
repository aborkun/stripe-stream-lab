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

// ---- Register-blocked GF(256) GEMM kernels (2-source x 4-dest NEON/EOR3) ---
//
// Keeps all 16 nibble lookup tables for two sources (V0..V7 for src[i] and
// V8..V15 for src[i+1]) resident across the entire rowBytes pass while
// accumulating both sources into V21..V24 (dst0..3) per 16B load/store.
// This keeps source streams 100% sequential for in-order prefetchers, avoids
// per-tile table reloads, and halves destination memory traffic.

#define ARM64_LOAD_TBL(cOff, lo, hi) \
	MOVBU cOff(R8), R10;          \
	ADD   R10<<5, R9, R11;        \
	VLD1  (R11), [lo.B16, hi.B16]

#define NEON_ACC4(srcLo, srcHi, t0, t1, t2, t3, t4, t5, t6, t7) \
	VTBL srcLo.B16, [t0.B16], V25.B16; \
	VTBL srcHi.B16, [t1.B16], V26.B16; \
	VTBL srcLo.B16, [t2.B16], V27.B16; \
	VTBL srcHi.B16, [t3.B16], V28.B16; \
	VEOR V25.B16, V21.B16, V21.B16;    \
	VTBL srcLo.B16, [t4.B16], V29.B16; \
	VEOR V27.B16, V22.B16, V22.B16;    \
	VTBL srcHi.B16, [t5.B16], V30.B16; \
	VEOR V26.B16, V21.B16, V21.B16;    \
	VTBL srcLo.B16, [t6.B16], V31.B16; \
	VEOR V28.B16, V22.B16, V22.B16;    \
	VTBL srcHi.B16, [t7.B16], V25.B16; \
	VEOR V29.B16, V23.B16, V23.B16;    \
	VEOR V31.B16, V24.B16, V24.B16;    \
	VEOR V30.B16, V23.B16, V23.B16;    \
	VEOR V25.B16, V24.B16, V24.B16

// func mulAdd4BatchNEON(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)
// rowBytes is a positive multiple of 16, k > 0.
TEXT ·mulAdd4BatchNEON(SB), NOSPLIT, $0-72
	MOVD  d0+0(FP), R0
	MOVD  d1+8(FP), R1
	MOVD  d2+16(FP), R2
	MOVD  d3+24(FP), R3
	MOVD  srcBase+32(FP), R4
	MOVD  srcStride+40(FP), R5
	MOVD  k+48(FP), R6
	MOVD  rowBytes+56(FP), R7
	MOVD  coeffs+64(FP), R8
	MOVD  $·nibbles(SB), R9
	VMOVI $15, V16.B16
	CMP   $2, R6
	BLT   nb1_check

nb2_outer:
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	ARM64_LOAD_TBL(4, V8, V9)
	ARM64_LOAD_TBL(5, V10, V11)
	ARM64_LOAD_TBL(6, V12, V13)
	ARM64_LOAD_TBL(7, V14, V15)
	MOVD R0, R10
	MOVD R1, R11
	MOVD R2, R12
	MOVD R3, R13
	MOVD R4, R14
	ADD  R5, R4, R15
	MOVD R7, R16

nb2_inner:
	VLD1.P 16(R14), [V17.B16]
	VLD1.P 16(R15), [V19.B16]
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	VLD1   (R12), [V23.B16]
	VLD1   (R13), [V24.B16]
	VUSHR  $4, V17.B16, V18.B16
	VUSHR  $4, V19.B16, V20.B16
	VAND   V16.B16, V17.B16, V17.B16
	VAND   V16.B16, V19.B16, V19.B16
	NEON_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	NEON_ACC4(V19, V20, V8, V9, V10, V11, V12, V13, V14, V15)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	VST1.P [V23.B16], 16(R12)
	VST1.P [V24.B16], 16(R13)
	SUBS   $16, R16
	BNE    nb2_inner

	ADD R5<<1, R4, R4
	ADD $8, R8
	SUB $2, R6
	CMP $2, R6
	BGE nb2_outer

nb1_check:
	CBZ R6, nb_done
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	MOVD R0, R10
	MOVD R1, R11
	MOVD R2, R12
	MOVD R3, R13
	MOVD R4, R14
	MOVD R7, R16

nb1_inner:
	VLD1.P 16(R14), [V17.B16]
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	VLD1   (R12), [V23.B16]
	VLD1   (R13), [V24.B16]
	VUSHR  $4, V17.B16, V18.B16
	VAND   V16.B16, V17.B16, V17.B16
	NEON_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	VST1.P [V23.B16], 16(R12)
	VST1.P [V24.B16], 16(R13)
	SUBS   $16, R16
	BNE    nb1_inner

nb_done:
	RET

#define EOR3_ACC4(srcLo, srcHi, t0, t1, t2, t3, t4, t5, t6, t7) \
	VTBL  srcLo.B16, [t0.B16], V25.B16;         \
	VTBL  srcHi.B16, [t1.B16], V26.B16;         \
	VTBL  srcLo.B16, [t2.B16], V27.B16;         \
	VTBL  srcHi.B16, [t3.B16], V28.B16;         \
	VEOR3 V25.B16, V26.B16, V21.B16, V21.B16;   \
	VTBL  srcLo.B16, [t4.B16], V29.B16;         \
	VTBL  srcHi.B16, [t5.B16], V30.B16;         \
	VEOR3 V27.B16, V28.B16, V22.B16, V22.B16;   \
	VTBL  srcLo.B16, [t6.B16], V31.B16;         \
	VTBL  srcHi.B16, [t7.B16], V25.B16;         \
	VEOR3 V29.B16, V30.B16, V23.B16, V23.B16;   \
	VEOR3 V31.B16, V25.B16, V24.B16, V24.B16

// func mulAdd4BatchEOR3(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)
// rowBytes is a positive multiple of 16, k > 0.
TEXT ·mulAdd4BatchEOR3(SB), NOSPLIT, $0-72
	MOVD  d0+0(FP), R0
	MOVD  d1+8(FP), R1
	MOVD  d2+16(FP), R2
	MOVD  d3+24(FP), R3
	MOVD  srcBase+32(FP), R4
	MOVD  srcStride+40(FP), R5
	MOVD  k+48(FP), R6
	MOVD  rowBytes+56(FP), R7
	MOVD  coeffs+64(FP), R8
	MOVD  $·nibbles(SB), R9
	VMOVI $15, V16.B16
	CMP   $2, R6
	BLT   eb1_check

eb2_outer:
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	ARM64_LOAD_TBL(4, V8, V9)
	ARM64_LOAD_TBL(5, V10, V11)
	ARM64_LOAD_TBL(6, V12, V13)
	ARM64_LOAD_TBL(7, V14, V15)
	MOVD R0, R10
	MOVD R1, R11
	MOVD R2, R12
	MOVD R3, R13
	MOVD R4, R14
	ADD  R5, R4, R15
	MOVD R7, R16

eb2_inner:
	VLD1.P 16(R14), [V17.B16]
	VLD1.P 16(R15), [V19.B16]
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	VLD1   (R12), [V23.B16]
	VLD1   (R13), [V24.B16]
	VUSHR  $4, V17.B16, V18.B16
	VUSHR  $4, V19.B16, V20.B16
	VAND   V16.B16, V17.B16, V17.B16
	VAND   V16.B16, V19.B16, V19.B16
	EOR3_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	EOR3_ACC4(V19, V20, V8, V9, V10, V11, V12, V13, V14, V15)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	VST1.P [V23.B16], 16(R12)
	VST1.P [V24.B16], 16(R13)
	SUBS   $16, R16
	BNE    eb2_inner

	ADD R5<<1, R4, R4
	ADD $8, R8
	SUB $2, R6
	CMP $2, R6
	BGE eb2_outer

eb1_check:
	CBZ R6, eb_done
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	MOVD R0, R10
	MOVD R1, R11
	MOVD R2, R12
	MOVD R3, R13
	MOVD R4, R14
	MOVD R7, R16

eb1_inner:
	VLD1.P 16(R14), [V17.B16]
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	VLD1   (R12), [V23.B16]
	VLD1   (R13), [V24.B16]
	VUSHR  $4, V17.B16, V18.B16
	VAND   V16.B16, V17.B16, V17.B16
	EOR3_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	VST1.P [V23.B16], 16(R12)
	VST1.P [V24.B16], 16(R13)
	SUBS   $16, R16
	BNE    eb1_inner

eb_done:
	RET

// ---- Pointer-array multi-source sum kernels (1 / 2 / 4 dests, NEON & EOR3) -
//
// Reads directly from ptrs[0..k-1] with interleaved r*k coefficients, keeping
// 4 sources fused for 1-dest and 2-dest, and 2 sources fused for 4-dest, with
// strictly sequential 16B source streams for in-order arm64 prefetchers.

#define NEON_ACC1(srcLo, srcHi, t0, t1) \
	VTBL srcLo.B16, [t0.B16], V25.B16; \
	VTBL srcHi.B16, [t1.B16], V26.B16; \
	VEOR V25.B16, V21.B16, V21.B16;    \
	VEOR V26.B16, V21.B16, V21.B16

#define EOR3_ACC1(srcLo, srcHi, t0, t1) \
	VTBL  srcLo.B16, [t0.B16], V25.B16; \
	VTBL  srcHi.B16, [t1.B16], V26.B16; \
	VEOR3 V25.B16, V26.B16, V21.B16, V21.B16

#define NEON_ACC2(srcLo, srcHi, t0, t1, t2, t3) \
	VTBL srcLo.B16, [t0.B16], V25.B16; \
	VTBL srcHi.B16, [t1.B16], V26.B16; \
	VTBL srcLo.B16, [t2.B16], V27.B16; \
	VTBL srcHi.B16, [t3.B16], V28.B16; \
	VEOR V25.B16, V21.B16, V21.B16;    \
	VEOR V27.B16, V22.B16, V22.B16;    \
	VEOR V26.B16, V21.B16, V21.B16;    \
	VEOR V28.B16, V22.B16, V22.B16

#define EOR3_ACC2(srcLo, srcHi, t0, t1, t2, t3) \
	VTBL  srcLo.B16, [t0.B16], V25.B16;       \
	VTBL  srcHi.B16, [t1.B16], V26.B16;       \
	VTBL  srcLo.B16, [t2.B16], V27.B16;       \
	VTBL  srcHi.B16, [t3.B16], V28.B16;       \
	VEOR3 V25.B16, V26.B16, V21.B16, V21.B16; \
	VEOR3 V27.B16, V28.B16, V22.B16, V22.B16

#define ARM64_STEP1(srcPtr, t0, t1, ACC1) \
	VLD1.P 16(srcPtr), [V17.B16];   \
	VUSHR  $4, V17.B16, V18.B16;    \
	VAND   V16.B16, V17.B16, V17.B16; \
	ACC1(V17, V18, t0, t1)

#define ARM64_STEP2(srcPtr, t0, t1, t2, t3, ACC2) \
	VLD1.P 16(srcPtr), [V17.B16];   \
	VUSHR  $4, V17.B16, V18.B16;    \
	VAND   V16.B16, V17.B16, V17.B16; \
	ACC2(V17, V18, t0, t1, t2, t3)

// func sumPtr1NEON(d0 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)
TEXT ·sumPtr1NEON(SB), NOSPLIT, $0-56
	MOVD  d0+0(FP), R0
	MOVD  ptrs+8(FP), R4
	MOVD  k+16(FP), R6
	MOVD  rowBytes+24(FP), R7
	MOVD  coeffs+32(FP), R8
	MOVD  tailDst+40(FP), R19
	MOVD  tailBack+48(FP), R5
	MOVD  $·nibbles(SB), R9
	VMOVI $15, V16.B16
	CMP   $4, R6
	BLT   sp1n2_chk

sp1n4_outer:
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	MOVD R0, R10
	MOVD 0(R4), R12
	MOVD 8(R4), R13
	MOVD 16(R4), R14
	MOVD 24(R4), R15
	MOVD R7, R16

sp1n4_inner:
	VLD1   (R10), [V21.B16]
	ARM64_STEP1(R12, V0, V1, NEON_ACC1)
	ARM64_STEP1(R13, V2, V3, NEON_ACC1)
	ARM64_STEP1(R14, V4, V5, NEON_ACC1)
	ARM64_STEP1(R15, V6, V7, NEON_ACC1)
	VST1.P [V21.B16], 16(R10)
	SUBS   $16, R16
	BNE    sp1n4_inner

	CBZ  R5, sp1n4_next
	SUB  R5, R12
	SUB  R5, R13
	SUB  R5, R14
	SUB  R5, R15
	VLD1 (R19), [V21.B16]
	ARM64_STEP1(R12, V0, V1, NEON_ACC1)
	ARM64_STEP1(R13, V2, V3, NEON_ACC1)
	ARM64_STEP1(R14, V4, V5, NEON_ACC1)
	ARM64_STEP1(R15, V6, V7, NEON_ACC1)
	VST1 [V21.B16], (R19)

sp1n4_next:
	ADD $32, R4
	ADD $4, R8
	SUB $4, R6
	CMP $4, R6
	BGE sp1n4_outer

sp1n2_chk:
	CMP $2, R6
	BLT sp1n1_chk
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	MOVD R0, R10
	MOVD 0(R4), R12
	MOVD 8(R4), R13
	MOVD R7, R16

sp1n2_inner:
	VLD1   (R10), [V21.B16]
	ARM64_STEP1(R12, V0, V1, NEON_ACC1)
	ARM64_STEP1(R13, V2, V3, NEON_ACC1)
	VST1.P [V21.B16], 16(R10)
	SUBS   $16, R16
	BNE    sp1n2_inner

	CBZ  R5, sp1n2_next
	SUB  R5, R12
	SUB  R5, R13
	VLD1 (R19), [V21.B16]
	ARM64_STEP1(R12, V0, V1, NEON_ACC1)
	ARM64_STEP1(R13, V2, V3, NEON_ACC1)
	VST1 [V21.B16], (R19)

sp1n2_next:
	ADD $16, R4
	ADD $2, R8
	SUB $2, R6

sp1n1_chk:
	CBZ R6, sp1n_done
	ARM64_LOAD_TBL(0, V0, V1)
	MOVD R0, R10
	MOVD 0(R4), R12
	MOVD R7, R16

sp1n1_inner:
	VLD1   (R10), [V21.B16]
	ARM64_STEP1(R12, V0, V1, NEON_ACC1)
	VST1.P [V21.B16], 16(R10)
	SUBS   $16, R16
	BNE    sp1n1_inner

	CBZ  R5, sp1n_done
	SUB  R5, R12
	VLD1 (R19), [V21.B16]
	ARM64_STEP1(R12, V0, V1, NEON_ACC1)
	VST1 [V21.B16], (R19)

sp1n_done:
	RET

// func sumPtr2NEON(d0, d1 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)
TEXT ·sumPtr2NEON(SB), NOSPLIT, $0-64
	MOVD  d0+0(FP), R0
	MOVD  d1+8(FP), R1
	MOVD  ptrs+16(FP), R4
	MOVD  k+24(FP), R6
	MOVD  rowBytes+32(FP), R7
	MOVD  coeffs+40(FP), R8
	MOVD  tailDst+48(FP), R19
	MOVD  tailBack+56(FP), R5
	MOVD  $·nibbles(SB), R9
	VMOVI $15, V16.B16
	CMP   $4, R6
	BLT   sp2n2_chk

sp2n4_outer:
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	ARM64_LOAD_TBL(4, V8, V9)
	ARM64_LOAD_TBL(5, V10, V11)
	ARM64_LOAD_TBL(6, V12, V13)
	ARM64_LOAD_TBL(7, V14, V15)
	MOVD R0, R10
	MOVD R1, R11
	MOVD 0(R4), R12
	MOVD 8(R4), R13
	MOVD 16(R4), R14
	MOVD 24(R4), R15
	MOVD R7, R16

sp2n4_inner:
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, NEON_ACC2)
	ARM64_STEP2(R13, V4, V5, V6, V7, NEON_ACC2)
	ARM64_STEP2(R14, V8, V9, V10, V11, NEON_ACC2)
	ARM64_STEP2(R15, V12, V13, V14, V15, NEON_ACC2)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	SUBS   $16, R16
	BNE    sp2n4_inner

	CBZ  R5, sp2n4_next
	SUB  R5, R12
	SUB  R5, R13
	SUB  R5, R14
	SUB  R5, R15
	VLD1 (R19), [V21.B16, V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, NEON_ACC2)
	ARM64_STEP2(R13, V4, V5, V6, V7, NEON_ACC2)
	ARM64_STEP2(R14, V8, V9, V10, V11, NEON_ACC2)
	ARM64_STEP2(R15, V12, V13, V14, V15, NEON_ACC2)
	VST1 [V21.B16, V22.B16], (R19)

sp2n4_next:
	ADD $32, R4
	ADD $8, R8
	SUB $4, R6
	CMP $4, R6
	BGE sp2n4_outer

sp2n2_chk:
	CMP $2, R6
	BLT sp2n1_chk
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	MOVD R0, R10
	MOVD R1, R11
	MOVD 0(R4), R12
	MOVD 8(R4), R13
	MOVD R7, R16

sp2n2_inner:
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, NEON_ACC2)
	ARM64_STEP2(R13, V4, V5, V6, V7, NEON_ACC2)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	SUBS   $16, R16
	BNE    sp2n2_inner

	CBZ  R5, sp2n2_next
	SUB  R5, R12
	SUB  R5, R13
	VLD1 (R19), [V21.B16, V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, NEON_ACC2)
	ARM64_STEP2(R13, V4, V5, V6, V7, NEON_ACC2)
	VST1 [V21.B16, V22.B16], (R19)

sp2n2_next:
	ADD $16, R4
	ADD $4, R8
	SUB $2, R6

sp2n1_chk:
	CBZ R6, sp2n_done
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	MOVD R0, R10
	MOVD R1, R11
	MOVD 0(R4), R12
	MOVD R7, R16

sp2n1_inner:
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, NEON_ACC2)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	SUBS   $16, R16
	BNE    sp2n1_inner

	CBZ  R5, sp2n_done
	SUB  R5, R12
	VLD1 (R19), [V21.B16, V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, NEON_ACC2)
	VST1 [V21.B16, V22.B16], (R19)

sp2n_done:
	RET

// func sumPtr4NEON(d0, d1, d2, d3 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)
TEXT ·sumPtr4NEON(SB), NOSPLIT, $0-80
	MOVD  d0+0(FP), R0
	MOVD  d1+8(FP), R1
	MOVD  d2+16(FP), R2
	MOVD  d3+24(FP), R3
	MOVD  ptrs+32(FP), R4
	MOVD  k+40(FP), R6
	MOVD  rowBytes+48(FP), R7
	MOVD  coeffs+56(FP), R8
	MOVD  tailDst+64(FP), R19
	MOVD  tailBack+72(FP), R5
	MOVD  $·nibbles(SB), R9
	VMOVI $15, V16.B16
	CMP   $2, R6
	BLT   sp4n1_chk

sp4n2_outer:
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	ARM64_LOAD_TBL(4, V8, V9)
	ARM64_LOAD_TBL(5, V10, V11)
	ARM64_LOAD_TBL(6, V12, V13)
	ARM64_LOAD_TBL(7, V14, V15)
	MOVD R0, R10
	MOVD R1, R11
	MOVD R2, R12
	MOVD R3, R13
	MOVD 0(R4), R14
	MOVD 8(R4), R15
	MOVD R7, R16

sp4n2_inner:
	VLD1.P 16(R14), [V17.B16]
	VLD1.P 16(R15), [V19.B16]
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	VLD1   (R12), [V23.B16]
	VLD1   (R13), [V24.B16]
	VUSHR  $4, V17.B16, V18.B16
	VUSHR  $4, V19.B16, V20.B16
	VAND   V16.B16, V17.B16, V17.B16
	VAND   V16.B16, V19.B16, V19.B16
	NEON_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	NEON_ACC4(V19, V20, V8, V9, V10, V11, V12, V13, V14, V15)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	VST1.P [V23.B16], 16(R12)
	VST1.P [V24.B16], 16(R13)
	SUBS   $16, R16
	BNE    sp4n2_inner

	CBZ   R5, sp4n2_next
	SUB   R5, R14
	SUB   R5, R15
	VLD1  (R14), [V17.B16]
	VLD1  (R15), [V19.B16]
	VLD1  (R19), [V21.B16, V22.B16, V23.B16, V24.B16]
	VUSHR $4, V17.B16, V18.B16
	VUSHR $4, V19.B16, V20.B16
	VAND  V16.B16, V17.B16, V17.B16
	VAND  V16.B16, V19.B16, V19.B16
	NEON_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	NEON_ACC4(V19, V20, V8, V9, V10, V11, V12, V13, V14, V15)
	VST1  [V21.B16, V22.B16, V23.B16, V24.B16], (R19)

sp4n2_next:
	ADD $16, R4
	ADD $8, R8
	SUB $2, R6
	CMP $2, R6
	BGE sp4n2_outer

sp4n1_chk:
	CBZ R6, sp4n_done
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	MOVD R0, R10
	MOVD R1, R11
	MOVD R2, R12
	MOVD R3, R13
	MOVD 0(R4), R14
	MOVD R7, R16

sp4n1_inner:
	VLD1.P 16(R14), [V17.B16]
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	VLD1   (R12), [V23.B16]
	VLD1   (R13), [V24.B16]
	VUSHR  $4, V17.B16, V18.B16
	VAND   V16.B16, V17.B16, V17.B16
	NEON_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	VST1.P [V23.B16], 16(R12)
	VST1.P [V24.B16], 16(R13)
	SUBS   $16, R16
	BNE    sp4n1_inner

	CBZ   R5, sp4n_done
	SUB   R5, R14
	VLD1  (R14), [V17.B16]
	VLD1  (R19), [V21.B16, V22.B16, V23.B16, V24.B16]
	VUSHR $4, V17.B16, V18.B16
	VAND  V16.B16, V17.B16, V17.B16
	NEON_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	VST1  [V21.B16, V22.B16, V23.B16, V24.B16], (R19)

sp4n_done:
	RET

// func sumPtr1EOR3(d0 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)
TEXT ·sumPtr1EOR3(SB), NOSPLIT, $0-56
	MOVD  d0+0(FP), R0
	MOVD  ptrs+8(FP), R4
	MOVD  k+16(FP), R6
	MOVD  rowBytes+24(FP), R7
	MOVD  coeffs+32(FP), R8
	MOVD  tailDst+40(FP), R19
	MOVD  tailBack+48(FP), R5
	MOVD  $·nibbles(SB), R9
	VMOVI $15, V16.B16
	CMP   $4, R6
	BLT   sp1e2_chk

sp1e4_outer:
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	MOVD R0, R10
	MOVD 0(R4), R12
	MOVD 8(R4), R13
	MOVD 16(R4), R14
	MOVD 24(R4), R15
	MOVD R7, R16

sp1e4_inner:
	VLD1   (R10), [V21.B16]
	ARM64_STEP1(R12, V0, V1, EOR3_ACC1)
	ARM64_STEP1(R13, V2, V3, EOR3_ACC1)
	ARM64_STEP1(R14, V4, V5, EOR3_ACC1)
	ARM64_STEP1(R15, V6, V7, EOR3_ACC1)
	VST1.P [V21.B16], 16(R10)
	SUBS   $16, R16
	BNE    sp1e4_inner

	CBZ  R5, sp1e4_next
	SUB  R5, R12
	SUB  R5, R13
	SUB  R5, R14
	SUB  R5, R15
	VLD1 (R19), [V21.B16]
	ARM64_STEP1(R12, V0, V1, EOR3_ACC1)
	ARM64_STEP1(R13, V2, V3, EOR3_ACC1)
	ARM64_STEP1(R14, V4, V5, EOR3_ACC1)
	ARM64_STEP1(R15, V6, V7, EOR3_ACC1)
	VST1 [V21.B16], (R19)

sp1e4_next:
	ADD $32, R4
	ADD $4, R8
	SUB $4, R6
	CMP $4, R6
	BGE sp1e4_outer

sp1e2_chk:
	CMP $2, R6
	BLT sp1e1_chk
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	MOVD R0, R10
	MOVD 0(R4), R12
	MOVD 8(R4), R13
	MOVD R7, R16

sp1e2_inner:
	VLD1   (R10), [V21.B16]
	ARM64_STEP1(R12, V0, V1, EOR3_ACC1)
	ARM64_STEP1(R13, V2, V3, EOR3_ACC1)
	VST1.P [V21.B16], 16(R10)
	SUBS   $16, R16
	BNE    sp1e2_inner

	CBZ  R5, sp1e2_next
	SUB  R5, R12
	SUB  R5, R13
	VLD1 (R19), [V21.B16]
	ARM64_STEP1(R12, V0, V1, EOR3_ACC1)
	ARM64_STEP1(R13, V2, V3, EOR3_ACC1)
	VST1 [V21.B16], (R19)

sp1e2_next:
	ADD $16, R4
	ADD $2, R8
	SUB $2, R6

sp1e1_chk:
	CBZ R6, sp1e_done
	ARM64_LOAD_TBL(0, V0, V1)
	MOVD R0, R10
	MOVD 0(R4), R12
	MOVD R7, R16

sp1e1_inner:
	VLD1   (R10), [V21.B16]
	ARM64_STEP1(R12, V0, V1, EOR3_ACC1)
	VST1.P [V21.B16], 16(R10)
	SUBS   $16, R16
	BNE    sp1e1_inner

	CBZ  R5, sp1e_done
	SUB  R5, R12
	VLD1 (R19), [V21.B16]
	ARM64_STEP1(R12, V0, V1, EOR3_ACC1)
	VST1 [V21.B16], (R19)

sp1e_done:
	RET

// func sumPtr2EOR3(d0, d1 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)
TEXT ·sumPtr2EOR3(SB), NOSPLIT, $0-64
	MOVD  d0+0(FP), R0
	MOVD  d1+8(FP), R1
	MOVD  ptrs+16(FP), R4
	MOVD  k+24(FP), R6
	MOVD  rowBytes+32(FP), R7
	MOVD  coeffs+40(FP), R8
	MOVD  tailDst+48(FP), R19
	MOVD  tailBack+56(FP), R5
	MOVD  $·nibbles(SB), R9
	VMOVI $15, V16.B16
	CMP   $4, R6
	BLT   sp2e2_chk

sp2e4_outer:
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	ARM64_LOAD_TBL(4, V8, V9)
	ARM64_LOAD_TBL(5, V10, V11)
	ARM64_LOAD_TBL(6, V12, V13)
	ARM64_LOAD_TBL(7, V14, V15)
	MOVD R0, R10
	MOVD R1, R11
	MOVD 0(R4), R12
	MOVD 8(R4), R13
	MOVD 16(R4), R14
	MOVD 24(R4), R15
	MOVD R7, R16

sp2e4_inner:
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, EOR3_ACC2)
	ARM64_STEP2(R13, V4, V5, V6, V7, EOR3_ACC2)
	ARM64_STEP2(R14, V8, V9, V10, V11, EOR3_ACC2)
	ARM64_STEP2(R15, V12, V13, V14, V15, EOR3_ACC2)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	SUBS   $16, R16
	BNE    sp2e4_inner

	CBZ  R5, sp2e4_next
	SUB  R5, R12
	SUB  R5, R13
	SUB  R5, R14
	SUB  R5, R15
	VLD1 (R19), [V21.B16, V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, EOR3_ACC2)
	ARM64_STEP2(R13, V4, V5, V6, V7, EOR3_ACC2)
	ARM64_STEP2(R14, V8, V9, V10, V11, EOR3_ACC2)
	ARM64_STEP2(R15, V12, V13, V14, V15, EOR3_ACC2)
	VST1 [V21.B16, V22.B16], (R19)

sp2e4_next:
	ADD $32, R4
	ADD $8, R8
	SUB $4, R6
	CMP $4, R6
	BGE sp2e4_outer

sp2e2_chk:
	CMP $2, R6
	BLT sp2e1_chk
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	MOVD R0, R10
	MOVD R1, R11
	MOVD 0(R4), R12
	MOVD 8(R4), R13
	MOVD R7, R16

sp2e2_inner:
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, EOR3_ACC2)
	ARM64_STEP2(R13, V4, V5, V6, V7, EOR3_ACC2)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	SUBS   $16, R16
	BNE    sp2e2_inner

	CBZ  R5, sp2e2_next
	SUB  R5, R12
	SUB  R5, R13
	VLD1 (R19), [V21.B16, V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, EOR3_ACC2)
	ARM64_STEP2(R13, V4, V5, V6, V7, EOR3_ACC2)
	VST1 [V21.B16, V22.B16], (R19)

sp2e2_next:
	ADD $16, R4
	ADD $4, R8
	SUB $2, R6

sp2e1_chk:
	CBZ R6, sp2e_done
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	MOVD R0, R10
	MOVD R1, R11
	MOVD 0(R4), R12
	MOVD R7, R16

sp2e1_inner:
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, EOR3_ACC2)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	SUBS   $16, R16
	BNE    sp2e1_inner

	CBZ  R5, sp2e_done
	SUB  R5, R12
	VLD1 (R19), [V21.B16, V22.B16]
	ARM64_STEP2(R12, V0, V1, V2, V3, EOR3_ACC2)
	VST1 [V21.B16, V22.B16], (R19)

sp2e_done:
	RET

// func sumPtr4EOR3(d0, d1, d2, d3 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)
TEXT ·sumPtr4EOR3(SB), NOSPLIT, $0-80
	MOVD  d0+0(FP), R0
	MOVD  d1+8(FP), R1
	MOVD  d2+16(FP), R2
	MOVD  d3+24(FP), R3
	MOVD  ptrs+32(FP), R4
	MOVD  k+40(FP), R6
	MOVD  rowBytes+48(FP), R7
	MOVD  coeffs+56(FP), R8
	MOVD  tailDst+64(FP), R19
	MOVD  tailBack+72(FP), R5
	MOVD  $·nibbles(SB), R9
	VMOVI $15, V16.B16
	CMP   $2, R6
	BLT   sp4e1_chk

sp4e2_outer:
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	ARM64_LOAD_TBL(4, V8, V9)
	ARM64_LOAD_TBL(5, V10, V11)
	ARM64_LOAD_TBL(6, V12, V13)
	ARM64_LOAD_TBL(7, V14, V15)
	MOVD R0, R10
	MOVD R1, R11
	MOVD R2, R12
	MOVD R3, R13
	MOVD 0(R4), R14
	MOVD 8(R4), R15
	MOVD R7, R16

sp4e2_inner:
	VLD1.P 16(R14), [V17.B16]
	VLD1.P 16(R15), [V19.B16]
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	VLD1   (R12), [V23.B16]
	VLD1   (R13), [V24.B16]
	VUSHR  $4, V17.B16, V18.B16
	VUSHR  $4, V19.B16, V20.B16
	VAND   V16.B16, V17.B16, V17.B16
	VAND   V16.B16, V19.B16, V19.B16
	EOR3_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	EOR3_ACC4(V19, V20, V8, V9, V10, V11, V12, V13, V14, V15)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	VST1.P [V23.B16], 16(R12)
	VST1.P [V24.B16], 16(R13)
	SUBS   $16, R16
	BNE    sp4e2_inner

	CBZ   R5, sp4e2_next
	SUB   R5, R14
	SUB   R5, R15
	VLD1  (R14), [V17.B16]
	VLD1  (R15), [V19.B16]
	VLD1  (R19), [V21.B16, V22.B16, V23.B16, V24.B16]
	VUSHR $4, V17.B16, V18.B16
	VUSHR $4, V19.B16, V20.B16
	VAND  V16.B16, V17.B16, V17.B16
	VAND  V16.B16, V19.B16, V19.B16
	EOR3_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	EOR3_ACC4(V19, V20, V8, V9, V10, V11, V12, V13, V14, V15)
	VST1  [V21.B16, V22.B16, V23.B16, V24.B16], (R19)

sp4e2_next:
	ADD $16, R4
	ADD $8, R8
	SUB $2, R6
	CMP $2, R6
	BGE sp4e2_outer

sp4e1_chk:
	CBZ R6, sp4e_done
	ARM64_LOAD_TBL(0, V0, V1)
	ARM64_LOAD_TBL(1, V2, V3)
	ARM64_LOAD_TBL(2, V4, V5)
	ARM64_LOAD_TBL(3, V6, V7)
	MOVD R0, R10
	MOVD R1, R11
	MOVD R2, R12
	MOVD R3, R13
	MOVD 0(R4), R14
	MOVD R7, R16

sp4e1_inner:
	VLD1.P 16(R14), [V17.B16]
	VLD1   (R10), [V21.B16]
	VLD1   (R11), [V22.B16]
	VLD1   (R12), [V23.B16]
	VLD1   (R13), [V24.B16]
	VUSHR  $4, V17.B16, V18.B16
	VAND   V16.B16, V17.B16, V17.B16
	EOR3_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	VST1.P [V21.B16], 16(R10)
	VST1.P [V22.B16], 16(R11)
	VST1.P [V23.B16], 16(R12)
	VST1.P [V24.B16], 16(R13)
	SUBS   $16, R16
	BNE    sp4e1_inner

	CBZ   R5, sp4e_done
	SUB   R5, R14
	VLD1  (R14), [V17.B16]
	VLD1  (R19), [V21.B16, V22.B16, V23.B16, V24.B16]
	VUSHR $4, V17.B16, V18.B16
	VAND  V16.B16, V17.B16, V17.B16
	EOR3_ACC4(V17, V18, V0, V1, V2, V3, V4, V5, V6, V7)
	VST1  [V21.B16, V22.B16, V23.B16, V24.B16], (R19)

sp4e_done:
	RET
