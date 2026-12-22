// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build amd64 && !purego

#include "textflag.h"

// Multi-source XOR kernels for amd64:
//   dst[0:n] = init[0:n] ^ XOR_{i=0..count-1} srcBase[indices[i]*stride : indices[i]*stride+n]
//
// When init == dst (in-place xorMany), callers pass n as a multiple of 32
// (AVX/AVX-512) or 16 (SSE2) so the overlapping tail path is never entered.
// When init != dst (non-overlapping xorManyFrom / xorCopyMany), callers pass
// exact n >= 64 (AVX-512), n >= 32 (AVX), or n >= 16 (SSE2); any trailing
// remainder is handled in-kernel via an unmasked overlapping final vector
// (fused into the 256B/192B tile when 257..288B or 193..224B remain, or at
// [n-32:n] / [n-16:n]) since dst is write-only.
//
// xorManyAVX512 uses pure EVEX 512-bit (VMOVDQU64 + VPXORQ) with live
// accumulators in Z0..Z7 across 512B/256B/128B/64B tiles (keeping working sets
// inside 48 KiB L1d for ~38-source sparse rows), a VEX 256-bit YMM remainder
// for a trailing 32B chunk / overlapping tail, zero legacy SSE instructions,
// and a single VZEROUPPER at exit.
//
// xorManyAVX uses pure 256-bit AVX1 (VMOVUPS + VXORPS, zero legacy SSE,
// zero AVX2 instructions, single VZEROUPPER at exit) so it runs at full
// 256-bit width on AVX1 CPUs as well as AVX2/AVX-512 CPUs. Accumulators stay
// live across all 16 YMM registers (Y0..Y15, 512B tile — VXORPS takes memory
// operands directly so no temp YMM registers are needed), cutting outer index
// walks and IMULQ address computations by 40% on 1280B rows while keeping the
// 38-source working set (~19.5 KiB) inside 32 KiB L1d.
//
// xorManySSE2 uses pure 128-bit SSE2 (MOVOU + PXOR, zero AVX/VEX/VZEROUPPER)
// with unaligned loads into X8..X15 and live accumulators in X0..X7.

#define ZMM_LOAD4(base, o0, o1, o2, o3, r0, r1, r2, r3) \
	VMOVDQU64 o0(base), r0; \
	VMOVDQU64 o1(base), r1; \
	VMOVDQU64 o2(base), r2; \
	VMOVDQU64 o3(base), r3

#define ZMM_XOR4(base, o0, o1, o2, o3, r0, r1, r2, r3) \
	VPXORQ o0(base), r0, r0; \
	VPXORQ o1(base), r1, r1; \
	VPXORQ o2(base), r2, r2; \
	VPXORQ o3(base), r3, r3

#define ZMM_STORE4(base, o0, o1, o2, o3, r0, r1, r2, r3) \
	VMOVDQU64 r0, o0(base); \
	VMOVDQU64 r1, o1(base); \
	VMOVDQU64 r2, o2(base); \
	VMOVDQU64 r3, o3(base)

#define YMM_LOAD4(base, o0, o1, o2, o3, r0, r1, r2, r3) \
	VMOVUPS o0(base), r0; \
	VMOVUPS o1(base), r1; \
	VMOVUPS o2(base), r2; \
	VMOVUPS o3(base), r3

#define YMM_XOR4(base, o0, o1, o2, o3, r0, r1, r2, r3) \
	VXORPS o0(base), r0, r0; \
	VXORPS o1(base), r1, r1; \
	VXORPS o2(base), r2, r2; \
	VXORPS o3(base), r3, r3

#define YMM_STORE4(base, o0, o1, o2, o3, r0, r1, r2, r3) \
	VMOVUPS r0, o0(base); \
	VMOVUPS r1, o1(base); \
	VMOVUPS r2, o2(base); \
	VMOVUPS r3, o3(base)

// func xorManyAVX512(dst, init, srcBase *byte, stride int, indices *int32, count, n int)
// n >= 64 (multiple of 32 when init == dst); count > 0.
TEXT ·xorManyAVX512(SB), NOSPLIT, $0-56
	MOVQ dst+0(FP), DI
	MOVQ init+8(FP), R14
	MOVQ srcBase+16(FP), SI
	MOVQ stride+24(FP), DX
	MOVQ indices+32(FP), R8
	MOVQ count+40(FP), R9
	MOVQ n+48(FP), CX

