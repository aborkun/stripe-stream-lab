<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# JSONL v2 Output Schema & Pairing Contract (v2.2)

Every `relaybench -json` execution emits **strictly one line** of JSON to `stdout`, even on error or timeout. Multi-line output, missing required keys, seed mismatch, or silent zero-fill of unavailable metrics are contract violations rejected by the runner.

## 1. Record Sections

### A. Comparison Conditions (full normalized effective inputs that define `case_hash`)

| Field | Type | Description |
|---|---|---|
| `schema_version` | `int` | Always `2`. |
| `layer` | `string` | Measurement layer (`"relay-udp"` for single-process `relaybench`, distinct labels for split-process / TUN / sim layers). |
| `backend` | `string` | Impairment backend (`"netem-udp"` for user-space UDP proxy; never mixed with `"sim"` or `"tc-netem"`). |
| `workload` | `string` | One of `small_dl`, `bulk_dl`, `bulk_ul`, `bidi_bulk`, `bulk_plus_short`, `repeat_burst`, `small_then_page`, `datagram`, `handshake`. |
| `direction` | `string` | Dominant application flow direction: `"down"` (server → client), `"up"` (client → server), or `"bidir"` (`datagram`, `bidi_bulk`, `handshake`). |
| `transport` | `string` | Wire transport mode (`"udp"` for baseline runs; explicit when testing other modes). |
| `max_wire` | `int` | Requested maximum UDP wire payload in bytes (`relay.Config.MaxWire`). |
| `paths_requested` | `int` | Requested path count (`-paths`). |
| `path_mode` | `string` | Path topology: `"single"` (1 netem route), `"shared"` (1 netem instance, N routes sharing one bottleneck), or `"disjoint"` (N independent netem instances with derived seeds, paths 2..N via `Config.Also`). Multi-path runs (`path_mode != "single"` or `paths_requested > 1`) strictly require primary binding on `127.0.0.2:<srvPort>` and distinct `127.0.0.<3+i>:0` listeners with zero fallback. |
| `streams_requested` | `bool` | Whether server `Config.Streams` was enabled (`false` = negative control). |
| `no_tail_repair` | `bool` | Whether proactive stream tail repair was disabled (`-no-tail-repair`). |
| `client_fec` | `bool` | Effective client `relay.Config.FEC.Enabled` (`-fec` / `-client-fec`). On `v313+`, streaming `along` FEC (`CapAlong`) requires both `client_fec` and `server_fec` to be `true`. |
| `server_fec` | `bool` | Effective server `relay.Config.FEC.Enabled` (`-fec` / `-server-fec`). |
| `fec_harq` | `bool` | Effective `relay.Config.FEC.HARQ` (`-fec-harq`, normalized to `false` when neither side enables FEC; applies to legacy gen-16 peers and is ignored when `CapAlong` negotiates). |
| `client_reorder` | `bool` | Effective client `relay.Config.Reorder` (`-reorder` / `-client-reorder`). |
| `server_reorder` | `bool` | Effective server `relay.Config.Reorder` (`-reorder` / `-server-reorder`). |
| `client_cc` | `bool` | Effective client `relay.Config.CC` datagram pacing (`-cc` / `-client-cc`). On `v313+`, `CC=true` routes that sender's `OpenUDP` datagrams through the stream layer rather than link-level `CapDatagramPacket`. |
| `server_cc` | `bool` | Effective server `relay.Config.CC` datagram pacing (`-cc` / `-server-cc`). |
| `rate_mode` | `string` | `"shaper"` (FIFO tail-drop queue) or `"policer"` (queue-less token bucket). |
| `loss_order` | `string` | `"rate_first"` (rate cap before transit loss) or `"drop_first"` (transit loss before rate cap). |
| `up_rate_mbps` | `float64` | Explicit uplink (client → server) wire rate cap in Mbps (`0` = unlimited). |
| `down_rate_mbps` | `float64` | Explicit downlink (server → client) wire rate cap in Mbps (`0` = unlimited). |
| `up_delay_ms` | `float64` | Explicit uplink one-way base delay in ms. |
| `down_delay_ms` | `float64` | Explicit downlink one-way base delay in ms. |
| `up_jitter_ms` | `float64` | Explicit uplink uniform `+/-` jitter in ms. |
| `down_jitter_ms` | `float64` | Explicit downlink uniform `+/-` jitter in ms. |
| `up_loss_pct` | `float64` | Explicit uplink loss percentage in `[0, 100]`. |
| `down_loss_pct` | `float64` | Explicit downlink loss percentage in `[0, 100]`. |
| `up_loss_corr` | `float64` | Explicit uplink Markov loss correlation in `[0, 0.99]`. |
| `down_loss_corr` | `float64` | Explicit downlink Markov loss correlation in `[0, 0.99]`. |
| `queue_depth_ms` | `float64` | Normalized shaper queue / policer burst horizon in ms (default `80.0`). |
| `burst_bytes` | `int` | Explicit policer burst size in bytes (`0` = auto). |
| `up_mtu` | `int` | Explicit uplink blackhole max UDP payload bytes in `netem-udp` (`0` = unlimited). |
| `down_mtu` | `int` | Explicit downlink blackhole max UDP payload bytes in `netem-udp` (`0` = unlimited). |
| `path_skew` | `string` | Trimmed per-path extra one-way delay list (`""` if unused). |
| `route_skew` | `string` | Path-skew assignment mode: `"flow"` (legacy per-flow arrival index) or `"fixed"` (deterministic per-route index via `netem.Config.FixedRouteSkew`). |
| `schedule` | `string` | Trimmed timed `netem-udp` step schedule (`""` if unused). |
| `schedule_clock_anchor` | `string` | Schedule elapsed-time anchor: `""` when `schedule == ""`, `"post_handshake"` when `netem` supports `ResetScheduleClock()` (non-`handshake` workloads), or `"emulator_start"` on legacy `netem-udp` / `handshake`. |
| `target_bytes` | `int64` | Effective target application bytes (`0` for duration-driven runs or `handshake`; on byte-driven `bidi_bulk`, equals `2 * -bytes`; on `repeat_burst`/`small_then_page`, equals `(perBurst + lead_bytes) * bursts`). |
| `duration_target_s` | `float64` | Effective target transfer duration in seconds (`0` for byte-driven runs). |
| `bg_dl` | `bool` | Effective background download flag for `datagram` workload (`false` on other workloads). |
| `bg_target_bytes` | `int64` | Finite background page download size in bytes for `datagram -bg-dl -bytes N` (`0` for continuous background download or other workloads). |
| `short_bytes` | `int64` | Effective short request size in bytes for `bulk_plus_short` or `bidi_bulk` with short probes enabled (`0` otherwise). |
| `short_interval_ms` | `float64` | Effective short request scheduling interval in ms for `bulk_plus_short` or `bidi_bulk` with short probes enabled (`0` otherwise). |
| `bursts` | `int` | Effective burst count for `repeat_burst` / `small_then_page` (`0` on other workloads). |
| `burst_pause_ms` | `float64` | Effective inter-burst idle pause in ms for `repeat_burst` / `small_then_page` (`0` on other workloads). |
| `lead_bytes` | `int64` | Small lead stream payload size in bytes fired ahead of each burst page on `small_then_page` / `repeat_burst -lead-bytes` (`0` otherwise). |
| `lead_gap_ms` | `float64` | Delay in ms between lead stream request write and page stream request write (`0` when `lead_bytes == 0`). |
| `dgram_bytes` | `int` | Effective probe datagram size in bytes for `datagram` (`0` on other workloads). |
| `dgram_count` | `int` | Effective datagram count for count-driven `datagram` (`0` when duration-driven or on other workloads). |
| `dgram_interval_ms` | `float64` | Effective datagram send interval in ms for `datagram` (`0` on other workloads). |
| `dgram_class` | `string` | Probe datagram first-byte class on `datagram`: `"non-quic"` (byte 0 = `0x12`, bit 6 clear) or `"quic"` (byte 0 = `0x52`, bit 6 set); `""` on other workloads. |
| `dgram_lead_ms` | `float64` | Lead window in ms during which `datagram` probes run before starting `-bg-dl` (`0` otherwise). |
| `handshake_runs` | `int` | Number of sequential fresh client handshakes for `handshake` workload (`0` on other workloads). |
| `gomaxprocs` | `int` | Initial `runtime.GOMAXPROCS(0)` before `Client.Start()`. (Post-start drift is tracked in Section C `gomaxprocs_after_start` / `gomaxprocs_drifted`.) |
| `profile_enabled` | `bool` | `true` if `-cpuprofile` or `-memprofile` was enabled (profiled runs must not be paired against unprofiled runs). |

