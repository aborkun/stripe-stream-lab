// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && (amd64 || arm64)

package benchio

import (
	"bytes"
	"encoding/binary"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func makeSizedBatch(sizes []int, baseSeq uint32) [][]byte {
	ps := make([][]byte, len(sizes))
	for i, sz := range sizes {
		b := make([]byte, sz)
		if sz >= 8 {
			binary.BigEndian.PutUint32(b[0:4], baseSeq+uint32(i))
			binary.BigEndian.PutUint32(b[4:8], uint32(sz))
			for j := 8; j < sz; j++ {
				b[j] = byte((int(baseSeq) + i*7 + j*13) & 0xff)
			}
		}
		ps[i] = b
	}
	return ps
}

func makeUniformSizes(n, sz int) []int {
	s := make([]int, n)
	for i := range s {
		s[i] = sz
	}
	return s
}

func openUDPLoopbackPair(t *testing.T, connected bool) (tx, rx *net.UDPConn, peer *net.UDPAddr) {
	t.Helper()
	rx, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen rx: %v", err)
	}
	_ = rx.SetReadBuffer(4 << 20)
	rxAddr := rx.LocalAddr().(*net.UDPAddr)

	if connected {
		tx, err = net.DialUDP("udp4", nil, rxAddr)
	} else {
		tx, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		peer = rxAddr
	}
	if err != nil {
		_ = rx.Close()
		t.Fatalf("open tx: %v", err)
	}
	_ = tx.SetWriteBuffer(4 << 20)
	return tx, rx, peer
}

func verifyPacketsDelivered(t *testing.T, rx *net.UDPConn, expected [][]byte, sendFn func() error) {
	t.Helper()
	got := make([][]byte, 0, len(expected))
	readErr := make(chan error, 1)
	go func() {
		_ = rx.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 4096)
		for len(got) < len(expected) {
			n, err := rx.Read(buf)
			if err != nil {
				readErr <- err
				return
			}
			got = append(got, append([]byte(nil), buf[:n]...))
		}
		readErr <- nil
	}()

	if err := sendFn(); err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if err := <-readErr; err != nil {
		t.Fatalf("read failed after %d/%d pkts: %v", len(got), len(expected), err)
	}

	wantBySeq := make(map[uint32][]byte, len(expected))
	for _, want := range expected {
		wantBySeq[binary.BigEndian.Uint32(want[0:4])] = want
	}
	seen := make(map[uint32]bool, len(expected))
	for i, pkt := range got {
		if len(pkt) < 8 {
			t.Fatalf("pkt %d truncated: len=%d", i, len(pkt))
		}
		gotSeq := binary.BigEndian.Uint32(pkt[0:4])
		want, ok := wantBySeq[gotSeq]
		if !ok {
			t.Fatalf("pkt %d unexpected seq=%d", i, gotSeq)
		}
		if seen[gotSeq] {
			t.Fatalf("pkt %d duplicate seq=%d", i, gotSeq)
		}
		if !bytes.Equal(pkt, want) {
			t.Fatalf("pkt seq=%d payload mismatch: got len=%d want len=%d", gotSeq, len(pkt), len(want))
		}
		seen[gotSeq] = true
	}
	if len(seen) != len(expected) {
		t.Fatalf("unique packets delivered=%d want %d", len(seen), len(expected))
	}
}

