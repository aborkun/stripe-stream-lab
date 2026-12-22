// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveDirectionsAsymmetric(t *testing.T) {
	// Symmetric default when rev overrides unset.
	symOpts := benchOpts{
		rtt:      100 * time.Millisecond,
		queue:    80 * time.Millisecond,
		revLoss:  -1,
		revRate:  0,
		revQueue: 0,
	}
	fwd, rev := resolveDirections(symOpts, 200, 0.20)
	if fwd.rateMbps != 200 || rev.rateMbps != 200 {
		t.Fatalf("symmetric rates: fwd=%v rev=%v", fwd.rateMbps, rev.rateMbps)
	}
	if fwd.loss != 0.20 || rev.loss != 0.20 {
		t.Fatalf("symmetric loss: fwd=%v rev=%v", fwd.loss, rev.loss)
	}
	if fwd.delay != 50*time.Millisecond || rev.delay != 50*time.Millisecond {
		t.Fatalf("symmetric delay: fwd=%v rev=%v", fwd.delay, rev.delay)
	}
	if fwd.queue != 80*time.Millisecond || rev.queue != 80*time.Millisecond {
		t.Fatalf("symmetric queue: fwd=%v rev=%v", fwd.queue, rev.queue)
	}

	// Asymmetric: 500M/50M, 70% fwd / explicit 0% rev, +80ms reverse delay, 30ms rev queue.
	asymOpts := benchOpts{
		rtt:         100 * time.Millisecond,
		queue:       80 * time.Millisecond,
		revRate:     50,
		revLoss:     0, // explicit zero must NOT inherit forward 0.70
		revRTTExtra: 80 * time.Millisecond,
		revQueue:    30 * time.Millisecond,
	}
	fwd, rev = resolveDirections(asymOpts, 500, 0.70)
	if fwd.rateMbps != 500 || rev.rateMbps != 50 {
		t.Fatalf("asymmetric rates: fwd=%v rev=%v", fwd.rateMbps, rev.rateMbps)
	}
	if fwd.loss != 0.70 || rev.loss != 0 {
		t.Fatalf("asymmetric loss: fwd=%v rev=%v (want 0.70 / 0)", fwd.loss, rev.loss)
	}
	if fwd.delay != 50*time.Millisecond || rev.delay != 130*time.Millisecond {
		t.Fatalf("asymmetric delay: fwd=%v rev=%v (want 50ms / 130ms)", fwd.delay, rev.delay)
	}
	if fwd.queue != 80*time.Millisecond || rev.queue != 30*time.Millisecond {
		t.Fatalf("asymmetric queue: fwd=%v rev=%v (want 80ms / 30ms)", fwd.queue, rev.queue)
	}
}

func TestSimLinkPolicerBurst(t *testing.T) {
	// Policer with 1 Mbps rate (125 B/ms) and 5000-byte burst: sending 20 x 1000B (+28B hdr = 1028B)
	// back-to-back must admit ~4 packets from the burst and drop the rest without queuing delay.
	var delivered atomic.Int64
	l := newSimLink(simLinkCfg{
		rateMbps:   1,
		delay:      5 * time.Millisecond,
		loss:       0,
		rateMode:   "policer",
		burstBytes: 5000,
		seed:       42,
	})
	l.deliver = func([]byte) { delivered.Add(1) }
	defer l.close()

	pkt := make([]byte, 1000)
	for range 20 {
		_ = l.send(pkt)
	}
	time.Sleep(30 * time.Millisecond)
	got := delivered.Load()
	if got < 4 || got > 5 {
		t.Fatalf("policer burst delivered %d/20 packets, want 4..5 (5000B / 1028B)", got)
	}
}

func TestSimBidirAsymmetricRun(t *testing.T) {
	opts := benchOpts{
		mode:        "sim",
		rateMode:    "fifo",
		codec:       "auto",
		rtt:         40 * time.Millisecond,
		queue:       60 * time.Millisecond,
		bidir:       true,
		revRate:     100,
		revLoss:     0.05,
		revRTTExtra: 40 * time.Millisecond,
		streams:     1,
		tailRepair:  true,
		fwdOWD:      true,
		mtu:         1300,
		warmup:      300 * time.Millisecond,
		dur:         600 * time.Millisecond,
	}
	res, err := runCase(opts, 100, 0.10, 42)
	if err != nil {
		t.Fatalf("runCase bidir: %v", err)
	}
	if res.GoodputMbps <= 0 {
		t.Fatalf("expected positive forward goodput, got %.2f Mbps", res.GoodputMbps)
	}
	if res.RevGoodputMbps == nil || *res.RevGoodputMbps <= 0 {
		t.Fatalf("expected positive reverse goodput, got %v", res.RevGoodputMbps)
	}
	if res.RevLossPct == nil || *res.RevLossPct != 5.0 {
		t.Fatalf("expected RevLossPct=5.0, got %v", res.RevLossPct)
	}
	if res.RevRTTExtraMs != 40.0 {
		t.Fatalf("expected RevRTTExtraMs=40.0, got %v", res.RevRTTExtraMs)
	}
	if !res.RecvClockOWD || !res.UseFwdOWD || res.FwdQueueSamples == 0 || res.RecvRateMbps <= 0 {
		t.Fatalf("expected fwd-owd telemetry populated: recvClock=%v useFwd=%v samples=%d recvRate=%.2f",
			res.RecvClockOWD, res.UseFwdOWD, res.FwdQueueSamples, res.RecvRateMbps)
	}
}
