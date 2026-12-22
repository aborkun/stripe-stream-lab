// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build amd64 && !purego

#include "textflag.h"

// func cpuid7() (ebx, ecx, edx uint32)
TEXT ·cpuid7(SB), NOSPLIT, $0-12
	MOVL $7, AX
	MOVL $0, CX
	CPUID
	MOVL BX, ebx+0(FP)
	MOVL CX, ecx+4(FP)
	MOVL DX, edx+8(FP)
	RET

DATA nibbleMask<>+0(SB)/8, $0x0f0f0f0f0f0f0f0f
DATA nibbleMask<>+8(SB)/8, $0x0f0f0f0f0f0f0f0f
GLOBL nibbleMask<>(SB), RODATA|NOPTR, $16

// Zeros, then ones: lastMask[r:r+32] keeps the last r of 32 bytes;
// lastMask[16+r:32+r] keeps the last r of 16 bytes.
DATA lastMask<>+0(SB)/8, $0
DATA lastMask<>+8(SB)/8, $0
DATA lastMask<>+16(SB)/8, $0
DATA lastMask<>+24(SB)/8, $0
DATA lastMask<>+32(SB)/8, $-1
DATA lastMask<>+40(SB)/8, $-1
DATA lastMask<>+48(SB)/8, $-1
DATA lastMask<>+56(SB)/8, $-1
GLOBL lastMask<>(SB), RODATA|NOPTR, $64

// ---- SSSE3 kernels (16B baseline, pure legacy SSE, no AVX/VZEROUPPER) ------

#define SSSE3_ADD_BLOCK(off) \
	MOVOU  off(SI), X3;       \
	MOVOU  off(DI), X4;       \
	MOVO   X3, X5;            \
	PSRLW  $4, X5;            \
	PAND   X2, X3;            \
	PAND   X2, X5;            \
	MOVO   X0, X6;            \
	MOVO   X1, X7;            \
	PSHUFB X3, X6;            \
	PSHUFB X5, X7;            \
	PXOR   X6, X4;            \
	PXOR   X7, X4;            \
	MOVOU  X4, off(DI)

// func mulAddSSSE3(tab *[32]byte, dst, src *byte, n int)
// n is a positive multiple of 16.
TEXT ·mulAddSSSE3(SB), NOSPLIT, $0-32
	MOVQ  tab+0(FP), AX
	MOVQ  dst+8(FP), DI
	MOVQ  src+16(FP), SI
	MOVQ  n+24(FP), CX
	MOVOU (AX), X0
	MOVOU 16(AX), X1
	MOVOU nibbleMask<>(SB), X2
	CMPQ  CX, $32
	JB    saddtail

saddloop:
	SSSE3_ADD_BLOCK(0)
	SSSE3_ADD_BLOCK(16)
	ADDQ $32, SI
	ADDQ $32, DI
	SUBQ $32, CX
	CMPQ CX, $32
	JAE  saddloop

saddtail:
	TESTQ CX, CX
	JZ    sadddone
	SSSE3_ADD_BLOCK(0)

sadddone:
	RET

#define SSSE3_MUL_BLOCK(off) \
	MOVOU  off(SI), X3;       \
	MOVO   X3, X5;            \
	PSRLW  $4, X5;            \
	PAND   X2, X3;            \
	PAND   X2, X5;            \
	MOVO   X0, X6;            \
	MOVO   X1, X7;            \
	PSHUFB X3, X6;            \
	PSHUFB X5, X7;            \
	PXOR   X6, X7;            \
	MOVOU  X7, off(DI)

// func mulSSSE3(tab *[32]byte, dst, src *byte, n int)
// n is a positive multiple of 16.
TEXT ·mulSSSE3(SB), NOSPLIT, $0-32
	MOVQ  tab+0(FP), AX
	MOVQ  dst+8(FP), DI
	MOVQ  src+16(FP), SI
	MOVQ  n+24(FP), CX
	MOVOU (AX), X0
	MOVOU 16(AX), X1
	MOVOU nibbleMask<>(SB), X2
	CMPQ  CX, $32
	JB    smultail

