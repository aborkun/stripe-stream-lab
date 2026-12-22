// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && (amd64 || arm64)

package benchio

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestMmsghdrLayout(t *testing.T) {
	if got := unsafe.Sizeof(unix.Msghdr{}); got != 56 {
		t.Fatalf("sizeof(unix.Msghdr) = %d, want 56", got)
	}
	if got := unsafe.Sizeof(mmsghdr{}); got != 64 {
		t.Fatalf("sizeof(mmsghdr) = %d, want 64", got)
	}
	if got := unsafe.Offsetof(mmsghdr{}.Len); got != 56 {
		t.Fatalf("offsetof(mmsghdr.Len) = %d, want 56", got)
	}
}

func makeTestBatch(count int, baseSeq uint32) [][]byte {
	ps := make([][]byte, count)
	for i := 0; i < count; i++ {
		sz := 16 + (i*37)%1200
		b := make([]byte, sz)
		binary.BigEndian.PutUint32(b[0:4], baseSeq+uint32(i))
		binary.BigEndian.PutUint32(b[4:8], uint32(sz))
		for j := 8; j < sz; j++ {
			b[j] = byte((i + j*13) & 0xff)
		}
		ps[i] = b
	}
	return ps
}

func runBatchDeliveryCheck(t *testing.T, connected bool) {
	t.Helper()
	rx, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen rx: %v", err)
	}
	defer rx.Close()
	_ = rx.SetReadBuffer(4 << 20)
	rxAddr := rx.LocalAddr().(*net.UDPAddr)

	var tx *net.UDPConn
	var peer *net.UDPAddr
	if connected {
		tx, err = net.DialUDP("udp4", nil, rxAddr)
	} else {
		tx, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		peer = rxAddr
	}
	if err != nil {
		t.Fatalf("open tx: %v", err)
	}
	defer tx.Close()
	_ = tx.SetWriteBuffer(4 << 20)

	var counts BatchCounters
	sender, err := NewMMSGSender(tx, &counts)
	if err != nil {
		t.Fatalf("NewMMSGSender: %v", err)
	}

	sizes := []int{1, 17, 64, 150}
	var expected [][]byte
	seq := uint32(1)
	batches := make([][][]byte, 0, len(sizes))
	for _, n := range sizes {
		batch := makeTestBatch(n, seq)
		seq += uint32(n)
		batches = append(batches, batch)
		expected = append(expected, batch...)
	}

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

	for i, batch := range batches {
		if err := sender.SendBatch(batch, peer); err != nil {
			t.Fatalf("SendBatch(%d): %v", sizes[i], err)
		}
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

	st := counts.Snap()
	if st.BatchCalls != int64(len(sizes)) {
		t.Fatalf("BatchCalls=%d want %d", st.BatchCalls, len(sizes))
	}
	if st.BatchPkts != int64(len(expected)) {
		t.Fatalf("BatchPkts=%d want %d", st.BatchPkts, len(expected))
	}
	if st.BatchSyscalls < 6 {
		t.Fatalf("BatchSyscalls=%d want >= 6", st.BatchSyscalls)
	}

	small := makeTestBatch(8, 9999)
	buf := make([]byte, 4096)
	allocs := testing.AllocsPerRun(50, func() {
		if err := sender.SendBatch(small, peer); err != nil {
			t.Fatalf("alloc test SendBatch: %v", err)
		}
		for range small {
			_, _ = rx.Read(buf)
		}
	})
	if allocs != 0 {
		t.Fatalf("connected=%v SendBatch allocs/run = %.1f, want 0", connected, allocs)
	}
}

func TestSendMmsgConnectedClient(t *testing.T) {
	runBatchDeliveryCheck(t, true)
}

func TestSendMmsgUnconnectedServer(t *testing.T) {
	runBatchDeliveryCheck(t, false)
}
