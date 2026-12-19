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

#define SSSE3_PRODUCT(dst, l, h) \
	MOVO   l, X11;            \
	MOVO   h, X12;            \
	PSHUFB X9, X11;           \
	PSHUFB X10, X12;          \
	MOVOU  (dst)(AX*1), X13;  \
	PXOR   X11, X13;          \
	PXOR   X12, X13;          \
	MOVOU  X13, (dst)(AX*1)

// func mulAdd4SSSE3(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)
// n is a positive multiple of 16.
TEXT ·mulAdd4SSSE3(SB), NOSPLIT, $0-52
	MOVQ    d0+0(FP), R8
	MOVQ    d1+8(FP), R9
	MOVQ    d2+16(FP), R10
	MOVQ    d3+24(FP), R11
	MOVQ    src+32(FP), SI
	MOVQ    n+40(FP), CX
	XORL    AX, AX
	LEAQ    ·nibbles(SB), BX
	MOVBLZX c0+48(FP), DX
	SHLQ    $5, DX
	MOVOU   (BX)(DX*1), X0
	MOVOU   16(BX)(DX*1), X1
	MOVBLZX c1+49(FP), DX
	SHLQ    $5, DX
	MOVOU   (BX)(DX*1), X2
	MOVOU   16(BX)(DX*1), X3
	MOVBLZX c2+50(FP), DX
	SHLQ    $5, DX
	MOVOU   (BX)(DX*1), X4
	MOVOU   16(BX)(DX*1), X5
	MOVBLZX c3+51(FP), DX
	SHLQ    $5, DX
	MOVOU   (BX)(DX*1), X6
	MOVOU   16(BX)(DX*1), X7
	MOVOU   nibbleMask<>(SB), X8

s4loop:
	MOVOU (SI)(AX*1), X9
	MOVO  X9, X10
	PSRLW $4, X10
	PAND  X8, X9
	PAND  X8, X10
	SSSE3_PRODUCT(R8, X0, X1)
	SSSE3_PRODUCT(R9, X2, X3)
	SSSE3_PRODUCT(R10, X4, X5)
	SSSE3_PRODUCT(R11, X6, X7)
	ADDQ  $16, AX
	CMPQ  AX, CX
	JB    s4loop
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

#define VEX_PRODUCT(dst, l, h, lo, hi, t, u) \
	VPSHUFB lo, l, t;          \
	VPSHUFB hi, h, u;          \
	VPXOR   (dst)(AX*1), t, t; \
	VPXOR   u, t, t;           \
	VMOVDQU t, (dst)(AX*1)

// func mulAdd4AVX128(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)
// n is a positive multiple of 16.
TEXT ·mulAdd4AVX128(SB), NOSPLIT, $0-52
	MOVQ    d0+0(FP), R8
	MOVQ    d1+8(FP), R9
	MOVQ    d2+16(FP), R10
	MOVQ    d3+24(FP), R11
	MOVQ    src+32(FP), SI
	MOVQ    n+40(FP), CX
	XORL    AX, AX
	LEAQ    ·nibbles(SB), BX
	MOVBLZX c0+48(FP), DX
	SHLQ    $5, DX
	VMOVDQU (BX)(DX*1), X0
	VMOVDQU 16(BX)(DX*1), X1
	MOVBLZX c1+49(FP), DX
	SHLQ    $5, DX
	VMOVDQU (BX)(DX*1), X2
	VMOVDQU 16(BX)(DX*1), X3
	MOVBLZX c2+50(FP), DX
	SHLQ    $5, DX
	VMOVDQU (BX)(DX*1), X4
	VMOVDQU 16(BX)(DX*1), X5
	MOVBLZX c3+51(FP), DX
	SHLQ    $5, DX
	VMOVDQU (BX)(DX*1), X6
	VMOVDQU 16(BX)(DX*1), X7
	VMOVDQU nibbleMask<>(SB), X8