smulloop:
	SSSE3_MUL_BLOCK(0)
	SSSE3_MUL_BLOCK(16)
	ADDQ $32, SI
	ADDQ $32, DI
	SUBQ $32, CX
	CMPQ CX, $32
	JAE  smulloop

smultail:
	TESTQ CX, CX
	JZ    smuldone
	SSSE3_MUL_BLOCK(0)

smuldone:
	RET

// ---- AVX128 kernels (pure VEX.128, non-destructive 3-op, zero YMM) ---------

#define VEX_ADD_BLOCK(off, lo, hi, mask, a, b) \
	VMOVDQU off(SI), a;       \
	VPSRLW  $4, a, b;         \
	VPAND   mask, a, a;       \
	VPAND   mask, b, b;       \
	VPSHUFB a, lo, a;         \
	VPSHUFB b, hi, b;         \
	VPXOR   off(DI), a, a;    \
	VPXOR   a, b, b;          \
	VMOVDQU b, off(DI)

#define VEX_MUL_BLOCK(off, lo, hi, mask, a, b) \
	VMOVDQU off(SI), a;       \
	VPSRLW  $4, a, b;         \
	VPAND   mask, a, a;       \
	VPAND   mask, b, b;       \
	VPSHUFB a, lo, a;         \
	VPSHUFB b, hi, b;         \
	VPXOR   a, b, b;          \
	VMOVDQU b, off(DI)

// func mulAddAVX128(tab *[32]byte, dst, src *byte, n int)
// n is a positive multiple of 16.
TEXT ·mulAddAVX128(SB), NOSPLIT, $0-32
	MOVQ    tab+0(FP), AX
	MOVQ    dst+8(FP), DI
	MOVQ    src+16(FP), SI
	MOVQ    n+24(FP), CX
	VMOVDQU (AX), X0
	VMOVDQU 16(AX), X1
	VMOVDQU nibbleMask<>(SB), X2
	CMPQ    CX, $32
	JB      xaddtail

xaddloop:
	VEX_ADD_BLOCK(0, X0, X1, X2, X3, X4)
	VEX_ADD_BLOCK(16, X0, X1, X2, X5, X6)
	ADDQ $32, SI
	ADDQ $32, DI
	SUBQ $32, CX
	CMPQ CX, $32
	JAE  xaddloop

xaddtail:
	TESTQ CX, CX
	JZ    xadddone
	VEX_ADD_BLOCK(0, X0, X1, X2, X3, X4)

xadddone:
	RET

// func mulAVX128(tab *[32]byte, dst, src *byte, n int)
// n is a positive multiple of 16.
TEXT ·mulAVX128(SB), NOSPLIT, $0-32
	MOVQ    tab+0(FP), AX
	MOVQ    dst+8(FP), DI
	MOVQ    src+16(FP), SI
	MOVQ    n+24(FP), CX
	VMOVDQU (AX), X0
	VMOVDQU 16(AX), X1
	VMOVDQU nibbleMask<>(SB), X2
	CMPQ    CX, $32
	JB      xmultail

xmulloop:
	VEX_MUL_BLOCK(0, X0, X1, X2, X3, X4)
	VEX_MUL_BLOCK(16, X0, X1, X2, X5, X6)
	ADDQ $32, SI
	ADDQ $32, DI
	SUBQ $32, CX
	CMPQ CX, $32
	JAE  xmulloop

xmultail:
	TESTQ CX, CX
	JZ    xmuldone
	VEX_MUL_BLOCK(0, X0, X1, X2, X3, X4)

xmuldone:
	RET

// ---- AVX2 kernels (pure VEX, zero legacy SSE) ------------------------------

#define AVX2_ADD_WHOLE(off, x, hi, lo, tblHi, mask) \
	VMOVDQU off(SI), x;       \
	VPSRLW  $4, x, hi;        \
	VPAND   mask, x, x;       \
	VPAND   mask, hi, hi;     \
	VPSHUFB x, lo, x;         \
	VPSHUFB hi, tblHi, hi;    \
	VPXOR   off(DI), x, x;    \
	VPXOR   x, hi, hi;        \
	VMOVDQU hi, off(DI)

