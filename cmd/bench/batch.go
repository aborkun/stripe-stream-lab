// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import "sync/atomic"

type batchCounters struct {
	BatchCalls    atomic.Int64
	BatchSyscalls atomic.Int64
	BatchPkts     atomic.Int64
	ShortWrites   atomic.Int64
	GSOBatches    atomic.Int64
	GSOPkts       atomic.Int64
	GSOFallbacks  atomic.Int64
}

type batchStats struct {
	BatchCalls    int64
	BatchSyscalls int64
	BatchPkts     int64
	ShortWrites   int64
	GSOBatches    int64
	GSOPkts       int64
	GSOFallbacks  int64
}

func (b *batchCounters) snap() batchStats {
	if b == nil {
		return batchStats{}
	}
	return batchStats{
		BatchCalls:    b.BatchCalls.Load(),
		BatchSyscalls: b.BatchSyscalls.Load(),
		BatchPkts:     b.BatchPkts.Load(),
		ShortWrites:   b.ShortWrites.Load(),
		GSOBatches:    b.GSOBatches.Load(),
		GSOPkts:       b.GSOPkts.Load(),
		GSOFallbacks:  b.GSOFallbacks.Load(),
	}
}