### B. Identity, Provenance & Status

| Field | Type | Description |
|---|---|---|
| `seed` | `int64` | Deterministic seed echoed verbatim from `-seed N`. Fixes `netem-udp` PRNG and payload patterns (not upstream explorer/CC wall-clock timers). Must match the runner's requested seed. |
| `repeat` | `int` | Repeat index (`-repeat`), allowing multiple independent attempts per `(case_hash, seed)`. |
| `arm` | `string` | Experimental arm label (`-arm`), separating the independent variable (e.g., upstream SHA or single-variable patch). |
| `upstream_sha` | `string` | Pinned upstream commit SHA injected via `-ldflags` (`"dev"` if unset). |
| `upstream_version` | `string` | Output of `version.String("relaybench")` including wire protocol, toolchain, platform, and active FEC kernel. |
| `driver_sha` | `string` | Driver commit SHA injected via `-ldflags`. |
| `driver_content_sha` | `string` | Content digest of staged `drivers/relaybench` inputs injected via `-ldflags` (`"dev"` if unset). |
| `netem_version` | `string` | Pinned `netem-udp` version/SHA injected via `-ldflags`. |
| `netem_content_sha` | `string` | Content digest of staged `netem-udp` inputs injected via `-ldflags` (`"dev"` if unset). |
| `go_version` | `string` | `runtime.Version()` used to build the binary. |
| `patch_sha` | `string` | Patch digest injected via `-ldflags` (`"none"` for unmodified upstream). |
| `build_tags` | `string` | Active Go build tags (`""` on default v312+/v313+ builds, `"tsubasa310"` on `-tags tsubasa310`, or overridden via `-ldflags`). |
| `status` | `string` | `"ok"` on full verified completion, `"error"` otherwise. |
| `fail_stage` | `string` | Empty on `"ok"`; otherwise one of `config`, `setup`, `handshake`, `capability`, `open`, `transfer`, `verify`, `datagram`, `timeout`, `output`. |
| `error` | `string` | Empty on `"ok"`; diagnostic error message on `"error"`. |
| `streams_available` | `bool` | Runtime value of `Client.StreamsAvailable()` after handshake. |
| `datagrams_available` | `bool` | Runtime value of `Client.DatagramsAvailable()` after handshake. |
| `paths_active` | `int` | Count of entries in `path_stats` with `sent_pkts > 0 \|\| recv_pkts > 0`. |
| `path_stats` | `array` | Per-path workload-window deltas from `Client.Paths()`: `[{id, sent_pkts, recv_pkts, sent_bytes, recv_bytes}]` (always `[]`, never `null`). Note: `sent_bytes` mirrors upstream `link.PathStat.Went` (peer-accounted sent bytes, not raw local socket egress), and dynamic flow IDs do not necessarily map 1:1 to physical `netem` listeners. |
| `emulator_stats` | `array` | Per-emulator workload-window ingress deltas: `[{index, up_pkts, up_bytes, down_pkts, down_bytes}]` (always `[]`, never `null`; never contains IP addresses or ports). |
| `route_stats` | `array` | Per-`(emulator, route)` workload-window ingress deltas aggregated over `netem.Stats.PerFlow`: `[{emulator, route, up_pkts, up_bytes, down_pkts, down_bytes}]` (always `[]`, never `null`; never contains IP addresses or ports). |