#define AVX2_PROD(x, hi, lo, tblHi, mask) \
	VPSRLW  $4, x, hi;        \
	VPAND   mask, x, x;       \
	VPAND   mask, hi, hi;     \
	VPSHUFB x, lo, x;         \
	VPSHUFB hi, tblHi, hi;    \
	VPXOR   x, hi, x

// func mulAddAVX2(tab *[32]byte, dst, src *byte, n int)
// n >= 16 (any length: 16B-aligned lengths skip the masked tail completely and
// use the non-overlapping 64B + 32B + 16B path; non-16B-aligned lengths handle
// trailing bytes via a masked overlapping 32B/16B tail so there is no scalar
// gfMul tail).
TEXT ·mulAddAVX2(SB), NOSPLIT, $0-32
	MOVQ           tab+0(FP), AX
	MOVQ           dst+8(FP), DI
	MOVQ           src+16(FP), SI
	MOVQ           n+24(FP), CX
	VBROADCASTI128 (AX), Y0
	VBROADCASTI128 16(AX), Y1
	VBROADCASTI128 nibbleMask<>(SB), Y2
	TESTQ          $15, CX
	JNZ            aadd_unaligned

aadd_whole:
	CMPQ CX, $64
	JB   aadd_tail

	// Keep aaddloop unaligned (no PCALIGN $32): aligning this 99-byte loop to
	// 32B places the macro-fused CMPQ+JAE across a 32B boundary (Intel JCC Erratum).
aaddloop:
	AVX2_ADD_WHOLE(0, Y3, Y4, Y0, Y1, Y2)
	AVX2_ADD_WHOLE(32, Y5, Y6, Y0, Y1, Y2)
	ADDQ $64, SI
	ADDQ $64, DI
	SUBQ $64, CX
	CMPQ CX, $64
	JAE  aaddloop

aadd_tail:
	TESTQ $32, CX
	JZ    aadd_16
	AVX2_ADD_WHOLE(0, Y3, Y4, Y0, Y1, Y2)
	ADDQ  $32, SI
	ADDQ  $32, DI

aadd_16:
	TESTQ $16, CX
	JZ    aadddone
	AVX2_ADD_WHOLE(0, X3, X4, X0, X1, X2)

aadddone:
	VZEROUPPER
	RET

aadd_unaligned:
	// (n & 15) != 0: handle trailing unaligned bytes first via a masked
	// overlapping 32B/16B tail so we never read back bytes just written.
	CMPQ CX, $32
	JB   aadd_tail16
	MOVQ CX, BX
	ANDQ $31, BX
	VMOVDQU -32(SI)(CX*1), Y3
	AVX2_PROD(Y3, Y4, Y0, Y1, Y2)
	LEAQ    lastMask<>(SB), DX
	VPAND   (DX)(BX*1), Y3, Y3
	VPXOR   -32(DI)(CX*1), Y3, Y3
	VMOVDQU Y3, -32(DI)(CX*1)
	SUBQ    BX, CX
	JMP     aadd_whole

aadd_tail16:
	// 16 < CX < 32: masked overlapping 16B tail, then first 16B.
	MOVQ CX, BX
	ANDQ $15, BX
	VMOVDQU -16(SI)(CX*1), X3
	AVX2_PROD(X3, X4, X0, X1, X2)
	LEAQ    lastMask<>+16(SB), DX
	VPAND   (DX)(BX*1), X3, X3
	VPXOR   -16(DI)(CX*1), X3, X3
	VMOVDQU X3, -16(DI)(CX*1)
	AVX2_ADD_WHOLE(0, X3, X4, X0, X1, X2)
	VZEROUPPER
	RET

#define AVX2_MUL_BLOCK(off, lo, hi, mask, a, b) \
	VMOVDQU off(SI), a;       \
	VPSRLW  $4, a, b;         \
	VPAND   mask, a, a;       \
	VPAND   mask, b, b;       \
	VPSHUFB a, lo, a;         \
	VPSHUFB b, hi, b;         \
	VPXOR   a, b, b;          \
	VMOVDQU b, off(DI)

