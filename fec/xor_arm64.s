// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build arm64 && !purego

#include "textflag.h"

// Multi-source tile-first NEON XOR kernel for arm64:
//   dst[0:n] = init[0:n] ^ XOR_{i=0..count-1} srcBase[indices[i]*stride : indices[i]*stride+n]
//
// Keeps 256B/128B/64B/32B/16B accumulator tiles live in V0..V15 across all
// count sources so init is loaded once and dst is stored once per tile (10x
// less dst traffic at k=38 than source-batched passes, while keeping the
// 38*256B = 9.7 KiB working set inside 32 KiB L1d). Inside the 256B/128B inner
// loops, 64B VLD1 chunks are software-pipelined with VEORs across V16..V31 to
// hide in-order load-use latency, and PRFM PLDL1KEEP prefetches the next
// source row while the current row executes.
//
// When init == dst (in-place xorMany), callers pass n as a multiple of 16 so
// the overlapping tail path is never entered.
// When init != dst (non-overlapping xorManyFrom / xorCopyMany), callers pass
// exact n >= 16; any trailing 1..31B remainder is covered in-kernel via a
// single overlapping 32B (when offset >= 32 and 17 <= rem <= 31) or 16B tile.
//
// Register convention (R18 untouched for darwin/arm64 ABI compatibility):
//   R0  = dst (advances per tile)
//   R16 = init (advances per tile)
//   R1  = srcBase + tileOff (advances per tile)
//   R19 = original srcBase (R1 != R19 iff offset >= 64)
//   R2  = stride
//   R3  = indices
//   R4  = count (> 0)
//   R5  = remaining n
//
// func xorManyNEON(dst, init, srcBase *byte, stride int, indices *int32, count, n int)
// n >= 16 (multiple of 16 when init == dst); count > 0.
TEXT ·xorManyNEON(SB), NOSPLIT, $0-56
	MOVD dst+0(FP), R0
	MOVD init+8(FP), R16
	MOVD srcBase+16(FP), R1
	MOVD stride+24(FP), R2
	MOVD indices+32(FP), R3
	MOVD count+40(FP), R4
	MOVD n+48(FP), R5
	MOVD R1, R19

	// ---- 256B tile (V0..V15 live accumulators, V16..V31 pipelined loads) ----
neon_256_check:
	CMP $256, R5
	BLT neon_128_check

neon_256_tile:
	VLD1.P 64(R16), [V0.B16, V1.B16, V2.B16, V3.B16]
	VLD1.P 64(R16), [V4.B16, V5.B16, V6.B16, V7.B16]
	VLD1.P 64(R16), [V8.B16, V9.B16, V10.B16, V11.B16]
	VLD1.P 64(R16), [V12.B16, V13.B16, V14.B16, V15.B16]

	MOVD   R3, R12
	MOVD   R4, R11
	MOVW.P 4(R12), R6
	MUL    R2, R6, R9
	ADD    R1, R9, R9
	CMP    $1, R11
	BLE    neon_256_last

neon_256_loop:
	MOVW.P 4(R12), R7
	MUL    R2, R7, R10
	ADD    R1, R10, R10

	VLD1.P 64(R9), [V16.B16, V17.B16, V18.B16, V19.B16]
	PRFM   (R10), PLDL1KEEP
	VLD1.P 64(R9), [V20.B16, V21.B16, V22.B16, V23.B16]
	PRFM   64(R10), PLDL1KEEP
	VEOR   V16.B16, V0.B16, V0.B16
	VEOR   V17.B16, V1.B16, V1.B16
	VEOR   V18.B16, V2.B16, V2.B16
	VEOR   V19.B16, V3.B16, V3.B16

	VLD1.P 64(R9), [V24.B16, V25.B16, V26.B16, V27.B16]
	PRFM   128(R10), PLDL1KEEP
	VEOR   V20.B16, V4.B16, V4.B16
	VEOR   V21.B16, V5.B16, V5.B16
	VEOR   V22.B16, V6.B16, V6.B16
	VEOR   V23.B16, V7.B16, V7.B16

	VLD1   (R9), [V28.B16, V29.B16, V30.B16, V31.B16]
	PRFM   192(R10), PLDL1KEEP
	VEOR   V24.B16, V8.B16, V8.B16
	VEOR   V25.B16, V9.B16, V9.B16
	VEOR   V26.B16, V10.B16, V10.B16
	VEOR   V27.B16, V11.B16, V11.B16

	MOVD   R10, R9
	VEOR   V28.B16, V12.B16, V12.B16
	VEOR   V29.B16, V13.B16, V13.B16
	VEOR   V30.B16, V14.B16, V14.B16
	VEOR   V31.B16, V15.B16, V15.B16

	SUB $1, R11
	CMP $1, R11
	BGT neon_256_loop

