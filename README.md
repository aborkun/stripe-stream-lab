# stripe-stream-lab

A non-turnkey transport and erasure-coding performance laboratory derived from [`AFK-in-RL/tsubasa`](https://github.com/AFK-in-RL/tsubasa) `v1.0.0-rc.3` (`de0620b`).

> **Scope & License:** This repository contains **only** the `fec/` erasure-coding package (dense GF(256) RLNC + `Hybrid12` pre-coded sparse-XOR/GF(256) codec), the `stream/` reliable stream & BBR congestion-control engine, and the `cmd/bench/` weak-network benchmark harness (using [`aborkun/netem-udp`](https://github.com/aborkun/netem-udp)). It is **not** a turnkey tunnel or proxy — there is no TUN interface, no proxy CLI, and no encryption, obfuscation, or traffic mimicry. Licensed under [`PolyForm-Noncommercial-1.0.0`](LICENSE), matching upstream `AFK-in-RL/tsubasa`.

---

## Headline Progression (`stock rc.3` → `Wave 1` → `Wave 2` → `Wave 3`)

All end-to-end runs use **110 ms base RTT**, **1300 B MTU**, `TailRepair=true`, and measure **both client and server in the same process** (`getrusage(RUSAGE_SELF)`). Values are **Goodput Mbps (`ms CPU/MiB`)**; `sim -drop-first` models a downstream bottleneck after transit loss (`100 ms` FIFO queue; `250 ms` for 1000M/2000M).

| Hardware & Default/Tuned Config | Link (110 ms RTT) | Stock `rc.3` (`1681854`) | Wave 1 (`192aea4`) | Wave 2 (`3244622`) | **Wave 3 (`7346e64`)** | Wave 3 Gain |
|---|---|---:|---:|---:|---:|---|
| **Intel Xeon E5-2697 v2** (1 vCPU, Ivy Bridge, AVX1, no AVX2; sync N=256) | `100M / 10%` | 18.69 (`239.5`) | 86.84 (`50.8`) | 95.94 (`24.3`) | **94.06 (`20.8`)** | **5.0×** goodput, **11.5×** less CPU/MiB vs rc.3 |
| **Intel Xeon E5-2697 v2** (1 vCPU, Ivy Bridge; sync N=256) | `100M / 20%` | 12.70 (`305.1`) | 71.63 (`72.9`) | 90.78 (`39.6`) | **95.45 (`17.9`)** | **7.5×** goodput, **17.0×** less CPU/MiB vs rc.3 |
| **Intel Xeon E5-2697 v2** (1 vCPU, Ivy Bridge; sync N=256) | `500M / 20%` | — | — | 251.72 (`27.7`) | **417.13 (`14.2`)*** | **+65.7%** goodput, **1.9×** less CPU/MiB vs W2 |
| **Intel Xeon E5-2697 v2** (1 vCPU, Ivy Bridge; sync N=256) | `500M / 40%` | — | — | 71.56 (`82.5`) | **402.47 (`14.5`)*** | **5.6×** goodput, **5.7×** less CPU/MiB vs W2 |
| **Intel Xeon E5-2697 v2** (1 vCPU, Ivy Bridge; sync N=256, q250) | `1000M / 20%` | — | — | — | **728.38 (`9.87`)** | 1 single 2013 vCPU @ 20% loss, 0 PTO |
| **Intel Xeon E5-2697 v2** (1 vCPU, Ivy Bridge; sync N=256, q250) | `1000M / 40%` | — | — | — | **716.15 (`10.53`)** | 1 single 2013 vCPU @ 40% loss, 0 PTO |
| **ARMv8 Cortex-A53** (2 cores, NEON; **default** sync N=256) | `100M / 20%` | 20.52 (`423.3`) | 42.15 (`225.6`) | 47.88 (`187.6`) | **92.12 (`66.2`)** | **4.5×** goodput, **6.4×** less CPU/MiB vs rc.3 |
| **ARMv8 Cortex-A53** (2 cores, NEON; **default** sync N=256) | `100M / 40%` | 13.37 (`690.8`) | 21.10 (`456.0`) | 23.69 (`378.9`) | **91.75 (`83.7`)** | **6.9×** goodput, **8.3×** less CPU/MiB vs rc.3 |
| **ARMv8 Cortex-A53** (2 cores, NEON; **default** sync N=256) | `200M / 40%` | — | — | — | **179.64 (`75.5`)** | **8.8×** vs half-dense (`21.3 Mbps`), 0 PTO |
| **ARMv8 Cortex-A53** (2 cores, NEON; tuned N=128, 2 workers) | `300M / 40%` | — | — | — | **260.26 (`56.4`)** | 0 PTOs on embedded ARMv8 |
| **Intel Core i3-9100T** (1 vCPU, AVX2; sync N=256) | `500M / 40%` | — | — | 385.40 (`21.2`, w2) | **453.53 (`5.49`)** | **29.7% CPU** on 1 vCPU (**3.9×** less CPU/MiB vs W2) |
| **Intel Core i3-9100T** (1 vCPU, AVX2; 2 workers, q250) | `1000M / 40%` | — | — | — | **790.46 (`6.50`)** | **61.2% CPU** on 1 vCPU, 0 PTO |
| **AMD EPYC 7K62** (2 vCPU, AVX2; 2 workers) | `500M / 40%` | 56.31 (`175.6`) | 309.78 (`34.4`) | 444.72 (`24.3`) | **439.51 (`6.88`)** | **7.8×** goodput, **25.5×** less CPU/MiB vs rc.3 |
| **AMD EPYC 7K62** (2 vCPU, AVX2; 2 workers, q250) | `1000M / 20%` | 164.53 (`72.6`) | 360.09 (`19.8`) | 807.89 (`14.6`) | **956.06 (`5.45`)** | **5.8×** goodput, **13.3×** less CPU/MiB vs rc.3 |
| **AMD EPYC 7K62** (2 vCPU, AVX2; 2 workers, q250) | `1000M / 40%` | — | — | 665.90 (`22.3`) | **934.20 (`6.49`)** | **+40.3%** goodput, **3.4×** less CPU/MiB vs W2 |
| **AMD EPYC 7K62** (2 vCPU, AVX2; 2 workers, q250) | `2000M / 40%` | — | — | — | **1,838.99 (`6.35`)** | 2 Gbps @ 40% loss on 2 vCPU (`ba47bb9`), 0 PTO |
| **AMD EPYC 7K62** (2 vCPU, AVX2; real OS UDP `netem-udp`) | `500M / 20%` | — | — | 316.77 (`33.6`) | **372.17 (`27.5`)** | **93.0%** of 400M post-loss UDP ceiling, 0 PTO |
| **AMD EPYC (Zen 5)** (4 vCPU, `gfni512` + `avx512`; 2 workers, q250) | `1000M / 40%` | — | — | — | **964.82 (`3.85`)** | Full 1 Gbps line rate @ 40% loss, 0 PTO (`44.3%` CPU) |
| **AMD EPYC (Zen 5)** (4 vCPU, `gfni512` + `avx512`; 2 workers, q250) | `2000M / 20%` | — | — | — | **1,888.80 (`2.98`)** | Full 2 Gbps @ 20% loss (`67.1%` CPU, `ba47bb9`), 0 PTO |
| **AMD EPYC (Zen 5)** (4 vCPU, `gfni512` + `avx512`; 4 workers, q250) | `2000M / 40%` | — | — | — | **1,971.05 (`3.79`)** | **2 Gbps @ 40% loss on <1 core (`89.0%` CPU)**, 0 PTO |
| **AMD EPYC (Zen 5)** (4 vCPU, `gfni512` + `avx1`; real OS UDP) | `500M / 20%` | — | — | — | **354.20 (`19.3`)** | **88.6%** of 400M post-loss UDP ceiling, 0 PTO |

*\*3-seed medians (`42, 43, 44`, 0 PTOs across all seeds). Every optimization commit from Wave 3 onward carries its own standalone real-hardware Before → After benchmark table directly in `git log`.*

---

## Architecture & Three Optimization Waves

### Wave 1 (`1681854` → `192aea4`): SIMD Correctness, 4-Way Fused Kernels, & Control-Plane $O(N^2)$ Removal
1. **Zen 2 Legacy SSE → AVX2 Transition Fix (`30f1540`)**: Stock `mulAddAVX2` used legacy non-VEX `MOVQ DX, X2` after dirtying `Y0`/`Y1`, triggering an ~88–93 ns SSE/AVX state-transition stall on AMD Zen 2 on every call (`4.87 → 19.20 GB/s`). Replaced with pure-VEX `VBROADCASTI128` / `VPBROADCASTQ` (`objdump -d` verified: 0 legacy SSE in VEX/EVEX kernels; 0 AVX in SSSE3 kernels). Also hoisted ARM64 NEON destination loads out of the inner loop.
2. **Cross-Arch SIMD & 4-Way Fused Kernels (`6a43e1b`, `6e1ac2f`, `e379958`)**: Added SSSE3 1-way & 4-way for x86-64-v2 CPUs without AVX2, 64 B padded working rows (`rowStride`, zero scalar tails), 4-repair batched `Block.Repair`, single-pass column-by-column LU + L1d-blocked 4-way `Rebuild` (`1,069 → 22` allocs), and `Encoder` buffer reuse.
3. **Stream Control-Plane $O(N^2)$ Elimination (`584b3d8`, `58731ed`, `fb2d8aa`)**: Zero-alloc tail-pruned `binomRowRange` + per-stripe cached `coveredTarget` (`StripeWants` 40% loss: **48.1×**, `684 → 0` allocs), $O(\log N)$ binary min-heap for `Stream.segs` (`KeepSegment` $N=6000$: **7.98×**), opt-in `Config.AsyncRebuild`, and `Config.MaxStripe`.

### Wave 2 (`3667df9` → `3244622`): BLAS Register-Blocked GF(256) GEMM & 1 Gbps High-BDP Unlock
1. **128-Bit Pure VEX (`avx128`) & Register-Blocked GF(256) GEMM (`3667df9`..`f4eb526`)**:
   - Moved the entire `k`-source inner loop inside assembly (`mulAdd4Batch*`), keeping 4 destination accumulators live in SIMD registers across all `k` sources with a single `VZEROUPPER` — hitting **61.7 GB/s** on EPYC 7K62 (`+42%`), **46.1 GB/s** on Core i3-9100T (**93.0%** of Coffee Lake's single Port-5 `VPSHUFB` hardware ceiling!), **14.5–14.9 GB/s** on Ivy Bridge (~68% of Port-5 ceiling), and **150.3 GB/s** on GFNI.
   - Hardware profiling on in-order ARM Cortex-A53 caught that strided 64 B-tile GEMM regressed from L2 stride misses; switching ARM64 to a **2-source × 4-dest sequential NEON kernel** utilizing all 32 vector registers (`V0..V31`) flipped it to a **+45.4%** win over strided (`+12.9%` over Wave 1).
2. **$O(1)$ `inflight`, Zero-Drift Ring Buffers, & `maxStripesNamed = 128` (`8d91fce`..`3244622`)**:
   - Eliminated `updateInflight`'s per-TALLY $O(|\text{unacked}|)$ scan (`11.83% → 0.00%` CPU), added a mathematical lower-bound guard `estMissing := set.k - set.got` before `gather()` (>99% fewer calls), replaced `segOffs` map with a generation-cleared open-addressed table, converted `recvStore` to a power-of-2 bitmask ring, added multi-worker `Config.RebuildWorkers`, and raised `maxStripesNamed` from `32 → 128` to lift the 110 ms RTT report-truncation ceiling from ~353 Mbps to >880 Mbps.

### Wave 3 (`12e5e18` → `7346e64`): Breaking the Dense $O(K \cdot R)$ Wall with `Hybrid12` + Full-Packet `F=1` + Zero-Copy Pooling
After Wave 2 drove dense GF(256) `PSHUFB` to 68%–93% of Port-5 silicon ceiling, `pprof` showed **78%–80% of total CPU** on Ivy Bridge and Cortex-A53 was still dense GF(256) coding. Wave 3 broke past the hardware `PSHUFB` ceiling algorithmically:

1. **Full-Packet `F=1` Coding (`50f7302`, `56649d6`)**:
   - Replaced fixed 32 B STREAM framing overhead with exact uvarint sizing (`streamMaxData`), enforced strict `maxOwn = maxPacket - 44` MTU invariants with single-commit repair generation and byte-bounded TALLY truncation.
   - Switched default stripes from 2 half-symbols/packet (`F=2`, $K=512, E=620\text{ B}$) to **1 full-packet symbol (`F=1`, $K=256, E=1240\text{ B}$)** with exact single-binomial coverage `coveredF`, immediately cutting dense GF(256) work by **2×**, LU by **8×**, and repair packet headers by **2×** while keeping `F=2` (`-codec half`) as baseline and dynamic-MTU fallback.
2. **`Hybrid12` Pre-Coded Sparse-XOR + 12-Column GF(256) Codec (`12e5e18`, `34c4b10`, `68145c6`, `927451b`, `a422be7`)**:
   - Pre-computes **12 local GF(256) parity rows** $Z = P \cdot X$ (never sent on the wire) using L1-tiled 16-row (`20 KiB`) fused `addMul4Batch` passes.
   - Each on-demand repair row computes $Y_r = B_r \cdot X \oplus J_r \cdot Z$ where $B_r$ is sparse binary ($q = 1/8$, 3-word SplitMix64 AND) and $J_r$ is a uniform 12-bit binary mask.
   - Across **320,000 simulated stripes** (N=128/256 × IID & Gilbert-Elliott burst GE8 × 10%/20%/40%/65% loss), rank failure at `m` rows is **`0.41%–0.56%`** (virtually identical to dense GF(256)'s theoretical `0.392%`), `≤ 0.005%` at `m+1`, and **`0/320,000` at `m+2`** — adding **`< 0.002%`** wire overhead vs ideal MDS!
   - `Workspace.Solve12` runs coefficient-only bitset GF(2) elimination (register-specialized 1-word/2-word loops + column-major SWAR `[][2]uint64` `lowerMat`) and verifies exact rank of the tiny `≤12×12` GF(256) core before touching any payload bytes.
   - **256-bit AVX1 `xorManyAVX`** (`VMOVUPS` + `VXORPS`, 0 legacy SSE, 0 AVX2) unlocks full 256-bit width on 13-year-old **Ivy Bridge (`25.9–44.8 GB/s`)** and hits **`92.7–109.3 GB/s`** on Zen 2; **4-source sequential `xorManyNEON`** hits **`3.4–4.5 GB/s`** on Cortex-A53. Size-classed noscan slab pooling cuts `Hybrid12` allocations from `416–558 KB / 35–88 allocs` down to **`64 B / 1 alloc` (Encode)** and **`80 B / 1 alloc` (Decode)**.
3. **Adaptive `FECAuto`, Post-H12 Zero-Copy Pooling, & Adversarial Audit Hardening (`b4ebed2`, `1220f6a`, `7346e64`)**:
   - Default `-codec auto` selects `Hybrid12` when `k >= 64 && wantReps >= 24 && poke == 0` and keeps short/low-loss/PTO stripes on `FullDense` (`F=1`).
   - Two-holder refcounted `SendBatch` wire-buffer pool (`Conn.txBufFree`), zero-copy immutable borrowing in `Stream.keepSegment` and `Conn.onRepair`, and single-threaded `sentPacket` recycling cut 5s `alloc_space` by **73.6%** (`1,528.6 → 403.0 MB`; `sendPacket` `-98.8%`) and `memclrNoHeapPointers` from `4.75% → 0.70%`.
   - Hardening commit `7346e64` resolved dynamic MTU shrink repair spin-loops (in-place `F=1 → F=2` pre-repair downgrade + bounded exponential backoff), `stripeDone` `memberIn` confirmation leaks when an earlier hole holds back `TALLY.next`, `gone()` nil-`Send` panics in `SendBatch`-only mode, unsendable `OPEN` reaping / `Open()` lock ordering / second-datagram `soloHalf`, and `sync.WaitGroup`-synchronized async worker shutdown.

4. **Native 512-Bit `xorManyAVX512`, Zero-Alloc Linux `sendmmsg`, & 2 Gbps High-BDP Deadlock Fix (`dbcf088`, `0829aa9`, `ba47bb9`)**:
   - Added pure-EVEX 512-bit `xorManyAVX512` (`VMOVDQU64` + `VPXORQ`, 8 live `ZMM` accumulators on 512 B tiles, 0 legacy SSE, 1 `VZEROUPPER`), gated on `HasAVX512F && HasAVX512BW && HasAVX512GFNI && HasBMI2` (matching `gfni512` to avoid Skylake-X downclocking). L1d-aware 512 B tiling (`38 × 512 B = 19.5 KiB < 48 KiB L1d`) outperformed 1024 B and 1280 B tiles on real AMD EPYC (Zen 5) silicon, lifting `xorMany 1280B_k38` to **`290.1 GB/s`** (`1.53×`), `1280B_k20` to **`371.2 GB/s`** (`1.86×`), and `Hybrid12` `N256 40%` Enc+Dec to **`141.9 µs` (`0.47 ms/MiB`, `2.53×` faster than 512-bit `gfni512` `FullDense`)**.
   - Replaced per-packet `Write`/`WriteToUDP` loops in `cmd/bench` UDP mode with zero-allocation Linux `unix.SYS_SENDMMSG` batching (64-message chunks, `EINTR`/`EAGAIN`/short-write safe, `-sendmmsg` toggleable): `+11.0%` goodput (`269.3 → 298.8 Mbps`) and `-12.5%` kernel `sys` CPU on 1-vCPU Ivy Bridge `500M/20%` UDP loopback; `+4.2%` goodput and `-2.6%` total CPU on standalone Cortex-A53 LAN TX (`47.4` pkts/syscall).
   - Eliminated a high-BDP receiver deadlock at 2 Gbps / 110 ms RTT (`27.5 MB` BDP, `316 MiB` `ConnWindow`): out-of-span pure repair frames targeting an already-tracked pinned stripe now bypass `maxRecvSpan` rejection via idempotent `c.onRepair` + `c.ackNow = true`, paired with lazy `maxRecvSpan 1<<18 → 1<<20`, `maxStripesNamed 128 → 512`, and `inQueue 4096 → 16384`. This unlocked **1,839–1,971 Mbps across 10%–40% loss with 0 PTOs** (`7.1×–45.9×` vs before) on both EPYC 7K62 (2 vCPU) and Zen 5 (`1,971 Mbps` @ 40% loss on **89.0% total CPU**, `Wire Ratio 1.692` vs `1.667` theoretical floor).

---

## Atomic Commit Stack (`1681854` → `ba47bb9`)

| Wave | Commit | Area | Summary |
|---|---|---|---|
| Base | `1681854` | baseline | Import stock `AFK-in-RL/tsubasa` `v1.0.0-rc.3` (`de0620b`) `fec/` and `stream/` |
| W1 | `30f1540` | `fec` | Pure-VEX AVX2/GFNI (fixes Zen 2 88 ns SSE→AVX2 stall) & hoisted ARM64 NEON dst load |
| W1 | `6a43e1b` | `fec` | SSSE3 1-way & 4-way fused SIMD kernels across amd64/arm64/purego |
| W1 | `6e1ac2f` | `fec` | 64 B padded working rows, 4-way batched `Block.Repair`, `Encoder` reuse |
| W1 | `e379958` | `fec` | Single-pass column LU & L1d-blocked 4-way `Rebuild` solver |
| W1 | `255f242` | `stream` | Verified `rc.3` BBR Drain, Careful Resume, heavy-loss, and stripe fixes |
| W1 | `584b3d8` | `stream` | Zero-alloc `binomRowRange` + cached `coveredTarget` (`48.1×` faster `StripeWants`) |
| W1 | `58731ed` | `stream` | Replace `Stream.segs` sorted slice with $O(\log N)$ min-heap (`7.98×` at $N=6000$) |
| W1 | `fb2d8aa` | `stream` | Opt-in `Config.AsyncRebuild` and configurable `Config.MaxStripe` |
| W1 | `192aea4` | `bench` | `cmd/bench` harness over `simLink` and real Linux UDP (`netem-udp`) |
| W1 | `fc4d587` | `docs` | Wave 1 architecture notes and multi-hardware results |
| W2 | `3667df9` | `fec` | 128-bit pure-VEX (`avx128`) 1-way and 4-way kernels for AVX1 CPUs |
| W2 | `7c8c52b` | `fec` | BLAS-style register-blocked GF(256) GEMM kernels (`mulAdd4Batch*`) |
| W2 | `f412218` | `fec` | Switch ARM64 `mulAdd4Batch` to 2-source × 4-dest sequential NEON/EOR3 |
| W2 | `f4eb526` | `fec` | Wire `mulAdd4Batch` GEMM into `Block.Repair`, `Rebuild`, and `Encoder` |
| W2 | `8d91fce` | `stream` | $O(1)$ incremental `inflight`, `gather` lower-bound guard, zero-map hot lookups |
| W2 | `3ab6efd` | `stream` | Pool packet/wire buffers, power-of-2 `recvStore` ring, cut `memmove`/`memclr` |
| W2 | `a51f9d2` | `stream` | Multi-worker `Config.RebuildWorkers` pool & high-BDP loop tuning |
| W2 | `326e777` | `bench` | Auto BDP windows (`-stream-win`, `-conn-win`), `-rebuild-workers`, batched `simLink` |
| W2 | `3244622` | `stream` | Raise `maxStripesNamed` `32 → 128` to unlock 1 Gbps high-BDP lossy paths |
| W3 | `12e5e18` | `fec` | Implement `Hybrid12` pre-coded sparse-XOR + GF(256) codec & `Workspace` *(with 4-host bench)* |
| W3 | `34c4b10` | `fec` | 256-bit AVX1 `xorManyAVX`, sequential `xorManyNEON`, & noscan slab pooling *(with 4-host bench)* |
| W3 | `50f7302` | `stream` | Exact uvarint STREAM framing & single-commit repair MTU invariant *(with 2-host bench)* |
| W3 | `56649d6` | `stream` | Full-packet `F=1` dense FEC mode, exact binomial `coveredF`, & `-codec` flag *(with 2-host bench)* |
| W3 | `68145c6` | `fec` | SWAR column-major `lowerMat`, bitmask filtering, & register GF(2) elim in `Solve12` *(with 4-host bench)* |
| W3 | `927451b` | `fec` | L1-tiled fused 12-row GF(256) passes & eliminate 6,192 B `RepairInto` stack zeroing *(with 4-host bench)* |
| W3 | `a422be7` | `fec` | Pool internal `knownSlab` and `coeffsBuf` in dense `Rebuild` (`-70–83%` allocs) *(with 4-host bench)* |
| W3 | `b4ebed2` | `stream` | Wire `fec.Hybrid12` with adaptive `FECAuto` & per-worker `Workspace` *(with 2-host bench)* |
| W3 | `1220f6a` | `stream` | Refcounted `SendBatch` tx buffer pool, zero-copy `keepSegment`/`onRepair`, `pktFree` *(with 2-host bench + pprof)* |
| W3 | `7346e64` | `stream` | Fix dynamic MTU shrink spin-loop, `stripeDone` `memberIn` leak, `SendBatch` `GONE` panic, & clean worker shutdown |
| W3+ | `dbcf088` | `fec` | 512-bit EVEX `xorManyAVX512` (8-ZMM L1d-tiled, `290–371 GB/s` on Zen 5) *(with Zen 5 A/B bench)* |
| W3+ | `0829aa9` | `bench` | Zero-alloc Linux `sendmmsg` UDP batch sender (`+11.0%` Ivy Bridge UDP / `+4.2%` Cortex-A53 TX) *(with 2-host A/B bench)* |
| W3+ | `ba47bb9` | `stream` | Eliminate `maxRecvSpan` rescue-repair deadlock & unlock 2 Gbps 10%–40% loss (`1,839–1,971 Mbps`, 0 PTO) *(with 2-host A/B bench)* |

---

## Wave 3 Microbenchmarks (`fec/` — Full-Stripe Encode + Decode, `GOMAXPROCS=1`)

Measured across all 5 real architectures (`N=256` = `316,928 B` stripe: `HalfDense` = `512 × 620 B`, `FullDense` & `Hybrid12` = `256 × 1240 B`; median of 3 runs, **µs/stripe**):

| CPU (Active Kernels) | Loss | HalfDense (`W2`) | FullDense (`F=1`) | **Hybrid12 (`W3`)** | **H12 ms/MiB** | **Speedup vs Half / Full** | `xorMany` 1280B k=38 |
|---|---|---:|---:|---:|---:|---:|---:|
| **Intel Xeon E5-2697 v2** (1 vCPU, `avx128` + `avx1`) | 10% | 3,157 | 1,687 | **708** | **2.34** | **4.46× / 2.38×** | 25.9 GB/s |
| **Intel Xeon E5-2697 v2** (1 vCPU, `avx128` + `avx1`) | 20% | 8,654 | 3,519 | **880** | **2.91** | **9.83× / 4.00×** | 25.9 GB/s |
| **Intel Xeon E5-2697 v2** (1 vCPU, `avx128` + `avx1`) | 40% | 14,716 | 7,412 | **1,391** | **4.60** | **10.58× / 5.33×** | 25.9 GB/s |
| **ARMv8 Cortex-A53** (`neon` 2×4 + 4-src `veor`) | 10% | 18,672 | 9,105 | **5,088** | **16.8** | **3.67× / 1.79×** | 3.41 GB/s |
| **ARMv8 Cortex-A53** (`neon` 2×4 + 4-src `veor`) | 20% | 38,684 | 17,851 | **6,487** | **21.5** | **5.96× / 2.75×** | 3.41 GB/s |
| **ARMv8 Cortex-A53** (`neon` 2×4 + 4-src `veor`) | 40% | 89,928 | 40,450 | **10,636** | **35.2** | **8.46× / 3.80×** | 3.41 GB/s |
| **Intel Core i3-9100T** (`avx2` + `avx1`) | 20% | 2,077 | 1,064 | **296** | **0.98** | **7.02× / 3.59×** | 89.8 GB/s |
| **Intel Core i3-9100T** (`avx2` + `avx1`) | 40% | 4,775 | 2,362 | **477** | **1.58** | **10.01× / 4.95×** | 89.8 GB/s |
| **AMD EPYC 7K62** (`avx2` + `avx1`) | 20% | 1,678 | 817 | **263** | **0.87** | **6.38× / 3.11×** | 92.7 GB/s |
| **AMD EPYC 7K62** (`avx2` + `avx1`) | 40% | 3,911 | 1,816 | **427** | **1.41** | **9.16× / 4.25×** | 92.7 GB/s |
| **AMD EPYC (Zen 5)** (`gfni512` + `avx512`) | 10% | 178 | 93.0 | **50.9** | **0.17** | **3.49× / 1.83×** | **290.1 GB/s** |
| **AMD EPYC (Zen 5)** (`gfni512` + `avx512`) | 20% | 372 | 169 | **72.0** | **0.24** | **5.16× / 2.35×** | **290.1 GB/s** |
| **AMD EPYC (Zen 5)** (`gfni512` + `avx512`) | 40% | 861 | 362 | **142.8** | **0.47** | **6.02× / 2.53×** | **290.1 GB/s** |

Steady-state heap allocations per stripe:
- Encode (`N=256`, 20%/40%): `416–558 KB / 35–88 allocs` (`HalfDense`) → **`64 B / 1 alloc`** (`Hybrid12`)
- Decode (`N=256`, 20%/40%): `442–548 KB / 22–23 allocs` (`HalfDense`) → **`80 B / 1 alloc`** (`Hybrid12`)

### All-6-Kernel Single-Core Scaling on AMD EPYC (Zen 5, `GOMAXPROCS=1`)

All 6 amd64 kernels (`gfni512`, `gfni`, `avx2`, `avx128`, `ssse3`, `table`) verified bit-exact on real AVX-512 + GFNI silicon (`mulAdd4Batch` GEMM at `K=512, stride=640 B`, 1.31 MB GF(256) MAC/op):

| Kernel | `mulAdd4Batch` GEMM | vs `avx2` | `AddMul` 64 B | `AddMul` 1200 B | `Seal` K32R12 |
|---|---:|---:|---:|---:|---:|
| **`gfni512` (512-bit `VGF2P8AFFINEQB`)** | **3,007 ns (435.8 GB/s)** | **3.96×** | **3.87 ns (16.5 GB/s)** | **9.76 ns (122.9 GB/s)** | **5.80 µs (6.62 GB/s)** |
| `gfni` (256-bit `VGF2P8AFFINEQB`) | 5,538 ns (236.7 GB/s) | 2.15× | 4.33 ns (14.8 GB/s) | 11.88 ns (101.0 GB/s) | 6.74 µs (5.70 GB/s) |
| `avx2` (256-bit `VPSHUFB`) | 11,896 ns (110.2 GB/s) | 1.00× | 4.10 ns (15.6 GB/s) | 16.02 ns (74.9 GB/s) | 9.01 µs (4.26 GB/s) |
| `avx128` (128-bit VEX `VPSHUFB`) | 23,788 ns (55.1 GB/s) | 0.50× | 4.42 ns (14.5 GB/s) | 35.55 ns (33.8 GB/s) | 13.21 µs (2.91 GB/s) |
| `ssse3` (128-bit `PSHUFB`) | 25,281 ns (51.8 GB/s) | 0.47× | 4.67 ns (13.7 GB/s) | 42.83 ns (28.0 GB/s) | 13.83 µs (2.78 GB/s) |
| `table` (scalar fallback) | — | — | 30.34 ns (2.11 GB/s) | 554.6 ns (2.16 GB/s) | 173.2 µs (0.22 GB/s) |

Even against a **435.8 GB/s** 512-bit `gfni512` dense kernel, `Hybrid12` (`gfni512` 12-row precode + `xorManyAVX512` sparse XOR) still beats `FullDense` by **1.83×–2.53×** across `N=256` `10%–40%` loss while cutting heap churn by **3,000×–5,300×** (`144 B / 2 allocs` vs `427–761 KB / 27–66 allocs`).

---

## Wave 3 End-to-End Multi-Hardware Details (`1220f6a`, 110 ms RTT, 1300 B MTU)

### 1. Intel Xeon E5-2697 v2 (1 vCPU, Ivy Bridge, AVX1, no AVX2 — Default Sync N=256)

#### 3-Seed A/B Codec Progression (`sim -drop-first -queue 100ms`, medians across seeds `42, 43, 44`, 0 PTOs)

| Link | `-codec half` (F=2) | `-codec full` (F=1 dense) | **`-codec auto` (Hybrid12)** | `half → auto` Bidir IP | `half → auto` CPU/MiB |
|---|---:|---:|---:|---:|---:|
| `200M / 20%` | 177.33 Mbps (`29.6 ms/MiB`) | 171.70 Mbps (`26.6 ms/MiB`) | **183.50 Mbps (`17.6 ms/MiB`)** | 1.342 → 1.346 | **-40.3%** |
| `500M / 20%` | 210.94 Mbps (`32.8 ms/MiB`) | 371.14 Mbps (`19.0 ms/MiB`) | **417.13 Mbps (`14.2 ms/MiB`)** | 1.311 → 1.324 | **-56.6%** |
| `500M / 40%` | 110.78 Mbps (`60.0 ms/MiB`) | 213.36 Mbps (`34.7 ms/MiB`) | **402.47 Mbps (`14.5 ms/MiB`)** | 1.827 → **1.795** | **-75.8%** (**3.63×** Mbps) |

#### 1000 Mbps High-BDP (`-queue 250ms`, `-codec auto`, 1 vCPU sync) & Real OS UDP (`netem-udp`, rate-before-drop)

| Mode & Link | Goodput (Mbps) | Wire Ratio | Bidir IP | CPU (%) | ms CPU/MiB | PTOs |
|---|---:|---:|---:|---:|---:|---:|
| `sim` 1000M / 0% (`-queue 250ms`) | 768.45 | 1.037 | 1.060 | 47.6% | 5.20 | 0 |
| `sim` 1000M / 20% (`-queue 250ms`) | **728.38** | 1.345 | 1.378 | 85.7% | **9.87** | 0 |
| `sim` 1000M / 40% (`-queue 250ms`) | **716.15** | 1.720 | 1.759 | 89.9% | **10.53** | 0 |
| `udp` 100M / 20% + 16 KiB RPC (80M ceiling) | **71.69** (RPC P50 `321.8 ms`) | 1.401 | 1.447 | 56.3% | 65.84 | 0 |
| `udp` 200M / 20% (160M ceiling, `-codec auto`) | **148.10** (**92.6%** ceiling) | 1.349 | 1.386 | **65.2%** | **36.92** | 0 |
| `udp` 200M / 20% (160M ceiling, `-codec half`) | 134.33 | 1.246 | 1.282 | 90.1% | 56.25 | 0 |
| `udp` 200M / 20% GE burst (`-loss-corr 0.75`) | **110.93** | 1.384 | 1.418 | 75.1% | 56.79 | 0 |
| `udp` 500M / 20% (400M ceiling) | **272.35** | 1.288 | 1.318 | 94.2% | 29.00 | 0 |

### 2. ARMv8 Cortex-A53 (2 Cores, NEON)

| Config & Link | `-codec half` | `-codec full` | **`-codec auto` (Hybrid12)** | CPU/MiB (`auto`) | PTOs |
|---|---:|---:|---:|---:|---:|
| Default sync N=256 — `sim 100M / 20%` | 47.88 Mbps | 85.32 Mbps | **92.12 Mbps** | **66.2 ms/MiB** | 0 |
| Default sync N=256 — `sim 100M / 40%` | 23.69 Mbps | 47.14 Mbps | **91.75 Mbps** | **83.7 ms/MiB** | 0 |
| Default sync N=256 — `sim 200M / 20%` | 48.10 Mbps | 115.60 Mbps | **181.30 Mbps** (**3.77×**) | **59.7 ms/MiB** | 0 |
| Default sync N=256 — `sim 200M / 40%` | 21.31 Mbps | 51.47 Mbps | **188.13 Mbps** (**8.83×**) | **70.8 ms/MiB** | 0 |
| Tuned N=128, 2 workers — `sim 300M / 20%` | — | — | **278.92 Mbps** | **49.7 ms/MiB** | 0 |
| Tuned N=128, 2 workers — `sim 300M / 40%` | — | — | **260.26 Mbps** | **56.4 ms/MiB** | 0 |
| Default sync N=256 — `udp 100M / 20%` (80M ceiling) | — | — | **73.61 Mbps** (**92.0%** ceiling) | 166.4 ms/MiB | 0 |

### 3. AMD EPYC 7K62 (2 vCPU, AVX2) & Intel Core i3-9100T (1 vCPU, AVX2)

| Hardware & Config | Mode & Link | Goodput (Mbps) | Wire Ratio | Bidir IP | CPU (%) | ms CPU/MiB | PTOs |
|---|---|---:|---:|---:|---:|---:|---:|
| **AMD EPYC 7K62** (2 vCPU, w2) | `sim 500M / 20%` | **457.60** | 1.355 | 1.392 | 31.4% | **5.76** | 0 |
| **AMD EPYC 7K62** (2 vCPU, w2) | `sim 500M / 40%` | **439.51** | 1.875 | 1.924 | 36.0% | **6.88** | 0 |
| **AMD EPYC 7K62** (2 vCPU, w2, q250) | `sim 1000M / 20%` (`ba47bb9`) | **956.06** | 1.281 | 1.317 | 62.1% | **5.45** | 0 |
| **AMD EPYC 7K62** (2 vCPU, w2, q250) | `sim 1000M / 40%` (`ba47bb9`) | **934.20** | 1.666 | 1.711 | 72.2% | **6.49** | 0 |
| **AMD EPYC 7K62** (2 vCPU, w2, q250) | `sim 2000M / 0%` (`ba47bb9`) | **1,924.83** | 0.996 | 1.019 | 62.1% | **2.70** | 0 |
| **AMD EPYC 7K62** (2 vCPU, w2, q250) | `sim 2000M / 10%` (`ba47bb9`) | **1,887.04** | 1.158 | 1.191 | 123.2% | **5.48** | 0 |
| **AMD EPYC 7K62** (2 vCPU, w2, q250) | `sim 2000M / 20%` (`ba47bb9`) | **1,863.81** | 1.217 | 1.252 | 113.1% | **5.09** | 0 |
| **AMD EPYC 7K62** (2 vCPU, w2, q250) | `sim 2000M / 40%` (`ba47bb9`) | **1,838.99** | 1.710 | 1.758 | 139.2% | **6.35** | 0 |
| **AMD EPYC 7K62** (2 vCPU, w2) | `udp 500M / 20%` (400M cap) | **372.17** (**93.0%**) | 1.349 | 1.400 | 122.0% | 27.49 | 0 |
| **Intel Core i3-9100T** (1 vCPU, sync) | `sim 500M / 40%` | **453.53** | 1.822 | 1.867 | **29.7%** | **5.49** | 0 |
| **Intel Core i3-9100T** (1 vCPU, sync, q250) | `sim 1000M / 10%` | **934.45** | 1.069 | 1.095 | 51.3% | **4.61** | 0 |
| **Intel Core i3-9100T** (1 vCPU, w2, q250) | `sim 1000M / 40%` | **790.46** | 1.640 | 1.680 | **61.2%** | **6.50** | 0 |

### 4. AMD EPYC (Zen 5, 4 vCPU, AVX-512 + GFNI — `gfni512` + `xorManyAVX512`, `ba47bb9`)

| Mode & Link | Goodput (Mbps) | Wire Ratio | Bidir IP | CPU (%) | ms CPU/MiB | PTOs |
|---|---:|---:|---:|---:|---:|---:|
| `sim 1000M / 0%` (`w=2`, `-queue 250ms`) | **962.70** | 0.996 | 1.018 | 28.2% | **2.46** | 0 |
| `sim 1000M / 20%` (`w=2`, `-queue 250ms`) | **957.62** | 1.244 | 1.278 | 45.5% | **3.99** | 0 |
| `sim 1000M / 40%` (`w=2`, `-queue 250ms`) | **964.82** | 1.663 | 1.708 | **44.3%** | **3.85** | 0 |
| `sim 2000M / 0%` (`w=2`, `-queue 250ms`) | **1,924.45** | 0.984 | 1.006 | 43.3% | **1.89** | 0 |
| `sim 2000M / 10%` (`w=2`, `-queue 250ms`) | **1,888.42** | 1.126 | 1.161 | 64.2% | **2.85** | 0 |
| `sim 2000M / 20%` (`w=2`, `-queue 250ms`) | **1,888.80** | 1.274 | 1.314 | 67.1% | **2.98** | 0 |
| `sim 2000M / 40%` (`w=2`, `-queue 250ms`) | **1,809.23** | 1.836 | 1.890 | 95.2% | **4.41** | 0 |
| **`sim 2000M / 40%` (`w=4`, `-queue 250ms`)** | **1,971.05** | **1.692** | **1.741** | **89.0%** | **3.79** | **0** |
| `udp 200M / 20%` (160M ceiling, `b4a78a3`) | **148.33** (**92.7%**) | 1.332 | 1.373 | 44.7% | 25.26 | 0 |
| `udp 500M / 20%` (400M ceiling, `b4a78a3`) | **354.20** (**88.6%**) | 1.396 | 1.451 | 81.6% | 19.32 | 0 |

### 5. Linux `sendmmsg` UDP Batching A/B (`0829aa9`, 110 ms RTT, `-codec auto`, 0 PTOs)

| Hardware & Setup | Link | Per-Packet (`-sendmmsg=false`) | **`sendmmsg` (`-sendmmsg=true`)** | `pkts/syscall` | Delta |
|---|---|---:|---:|---:|---|
| **Intel Xeon E5-2697 v2** (1 vCPU, single-proc UDP loopback, `n=3`) | `500M / 20%` | 269.30 Mbps (`28.50 ms/MiB`, sys `15.17`) | **298.81 Mbps (`26.00 ms/MiB`, sys `13.28`)** | 51.2 | **+11.0%** goodput, **-12.5%** sys CPU (3/3 pairs) |
| **ARMv8 Cortex-A53** (2 cores, standalone TX over Wi-Fi LAN, `n=5`) | `200M / 20%` | 118.79 Mbps (`68.32 ms/MiB`, sys `39.46`) | **123.79 Mbps (`66.53 ms/MiB`, sys `40.29`)** | 47.4 | **+4.2%** goodput (4/5 pairs), user `-6.5%`, sys flat |
| **ARMv8 Cortex-A53** (2 cores, standalone TX over Wi-Fi LAN, `n=3`) | `100M / 20%` | 73.60 Mbps (`91.17 ms/MiB`, link-capped) | **74.76 Mbps (`88.80 ms/MiB`, link-capped)** | 14.0 | **-2.6%** total CPU (3/3 pairs), user `-8.9%`, sys flat |

---

## Reproducing Locally

```bash
# Run full FEC & stream test suites with race detector
go test -race -count=1 ./fec ./stream
go test -count=1 -tags=purego ./fec

# FEC microbenchmarks (HalfDense vs FullDense vs Hybrid12 + xorMany)
go test -run=^$ -bench 'Benchmark(Wave3|GEMM4|XorMany)' -benchmem -benchtime=500ms ./fec

# Compare codecs head-to-head on 500 Mbps / 20% & 40% loss (110 ms RTT)
for c in half full auto; do
  go run ./cmd/bench -mode sim -drop-first -codec "$c" -rtt 110ms -queue 100ms \
    -rate 500 -losses 0.20,0.40 -warmup 2s -dur 6s
done

# Real OS UDP sockets through netem-udp (with concurrent 16 KiB RPC probes or GE burst loss)
go run ./cmd/bench -mode udp -codec auto -rtt 110ms -queue 100ms -rate 200 -loss 0.20 -rpc
go run ./cmd/bench -mode udp -codec auto -rtt 110ms -queue 100ms -rate 200 -loss 0.20 -loss-corr 0.75

# High-BDP 1 Gbps lossy benchmark with 2 async decode workers
go run ./cmd/bench -mode sim -drop-first -codec auto -rtt 110ms -queue 250ms \
  -rate 1000 -losses 0.10,0.20,0.40 -rebuild-workers 2 -warmup 2s -dur 6s
```