// func mulAVX2(tab *[32]byte, dst, src *byte, n int)
// n is a positive multiple of 16.
TEXT ·mulAVX2(SB), NOSPLIT, $0-32
	MOVQ           tab+0(FP), AX
	MOVQ           dst+8(FP), DI
	MOVQ           src+16(FP), SI
	MOVQ           n+24(FP), CX
	VBROADCASTI128 (AX), Y0
	VBROADCASTI128 16(AX), Y1
	VBROADCASTI128 nibbleMask<>(SB), Y2
	CMPQ           CX, $64
	JB             amultail

amulloop:
	AVX2_MUL_BLOCK(0, Y0, Y1, Y2, Y3, Y4)
	AVX2_MUL_BLOCK(32, Y0, Y1, Y2, Y5, Y6)
	ADDQ $64, SI
	ADDQ $64, DI
	SUBQ $64, CX
	CMPQ CX, $64
	JAE  amulloop

amultail:
	TESTQ $32, CX
	JZ    amul16
	AVX2_MUL_BLOCK(0, Y0, Y1, Y2, Y3, Y4)
	ADDQ  $32, SI
	ADDQ  $32, DI

amul16:
	TESTQ $16, CX
	JZ    amuldone
	AVX2_MUL_BLOCK(0, X0, X1, X2, X3, X4)

amuldone:
	VZEROUPPER
	RET

// ---- GFNI 256-bit kernels (pure VEX, zero legacy SSE) ----------------------

#define GFNI_ADD_BLOCK(off, m, a) \
	VMOVDQU        off(SI), a;       \
	VGF2P8AFFINEQB $0, m, a, a;      \
	VPXOR          off(DI), a, a;    \
	VMOVDQU        a, off(DI)

// func mulAddGFNI(m uint64, dst, src *byte, n int)
// n is a positive multiple of 16.
TEXT ·mulAddGFNI(SB), NOSPLIT, $0-32
	VPBROADCASTQ m+0(FP), Y0
	MOVQ         dst+8(FP), DI
	MOVQ         src+16(FP), SI
	MOVQ         n+24(FP), CX
	CMPQ         CX, $128
	JB           gadd32

gadd128:
	GFNI_ADD_BLOCK(0, Y0, Y1)
	GFNI_ADD_BLOCK(32, Y0, Y2)
	GFNI_ADD_BLOCK(64, Y0, Y3)
	GFNI_ADD_BLOCK(96, Y0, Y4)
	ADDQ $128, SI
	ADDQ $128, DI
	SUBQ $128, CX
	CMPQ CX, $128
	JAE  gadd128

gadd32:
	CMPQ CX, $32
	JB   gadd16
	GFNI_ADD_BLOCK(0, Y0, Y1)
	ADDQ $32, SI
	ADDQ $32, DI
	SUBQ $32, CX
	JMP  gadd32

gadd16:
	TESTQ CX, CX
	JZ    gadddone
	GFNI_ADD_BLOCK(0, X0, X1)

gadddone:
	VZEROUPPER
	RET

#define GFNI_MUL_BLOCK(off, m, a) \
	VMOVDQU        off(SI), a;       \
	VGF2P8AFFINEQB $0, m, a, a;      \
	VMOVDQU        a, off(DI)

// func mulGFNI(m uint64, dst, src *byte, n int)
// n is a positive multiple of 16.
TEXT ·mulGFNI(SB), NOSPLIT, $0-32
	VPBROADCASTQ m+0(FP), Y0
	MOVQ         dst+8(FP), DI
	MOVQ         src+16(FP), SI
	MOVQ         n+24(FP), CX
	CMPQ         CX, $128
	JB           gmul32

gmul128:
	GFNI_MUL_BLOCK(0, Y0, Y1)
	GFNI_MUL_BLOCK(32, Y0, Y2)
	GFNI_MUL_BLOCK(64, Y0, Y3)
	GFNI_MUL_BLOCK(96, Y0, Y4)
	ADDQ $128, SI
	ADDQ $128, DI
	SUBQ $128, CX
	CMPQ CX, $128
	JAE  gmul128

gmul32:
	CMPQ CX, $32
	JB   gmul16
	GFNI_MUL_BLOCK(0, Y0, Y1)
	ADDQ $32, SI
	ADDQ $32, DI
	SUBQ $32, CX
	JMP  gmul32

gmul16:
	TESTQ CX, CX
	JZ    gmuldone
	GFNI_MUL_BLOCK(0, X0, X1)

