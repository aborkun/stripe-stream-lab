// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build arm64 && !purego

#include "textflag.h"

// Multi-source sequential NEON XOR kernel for arm64:
//   dst[0:n] = init[0:n] ^ XOR_{i=0..count-1} srcBase[indices[i]*stride : indices[i]*stride+n]
//
// Processes 4 source rows simultaneously in full sequential passes over [0:n]
// (64B cache-line bursts + 16B tail), keeping dst L1-resident while letting
// in-order hardware prefetchers stream each source row linearly without
// strided jumps across a 320+ KiB slab. The first batch reads from init (R16),
// then switches R16 to dst (R0) for all subsequent batches, fusing the initial
// copy with zero extra instructions inside the inner loops.
//
// func xorManyNEON(dst, init, srcBase *byte, stride int, indices *int32, count, n int)
// n must be a positive multiple of 16; count > 0.
TEXT ·xorManyNEON(SB), NOSPLIT, $0-56
	MOVD dst+0(FP), R0
	MOVD init+8(FP), R16
	MOVD srcBase+16(FP), R1
	MOVD stride+24(FP), R2
	MOVD indices+32(FP), R3
	MOVD count+40(FP), R4
	MOVD n+48(FP), R5

neon_4_check:
	CMP $4, R4
	BLT neon_2_check

neon_4_outer:
	MOVW 0(R3), R6
	MOVW 4(R3), R7
	MOVW 8(R3), R8
	MOVW 12(R3), R15
	ADD  $16, R3
	SUB  $4, R4

	MUL R2, R6, R9
	MUL R2, R7, R10
	MUL R2, R8, R11
	MUL R2, R15, R12
	ADD R1, R9, R9
	ADD R1, R10, R10
	ADD R1, R11, R11
	ADD R1, R12, R12

	MOVD R0, R13
	MOVD R16, R17
	MOVD R5, R14
	CMP  $64, R14
	BLT  neon_4_t16

neon_4_64:
	VLD1.P 64(R17), [V0.B16, V1.B16, V2.B16, V3.B16]
	VLD1.P 64(R9), [V4.B16, V5.B16, V6.B16, V7.B16]
	VLD1.P 64(R10), [V8.B16, V9.B16, V10.B16, V11.B16]
	VLD1.P 64(R11), [V12.B16, V13.B16, V14.B16, V15.B16]
	VLD1.P 64(R12), [V16.B16, V17.B16, V18.B16, V19.B16]
	VEOR   V4.B16, V0.B16, V0.B16
	VEOR   V5.B16, V1.B16, V1.B16
	VEOR   V6.B16, V2.B16, V2.B16
	VEOR   V7.B16, V3.B16, V3.B16
	VEOR   V8.B16, V12.B16, V8.B16
	VEOR   V9.B16, V13.B16, V9.B16
	VEOR   V10.B16, V14.B16, V10.B16
	VEOR   V11.B16, V15.B16, V11.B16
	VEOR   V16.B16, V0.B16, V0.B16
	VEOR   V17.B16, V1.B16, V1.B16
	VEOR   V18.B16, V2.B16, V2.B16
	VEOR   V19.B16, V3.B16, V3.B16
	VEOR   V8.B16, V0.B16, V0.B16
	VEOR   V9.B16, V1.B16, V1.B16
	VEOR   V10.B16, V2.B16, V2.B16
	VEOR   V11.B16, V3.B16, V3.B16
	VST1.P [V0.B16, V1.B16, V2.B16, V3.B16], 64(R13)
	SUB    $64, R14
	CMP    $64, R14
	BGE    neon_4_64

neon_4_t16:
	CBZ    R14, neon_4_next
	VLD1.P 16(R17), [V0.B16]
	VLD1.P 16(R9), [V4.B16]
	VLD1.P 16(R10), [V8.B16]
	VLD1.P 16(R11), [V12.B16]
	VLD1.P 16(R12), [V16.B16]
	VEOR   V4.B16, V0.B16, V0.B16
	VEOR   V8.B16, V12.B16, V8.B16
	VEOR   V16.B16, V0.B16, V0.B16
	VEOR   V8.B16, V0.B16, V0.B16
	VST1.P [V0.B16], 16(R13)
	SUB    $16, R14
	CBNZ   R14, neon_4_t16

neon_4_next:
	MOVD R0, R16
	CMP  $4, R4
	BGE  neon_4_outer

neon_2_check:
	CMP $2, R4
	BLT neon_1_check

	MOVW 0(R3), R6
	MOVW 4(R3), R7
	ADD  $8, R3
	SUB  $2, R4

	MUL R2, R6, R9
	MUL R2, R7, R10
	ADD R1, R9, R9
	ADD R1, R10, R10

	MOVD R0, R13
	MOVD R16, R17
	MOVD R5, R14
	CMP  $64, R14
	BLT  neon_2_t16

neon_2_64:
	VLD1.P 64(R17), [V0.B16, V1.B16, V2.B16, V3.B16]
	VLD1.P 64(R9), [V4.B16, V5.B16, V6.B16, V7.B16]
	VLD1.P 64(R10), [V8.B16, V9.B16, V10.B16, V11.B16]
	VEOR   V4.B16, V0.B16, V0.B16
	VEOR   V5.B16, V1.B16, V1.B16
	VEOR   V6.B16, V2.B16, V2.B16
	VEOR   V7.B16, V3.B16, V3.B16
	VEOR   V8.B16, V0.B16, V0.B16
	VEOR   V9.B16, V1.B16, V1.B16
	VEOR   V10.B16, V2.B16, V2.B16
	VEOR   V11.B16, V3.B16, V3.B16
	VST1.P [V0.B16, V1.B16, V2.B16, V3.B16], 64(R13)
	SUB    $64, R14
	CMP    $64, R14
	BGE    neon_2_64

neon_2_t16:
	CBZ    R14, neon_2_done
	VLD1.P 16(R17), [V0.B16]
	VLD1.P 16(R9), [V4.B16]
	VLD1.P 16(R10), [V8.B16]
	VEOR   V4.B16, V0.B16, V0.B16
	VEOR   V8.B16, V0.B16, V0.B16
	VST1.P [V0.B16], 16(R13)
	SUB    $16, R14
	CBNZ   R14, neon_2_t16

neon_2_done:
	MOVD R0, R16

neon_1_check:
	CBZ R4, neon_done

	MOVW 0(R3), R6
	MUL  R2, R6, R9
	ADD  R1, R9, R9

	MOVD R0, R13
	MOVD R16, R17
	MOVD R5, R14
	CMP  $64, R14
	BLT  neon_1_t16

neon_1_64:
	VLD1.P 64(R17), [V0.B16, V1.B16, V2.B16, V3.B16]
	VLD1.P 64(R9), [V4.B16, V5.B16, V6.B16, V7.B16]
	VEOR   V4.B16, V0.B16, V0.B16
	VEOR   V5.B16, V1.B16, V1.B16
	VEOR   V6.B16, V2.B16, V2.B16
	VEOR   V7.B16, V3.B16, V3.B16
	VST1.P [V0.B16, V1.B16, V2.B16, V3.B16], 64(R13)
	SUB    $64, R14
	CMP    $64, R14
	BGE    neon_1_64

neon_1_t16:
	CBZ    R14, neon_done
	VLD1.P 16(R17), [V0.B16]
	VLD1.P 16(R9), [V4.B16]
	VEOR   V4.B16, V0.B16, V0.B16
	VST1.P [V0.B16], 16(R13)
	SUB    $16, R14
	CBNZ   R14, neon_1_t16

neon_done:
	RET