neon_256_last:
	VLD1.P 64(R9), [V16.B16, V17.B16, V18.B16, V19.B16]
	VLD1.P 64(R9), [V20.B16, V21.B16, V22.B16, V23.B16]
	VEOR   V16.B16, V0.B16, V0.B16
	VEOR   V17.B16, V1.B16, V1.B16
	VEOR   V18.B16, V2.B16, V2.B16
	VEOR   V19.B16, V3.B16, V3.B16
	VLD1.P 64(R9), [V24.B16, V25.B16, V26.B16, V27.B16]
	VEOR   V20.B16, V4.B16, V4.B16
	VEOR   V21.B16, V5.B16, V5.B16
	VEOR   V22.B16, V6.B16, V6.B16
	VEOR   V23.B16, V7.B16, V7.B16
	VLD1   (R9), [V28.B16, V29.B16, V30.B16, V31.B16]
	VEOR   V24.B16, V8.B16, V8.B16
	VEOR   V25.B16, V9.B16, V9.B16
	VEOR   V26.B16, V10.B16, V10.B16
	VEOR   V27.B16, V11.B16, V11.B16
	VEOR   V28.B16, V12.B16, V12.B16
	VEOR   V29.B16, V13.B16, V13.B16
	VEOR   V30.B16, V14.B16, V14.B16
	VEOR   V31.B16, V15.B16, V15.B16

	VST1.P [V0.B16, V1.B16, V2.B16, V3.B16], 64(R0)
	VST1.P [V4.B16, V5.B16, V6.B16, V7.B16], 64(R0)
	VST1.P [V8.B16, V9.B16, V10.B16, V11.B16], 64(R0)
	VST1.P [V12.B16, V13.B16, V14.B16, V15.B16], 64(R0)

	ADD $256, R1
	SUB $256, R5
	CMP $256, R5
	BGE neon_256_tile

	// ---- 128B tile (V0..V7 live accumulators, V16..V23 pipelined loads) ----
neon_128_check:
	CMP $128, R5
	BLT neon_64_check

	VLD1.P 64(R16), [V0.B16, V1.B16, V2.B16, V3.B16]
	VLD1.P 64(R16), [V4.B16, V5.B16, V6.B16, V7.B16]

	MOVD   R3, R12
	MOVD   R4, R11
	MOVW.P 4(R12), R6
	MUL    R2, R6, R9
	ADD    R1, R9, R9
	CMP    $1, R11
	BLE    neon_128_last

neon_128_loop:
	MOVW.P 4(R12), R7
	MUL    R2, R7, R10
	ADD    R1, R10, R10

	VLD1.P 64(R9), [V16.B16, V17.B16, V18.B16, V19.B16]
	PRFM   (R10), PLDL1KEEP
	VLD1   (R9), [V20.B16, V21.B16, V22.B16, V23.B16]
	PRFM   64(R10), PLDL1KEEP
	VEOR   V16.B16, V0.B16, V0.B16
	VEOR   V17.B16, V1.B16, V1.B16
	VEOR   V18.B16, V2.B16, V2.B16
	VEOR   V19.B16, V3.B16, V3.B16
	MOVD   R10, R9
	VEOR   V20.B16, V4.B16, V4.B16
	VEOR   V21.B16, V5.B16, V5.B16
	VEOR   V22.B16, V6.B16, V6.B16
	VEOR   V23.B16, V7.B16, V7.B16

	SUB $1, R11
	CMP $1, R11
	BGT neon_128_loop