gmuldone:
	VZEROUPPER
	RET

// ---- GFNI 512-bit kernels (pure EVEX, zero legacy SSE) ---------------------

#define GFNI512_ADD_BLOCK(off, m, a) \
	VMOVDQU64      off(SI), a;       \
	VGF2P8AFFINEQB $0, m, a, a;      \
	VPXORQ         off(DI), a, a;    \
	VMOVDQU64      a, off(DI)

// func mulAddGFNI512(m uint64, dst, src *byte, n int)
// n is not zero.
TEXT ·mulAddGFNI512(SB), NOSPLIT, $0-32
	VPBROADCASTQ m+0(FP), Z0
	MOVQ         dst+8(FP), DI
	MOVQ         src+16(FP), SI
	MOVQ         n+24(FP), CX
	CMPQ         CX, $128
	JB           wadd64

wadd128:
	GFNI512_ADD_BLOCK(0, Z0, Z1)
	GFNI512_ADD_BLOCK(64, Z0, Z2)
	ADDQ $128, SI
	ADDQ $128, DI
	SUBQ $128, CX
	CMPQ CX, $128
	JAE  wadd128

wadd64:
	CMPQ CX, $64
	JB   waddtail
	GFNI512_ADD_BLOCK(0, Z0, Z1)
	ADDQ $64, SI
	ADDQ $64, DI
	SUBQ $64, CX

waddtail:
	TESTQ          CX, CX
	JZ             wadddone
	MOVQ           $-1, AX
	BZHIQ          CX, AX, AX
	KMOVQ          AX, K1
	VMOVDQU8.Z     (SI), K1, Z1
	VGF2P8AFFINEQB $0, Z0, Z1, Z1
	VMOVDQU8.Z     (DI), K1, Z2
	VPXORQ         Z2, Z1, Z1
	VMOVDQU8       Z1, K1, (DI)

wadddone:
	VZEROUPPER
	RET

#define GFNI512_MUL_BLOCK(off, m, a) \
	VMOVDQU64      off(SI), a;       \
	VGF2P8AFFINEQB $0, m, a, a;      \
	VMOVDQU64      a, off(DI)

// func mulGFNI512(m uint64, dst, src *byte, n int)
// n is not zero.
TEXT ·mulGFNI512(SB), NOSPLIT, $0-32
	VPBROADCASTQ m+0(FP), Z0
	MOVQ         dst+8(FP), DI
	MOVQ         src+16(FP), SI
	MOVQ         n+24(FP), CX
	CMPQ         CX, $128
	JB           wmul64

wmul128:
	GFNI512_MUL_BLOCK(0, Z0, Z1)
	GFNI512_MUL_BLOCK(64, Z0, Z2)
	ADDQ $128, SI
	ADDQ $128, DI
	SUBQ $128, CX
	CMPQ CX, $128
	JAE  wmul128

wmul64:
	CMPQ CX, $64
	JB   wmultail
	GFNI512_MUL_BLOCK(0, Z0, Z1)
	ADDQ $64, SI
	ADDQ $64, DI
	SUBQ $64, CX

wmultail:
	TESTQ          CX, CX
	JZ             wmuldone
	MOVQ           $-1, AX
	BZHIQ          CX, AX, AX
	KMOVQ          AX, K1
	VMOVDQU8.Z     (SI), K1, Z1
	VGF2P8AFFINEQB $0, Z0, Z1, Z1
	VMOVDQU8       Z1, K1, (DI)

wmuldone:
	VZEROUPPER
	RET

// ---- Register-blocked GF(256) GEMM kernels (mulAdd4Batch*) -----------------
//
// Computes for j in 0..3:
//   dst[j][0:rowBytes] ^= sum_{i=0..k-1} coeffs[i*4+j] * src[i*srcStride : i*srcStride+rowBytes]
// keeping dst0..3 accumulators live in SIMD registers across all k sources.
// Caller guarantees k > 0 and rowBytes is a positive multiple of the tile width.