### C. Core & Supplementary Runtime Observations (outside `case_hash`)

| Field | Type | Description |
|---|---|---|
| `app_bytes` | `int64` | Verified application payload bytes for the primary measurement stream. In `datagram` with `bg_dl=true`, equals `bg_app_bytes` strictly (never mixed with `dgram_echo_bytes`); in pure `datagram` (`bg_dl=false`), equals `dgram_echo_bytes`; in `bidi_bulk`, equals `dl_app_bytes + ul_app_bytes` (+ verified short bytes if enabled); in `bulk_plus_short`, equals bulk + verified short stream bytes; in `bulk_ul`, equals server-verified receipt bytes; in `handshake`, `0`. |
| `bytes_verified` | `bool` | `true` only when every delivered byte (and echoed datagram magic, sequence, `[12:20]` send timestamp, and payload — or all `handshake_runs` authenticated handshakes for `handshake`) passed deterministic verification and completion bounds. |
| `handshake_ms` | `float64` | Elapsed time for `Client.Start(ctx)` in ms (median `hs_p50_ms` on `handshake`; includes handshake retries; starts after deterministic 32-byte raw PSK derivation, skipping Argon2id KDF). |
| `ttfb_ms` | `float64` | First-byte latency in ms (excludes handshake; stream timings begin after `OpenStream` returns): `small_dl`/`bulk_dl`/`bidi_bulk`/`bulk_plus_short` measure from DL request header write to first payload byte; `bulk_ul` measures to the 1-byte server ready ACK; `repeat_burst`/`small_then_page` report the first burst page's TTFB; `datagram` measures from window start `tStart` to the first verified echo. |
| `transfer_ms` | `float64` | Active transfer phase duration in ms (`bulk_ul` includes waiting for the server's final verification receipt; `repeat_burst`/`small_then_page` sum active page burst durations and exclude `burst_pause_ms`; `datagram` spans `[tStart, tEnd]`; `handshake` spans the sequential handshake loop). |
| `duration_s` | `float64` | `transfer_ms / 1000`. |
| `goodput_mbps` | `float64` | `app_bytes * 8 / (duration_s * 1e6)` (`0` when `duration_s == 0` or `app_bytes == 0`). In legacy continuous `datagram -bg-dl`, matches `bg_goodput_mbps`; in `bidi_bulk`, reflects combined verified bidirectional rate while `dl_goodput_mbps`/`ul_goodput_mbps` report per-direction rates. |
| `link_up_pkts` / `link_up_bytes` | `uint64` | Workload-window delta of emulator uplink ingress packets / UDP payload bytes (`Up.RxPkts`, `Up.RxBytes`). |
| `link_down_pkts` / `link_down_bytes` | `uint64` | Workload-window delta of emulator downlink ingress packets / UDP payload bytes (`Down.RxPkts`, `Down.RxBytes`). |
| `wire_overhead_ipv4` | `float64` | Bidirectional IPv4+UDP ingress model ratio: `((link_up_bytes + 28*link_up_pkts) + (link_down_bytes + 28*link_down_pkts)) / app_bytes` (`0` if `app_bytes == 0`). Pre-ingress socket drops are tracked separately in `sock_drop_*`. |
| `loss_drop_up` / `loss_drop_down` | `uint64` | Markov/i.i.d. loss drops by direction. |
| `queue_drop_up` / `queue_drop_down` | `uint64` | Shaper queue, policer token, or internal pipe drops by direction. |
| `mtu_drop_up` / `mtu_drop_down` | `uint64` | Blackhole MTU drops (`DirStats.MTUDrops`) by direction when `-up-mtu`/`-down-mtu` or scheduled `up-mtu=`/`down-mtu=` is active (`0` on legacy `netem-udp`). |
| `sock_drop_up` / `sock_drop_down` | `uint64` | Emulator socket-level drop counters by direction. |
| `user_cpu_ms_per_mib` / `sys_cpu_ms_per_mib` | `float64 \| null` | Process user / system CPU time (ms) per MiB of verified `app_bytes` across the workload window (`null` if unsupported on platform or `app_bytes == 0`). |
| `cpu_scope` | `string` | `"single_proc_with_netem"` (single process includes client, server, and netem; never compare directly against split-process per-role CPU). |
| `effective_max_wire` | `int` | Supplementary: runtime `Client.Stats().MaxWire` (`link.Params().MaxWire`) observed at end of run (falls back to `max_wire` if 0; reflects client link parameter, not server egress PMTU). |
| `client_min_rtt_ms` | `float64 \| null` | Supplementary: runtime `Client.Stats().MinRTT` in ms (`null` if no RTT sample observed). |
| `gomaxprocs_after_start` | `int \| null` | `runtime.GOMAXPROCS(0)` measured immediately after `Client.Start()` (`null` if failed before handshake). Exposes v313's `relay/listen_linux.go:readInTime()` `1 -> 2` lift on low-`rmem` Linux hosts. |
| `gomaxprocs_drifted` | `bool` | `true` iff `gomaxprocs_after_start != nil && *gomaxprocs_after_start != gomaxprocs`. |
| `client_so_rcvbuf_bytes` | `int \| null` | Kernel `SO_RCVBUF` size observed on a fresh UDP socket using upstream's buffer sizing probe (`null` if unavailable on OS). On Linux without `CAP_NET_ADMIN`, `< 2097152` triggers v313 `readInTime`. |
| `pq_secured` | `bool \| null` | Runtime `Client.Stats().Secured` (`true` once post-quantum session keys are active; on `handshake`, `true` iff `pq_secured_ok == handshake_runs`; `null` if failed before handshake). Note: confirms PQ keys are active at observation time, not whether they completed in the first RTT vs asynchronously. |
| `fec_delivered` | `uint64 \| null` | Workload-window delta of `Client.Stats().Delivered` (link-layer datagrams handed up; `null` if failed before handshake). |
| `fec_recovered` | `uint64 \| null` | Workload-window delta of `Client.Stats().Recovered` (link-layer datagrams reconstructed by FEC/Along; `null` if failed before handshake). |

### D. Optional Workload Metrics (MUST be `null` when unused — NEVER `0`)

| Field | Type | Active Workload & Semantics |
|---|---|---|
| `dl_app_bytes` / `ul_app_bytes` | `int64 \| null` | `bidi_bulk`: verified download and upload stream payload bytes respectively. |
| `dl_goodput_mbps` / `ul_goodput_mbps` | `float64 \| null` | `bidi_bulk`: independent download and upload goodput in Mbps computed over each stream's own transfer duration. |
| `short_scheduled` | `int \| null` | `bulk_plus_short` (and `bidi_bulk` when `short_bytes > 0`): total short requests scheduled in `[tStart, tEnd - margin)`. Invariant: `short_scheduled == short_started + short_skipped`. |
| `short_started` | `int \| null` | Started short requests. Invariant: `short_started == short_ok + short_failed`. |
| `short_total` | `int \| null` | Compatibility alias equal to `short_started`. |
| `short_ok` | `int \| null` | Started short requests that completed and passed full byte verification. |
| `short_skipped` | `int \| null` | Scheduled short requests skipped because all concurrency slots were busy. |
| `short_failed` | `int \| null` | Started short requests that failed (any non-zero value marks the run `status="error"`). |
| `short_p50_ms` / `short_p99_ms` | `float64 \| null` | Nearest-rank 50th / 99th percentile completed short-request duration (including EOF wait). |
| `page_body_ms` | `float64 \| null` | `small_then_page` / `repeat_burst -lead-bytes`: median `page_transfer - page_ttfb` in ms across bursts, isolating post-TTFB body delivery behind an in-flight `< MSS` lead packet. |
| `dgram_sent` / `dgram_recv` | `int \| null` | `datagram`: probe datagrams sent during the probe window / unique verified echoed datagrams received before the bounded drain cutoff. |
| `dgram_loss_pct` | `float64 \| null` | `datagram` (when `dgram_sent > 0`): `100 * (dgram_sent - dgram_recv) / dgram_sent`; combines local `tooLong()` drops, bidirectional wire loss, queue drops, and echoes arriving after drain cutoff. |
| `dgram_p95_ms` / `dgram_p99_ms` / `dgram_p999_ms` | `float64 \| null` | `datagram` (when `dgram_recv > 0`): nearest-rank 95th / 99th / 99.9th percentile round-trip echo latency in ms. |
| `dgram_echo_bytes` | `int64 \| null` | `datagram`: `dgram_recv * dgram_bytes` verified echoed payload bytes. |
| `bg_app_bytes` | `int64 \| null` | `datagram -bg-dl`: verified background download bytes delivered inside the measurement window (must be `> 0` for `status="ok"`). |
| `bg_goodput_mbps` | `float64 \| null` | `datagram -bg-dl`: `bg_app_bytes * 8 / (bg_transfer_ms * 1e3)`. |
| `bg_ttfb_ms` | `float64 \| null` | `datagram -bg-dl`: time in ms from background download request write to first received payload byte. |
| `bg_transfer_ms` | `float64 \| null` | `datagram -bg-dl`: active background download duration in ms (exact page completion time when `bg_target_bytes > 0`; active window span when continuous). |
| `hs_p50_ms` / `hs_p95_ms` / `hs_max_ms` | `float64 \| null` | `handshake`: nearest-rank 50th / 95th / 100th percentile `Client.Start()` duration across completed runs. |
| `hs_ok` | `int \| null` | `handshake`: count of sequential handshakes that succeeded out of `handshake_runs`. |
| `pq_secured_ok` | `int \| null` | `handshake`: count of completed handshakes where `Client.Stats().Secured == true` immediately on `Client.Start()` return. |

## 2. Pairing Key & `case_hash` Computation

Paired A/B analysis groups rows strictly by the 4-tuple:

```text
(host, case_hash, seed, repeat)
```

where:
- `host` is attached by the outer orchestrator (not emitted by `relaybench` itself).
- `arm` (along with `upstream_sha`, `patch_sha`, `upstream_version`, `build_tags`) holds the **controlled experimental variable** and is excluded from `case_hash`.
- `case_hash` is the first 12 lowercase hex characters of the SHA-256 digest over a canonical sorted-key JSON object (UTF-8, `separators=(",",":")`, no extra whitespace, whole-number floats normalized to ints) containing `"_case_hash_schema": "v2.2"` together with **all 56** normalized **Comparison Conditions** emitted directly by the driver:

```json
[
  "schema_version", "layer", "backend", "workload", "direction", "transport",
  "max_wire", "paths_requested", "path_mode", "streams_requested", "no_tail_repair",
  "client_fec", "server_fec", "fec_harq",
  "client_reorder", "server_reorder", "client_cc", "server_cc",
  "rate_mode", "loss_order", "up_rate_mbps", "down_rate_mbps",
  "up_delay_ms", "down_delay_ms", "up_jitter_ms", "down_jitter_ms",
  "up_loss_pct", "down_loss_pct", "up_loss_corr", "down_loss_corr",
  "queue_depth_ms", "burst_bytes", "up_mtu", "down_mtu",
  "path_skew", "route_skew", "schedule", "schedule_clock_anchor",
  "target_bytes", "duration_target_s",
  "bg_dl", "bg_target_bytes", "short_bytes", "short_interval_ms",
  "bursts", "burst_pause_ms", "lead_bytes", "lead_gap_ms",
  "dgram_bytes", "dgram_count", "dgram_interval_ms", "dgram_class", "dgram_lead_ms",
  "handshake_runs",
  "gomaxprocs", "profile_enabled"
]
```

*(Historical v2.0 22-field records omit `"_case_hash_schema"`, and historical v2.1 39-field records use `"_case_hash_schema": "v2.1"`. Orchestrators MUST isolate v2.0, v2.1, and v2.2 namespaces and reject any record missing required comparison conditions rather than backfilling defaults or silently pairing across schema versions.)*

Default comparisons only pair rows with identical `layer`, `backend`, `gomaxprocs`, and `profile_enabled`. Cross-layer runs are retained side-by-side for attribution only. Re-ingested JSONL records MUST recompute `case_hash` from the echoed comparison fields and reject mismatches rather than trusting a stored hash blindly.

## 3. Ingestion & Failure Rejection Rules

A runner or aggregator ingesting JSONL v2 records MUST enforce:

1. **Strict single-line framing**: stdout must contain exactly one JSON object with unique keys and finite numeric values (no multi-line objects, no JSON arrays, no `NaN`/`Infinity`, no interleaved log text). Reject empty output or multi-line stdout.
2. **Verbatim integer `seed` echo**: `record["seed"]` must be an exact `int64` equal to the runner's requested `-seed N` (never parse via float or overwrite the driver's reported seed).
3. **No duplicate key overwrite**: two rows sharing `(host, case_hash, seed, repeat, arm)` in the same run file are a hard rejection error, not a silent last-write-wins overwrite.
4. **No silent zero-fill**: missing required keys are rejected; `null` optional or unavailable fields (`dl_*`, `ul_*`, `short_*`, `page_body_ms`, `dgram_*`, `bg_*`, `hs_*`, `pq_secured_ok`, `user_cpu_ms_per_mib`, `sys_cpu_ms_per_mib`, `client_min_rtt_ms`, `gomaxprocs_after_start`, `client_so_rcvbuf_bytes`, `pq_secured`, `fec_delivered`, `fec_recovered`) remain `null` and are excluded from quantiles rather than coerced to `0`.
5. **Preserve failed rows**: rows with non-zero exit code, `status != "ok"`, or `bytes_verified == false` MUST be kept in raw JSONL with their `fail_stage` and `error` intact, counted in failure/unpaired totals, and excluded from paired throughput/latency medians.
6. **Negative-control integrity**: when `streams_requested == false`, any row reporting `status == "ok"` or `streams_available == true` is a hard protocol-regression failure.
7. **Capability honesty**: `streams_available == true` does not prove multi-path aggregation, `CapAlong` negotiation, or 1-RTT PQ completion; multi-path claims require verifying `paths_active >= 2` together with workload-window `emulator_stats`, `route_stats`, and `path_stats` deltas.

