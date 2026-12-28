<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->
<!-- Required Notice: Copyright 2026 AFK-in-RL (https://github.com/AFK-in-RL) -->

# Scenario Manifests & Schema

This directory holds versioned scenario manifests (pure JSON files for testbed runners) and the canonical JSONL v2 schema specification (`schema_v2.md`).

All files in this directory are licensed under the repository's `LICENSE` (`PolyForm-Noncommercial-1.0.0`); see `../NOTICE` for upstream attribution.

## Files

- `schema_v2.md` — Canonical single-line JSONL v2 (v2.2) contract emitted by `drivers/relaybench`, including all 56 normalized `case_hash` comparison fields, metric definitions, strict ingestion/rejection rules, and `v313` comparability pitfalls.
- `v312_regression.json` — Historical `v312` single-path and multipath (`disjoint` / `shared`) regression scenarios (preserved verbatim for cross-generation replay).
- `v312_weak_cpu.json` — Historical `v312` lighter-rate subset for low-power ARM64 / single-core CPUs.
- `v313_screen_vps.json` — Tier 1 fast pre-screen `v313` VPS manifest (`3s` bulk, `bidi_bulk`, `small_then_page`, `datagram -fec -dgram-lead`, `handshake`, `mp_disjoint -route-skew fixed`, and `short_mtu`).
- `v313_final_vps.json` — Tier 2 final signoff `v313` VPS manifest (`6–10s` bulk, asymmetric `bidi_bulk`, `beside` call+page, `datagram` FEC vs CC split, clean & lossy `handshake`, fixed-route multipath, static & mid-run MTU drops, and 60% loss cold start).
- `v313_weak_cpu.json` — `v313` subset sized for low-power ARM64 / single-core CPUs (40–100 Mbps).
- `v313_cc_matrix.json` — Dedicated `v313` congestion-control evaluation matrix covering simultaneous bidi upload+download, unpaced datagrams beside pages (`beside`), static and mid-run short-MTU discovery (`reach`), burst-behind-small-packet `haste` (`small_then_page`), and Startup bounded-buffer guardrails.