// Pure SSSE3 register-blocked GEMM (32B tile = 8 XMM accumulators, zero AVX).
#define SSSE3_BATCH_DST(cOff, acc0, acc1) \
	MOVBLZX cOff(AX), DX;       \
	SHLQ    $5, DX;             \
	MOVOU   (BX)(DX*1), X5;     \
	MOVOU   16(BX)(DX*1), X6;   \
	MOVO    X5, X7;             \
	PSHUFB  X1, X7;             \
	PSHUFB  X3, X5;             \
	PXOR    X7, acc0;           \
	PXOR    X5, acc1;           \
	MOVO    X6, X7;             \
	PSHUFB  X2, X7;             \
	PSHUFB  X4, X6;             \
	PXOR    X7, acc0;           \
	PXOR    X6, acc1

// func mulAdd4BatchSSSE3(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)
// rowBytes is a positive multiple of 32, k > 0.
TEXT ·mulAdd4BatchSSSE3(SB), NOSPLIT, $0-72
	MOVQ  d0+0(FP), R8
	MOVQ  d1+8(FP), R9
	MOVQ  d2+16(FP), R10
	MOVQ  d3+24(FP), R11
	MOVQ  srcBase+32(FP), R12
	MOVQ  srcStride+40(FP), R13
	MOVQ  k+48(FP), R14
	MOVQ  rowBytes+56(FP), DI
	MOVQ  coeffs+64(FP), R15
	LEAQ  ·nibbles(SB), BX
	MOVOU nibbleMask<>(SB), X0

sb_outer:
	MOVOU (R8), X8
	MOVOU 16(R8), X9
	MOVOU (R9), X10
	MOVOU 16(R9), X11
	MOVOU (R10), X12
	MOVOU 16(R10), X13
	MOVOU (R11), X14
	MOVOU 16(R11), X15
	MOVQ  R12, SI
	MOVQ  R15, AX
	MOVQ  R14, CX

sb_inner:
	MOVOU (SI), X1
	MOVOU 16(SI), X3
	MOVO  X1, X2
	MOVO  X3, X4
	PSRLW $4, X2
	PSRLW $4, X4
	PAND  X0, X1
	PAND  X0, X2
	PAND  X0, X3
	PAND  X0, X4
	SSSE3_BATCH_DST(0, X8, X9)
	SSSE3_BATCH_DST(1, X10, X11)
	SSSE3_BATCH_DST(2, X12, X13)
	SSSE3_BATCH_DST(3, X14, X15)
	ADDQ  R13, SI
	ADDQ  $4, AX
	DECQ  CX
	JNZ   sb_inner

	MOVOU X8, (R8)
	MOVOU X9, 16(R8)
	MOVOU X10, (R9)
	MOVOU X11, 16(R9)
	MOVOU X12, (R10)
	MOVOU X13, 16(R10)
	MOVOU X14, (R11)
	MOVOU X15, 16(R11)
	ADDQ  $32, R8
	ADDQ  $32, R9
	ADDQ  $32, R10
	ADDQ  $32, R11
	ADDQ  $32, R12
	SUBQ  $32, DI
	JNZ   sb_outer
	RET

// Pure VEX.128 register-blocked GEMM (32B tile = 8 XMM accumulators, zero MOVO, zero YMM).
#define AVX128_BATCH_DST(cOff, acc0, acc1) \
	MOVBLZX cOff(AX), DX;      \
	SHLQ    $5, DX;            \
	VMOVDQU (BX)(DX*1), X5;    \
	VMOVDQU 16(BX)(DX*1), X6;  \
	VPSHUFB X1, X5, X7;        \
	VPSHUFB X3, X5, X5;        \
	VPXOR   X7, acc0, acc0;    \
	VPXOR   X5, acc1, acc1;    \
	VPSHUFB X2, X6, X7;        \
	VPSHUFB X4, X6, X6;        \
	VPXOR   X7, acc0, acc0;    \
	VPXOR   X6, acc1, acc1

// func mulAdd4BatchAVX128(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)
// rowBytes is a positive multiple of 32, k > 0.
TEXT ·mulAdd4BatchAVX128(SB), NOSPLIT, $0-72
	MOVQ    d0+0(FP), R8
	MOVQ    d1+8(FP), R9
	MOVQ    d2+16(FP), R10
	MOVQ    d3+24(FP), R11
	MOVQ    srcBase+32(FP), R12
	MOVQ    srcStride+40(FP), R13
	MOVQ    k+48(FP), R14
	MOVQ    rowBytes+56(FP), DI
	MOVQ    coeffs+64(FP), R15
	LEAQ    ·nibbles(SB), BX
	VMOVDQU nibbleMask<>(SB), X0