## 4. `v313` Comparability Pitfalls Guarded by Schema v2.2

Four behavioral shifts introduced in upstream `v313.05..v313.43` can silently invalidate cross-version (`v312` vs `v313`) or single-variable A/B runs unless controlled explicitly:

1. **UDP datagram path split (`CapDatagramPacket` + `CapAlong` requires `-fec`)**:
   - In `v313+`, `OpenUDP` datagrams bypass the stream layer and travel directly over `Link.Encode` (`cc.Unsaid`) whenever both peers announce `CapDatagramPacket` and the sender has `Config.CC == false`.
   - Streaming FEC (`along.go`, `CapAlong`) **only activates when `Config.FEC.Enabled == true` on both ends**. Leaving `-fec=false` causes `v313` `OpenUDP` traffic to experience unrecovered wire loss, whereas `v312` carried datagrams through stream packets. Always make `-fec` / `-client-fec` / `-server-fec` and `-cc` / `-client-cc` / `-server-cc` explicit in `datagram` A/B runs and inspect `fec_delivered` / `fec_recovered`.
2. **QUIC Fixed Bit (`0x40`) silent `tooLong()` drop (`-dgram-class`)**:
   - In `v313+`, `relay/streams.go:tooLong()` silently drops any `OpenUDP` payload with `len(p) > 1200 && p[0]&0x40 != 0 && !l.Whole(len(p)+28)` while returning `nil` from `SendDatagram()`.
   - ASCII `'R'` (`0x52`, from legacy `"RBDG"` magic) has bit 6 (`0x40`) set, causing accidental silent drops on `>1200 B` probe datagrams. `relaybench` v2.1 defaults to `-dgram-class non-quic` (`0x12424447`, bit 6 clear) and exposes `-dgram-class quic` (`0x52424447`, bit 6 set) for explicit QUIC MTU testing.
