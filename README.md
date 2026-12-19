# stripe-stream-lab

A non-turnkey transport and erasure-coding performance laboratory derived from [`AFK-in-RL/tsubasa`](https://github.com/AFK-in-RL/tsubasa) `v1.0.0-rc.3` (`de0620b`).

> **Scope & License:** This repository contains **only** the `fec/` GF(256) random linear network coding package, the `stream/` reliable stream & BBR congestion-control engine, and the `cmd/bench/` weak-network benchmark harness (using [`aborkun/netem-udp`](https://github.com/aborkun/netem-udp)). It is **not** a turnkey tunnel or proxy — there is no TUN interface, no proxy CLI, and no encryption, obfuscation, or traffic mimicry. Licensed under [`PolyForm-Noncommercial-1.0.0`](LICENSE), matching upstream `AFK-in-RL/tsubasa`.

## Motivation & Architecture

High-loss, high-BDP UDP transports live or die by two budgets:

1. **GF(256) coding throughput (`fec/`)**: On a 256-packet stripe ($K = 512$ half-symbols, $E \approx 620\text{ B}$), repair generation and Gaussian elimination scale as $O(K^2)$ in symbol operations. A single legacy SSE instruction inside an AVX2 loop, missing SIMD support on x86-64-v2 CPUs, scalar tail loops, or two-pass Gauss-Jordan elimination can cap single-connection goodput far below link capacity.
2. **Per-packet control-plane overhead (`stream/`)**: Calling `covered()` / `binomRow()` on every outgoing repair packet ($O(R^2)$ per stripe) and inserting rebuilt out-of-order segments into a flat sorted `[]segment` slice ($O(N^2)$ `memmove`) together consumed **23%–30% of total CPU** at 500 Mbps / 20%–40% loss.

This lab isolates and eliminates each bottleneck in a clean, linear commit stack on top of the stock `v1.0.0-rc.3` baseline (`1681854`) while keeping the `fec/` public API 100% compatible and bit-exact with the reference `table` implementation.

## Atomic Commit Stack (`1681854` → `192aea4`)

| Commit | Area | Summary |
|--------|------|---------|
| `1681854` | baseline | Import stock `AFK-in-RL/tsubasa` `v1.0.0-rc.3` (`de0620b`) `fec/` and `stream/` |
| `30f1540` | `fec` | Replace legacy SSE `MOVQ` in AVX2/GFNI kernels with pure VEX (`VBROADCASTI128` / `VPBROADCASTQ`); unroll amd64 & hoist ARM64 NEON dst `VLD1` loads |
| `6a43e1b` | `fec` | Add SSSE3 1-way kernel (x86-64-v2, zero AVX) and 4-way fused `addMul4` kernels (`GFNI512`, `GFNI`, `AVX2`, `SSSE3`, `EOR3`, `NEON`, `table`) |
| `6e1ac2f` | `fec` | Pad internal working rows to 64 B (`rowStride`), batch 4-way `Block.Repair`, add zero-alloc streaming coefficients, reuse `Encoder` buffers |
| `e379958` | `fec` | Single-pass column-by-column LU factorization and L1d-blocked 4-way `Rebuild` solver |
| `255f242` | `stream` | Apply verified `rc.3` fixes: `bbrDrain` `lossFactor()` scaling, heavy-loss Startup/foldFate, Careful Resume `crJudge()`, `stripeDone` `inflight` cleanup, multipath rebuilt-packet `lateness`, idle `ProbeRTT` guard, datagram/report edge fixes |
| `584b3d8` | `stream` | Zero-alloc tail-pruned `binomRowRange` + per-stripe cached `coveredTarget` binary search in `stripeWants` |
| `58731ed` | `stream` | Replace `Stream.segs` sorted slice with an $O(\log N)$ binary min-heap + lazy `segOffs` deduplication map |
| `fb2d8aa` | `stream` | Add opt-in `Config.AsyncRebuild` background decode worker and configurable `Config.MaxStripe` (`1..256`) |
| `192aea4` | `bench` | Add `cmd/bench` supporting in-process `simLink` (`-mode sim`) and real OS UDP sockets over `netem-udp` (`-mode udp`) |

---

## Microbenchmarks

### 1. Multi-Hardware `fec/` Benchmarks (`1681854` Baseline → `e379958`)

Measured with `go test -run=^$ -bench . -benchmem -benchtime=500ms ./fec` across four architectures/microarchitectures. All kernels are verified bit-exact against `-tags=purego` (`table`).

| CPU (Active Kernel: Base → Opt) | `AddMul/620B` | `AddMul4/640B` (eff / out) | `BlockRepair` K512/R135 (20%) | `Rebuild` K512/m104 (20%) | `Rebuild` K512/m205 (40%) | `SealReuse` K32R12 |
|---|---|---|---|---|---|---|
| **AMD EPYC 7K62 48-Core Processor** (`avx2` → pure-VEX `avx2` 4-way) | 127.4 ns → **32.3 ns** (**3.95×**, 19.2 GB/s) | 120.4 ns → **15.0 ns** (**8.05×**, 42.8 GB/s) | 9.21 ms → **1.21 ms** (**7.64×**) | 9.46 ms → **1.26 ms** (**7.54×**) | 22.59 ms → **2.65 ms** (**8.54×**) | 95.1 µs → **15.0 µs** (**6.35×**) |
| **Intel(R) Core(TM) i3-9100T CPU @ 3.10GHz** (`avx2` → pure-VEX `avx2` 4-way) | 34.5 ns → **33.6 ns** (**1.03×**, 18.4 GB/s) | 26.5 ns → **15.6 ns** (**1.70×**, 41.0 GB/s) | 3.23 ms → **1.35 ms** (**2.40×**) | 3.09 ms → **1.22 ms** (**2.54×**) | 7.36 ms → **2.60 ms** (**2.83×**) | 49.7 µs → **15.1 µs** (**3.30×**) |
| **Intel(R) Xeon(R) CPU E5-2697 v2 @ 2.70GHz** (`table` → `ssse3` 4-way) | 791.4 ns → **90.6 ns** (**8.73×**, 6.8 GB/s) | 709.5 ns → **49.1 ns** (**14.46×**, 13.1 GB/s) | 87.22 ms → **5.01 ms** (**17.40×**) | 41.25 ms → **3.51 ms** (**11.77×**) | 97.69 ms → **7.26 ms** (**13.45×**) | 634.6 µs → **46.9 µs** (**13.53×**) |
| **ARM Cortex-A53 (aarch64)** (`neon` → hoisted `neon` 4-way) | 674.8 ns → **569.2 ns** (**1.19×**, 1.09 GB/s) | 571.0 ns → **315.8 ns** (**1.81×**, 2.03 GB/s) | 61.67 ms → **24.33 ms** (**2.53×**) | 63.91 ms → **21.48 ms** (**2.98×**) | 154.86 ms → **44.76 ms** (**3.46×**) | 739.1 µs → **277.4 µs** (**2.66×**) |

Heap allocations per `Rebuild/K512/m205` dropped from **1,069 → 22**; `BlockRepair/K512/R340` from **680 → 85**; `SealReuse/K32R12` from **64 → 3**.

### 2. `stream/` Control-Plane Microbenchmarks (`584b3d8`, `58731ed`)

Measured on `AMD EPYC 7K62 48-Core Processor` (`-cpu=1 -bench='Benchmark(Covered|StripeWants|KeepSegment)' -benchmem -benchtime=300ms -count=3`, medians):

| Benchmark | Baseline | Optimized | Speedup | Allocs (`base → opt`) |
|---|---:|---:|---:|---:|
| `Covered` (20% loss, 256 srcs, 128 reps) | 4,774 ns/op | **2,148 ns/op** | **2.22×** | 2 → **0** |
| `Covered` (40% loss, 256 srcs, 340 reps) | 7,735 ns/op | **3,471 ns/op** | **2.23×** | 2 → **0** |
| `StripeWants` full stripe (20%, $K=256$) | 525.8 µs/op (368 KB) | **24.3 µs/op** (0 B) | **21.7×** | 258 → **0** |
| `StripeWants` full stripe (40%, $K=256$) | 1,864.7 µs/op (1.29 MB) | **38.8 µs/op** (0 B) | **48.1×** | 684 → **0** |
| `KeepSegment` reverse stripe-rebuild + drain ($N=2000$, 1200 B/seg) | 6.75 ms/op | **1.36 ms/op** | **4.95×** | eliminates $O(N^2)$ `typedslicecopy` |
| `KeepSegment` reverse stripe-rebuild + drain ($N=6000$, 1200 B/seg) | 38.22 ms/op | **4.79 ms/op** | **7.98×** | eliminates $O(N^2)$ `typedslicecopy` |

---

## End-to-End Benchmarks (`1681854` Baseline vs Combined `192aea4`)

All end-to-end runs use 110 ms base RTT, 100 ms FIFO queue, 2 s warmup + 8 s measured window, `TailRepair=true`, and 8 MiB stream / 32 MiB connection windows (`CGO_ENABLED=0`). Process CPU% and `ms CPU/MiB` are measured via `getrusage(RUSAGE_SELF)` across both client and server in the same process (200% = 2 full cores).

### 1. AMD EPYC 7K62 48-Core Processor (2 vCPU)

#### In-Process `simLink` (`-mode sim -drop-first=true` — downstream bottleneck after transit loss)

| Link Profile | Build | Goodput (Mbps) | Wire Ratio | CPU (%) | ms CPU/MiB | Rebuilt | PTOs |
|---|---|---:|---:|---:|---:|---:|---:|
| **100M / 20%** | Baseline `1681854` | 92.90 | 1.327 | 87.3% | 78.82 | 14,926 | 0 |
| **100M / 20%** | Combined `192aea4` (sync) | 93.31 | 1.310 | 23.9% | 21.46 | 14,957 | 0 |
| **100M / 20%** | Combined `192aea4` (`-async-rebuild`) | **93.63** | 1.304 | **23.2%** | **20.74** (**3.80×** less) | 15,029 | 0 |
| **500M / 20%** | Baseline `1681854` | 164.40 | 1.273 | 144.6% | 73.80 | 26,581 | 0 |
| **500M / 20%** | Combined `192aea4` (sync) | 333.66 | 1.291 | 69.1% | **17.38** (**4.25×** less) | 52,215 | 0 |
| **500M / 20%** | Combined `192aea4` (`-async-rebuild`) | **355.16** (**2.16×**) | 1.303 | 77.2% | 18.22 | 56,029 | 0 |
| **500M / 40%** | Baseline `1681854` | 56.31 | 1.777 | 117.9% | 175.64 | 18,020 | 0 |
| **500M / 40%** | Combined `192aea4` (sync) | 302.86 | 1.752 | 121.9% | **33.78** (**5.20×** less) | 97,181 | 0 |
| **500M / 40%** | Combined `192aea4` (`-async-rebuild`) | **309.78** (**5.50×**) | 1.731 | 126.9% | 34.36 | 100,330 | 0 |
| **1000M / 20%** | Baseline `1681854` | 164.53 | 1.256 | 142.5% | 72.63 | 26,638 | 0 |
| **1000M / 20%** | Combined `192aea4` (sync) | 314.71 | 1.299 | 65.7% | 17.52 | 49,469 | 2 |
| **1000M / 20%** | Combined `192aea4` (`-async-rebuild`) | **360.09** (**2.19×**) | 1.282 | 84.9% | 19.77 | 56,365 | 0 |

#### Real Linux UDP Sockets via `netem-udp` (`-mode udp -drop-first=false` — rate-before-drop, post-loss ceiling = 80% of cap)

| Link Profile | Build | Goodput (Mbps) | Wire Ratio | CPU (%) | ms CPU/MiB | 16 KiB RPC P50 / P95 / P99 |
|---|---|---:|---:|---:|---:|---:|
| **100M / 20% + RPC** (80M ceiling) | Baseline `1681854` | 72.76 | 1.399 | 99.4% | 114.66 | 421.1 / 624.7 / 624.7 ms |
| **100M / 20% + RPC** (80M ceiling) | Combined `192aea4` (`-async-rebuild`) | **73.18** | **1.367** | **51.0%** | **58.52** (**1.96×** less) | **323.8 / 543.0 / 543.0 ms** |
| **200M / 20%** (160M ceiling) | Baseline `1681854` | 87.32 | 1.439 | 130.5% | 125.33 | — |
| **200M / 20%** (160M ceiling) | Combined `192aea4` (`-async-rebuild`) | **147.77** (**1.69×**) | **1.340** | **79.4%** | **45.09** (**2.78×** less) | — |

### 2. Intel(R) Xeon(R) CPU E5-2697 v2 @ 2.70GHz (1 vCPU, x86-64-v2 without AVX2)

In-process `simLink` (`-mode sim -drop-first=true`):

| Link Profile | Build (Kernel) | Goodput (Mbps) | Wire Ratio | CPU (%) | ms CPU/MiB | Speedup |
|---|---|---:|---:|---:|---:|---:|
| **100M / 10%** | Baseline `1681854` (`table`) | 18.69 | 1.120 | 53.4% | 239.48 | — |
| **100M / 10%** | Combined `192aea4` (`ssse3` 4-way) | **86.84** | 1.163 | 52.6% | **50.82** | **4.65×** goodput / **4.71×** less CPU/MiB |
| **100M / 20%** | Baseline `1681854` (`table`) | 12.70 | 1.308 | 46.2% | 305.08 | — |
| **100M / 20%** | Combined `192aea4` (`ssse3` 4-way) | **71.63** | 1.297 | 62.3% | **72.90** | **5.64×** goodput / **4.18×** less CPU/MiB |

### 3. ARM Cortex-A53 (aarch64, 2 cores @ 1.3 GHz)

In-process `simLink` (`-mode sim -drop-first=true`):

| Link Profile | Build | Stripe | Goodput (Mbps) | Wire Ratio | CPU (%) | ms CPU/MiB | Speedup |
|---|---|---:|---:|---:|---:|---:|---:|
| **100M / 10%** | Baseline `1681854` (`neon`) | 256 | 44.41 | 1.056 | 117.5% | 221.94 | — |
| **100M / 10%** | Combined `192aea4` (sync) | 256 | **74.66** | 1.157 | 122.0% | **137.06** | **1.68×** |
| **100M / 20%** | Baseline `1681854` (`neon`) | 256 | 20.52 | 1.236 | 103.5% | 423.28 | — |
| **100M / 20%** | Combined `192aea4` (sync) | 256 | 42.15 | 1.297 | 113.3% | 225.57 | **2.05×** |
| **100M / 20%** | Combined `192aea4` (`-stripe-max 128`) | **128** | **90.38** | 1.309 | 159.3% | **147.85** | **4.40×** |
| **100M / 40%** | Baseline `1681854` (`neon`) | 256 | 13.37 | 1.743 | 110.1% | 690.76 | — |
| **100M / 40%** | Combined `192aea4` (sync) | 256 | **21.10** | 1.732 | 114.7% | **456.04** | **1.58×** |

---

## Key Engineering Notes

### Zen 2 Legacy SSE → AVX2 Transition Penalty (`MOVQ` vs `VMOVQ` / `VBROADCASTI128`)
In the baseline `mulAddAVX2` assembly, loading the nibble mask via legacy SSE `MOVQ DX, X2` (non-VEX encoding) inside a VEX-256 function triggered an ~88 ns SSE/AVX state transition stall on AMD Zen 2 (`EPYC 7K62`) on **every single `addMul` call** — masking the entire 32-byte SIMD benefit (`4.87 GB/s` vs `19.20 GB/s` after replacing with pure-VEX `VBROADCASTI128 nibbleMask<>(SB)` and `VPBROADCASTQ`). Disassembly inspection (`objdump -d`) verifies **0 legacy SSE instructions** across all 9 VEX/EVEX amd64 kernels and **0 AVX/VEX/`VZEROUPPER` instructions** across all 3 SSSE3 kernels.

### Stripe-Size Scaling on Weak In-Order ARM64
FEC encoding and decoding cost per byte grows roughly linearly with stripe size $K$, while the statistical parity margin shrinks slowly past $K = 128$. On a 1.3 GHz dual-core Cortex-A53 at 100 Mbps / 20% loss, setting `-stripe-max 128` keeps wire overhead virtually unchanged (`1.297` → `1.309`) while lifting goodput from `42.15 Mbps` to **`90.38 Mbps`** (**4.40×** over baseline).

### Remaining `pprof` Profile After All Optimizations
CPU profile of `192aea4` (sync) on `AMD EPYC 7K62` at `500M / 20%` (`333.7 Mbps` goodput, `69.1%` total CPU across client + server):

```text
  flat%    cum%   function
 28.88%  28.88%   fec.mulAdd4AVX2          (4-way fused GF(256) SIMD core @ 42.8 GB/s)
 10.78%  10.78%   runtime.memmove          (packet/stream payload copies)
  5.89%   5.89%   stream.(*Conn).updateInflight
  5.46%   5.46%   runtime.memclrNoHeapPointers
  3.74%  36.93%   fec.addMul4
  2.30%  20.98%   fec.rebuild
  1.01%   1.29%   stream.binomRowRange     (was 10.3%–17.0%)
  0.57%   0.57%   stream.segLess           (was 12.6% typedslicecopy)
```

All three original CPU bottlenecks (`fec`, `covered/binomRow`, and `keepSegment`) are now either eliminated or running near L1 cache bandwidth; at 334–360 Mbps the connection is no longer CPU-bound on 2 vCPUs.

---

## Reproducing Locally

```bash
# Run full FEC & stream test suites
go test -race -count=1 ./fec
go test -count=1 -tags=purego ./fec
go test -race -count=1 -run 'TestResume|TestDrain|TestCovered|TestKeepSegment|TestAsyncRebuild|TestStripe' ./stream

# FEC & stream microbenchmarks
go test -run=^$ -bench . -benchmem -benchtime=500ms ./fec
go test -run=^$ -bench 'BenchmarkCovered|BenchmarkStripeWants|BenchmarkKeepSegment' -benchmem ./stream

# End-to-end in-process simLink benchmark
go run ./cmd/bench -mode sim -drop-first=true -rtt 110ms -queue 100ms -warmup 2s -dur 8s \
  -rates 100,500 -losses 0.20,0.40 -async-rebuild

# End-to-end real OS UDP sockets through netem-udp (with concurrent 16 KiB RPC probes)
go run ./cmd/bench -mode udp -drop-first=false -rtt 110ms -queue 100ms -warmup 2s -dur 8s \
  -rate 100 -loss 0.20 -rpc -async-rebuild

# Tuned stripe size for constrained ARM64 CPUs
go run ./cmd/bench -mode sim -drop-first=true -rtt 110ms -queue 100ms -warmup 2s -dur 8s \
  -rate 100 -loss 0.20 -stripe-max 128
```