xb_outer:
	VMOVDQU (R8), X8
	VMOVDQU 16(R8), X9
	VMOVDQU (R9), X10
	VMOVDQU 16(R9), X11
	VMOVDQU (R10), X12
	VMOVDQU 16(R10), X13
	VMOVDQU (R11), X14
	VMOVDQU 16(R11), X15
	MOVQ    R12, SI
	MOVQ    R15, AX
	MOVQ    R14, CX

xb_inner:
	VMOVDQU (SI), X1
	VMOVDQU 16(SI), X3
	VPSRLW  $4, X1, X2
	VPSRLW  $4, X3, X4
	VPAND   X0, X1, X1
	VPAND   X0, X2, X2
	VPAND   X0, X3, X3
	VPAND   X0, X4, X4
	AVX128_BATCH_DST(0, X8, X9)
	AVX128_BATCH_DST(1, X10, X11)
	AVX128_BATCH_DST(2, X12, X13)
	AVX128_BATCH_DST(3, X14, X15)
	ADDQ    R13, SI
	ADDQ    $4, AX
	DECQ    CX
	JNZ     xb_inner

	VMOVDQU X8, (R8)
	VMOVDQU X9, 16(R8)
	VMOVDQU X10, (R9)
	VMOVDQU X11, 16(R9)
	VMOVDQU X12, (R10)
	VMOVDQU X13, 16(R10)
	VMOVDQU X14, (R11)
	VMOVDQU X15, 16(R11)
	ADDQ    $32, R8
	ADDQ    $32, R9
	ADDQ    $32, R10
	ADDQ    $32, R11
	ADDQ    $32, R12
	SUBQ    $32, DI
	JNZ     xb_outer
	RET

// Pure VEX AVX2 register-blocked GEMM (64B tile = 8 YMM accumulators, ONE VZEROUPPER).
#define AVX2_BATCH_DST(cOff, acc0, acc1) \
	MOVBLZX        cOff(AX), DX;        \
	SHLQ           $5, DX;              \
	VBROADCASTI128 (BX)(DX*1), Y5;      \
	VBROADCASTI128 16(BX)(DX*1), Y6;    \
	VPSHUFB        Y1, Y5, Y7;          \
	VPSHUFB        Y3, Y5, Y5;          \
	VPXOR          Y7, acc0, acc0;      \
	VPXOR          Y5, acc1, acc1;      \
	VPSHUFB        Y2, Y6, Y7;          \
	VPSHUFB        Y4, Y6, Y6;          \
	VPXOR          Y7, acc0, acc0;      \
	VPXOR          Y6, acc1, acc1

// func mulAdd4BatchAVX2(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)
// rowBytes is a positive multiple of 64, k > 0.
TEXT ·mulAdd4BatchAVX2(SB), NOSPLIT, $0-72
	MOVQ           d0+0(FP), R8
	MOVQ           d1+8(FP), R9
	MOVQ           d2+16(FP), R10
	MOVQ           d3+24(FP), R11
	MOVQ           srcBase+32(FP), R12
	MOVQ           srcStride+40(FP), R13
	MOVQ           k+48(FP), R14
	MOVQ           rowBytes+56(FP), DI
	MOVQ           coeffs+64(FP), R15
	LEAQ           ·nibbles(SB), BX
	VBROADCASTI128 nibbleMask<>(SB), Y0

ab_outer:
	VMOVDQU (R8), Y8
	VMOVDQU 32(R8), Y9
	VMOVDQU (R9), Y10
	VMOVDQU 32(R9), Y11
	VMOVDQU (R10), Y12
	VMOVDQU 32(R10), Y13
	VMOVDQU (R11), Y14
	VMOVDQU 32(R11), Y15
	MOVQ    R12, SI
	MOVQ    R15, AX
	MOVQ    R14, CX

	PCALIGN $32
