// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build amd64 && !purego

#include "textflag.h"

// Multi-source XOR kernels for amd64:
//   dst[0:n] ^= XOR_{i=0..count-1} srcBase[indices[i]*stride : indices[i]*stride+n]
//
// xorManyAVX512 uses pure EVEX 512-bit (VMOVDQU64 + VPXORQ) with live
// accumulators in Z0..Z7 across 512B/256B/128B/64B tiles (keeping working sets
// inside 48 KiB L1d for ~38-source sparse rows), a VEX 256-bit YMM remainder
// for a trailing 32B chunk, zero legacy SSE instructions, and a single
// VZEROUPPER at exit.
//
// xorManyAVX uses pure 256-bit AVX1 (VMOVUPS + VXORPS, zero legacy SSE,
// zero AVX2 instructions, single VZEROUPPER at exit) so it runs at full
// 256-bit width on AVX1 CPUs (e.g. Ivy Bridge) as well as AVX2/AVX-512 CPUs.
// Accumulators stay live in Y0..Y7 across all count sources with a single
// writeback to dst per 256B/128B/64B/32B tile.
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

// func xorManyAVX512(dst, srcBase *byte, stride int, indices *int32, count, n int)
// n must be a positive multiple of 32 (>= 64); count > 0.
TEXT ·xorManyAVX512(SB), NOSPLIT, $0-48
	MOVQ dst+0(FP), DI
	MOVQ srcBase+8(FP), SI
	MOVQ stride+16(FP), DX
	MOVQ indices+24(FP), R8
	MOVQ count+32(FP), R9
	MOVQ n+40(FP), CX

zmm_512_check:
	CMPQ CX, $512
	JL   zmm_256_check

zmm_512_tile:
	ZMM_LOAD4(DI, 0, 64, 128, 192, Z0, Z1, Z2, Z3)
	ZMM_LOAD4(DI, 256, 320, 384, 448, Z4, Z5, Z6, Z7)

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
	ADDQ $512, SI
	SUBQ $512, CX
	CMPQ CX, $512
	JGE  zmm_512_tile

zmm_256_check:
	CMPQ CX, $256
	JL   zmm_128_check

	ZMM_LOAD4(DI, 0, 64, 128, 192, Z0, Z1, Z2, Z3)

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
	ADDQ $256, SI
	SUBQ $256, CX

zmm_128_check:
	CMPQ CX, $128
	JL   zmm_64_check

	VMOVDQU64 0(DI), Z0
	VMOVDQU64 64(DI), Z1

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
	ADDQ $128, SI
	SUBQ $128, CX

zmm_64_check:
	CMPQ CX, $64
	JL   zmm_32_check

	VMOVDQU64 0(DI), Z0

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
	ADDQ $64, SI
	SUBQ $64, CX

zmm_32_check:
	CMPQ CX, $32
	JL   zmm_done

	VMOVDQU 0(DI), Y0
	MOVQ    R8, R10
	MOVQ    R9, R11

zmm_32_k:
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	VPXOR   0(AX), Y0, Y0
	ADDQ    $4, R10
	DECQ    R11
	JNZ     zmm_32_k

	VMOVDQU Y0, 0(DI)

zmm_done:
	VZEROUPPER
	RET

// func xorManyAVX(dst, srcBase *byte, stride int, indices *int32, count, n int)
// n must be a positive multiple of 32; count > 0.
TEXT ·xorManyAVX(SB), NOSPLIT, $0-48
	MOVQ dst+0(FP), DI
	MOVQ srcBase+8(FP), SI
	MOVQ stride+16(FP), DX
	MOVQ indices+24(FP), R8
	MOVQ count+32(FP), R9
	MOVQ n+40(FP), CX

avx_256_check:
	CMPQ CX, $256
	JL   avx_128_check

avx_256_tile:
	VMOVUPS 0(DI), Y0
	VMOVUPS 32(DI), Y1
	VMOVUPS 64(DI), Y2
	VMOVUPS 96(DI), Y3
	VMOVUPS 128(DI), Y4
	VMOVUPS 160(DI), Y5
	VMOVUPS 192(DI), Y6
	VMOVUPS 224(DI), Y7

	MOVQ R8, R10
	MOVQ R9, R11
	CMPQ R11, $2
	JL   avx_256_k1

avx_256_k2:
	MOVLQSX 0(R10), AX
	MOVLQSX 4(R10), BX
	IMULQ   DX, AX
	IMULQ   DX, BX
	ADDQ    SI, AX
	ADDQ    SI, BX
	VXORPS  0(AX), Y0, Y0
	VXORPS  32(AX), Y1, Y1
	VXORPS  64(AX), Y2, Y2
	VXORPS  96(AX), Y3, Y3
	VXORPS  128(AX), Y4, Y4
	VXORPS  160(AX), Y5, Y5
	VXORPS  192(AX), Y6, Y6
	VXORPS  224(AX), Y7, Y7
	VXORPS  0(BX), Y0, Y0
	VXORPS  32(BX), Y1, Y1
	VXORPS  64(BX), Y2, Y2
	VXORPS  96(BX), Y3, Y3
	VXORPS  128(BX), Y4, Y4
	VXORPS  160(BX), Y5, Y5
	VXORPS  192(BX), Y6, Y6
	VXORPS  224(BX), Y7, Y7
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
	VXORPS  0(AX), Y0, Y0
	VXORPS  32(AX), Y1, Y1
	VXORPS  64(AX), Y2, Y2
	VXORPS  96(AX), Y3, Y3
	VXORPS  128(AX), Y4, Y4
	VXORPS  160(AX), Y5, Y5
	VXORPS  192(AX), Y6, Y6
	VXORPS  224(AX), Y7, Y7