zmm_512_check:
	CMPQ CX, $512
	JL   zmm_256_check

zmm_512_tile:
	ZMM_LOAD4(R14, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	ZMM_LOAD4(R14, 256, 320, 384, 448, Z4, Z5, Z6, Z7)

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   zmm_512_k1

zmm_512_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	ZMM_XOR4(AX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	ZMM_XOR4(AX, 256, 320, 384, 448, Z4, Z5, Z6, Z7)
	ZMM_XOR4(BX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	ZMM_XOR4(BX, 256, 320, 384, 448, Z4, Z5, Z6, Z7)
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     zmm_512_k2

zmm_512_k1:
	TESTQ   R11, R11
	JZ      zmm_512_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	ZMM_XOR4(AX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	ZMM_XOR4(AX, 256, 320, 384, 448, Z4, Z5, Z6, Z7)

zmm_512_store:
	ZMM_STORE4(DI, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	ZMM_STORE4(DI, 256, 320, 384, 448, Z4, Z5, Z6, Z7)

	ADDQ $512, DI
	ADDQ $512, R14
	ADDQ $512, SI
	SUBQ $512, CX
	CMPQ CX, $512
	JGE  zmm_512_tile

zmm_320_check:
	CMPQ CX, $320
	JL   zmm_256_check

	ZMM_LOAD4(R14, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	VMOVDQU64 256(R14), Z4

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   zmm_320_k1

zmm_320_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	ZMM_XOR4(AX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	VPXORQ  256(AX), Z4, Z4
	ZMM_XOR4(BX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	VPXORQ  256(BX), Z4, Z4
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     zmm_320_k2

zmm_320_k1:
	TESTQ   R11, R11
	JZ      zmm_320_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	ZMM_XOR4(AX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	VPXORQ  256(AX), Z4, Z4

zmm_320_store:
	ZMM_STORE4(DI, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	VMOVDQU64 Z4, 256(DI)

	ADDQ $320, DI
	ADDQ $320, R14
	ADDQ $320, SI
	SUBQ $320, CX

	PCALIGN $32
zmm_256_check:
	CMPQ CX, $256
	JL   zmm_128_check
	JE   zmm_256_exact
	CMPQ CX, $288
	JG   zmm_256_exact
	CMPQ DI, R14
	JE   zmm_256_exact

	// 257 <= CX <= 288 and init != dst: fuse 256B aligned + 32B overlapping tail in one walk.
	LEAQ      -32(CX), R12
	ZMM_LOAD4(R14, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	VMOVDQU   (R14)(R12*1), Y4

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   zmm_256t_k1

zmm_256t_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	ZMM_XOR4(AX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	VPXOR   (AX)(R12*1), Y4, Y4
	ZMM_XOR4(BX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	VPXOR   (BX)(R12*1), Y4, Y4
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     zmm_256t_k2

zmm_256t_k1:
	TESTQ   R11, R11
	JZ      zmm_256t_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	ZMM_XOR4(AX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	VPXOR   (AX)(R12*1), Y4, Y4

zmm_256t_store:
	ZMM_STORE4(DI, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	VMOVDQU Y4, (DI)(R12*1)
	JMP     zmm_done

zmm_256_exact:

	ZMM_LOAD4(R14, 0, 64, 128, 192, Z0, Z1, Z2, Z3)

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   zmm_256_k1

zmm_256_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	ZMM_XOR4(AX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	ZMM_XOR4(BX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     zmm_256_k2

zmm_256_k1:
	TESTQ   R11, R11
	JZ      zmm_256_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	ZMM_XOR4(AX, 0, 64, 128, 192, Z0, Z1, Z2, Z3)

zmm_256_store:
	ZMM_STORE4(DI, 0, 64, 128, 192, Z0, Z1, Z2, Z3)

	ADDQ $256, DI
	ADDQ $256, R14
	ADDQ $256, SI
	SUBQ $256, CX

zmm_128_check:
	CMPQ CX, $128
	JL   zmm_64_check

	VMOVDQU64 0(R14), Z0
	VMOVDQU64 64(R14), Z1

	MOVQ R8, R10
	MOVQ R9, R11

zmm_128_k:
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	VPXORQ  0(AX), Z0, Z0
	VPXORQ  64(AX), Z1, Z1
	ADDQ    $4, R10
	DECQ    R11
	JNZ     zmm_128_k

	VMOVDQU64 Z0, 0(DI)
	VMOVDQU64 Z1, 64(DI)

	ADDQ $128, DI
	ADDQ $128, R14
	ADDQ $128, SI
	SUBQ $128, CX

zmm_64_check:
	CMPQ CX, $64
	JL   zmm_32_check

	VMOVDQU64 0(R14), Z0

	MOVQ R8, R10
	MOVQ R9, R11

zmm_64_k:
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	VPXORQ  0(AX), Z0, Z0
	ADDQ    $4, R10
	DECQ    R11
	JNZ     zmm_64_k

	VMOVDQU64 Z0, 0(DI)

	ADDQ $64, DI
	ADDQ $64, R14
	ADDQ $64, SI
	SUBQ $64, CX

zmm_32_check:
	TESTQ CX, CX
	JZ    zmm_done
	CMPQ  CX, $32
	JGE   zmm_32_ge
	// 1 <= CX <= 31 (only when init != dst, and offset >= 64): back up to [n-32:n].
	SUBQ  $32, CX
	ADDQ  CX, DI
	ADDQ  CX, R14
	ADDQ  CX, SI
	XORQ  CX, CX
	JMP   zmm_32_body

zmm_32_ge:
	SUBQ  $32, CX

zmm_32_body:
	VMOVDQU 0(R14), Y0
	MOVQ    R8, R10
	MOVQ    R9, R11

	PCALIGN $16
zmm_32_k:
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	VPXOR   0(AX), Y0, Y0
	ADDQ    $4, R10
	DECQ    R11
	JNZ     zmm_32_k

	VMOVDQU Y0, 0(DI)
	TESTQ   CX, CX
	JZ      zmm_done
	ADDQ    CX, DI
	ADDQ    CX, R14
	ADDQ    CX, SI
	XORQ    CX, CX
	JMP     zmm_32_body

zmm_done:
	VZEROUPPER
	RET

// func xorManyAVX(dst, init, srcBase *byte, stride int, indices *int32, count, n int)
// n >= 32 (multiple of 32 when init == dst); count > 0.
TEXT ·xorManyAVX(SB), NOSPLIT, $0-56
	MOVQ dst+0(FP), DI
	MOVQ init+8(FP), R14
	MOVQ srcBase+16(FP), SI
	MOVQ stride+24(FP), DX
	MOVQ indices+32(FP), R8
	MOVQ count+40(FP), R9
	MOVQ n+48(FP), CX

avx_512_check:
	CMPQ CX, $512
	JL   avx_256_check

avx_512_tile:
	YMM_LOAD4(R14, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_LOAD4(R14, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	YMM_LOAD4(R14, 256, 288, 320, 352, Y8, Y9, Y10, Y11)
	YMM_LOAD4(R14, 384, 416, 448, 480, Y12, Y13, Y14, Y15)

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   avx_512_k1

	PCALIGN $32
avx_512_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(AX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	YMM_XOR4(AX, 256, 288, 320, 352, Y8, Y9, Y10, Y11)
	YMM_XOR4(AX, 384, 416, 448, 480, Y12, Y13, Y14, Y15)
	YMM_XOR4(BX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(BX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	YMM_XOR4(BX, 256, 288, 320, 352, Y8, Y9, Y10, Y11)
	YMM_XOR4(BX, 384, 416, 448, 480, Y12, Y13, Y14, Y15)
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     avx_512_k2

avx_512_k1:
	TESTQ   R11, R11
	JZ      avx_512_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(AX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	YMM_XOR4(AX, 256, 288, 320, 352, Y8, Y9, Y10, Y11)
	YMM_XOR4(AX, 384, 416, 448, 480, Y12, Y13, Y14, Y15)

	PCALIGN $32
avx_512_store:
	YMM_STORE4(DI, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_STORE4(DI, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	YMM_STORE4(DI, 256, 288, 320, 352, Y8, Y9, Y10, Y11)
	YMM_STORE4(DI, 384, 416, 448, 480, Y12, Y13, Y14, Y15)

	ADDQ $512, DI
	ADDQ $512, R14
	ADDQ $512, SI
	SUBQ $512, CX
	CMPQ CX, $512
	JGE  avx_512_tile

avx_320_check:
	CMPQ CX, $320
	JL   avx_256_check

	// 320B aligned tile (10 YMMs: Y0..Y9): covers 1344B stride in 3 aligned walks.
	YMM_LOAD4(R14, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_LOAD4(R14, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	VMOVUPS 256(R14), Y8
	VMOVUPS 288(R14), Y9

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   avx_320_k1

	PCALIGN $32
avx_320_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(AX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	VXORPS  256(AX), Y8, Y8
	VXORPS  288(AX), Y9, Y9
	YMM_XOR4(BX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(BX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	VXORPS  256(BX), Y8, Y8
	VXORPS  288(BX), Y9, Y9
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     avx_320_k2

avx_320_k1:
	TESTQ   R11, R11
	JZ      avx_320_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(AX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	VXORPS  256(AX), Y8, Y8
	VXORPS  288(AX), Y9, Y9

avx_320_store:
	YMM_STORE4(DI, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_STORE4(DI, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	VMOVUPS Y8, 256(DI)
	VMOVUPS Y9, 288(DI)

	ADDQ $320, DI
	ADDQ $320, R14
	ADDQ $320, SI
	SUBQ $320, CX

avx_256_check:
	CMPQ CX, $256
	JL   avx_192_check
	JE   avx_256_exact
	CMPQ CX, $288
	JG   avx_256_exact
	CMPQ DI, R14
	JE   avx_256_exact

	// 257 <= CX <= 288 and init != dst: fuse 256B aligned (Y0..Y7) + 32B overlapping
	// tail (Y8 at CX-32) into a single walk, covering 1281..1312B in 3 walks.
	LEAQ    -32(CX), R12
	YMM_LOAD4(R14, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_LOAD4(R14, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	VMOVUPS (R14)(R12*1), Y8

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   avx_256t_k1

	PCALIGN $32
avx_256t_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(AX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	VXORPS  (AX)(R12*1), Y8, Y8
	YMM_XOR4(BX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(BX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	VXORPS  (BX)(R12*1), Y8, Y8
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     avx_256t_k2

avx_256t_k1:
	TESTQ   R11, R11
	JZ      avx_256t_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(AX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	VXORPS  (AX)(R12*1), Y8, Y8

avx_256t_store:
	YMM_STORE4(DI, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_STORE4(DI, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	VMOVUPS Y8, (DI)(R12*1)
	JMP     avx_done

avx_256_exact:

	YMM_LOAD4(R14, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_LOAD4(R14, 128, 160, 192, 224, Y4, Y5, Y6, Y7)

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   avx_256_k1

	PCALIGN $32
avx_256_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(AX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	YMM_XOR4(BX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(BX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     avx_256_k2

avx_256_k1:
	TESTQ   R11, R11
	JZ      avx_256_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(AX, 128, 160, 192, 224, Y4, Y5, Y6, Y7)

avx_256_store:
	YMM_STORE4(DI, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_STORE4(DI, 128, 160, 192, 224, Y4, Y5, Y6, Y7)

	ADDQ $256, DI
	ADDQ $256, R14
	ADDQ $256, SI
	SUBQ $256, CX

avx_192_check:
	CMPQ CX, $192
	JL   avx_128_check
	JE   avx_128_check
	CMPQ CX, $224
	JG   avx_128_check
	CMPQ DI, R14
	JE   avx_128_check

	// 193 <= CX <= 224 and init != dst: fuse 192B aligned (Y0..Y5) + 32B overlapping
	// tail (Y6 at CX-32) into a single walk, covering 1217..1248B (e.g. 1240B) in 3 walks.
	LEAQ    -32(CX), R12
	YMM_LOAD4(R14, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	VMOVUPS 128(R14), Y4
	VMOVUPS 160(R14), Y5
	VMOVUPS (R14)(R12*1), Y6

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   avx_192t_k1

	PCALIGN $32
avx_192t_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	VXORPS  128(AX), Y4, Y4
	VXORPS  160(AX), Y5, Y5
	VXORPS  (AX)(R12*1), Y6, Y6
	YMM_XOR4(BX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	VXORPS  128(BX), Y4, Y4
	VXORPS  160(BX), Y5, Y5
	VXORPS  (BX)(R12*1), Y6, Y6
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     avx_192t_k2

avx_192t_k1:
	TESTQ   R11, R11
	JZ      avx_192t_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	VXORPS  128(AX), Y4, Y4
	VXORPS  160(AX), Y5, Y5
	VXORPS  (AX)(R12*1), Y6, Y6

avx_192t_store:
	YMM_STORE4(DI, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	VMOVUPS Y4, 128(DI)
	VMOVUPS Y5, 160(DI)
	VMOVUPS Y6, (DI)(R12*1)
	JMP     avx_done

avx_128_check:
	CMPQ CX, $128
	JL   avx_64_check

	YMM_LOAD4(R14, 0, 32, 64, 96, Y0, Y1, Y2, Y3)

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   avx_128_k1

avx_128_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	YMM_XOR4(BX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     avx_128_k2

avx_128_k1:
	TESTQ   R11, R11
	JZ      avx_128_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	YMM_XOR4(AX, 0, 32, 64, 96, Y0, Y1, Y2, Y3)

avx_128_store:
	YMM_STORE4(DI, 0, 32, 64, 96, Y0, Y1, Y2, Y3)

	ADDQ $128, DI
	ADDQ $128, R14
	ADDQ $128, SI
	SUBQ $128, CX

avx_64_check:
	CMPQ CX, $64
	JL   avx_32_check

	VMOVUPS 0(R14), Y0
	VMOVUPS 32(R14), Y1

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   avx_64_k1

avx_64_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	VXORPS  0(AX), Y0, Y0
	VXORPS  32(AX), Y1, Y1
	VXORPS  0(BX), Y0, Y0
	VXORPS  32(BX), Y1, Y1
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     avx_64_k2

avx_64_k1:
	TESTQ   R11, R11
	JZ      avx_64_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	VXORPS  0(AX), Y0, Y0
	VXORPS  32(AX), Y1, Y1

avx_64_store:
	VMOVUPS Y0, 0(DI)
	VMOVUPS Y1, 32(DI)

	ADDQ $64, DI
	ADDQ $64, R14
	ADDQ $64, SI
	SUBQ $64, CX

avx_32_check:
	TESTQ CX, CX
	JZ    avx_done
	CMPQ  CX, $32
	JGE   avx_32_ge
	// 1 <= CX <= 31 (only when init != dst, and offset >= 64): back up to [n-32:n].
	SUBQ  $32, CX
	ADDQ  CX, DI
	ADDQ  CX, R14
	ADDQ  CX, SI
	XORQ  CX, CX
	JMP   avx_32_body

avx_32_ge:
	SUBQ  $32, CX

avx_32_body:
	VMOVUPS 0(R14), Y0
	MOVQ    R8, R10
	MOVQ    R9, R11
	CMPQ    R11, $2
	JL      avx_32_k1

avx_32_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	VXORPS  0(AX), Y0, Y0
	VXORPS  0(BX), Y0, Y0
	ADDQ    $8, R10
	SUBQ    $2, R11
	CMPQ    R11, $2
	JGE     avx_32_k2

avx_32_k1:
	TESTQ   R11, R11
	JZ      avx_32_store
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	VXORPS  0(AX), Y0, Y0

avx_32_store:
	VMOVUPS Y0, 0(DI)
	TESTQ   CX, CX
	JZ      avx_done
	ADDQ    CX, DI
	ADDQ    CX, R14
	ADDQ    CX, SI
	XORQ    CX, CX
	JMP     avx_32_body

avx_done:
	VZEROUPPER
	RET

// func xorManySSE2(dst, init, srcBase *byte, stride int, indices *int32, count, n int)
// n >= 16 (multiple of 16 when init == dst); count > 0.
TEXT ·xorManySSE2(SB), NOSPLIT, $0-56
	MOVQ dst+0(FP), DI
	MOVQ init+8(FP), R14
	MOVQ srcBase+16(FP), SI
	MOVQ stride+24(FP), DX
	MOVQ indices+32(FP), R8
	MOVQ count+40(FP), R9
	MOVQ n+48(FP), CX

sse_128_check:
	CMPQ CX, $128
	JL   sse_64_check

sse_128_tile:
	MOVOU 0(R14), X0
	MOVOU 16(R14), X1
	MOVOU 32(R14), X2
	MOVOU 48(R14), X3
	MOVOU 64(R14), X4
	MOVOU 80(R14), X5
	MOVOU 96(R14), X6
	MOVOU 112(R14), X7

	MOVQ R8, R10
	MOVQ R9, R11

sse_128_k:
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	MOVOU   0(AX), X8
	MOVOU   16(AX), X9
	MOVOU   32(AX), X10
	MOVOU   48(AX), X11
	MOVOU   64(AX), X12
	MOVOU   80(AX), X13
	MOVOU   96(AX), X14
	MOVOU   112(AX), X15
	PXOR    X8, X0
	PXOR    X9, X1
	PXOR    X10, X2
	PXOR    X11, X3
	PXOR    X12, X4
	PXOR    X13, X5
	PXOR    X14, X6
	PXOR    X15, X7
	ADDQ    $4, R10
	DECQ    R11
	JNZ     sse_128_k

	MOVOU X0, 0(DI)
	MOVOU X1, 16(DI)
	MOVOU X2, 32(DI)
	MOVOU X3, 48(DI)
	MOVOU X4, 64(DI)
	MOVOU X5, 80(DI)
	MOVOU X6, 96(DI)
	MOVOU X7, 112(DI)

	ADDQ $128, DI
	ADDQ $128, R14
	ADDQ $128, SI
	SUBQ $128, CX
	CMPQ CX, $128
	JGE  sse_128_tile

sse_64_check:
	CMPQ CX, $64
	JL   sse_32_check

	MOVOU 0(R14), X0
	MOVOU 16(R14), X1
	MOVOU 32(R14), X2
	MOVOU 48(R14), X3

	MOVQ R8, R10
	MOVQ R9, R11

sse_64_k:
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	MOVOU   0(AX), X8
	MOVOU   16(AX), X9
	MOVOU   32(AX), X10
	MOVOU   48(AX), X11
	PXOR    X8, X0
	PXOR    X9, X1
	PXOR    X10, X2
	PXOR    X11, X3
	ADDQ    $4, R10
	DECQ    R11
	JNZ     sse_64_k

	MOVOU X0, 0(DI)
	MOVOU X1, 16(DI)
	MOVOU X2, 32(DI)
	MOVOU X3, 48(DI)

	ADDQ $64, DI
	ADDQ $64, R14
	ADDQ $64, SI
	SUBQ $64, CX

sse_32_check:
	CMPQ CX, $32
	JL   sse_16_check

	MOVOU 0(R14), X0
	MOVOU 16(R14), X1

	MOVQ R8, R10
	MOVQ R9, R11

sse_32_k:
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	MOVOU   0(AX), X8
	MOVOU   16(AX), X9
	PXOR    X8, X0
	PXOR    X9, X1
	ADDQ    $4, R10
	DECQ    R11
	JNZ     sse_32_k

	MOVOU X0, 0(DI)
	MOVOU X1, 16(DI)

	ADDQ $32, DI
	ADDQ $32, R14
	ADDQ $32, SI
	SUBQ $32, CX

sse_16_check:
	TESTQ CX, CX
	JZ    sse_done
	CMPQ  CX, $16
	JGE   sse_16_ge
	// 1 <= CX <= 15 (only when init != dst, and offset >= 32): back up to [n-16:n].
	SUBQ  $16, CX
	ADDQ  CX, DI
	ADDQ  CX, R14
	ADDQ  CX, SI
	XORQ  CX, CX
	JMP   sse_16_body

sse_16_ge:
	SUBQ  $16, CX

sse_16_body:
	MOVOU 0(R14), X0
	MOVQ  R8, R10
	MOVQ  R9, R11

sse_16_k:
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	MOVOU   0(AX), X8
	PXOR    X8, X0
	ADDQ    $4, R10
	DECQ    R11
	JNZ     sse_16_k

	MOVOU X0, 0(DI)
	TESTQ CX, CX
	JZ    sse_done
	ADDQ  CX, DI
	ADDQ  CX, R14
	ADDQ  CX, SI
	XORQ  CX, CX
	JMP   sse_16_body

sse_done:
	RET