func runGSODeliveryCheck(t *testing.T, connected bool) {
	t.Helper()
	tx, rx, peer := openUDPLoopbackPair(t, connected)
	defer rx.Close()
	defer tx.Close()

	var counts BatchCounters
	sender, err := NewGSOSender(tx, nil, &counts)
	if err != nil {
		t.Fatalf("NewGSOSender: %v", err)
	}

	// 1. 50 x 1300B -> 2 GSO runs (44 + 6)
	b1 := makeSizedBatch(makeUniformSizes(50, 1300), 1)
	// 2. 10 x 1300B + 1 x 417B -> 1 GSO run (11 segs with shorter tail)
	b2Sizes := append(makeUniformSizes(10, 1300), 417)
	b2 := makeSizedBatch(b2Sizes, 100)
	// 3. Mixed lengths -> 3 GSO runs: [1300,1300,500], [1300,1300,1300], [1400,1400]
	b3 := makeSizedBatch([]int{1300, 1300, 500, 1300, 1300, 1300, 1400, 1400}, 200)
	// 4. Heterogeneous ascending + GSO with shorter tail + trailing singleton:
	//    [100, 200, 300] (1 sendmmsg), [1300, 1300, 600] (1 GSO), [700] (1 sendmmsg)
	b4 := makeSizedBatch([]int{100, 200, 300, 1300, 1300, 600, 700}, 300)
	// 5. Max standard-MTU segSize (1472B x 50): splits at maxGSOSegs=44 (64768B <= 65507) + 6 segs.
	b5 := makeSizedBatch(makeUniformSizes(50, 1472), 400)

	batches := [][][]byte{b1, b2, b3, b4, b5}
	var expected [][]byte
	for _, b := range batches {
		expected = append(expected, b...)
	}

	verifyPacketsDelivered(t, rx, expected, func() error {
		for _, b := range batches {
			if err := sender.SendBatch(b, peer); err != nil {
				return err
			}
		}
		return nil
	})

	st := counts.Snap()
	if st.GSOFallbacks != 0 {
		t.Fatalf("connected=%v unexpected GSOFallbacks=%d (does loopback support UDP_SEGMENT?)", connected, st.GSOFallbacks)
	}
	if st.BatchCalls != 5 {
		t.Fatalf("BatchCalls=%d want 5", st.BatchCalls)
	}
	if st.BatchPkts != int64(len(expected)) {
		t.Fatalf("BatchPkts=%d want %d", st.BatchPkts, len(expected))
	}
	// Expected GSO batches: 2 (b1) + 1 (b2) + 3 (b3) + 1 (b4) + 2 (b5: 44+6) = 9
	if st.GSOBatches != 9 {
		t.Fatalf("GSOBatches=%d want 9", st.GSOBatches)
	}
	// Expected GSO pkts: 50 + 11 + 8 + 3 + 50 = 122
	if st.GSOPkts != 122 {
		t.Fatalf("GSOPkts=%d want 122", st.GSOPkts)
	}
	// Expected syscalls: 9 GSO + 2 sendmmsg (for [100,200,300] and [700]) = 11
	if st.BatchSyscalls != 11 {
		t.Fatalf("BatchSyscalls=%d want 11", st.BatchSyscalls)
	}

	// Steady-state 0 allocs/batch check (16 x 1300B + 1 x 512B).
	steady := makeSizedBatch(append(makeUniformSizes(16, 1300), 512), 9000)
	buf := make([]byte, 4096)
	allocs := testing.AllocsPerRun(50, func() {
		if err := sender.SendBatch(steady, peer); err != nil {
			t.Fatalf("alloc test SendBatch: %v", err)
		}
		for range steady {
			_, _ = rx.Read(buf)
		}
	})
	if allocs != 0 {
		t.Fatalf("connected=%v GSO SendBatch allocs/run = %.1f, want 0", connected, allocs)
	}
}

func TestGSOConnectedClient(t *testing.T) {
	runGSODeliveryCheck(t, true)
}

func TestGSOUnconnectedServer(t *testing.T) {
	runGSODeliveryCheck(t, false)
}

func TestGSOFallbackZeroLoss(t *testing.T) {
	fallbackErrs := []struct {
		name string
		err  error
	}{
		{"EIO", unix.EIO},
		{"EINVAL", unix.EINVAL},
		{"ENOPROTOOPT", unix.ENOPROTOOPT},
		{"EMSGSIZE", unix.EMSGSIZE},
		{"EPERM", unix.EPERM},
	}
	for _, tc := range fallbackErrs {
		t.Run(tc.name, func(t *testing.T) {
			tx, rx, peer := openUDPLoopbackPair(t, false)
			defer rx.Close()
			defer tx.Close()

			var counts BatchCounters
			sender, err := NewGSOSender(tx, nil, &counts)
			if err != nil {
				t.Fatalf("NewGSOSender: %v", err)
			}

			// Allow first GSO run (44 pkts) to succeed, then fail the second run (6 pkts)
			// inside the SAME 50-pkt batch to verify mid-batch zero-loss fallback.
			var calls atomic.Int32
			sender.sendMsgFn = func(fd int, p, oob []byte, to unix.Sockaddr, flags int) (int, error) {
				if calls.Add(1) == 2 {
					return 0, tc.err
				}
				return unix.SendmsgN(fd, p, oob, to, flags)
			}

			b1 := makeSizedBatch(makeUniformSizes(50, 1300), 1)
			b2 := makeSizedBatch(append(makeUniformSizes(10, 1300), 417), 100)
			expected := append(append([][]byte(nil), b1...), b2...)

			verifyPacketsDelivered(t, rx, expected, func() error {
				if err := sender.SendBatch(b1, peer); err != nil {
					return err
				}
				return sender.SendBatch(b2, peer)
			})

			if !sender.disabled.Load() {
				t.Fatalf("expected GSO to be permanently disabled after %s", tc.name)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("sendMsgFn calls = %d, want 2 (must not retry GSO after disable)", got)
			}
			st := counts.Snap()
			if st.GSOFallbacks != 1 {
				t.Fatalf("GSOFallbacks = %d, want 1", st.GSOFallbacks)
			}
			if st.GSOBatches != 1 || st.GSOPkts != 44 {
				t.Fatalf("GSOBatches=%d GSOPkts=%d, want 1 and 44", st.GSOBatches, st.GSOPkts)
			}
			if st.BatchPkts != int64(len(expected)) {
				t.Fatalf("BatchPkts = %d, want %d", st.BatchPkts, len(expected))
			}
		})
	}
}