3. **Low-`rmem` Linux `GOMAXPROCS` `1 -> 2` lift (`readInTime`)**:
   - On Linux hosts where `SO_RCVBUF < 2 MiB` (e.g., default unprivileged `net.core.rmem_max = 212992`), `v313`'s `relay/listen_linux.go:readInTime()` calls `runtime.GOMAXPROCS(2)` inside `Client.Start()` whenever `GOMAXPROCS == 1`.
   - In single-process `relaybench`, that lifts client, server, and `netem-udp` together from 1 P to 2 Ps on `v313` while `v312` stays at 1 P. Schema v2.2 records `gomaxprocs_after_start`, `gomaxprocs_drifted`, and `client_so_rcvbuf_bytes` so orchestrators can flag drift immediately (and use `taskset` or split-process runs when strict 1-core isolation is required).
4. **Multi-port handshake flow skew & pre-handshake schedule clock**:
   - `v313` opens up to 4–8 handshake flows (`askports`) even with `-paths 1`, shifting flow-arrival-indexed `path-skew`, and variable handshake duration shifts schedules timed from `netem.Start`.
   - Schema v2.2 adds `-route-skew fixed` (`netem.Config.FixedRouteSkew`) and post-handshake `ResetScheduleClock()` (`schedule_clock_anchor == "post_handshake"`), failing closed (`fail_stage="capability"`) if `-up-mtu`/`-down-mtu` or `-route-skew fixed` is requested against an older `netem-udp` build.
