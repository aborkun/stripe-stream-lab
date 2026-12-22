// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package benchio provides shared UDP batching (Linux sendmmsg and UDP_SEGMENT
// GSO), process CPU accounting, and OS network/CPU telemetry for benchmark tools.
package benchio

import "sync/atomic"

// BatchCounters holds atomic counters for batched UDP socket transmission.
type BatchCounters struct {
	BatchCalls    atomic.Int64
	BatchSyscalls atomic.Int64
	BatchPkts     atomic.Int64
	ShortWrites   atomic.Int64
	GSOBatches    atomic.Int64
	GSOPkts       atomic.Int64
	GSOFallbacks  atomic.Int64
}

// BatchStats is a point-in-time snapshot of BatchCounters.
type BatchStats struct {
	BatchCalls    int64
	BatchSyscalls int64
	BatchPkts     int64
	ShortWrites   int64
	GSOBatches    int64
	GSOPkts       int64
	GSOFallbacks  int64
}

// Snap returns a consistent snapshot of the current counter values.
func (b *BatchCounters) Snap() BatchStats {
	if b == nil {
		return BatchStats{}
	}
	return BatchStats{
		BatchCalls:    b.BatchCalls.Load(),
		BatchSyscalls: b.BatchSyscalls.Load(),
		BatchPkts:     b.BatchPkts.Load(),
		ShortWrites:   b.ShortWrites.Load(),
		GSOBatches:    b.GSOBatches.Load(),
		GSOPkts:       b.GSOPkts.Load(),
		GSOFallbacks:  b.GSOFallbacks.Load(),
	}
}

// DiffBatch returns end - start for interval counters while preserving
// end.GSOFallbacks cumulatively so a warmup-time GSO disable is never hidden.
func DiffBatch(start, end BatchStats) BatchStats {
	return BatchStats{
		BatchCalls:    end.BatchCalls - start.BatchCalls,
		BatchSyscalls: end.BatchSyscalls - start.BatchSyscalls,
		BatchPkts:     end.BatchPkts - start.BatchPkts,
		ShortWrites:   end.ShortWrites - start.ShortWrites,
		GSOBatches:    end.GSOBatches - start.GSOBatches,
		GSOPkts:       end.GSOPkts - start.GSOPkts,
		GSOFallbacks:  end.GSOFallbacks,
	}
}