x4loop:
	VMOVDQU (SI)(AX*1), X9
	VPSRLW  $4, X9, X10
	VPAND   X8, X9, X9
	VPAND   X8, X10, X10
	VEX_PRODUCT(R8, X0, X1, X9, X10, X11, X12)
	VEX_PRODUCT(R9, X2, X3, X9, X10, X11, X12)
	VEX_PRODUCT(R10, X4, X5, X9, X10, X11, X12)
	VEX_PRODUCT(R11, X6, X7, X9, X10, X11, X12)
	ADDQ    $16, AX
	CMPQ    AX, CX
	JB      x4loop
	RET

// ---- AVX2 kernels (pure VEX, zero legacy SSE) ------------------------------

#define AVX2_ADD_BLOCK(off, lo, hi, mask, a, b) \
	VMOVDQU off(SI), a;       \
	VPSRLW  $4, a, b;         \
	VPAND   mask, a, a;       \
	VPAND   mask, b, b;       \
	VPSHUFB a, lo, a;         \
	VPSHUFB b, hi, b;         \
	VPXOR   off(DI), a, a;    \
	VPXOR   a, b, b;          \
	VMOVDQU b, off(DI)

// func mulAddAVX2(tab *[32]byte, dst, src *byte, n int)
// n is a positive multiple of 16.
TEXT ·mulAddAVX2(SB), NOSPLIT, $0-32
	MOVQ           tab+0(FP), AX
	MOVQ           dst+8(FP), DI
	MOVQ           src+16(FP), SI
	MOVQ           n+24(FP), CX
	VBROADCASTI128 (AX), Y0
	VBROADCASTI128 16(AX), Y1
	VBROADCASTI128 nibbleMask<>(SB), Y2
	CMPQ           CX, $64
	JB             aaddtail

aaddloop:
	AVX2_ADD_BLOCK(0, Y0, Y1, Y2, Y3, Y4)
	AVX2_ADD_BLOCK(32, Y0, Y1, Y2, Y5, Y6)
	ADDQ $64, SI
	ADDQ $64, DI
	SUBQ $64, CX
	CMPQ CX, $64
	JAE  aaddloop

aaddtail:
	TESTQ $32, CX
	JZ    aadd16
	AVX2_ADD_BLOCK(0, Y0, Y1, Y2, Y3, Y4)
	ADDQ  $32, SI
	ADDQ  $32, DI

aadd16:
	TESTQ $16, CX
	JZ    aadddone
	AVX2_ADD_BLOCK(0, X0, X1, X2, X3, X4)

aadddone:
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

#define AVX2_PRODUCT(dst, l, h, lo, hi, t, u) \
	VPSHUFB lo, l, t;         \
	VPSHUFB hi, h, u;         \
	VPXOR   (dst)(AX*1), t, t; \
	VPXOR   u, t, t;          \
	VMOVDQU t, (dst)(AX*1)

// func mulAdd4AVX2(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)
// n is a positive multiple of 32.
TEXT ·mulAdd4AVX2(SB), NOSPLIT, $0-52
	MOVQ           d0+0(FP), R8
	MOVQ           d1+8(FP), R9
	MOVQ           d2+16(FP), R10
	MOVQ           d3+24(FP), R11
	MOVQ           src+32(FP), SI
	MOVQ           n+40(FP), CX
	XORL           AX, AX
	LEAQ           ·nibbles(SB), BX
	MOVBLZX        c0+48(FP), DX
	SHLQ           $5, DX
	VBROADCASTI128 (BX)(DX*1), Y0
	VBROADCASTI128 16(BX)(DX*1), Y1
	MOVBLZX        c1+49(FP), DX
	SHLQ           $5, DX
	VBROADCASTI128 (BX)(DX*1), Y2
	VBROADCASTI128 16(BX)(DX*1), Y3
	MOVBLZX        c2+50(FP), DX
	SHLQ           $5, DX
	VBROADCASTI128 (BX)(DX*1), Y4
	VBROADCASTI128 16(BX)(DX*1), Y5
	MOVBLZX        c3+51(FP), DX
	SHLQ           $5, DX
	VBROADCASTI128 (BX)(DX*1), Y6
	VBROADCASTI128 16(BX)(DX*1), Y7
	VBROADCASTI128 nibbleMask<>(SB), Y8

