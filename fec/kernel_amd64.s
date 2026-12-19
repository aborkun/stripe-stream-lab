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
