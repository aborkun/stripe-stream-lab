<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->
<!-- Required Notice: Copyright 2026 AFK-in-RL (https://github.com/AFK-in-RL) -->

# Scenario Manifests & Schema

This directory holds versioned scenario manifests (pure JSON files for testbed runners) and the canonical JSONL v2 schema specification (`schema_v2.md`).

All files in this directory are licensed under the repository's `LICENSE` (`PolyForm-Noncommercial-1.0.0`); see `../NOTICE` for upstream attribution.

## Files

- `schema_v2.md` — Canonical single-line JSONL v2 contract emitted by `drivers/relaybench`, including all 39 normalized `case_hash` comparison fields, metric definitions, and strict ingestion/rejection rules.
- `v312_regression.json` — Standard single-path and multipath (`disjoint` / `shared`) regression scenarios covering clean short transfer, lossy bulk download, concurrent short requests (`bulk_plus_short`), same-session repeat bursts (`repeat_burst`), stream UDP datagrams (`datagram -bg-dl`), asymmetric delay, and 60% loss cold start.
- `v312_weak_cpu.json` — Lighter-rate subset sized for low-power ARM64 / single-core CPUs.