avx_256_store:
	VMOVUPS Y0, 0(DI)
	VMOVUPS Y1, 32(DI)
	VMOVUPS Y2, 64(DI)
	VMOVUPS Y3, 96(DI)
	VMOVUPS Y4, 128(DI)
	VMOVUPS Y5, 160(DI)
	VMOVUPS Y6, 192(DI)
	VMOVUPS Y7, 224(DI)

	ADDQ $256, DI
	ADDQ $256, SI
	SUBQ $256, CX
	CMPQ CX, $256
	JGE  avx_256_tile

avx_128_check:
	CMPQ CX, $128
	JL   avx_64_check

	VMOVUPS 0(DI), Y0
	VMOVUPS 32(DI), Y1
	VMOVUPS 64(DI), Y2
	VMOVUPS 96(DI), Y3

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
	VXORPS  0(AX), Y0, Y0
	VXORPS  32(AX), Y1, Y1
	VXORPS  64(AX), Y2, Y2
	VXORPS  96(AX), Y3, Y3
	VXORPS  0(BX), Y0, Y0
	VXORPS  32(BX), Y1, Y1
	VXORPS  64(BX), Y2, Y2
	VXORPS  96(BX), Y3, Y3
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
	VXORPS  0(AX), Y0, Y0
	VXORPS  32(AX), Y1, Y1
	VXORPS  64(AX), Y2, Y2
	VXORPS  96(AX), Y3, Y3

avx_128_store:
	VMOVUPS Y0, 0(DI)
	VMOVUPS Y1, 32(DI)
	VMOVUPS Y2, 64(DI)
	VMOVUPS Y3, 96(DI)

	ADDQ $128, DI
	ADDQ $128, SI
	SUBQ $128, CX

avx_64_check:
	CMPQ CX, $64
	JL   avx_32_check

	VMOVUPS 0(DI), Y0
	VMOVUPS 32(DI), Y1

	MOVQ R8, R10
	MOVQ R9, R11

avx_64_k:
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	VXORPS  0(AX), Y0, Y0
	VXORPS  32(AX), Y1, Y1
	ADDQ    $4, R10
	DECQ    R11
	JNZ     avx_64_k

	VMOVUPS Y0, 0(DI)
	VMOVUPS Y1, 32(DI)

	ADDQ $64, DI
	ADDQ $64, SI
	SUBQ $64, CX

avx_32_check:
	CMPQ CX, $32
	JL   avx_done

	VMOVUPS 0(DI), Y0
	MOVQ    R8, R10
	MOVQ    R9, R11

avx_32_k:
	MOVLQSX 0(R10), AX
	IMULQ   DX, AX
	ADDQ    SI, AX
	VXORPS  0(AX), Y0, Y0
	ADDQ    $4, R10
	DECQ    R11
	JNZ     avx_32_k

	VMOVUPS Y0, 0(DI)

avx_done:
	VZEROUPPER
	RET

// func xorManySSE2(dst, srcBase *byte, stride int, indices *int32, count, n int)
// n must be a positive multiple of 16; count > 0.
TEXT ·xorManySSE2(SB), NOSPLIT, $0-48
	MOVQ dst+0(FP), DI
	MOVQ srcBase+8(FP), SI
	MOVQ stride+16(FP), DX
	MOVQ indices+24(FP), R8
	MOVQ count+32(FP), R9
	MOVQ n+40(FP), CX

sse_128_check:
	CMPQ CX, $128
	JL   sse_64_check

sse_128_tile:
	MOVOU 0(DI), X0
	MOVOU 16(DI), X1
	MOVOU 32(DI), X2
	MOVOU 48(DI), X3
	MOVOU 64(DI), X4
	MOVOU 80(DI), X5
	MOVOU 96(DI), X6
	MOVOU 112(DI), X7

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
	ADDQ $128, SI
	SUBQ $128, CX
	CMPQ CX, $128
	JGE  sse_128_tile

sse_64_check:
	CMPQ CX, $64
	JL   sse_32_check

	MOVOU 0(DI), X0
	MOVOU 16(DI), X1
	MOVOU 32(DI), X2
	MOVOU 48(DI), X3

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
	ADDQ $64, SI
	SUBQ $64, CX

sse_32_check:
	CMPQ CX, $32
	JL   sse_16_check

	MOVOU 0(DI), X0
	MOVOU 16(DI), X1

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
	ADDQ $32, SI
	SUBQ $32, CX

sse_16_check:
	CMPQ CX, $16
	JL   sse_done

	MOVOU 0(DI), X0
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

sse_done:
	RET