neon_128_last:
	VLD1.P 64(R9), [V16.B16, V17.B16, V18.B16, V19.B16]
	VLD1   (R9), [V20.B16, V21.B16, V22.B16, V23.B16]
	VEOR   V16.B16, V0.B16, V0.B16
	VEOR   V17.B16, V1.B16, V1.B16
	VEOR   V18.B16, V2.B16, V2.B16
	VEOR   V19.B16, V3.B16, V3.B16
	VEOR   V20.B16, V4.B16, V4.B16
	VEOR   V21.B16, V5.B16, V5.B16
	VEOR   V22.B16, V6.B16, V6.B16
	VEOR   V23.B16, V7.B16, V7.B16

	VST1.P [V0.B16, V1.B16, V2.B16, V3.B16], 64(R0)
	VST1.P [V4.B16, V5.B16, V6.B16, V7.B16], 64(R0)

	ADD $128, R1
	SUB $128, R5

	// ---- 64B tile (V0..V3 live accumulators) ----
neon_64_check:
	CMP $64, R5
	BLT neon_32_check

	VLD1.P 64(R16), [V0.B16, V1.B16, V2.B16, V3.B16]

	MOVD   R3, R12
	MOVD   R4, R11
	MOVW.P 4(R12), R6
	MUL    R2, R6, R9
	ADD    R1, R9, R9
	CMP    $1, R11
	BLE    neon_64_last

neon_64_loop:
	MOVW.P 4(R12), R7
	MUL    R2, R7, R10
	ADD    R1, R10, R10

	VLD1 (R9), [V16.B16, V17.B16, V18.B16, V19.B16]
	PRFM (R10), PLDL1KEEP
	MOVD R10, R9
	VEOR V16.B16, V0.B16, V0.B16
	VEOR V17.B16, V1.B16, V1.B16
	VEOR V18.B16, V2.B16, V2.B16
	VEOR V19.B16, V3.B16, V3.B16

	SUB $1, R11
	CMP $1, R11
	BGT neon_64_loop

neon_64_last:
	VLD1   (R9), [V16.B16, V17.B16, V18.B16, V19.B16]
	VEOR   V16.B16, V0.B16, V0.B16
	VEOR   V17.B16, V1.B16, V1.B16
	VEOR   V18.B16, V2.B16, V2.B16
	VEOR   V19.B16, V3.B16, V3.B16
	VST1.P [V0.B16, V1.B16, V2.B16, V3.B16], 64(R0)

	ADD $64, R1
	SUB $64, R5

	// ---- 32B tile (V0..V1 live accumulators; also covers 17..31B overlap when offset >= 64) ----
neon_32_check:
	CBZ R5, neon_done
	CMP $32, R5
	BGE neon_32_body
	// If init != dst, offset >= 64 (R1 != R19), and 17 <= R5 <= 31: cover in one overlapping 32B tile.
	CMP $16, R5
	BLE neon_16_check
	CMP R0, R16
	BEQ neon_16_check
	CMP R1, R19
	BEQ neon_16_check
	SUB $32, R5
	ADD R5, R0
	ADD R5, R16
	ADD R5, R1
	MOVD $32, R5

neon_32_body:
	VLD1.P 32(R16), [V0.B16, V1.B16]
	MOVD   R3, R12
	MOVD   R4, R11

neon_32_loop:
	MOVW.P 4(R12), R6
	MUL    R2, R6, R9
	ADD    R1, R9, R9
	VLD1   (R9), [V16.B16, V17.B16]
	VEOR   V16.B16, V0.B16, V0.B16
	VEOR   V17.B16, V1.B16, V1.B16
	SUBS   $1, R11
	BNE    neon_32_loop

	VST1.P [V0.B16, V1.B16], 32(R0)
	ADD    $32, R1
	SUB    $32, R5

	// ---- 16B tile (V0 live accumulator; also covers 1..15B overlap when init != dst) ----
neon_16_check:
	CBZ R5, neon_done
	CMP $16, R5
	BGE neon_16_body
	// 1 <= R5 <= 15 (only when init != dst and offset >= 16): back up to [n-16:n].
	SUB  $16, R5
	ADD  R5, R0
	ADD  R5, R16
	ADD  R5, R1
	MOVD $16, R5

neon_16_body:
	VLD1.P 16(R16), [V0.B16]
	MOVD   R3, R12
	MOVD   R4, R11

neon_16_loop:
	MOVW.P 4(R12), R6
	MUL    R2, R6, R9
	ADD    R1, R9, R9
	VLD1   (R9), [V16.B16]
	VEOR   V16.B16, V0.B16, V0.B16
	SUBS   $1, R11
	BNE    neon_16_loop

	VST1.P [V0.B16], 16(R0)
	ADD    $16, R1
	SUB    $16, R5
	CBNZ   R5, neon_16_check

neon_done:
	RET
