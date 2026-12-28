<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# Probe: `probes/fec/along_combine_alloc_probe_test.go`

- **Pinned upstream SHA**: `cd4e0bd67906ea1d8189d64017069c6f2850f776` (`AFK-in-RL/tsubasa` `v1.313.43`)
- **Target package**: `internal/fec` (`package fec`, 100% self-contained — no symbol coupling to upstream `fec_test.go`)

## Question Investigated

Why does streaming FEC (`along.go:combine()`, called by `Sent.Repair` and `Came.Repair`) allocate `8 B/op (1 alloc/op)` on `amd64` and `128 B/op (3 allocs/op)` on `arm64` whenever a multi-target kernel (`best.group > 0`) is active?

## Root Cause Confirmed on `cd4e0bd`

1. **All architectures (`8–32 B/op, 1 alloc/op`)**: `internal/fec/along.go:96` calls `lengths(src, len(dst))`, which heap-allocates a `[]int` slice, whereas `fec.go:solveWide` already uses stack-allocated `lengths4()`.
2. **`arm64` (`linux/arm64`, `darwin/arm64`, `windows/arm64`, additional `96 B + 24 B = 120 B/op, 2 allocs/op`)**: `internal/fec/kernel_arm64.go:112` dispatches `best.many(dsts, srcs, coeffs, at, n)` indirectly through a struct function field. Go escape analysis conservatively treats arguments to an indirect call as escaping, pushing `gf.go:112` `var group [4][]byte` (`96 B`) and `along.go:98` `[][]byte{coeffs}` (`24 B`) onto the heap even though `sumAMX` does not retain them. The `gf.go:112` escape also causes `Block.Repairs` to allocate `96 B/op (1 alloc/op)` on `arm64` whenever `best.group > 0`, despite `block.go`'s reusable repair buffers.

### Observed Baseline Numbers (`cd4e0bd`)

- `linux/amd64` (`gfni`, `group=4`): `combine()` allocates `8 B/op, 1 allocs/op`; warmed `Block.Repairs(0, 4)` allocates `0 B/op, 0 allocs/op`.
- `linux/arm64` (dual-core ARMv8.0 Cortex-A53 with `group=4` enabled): `combine()` allocates `128 B/op, 3 allocs/op` (~`21.8 us/op`); eliminating both escapes drops `combine()` to `0 B/op, 0 allocs/op` (~`20.0 us/op`, `-8.2%`) and drops warmed `Block.Repairs(0, 4)` from `1 alloc/op` to `0 allocs/op`.

## How to Run

```bash
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT
git -C "$TSUBASA_REPO" archive cd4e0bd67906ea1d8189d64017069c6f2850f776 | tar -x -C "$STAGE"
cp probes/fec/along_combine_alloc_probe_test.go "$STAGE/internal/fec/"

# Run probe & benchmarks
(cd "$STAGE" && GOWORK=off go test -v -run TestAlongCombineAllocProbe ./internal/fec)
(cd "$STAGE" && GOWORK=off go test -run=^$ -bench=BenchmarkAlongCombineProbe -benchmem -count=3 ./internal/fec)

# Inspect escape analysis directly on arm64 (even from an amd64 host)
(cd "$STAGE" && GOWORK=off GOOS=linux GOARCH=arm64 go build -gcflags=-m ./internal/fec 2>&1 | grep -E "along\.go|gf\.go:112|kernel_arm64\.go")
```

## Exit / Retirement Criteria

Retire this probe once upstream `AFK-in-RL/tsubasa` switches `along.go:combine()` to `lengths4()` and replaces the indirect `best.many(...)` call in `kernel_arm64.go:sumRuns` with a direct call so both `combine()` and warmed `Block.Repairs` are `0 allocs/op` across `amd64` and `arm64`.