a4loop:
	VMOVDQU (SI)(AX*1), Y9
	VPSRLW  $4, Y9, Y10
	VPAND   Y8, Y9, Y9
	VPAND   Y8, Y10, Y10
	AVX2_PRODUCT(R8, Y0, Y1, Y9, Y10, Y11, Y12)
	AVX2_PRODUCT(R9, Y2, Y3, Y9, Y10, Y11, Y12)
	AVX2_PRODUCT(R10, Y4, Y5, Y9, Y10, Y11, Y12)
	AVX2_PRODUCT(R11, Y6, Y7, Y9, Y10, Y11, Y12)
	ADDQ    $32, AX
	CMPQ    AX, CX
	JB      a4loop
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

#define GFNI_PRODUCT(dst, m, t) \
	VGF2P8AFFINEQB $0, m, Y4, t;  \
	VPXOR          (dst)(AX*1), t, t; \
	VMOVDQU        t, (dst)(AX*1)

// func mulAdd4GFNI(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)
// n is a positive multiple of 32.
TEXT ·mulAdd4GFNI(SB), NOSPLIT, $0-52
	MOVQ         d0+0(FP), R8
	MOVQ         d1+8(FP), R9
	MOVQ         d2+16(FP), R10
	MOVQ         d3+24(FP), R11
	MOVQ         src+32(FP), SI
	MOVQ         n+40(FP), CX
	XORL         AX, AX
	LEAQ         ·affine(SB), BX
	MOVBLZX      c0+48(FP), DX
	VPBROADCASTQ (BX)(DX*8), Y0
	MOVBLZX      c1+49(FP), DX
	VPBROADCASTQ (BX)(DX*8), Y1
	MOVBLZX      c2+50(FP), DX
	VPBROADCASTQ (BX)(DX*8), Y2
	MOVBLZX      c3+51(FP), DX
	VPBROADCASTQ (BX)(DX*8), Y3

g4loop:
	VMOVDQU (SI)(AX*1), Y4
	GFNI_PRODUCT(R8, Y0, Y5)
	GFNI_PRODUCT(R9, Y1, Y6)
	GFNI_PRODUCT(R10, Y2, Y7)
	GFNI_PRODUCT(R11, Y3, Y8)
	ADDQ    $32, AX
	CMPQ    AX, CX
	JB      g4loop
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

#define GFNI512_PRODUCT(dst, m, t) \
	VGF2P8AFFINEQB $0, m, Z4, t;      \
	VPXORQ         (dst)(AX*1), t, t; \
	VMOVDQU64      t, (dst)(AX*1)

// func mulAdd4GFNI512(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)
// n is a positive multiple of 64.
TEXT ·mulAdd4GFNI512(SB), NOSPLIT, $0-52
	MOVQ         d0+0(FP), R8
	MOVQ         d1+8(FP), R9
	MOVQ         d2+16(FP), R10
	MOVQ         d3+24(FP), R11
	MOVQ         src+32(FP), SI
	MOVQ         n+40(FP), CX
	XORL         AX, AX
	LEAQ         ·affine(SB), BX
	MOVBLZX      c0+48(FP), DX
	VPBROADCASTQ (BX)(DX*8), Z0
	MOVBLZX      c1+49(FP), DX
	VPBROADCASTQ (BX)(DX*8), Z1
	MOVBLZX      c2+50(FP), DX
	VPBROADCASTQ (BX)(DX*8), Z2
	MOVBLZX      c3+51(FP), DX
	VPBROADCASTQ (BX)(DX*8), Z3

w4loop:
	VMOVDQU64 (SI)(AX*1), Z4
	GFNI512_PRODUCT(R8, Z0, Z5)
	GFNI512_PRODUCT(R9, Z1, Z6)
	GFNI512_PRODUCT(R10, Z2, Z7)
	GFNI512_PRODUCT(R11, Z3, Z8)
	ADDQ      $64, AX
	CMPQ      AX, CX
	JB        w4loop
	VZEROUPPER
	RET