ab_inner:
	VMOVDQU (SI), Y1
	VMOVDQU 32(SI), Y3
	VPSRLW  $4, Y1, Y2
	VPSRLW  $4, Y3, Y4
	VPAND   Y0, Y1, Y1
	VPAND   Y0, Y2, Y2
	VPAND   Y0, Y3, Y3
	VPAND   Y0, Y4, Y4
	AVX2_BATCH_DST(0, Y8, Y9)
	AVX2_BATCH_DST(1, Y10, Y11)
	AVX2_BATCH_DST(2, Y12, Y13)
	AVX2_BATCH_DST(3, Y14, Y15)
	ADDQ    R13, SI
	ADDQ    $4, AX
	DECQ    CX
	JNZ     ab_inner

	VMOVDQU Y8, (R8)
	VMOVDQU Y9, 32(R8)
	VMOVDQU Y10, (R9)
	VMOVDQU Y11, 32(R9)
	VMOVDQU Y12, (R10)
	VMOVDQU Y13, 32(R10)
	VMOVDQU Y14, (R11)
	VMOVDQU Y15, 32(R11)
	ADDQ    $64, R8
	ADDQ    $64, R9
	ADDQ    $64, R10
	ADDQ    $64, R11
	ADDQ    $64, R12
	SUBQ    $64, DI
	JNZ     ab_outer
	VZEROUPPER
	RET

// Pure VEX GFNI register-blocked GEMM (64B tile = 8 YMM accumulators, ONE VZEROUPPER).
#define GFNI_BATCH_DST(cOff, mReg, acc0, acc1) \
	MOVBLZX        cOff(AX), DX;         \
	VPBROADCASTQ   (BX)(DX*8), mReg;     \
	VGF2P8AFFINEQB $0, mReg, Y0, Y6;     \
	VGF2P8AFFINEQB $0, mReg, Y1, mReg;   \
	VPXOR          Y6, acc0, acc0;       \
	VPXOR          mReg, acc1, acc1

// func mulAdd4BatchGFNI(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)
// rowBytes is a positive multiple of 64, k > 0.
TEXT ·mulAdd4BatchGFNI(SB), NOSPLIT, $0-72
	MOVQ d0+0(FP), R8
	MOVQ d1+8(FP), R9
	MOVQ d2+16(FP), R10
	MOVQ d3+24(FP), R11
	MOVQ srcBase+32(FP), R12
	MOVQ srcStride+40(FP), R13
	MOVQ k+48(FP), R14
	MOVQ rowBytes+56(FP), DI
	MOVQ coeffs+64(FP), R15
	LEAQ ·affine(SB), BX

gb_outer:
	VMOVDQU (R8), Y8
	VMOVDQU 32(R8), Y9
	VMOVDQU (R9), Y10
	VMOVDQU 32(R9), Y11
	VMOVDQU (R10), Y12
	VMOVDQU 32(R10), Y13
	VMOVDQU (R11), Y14
	VMOVDQU 32(R11), Y15
	MOVQ    R12, SI
	MOVQ    R15, AX
	MOVQ    R14, CX

gb_inner:
	VMOVDQU (SI), Y0
	VMOVDQU 32(SI), Y1
	GFNI_BATCH_DST(0, Y2, Y8, Y9)
	GFNI_BATCH_DST(1, Y3, Y10, Y11)
	GFNI_BATCH_DST(2, Y4, Y12, Y13)
	GFNI_BATCH_DST(3, Y5, Y14, Y15)
	ADDQ    R13, SI
	ADDQ    $4, AX
	DECQ    CX
	JNZ     gb_inner

	VMOVDQU Y8, (R8)
	VMOVDQU Y9, 32(R8)
	VMOVDQU Y10, (R9)
	VMOVDQU Y11, 32(R9)
	VMOVDQU Y12, (R10)
	VMOVDQU Y13, 32(R10)
	VMOVDQU Y14, (R11)
	VMOVDQU Y15, 32(R11)
	ADDQ    $64, R8
	ADDQ    $64, R9
	ADDQ    $64, R10
	ADDQ    $64, R11
	ADDQ    $64, R12
	SUBQ    $64, DI
	JNZ     gb_outer
	VZEROUPPER
	RET

