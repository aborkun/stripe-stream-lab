// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package benchio

import (
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
)

// BBRSeed derives a deterministic non-zero BBR RNG seed for client and server
// from a benchmark case seed. When caseSeed == 0, returns 0 (wall-clock seed).
func BBRSeed(caseSeed int64, client bool) int64 {
	if caseSeed == 0 {
		return 0
	}
	if client {
		return caseSeed
	}
	s := caseSeed ^ 0x517cc1b727220a95
	if s == 0 {
		s = 1
	}
	return s
}

// ResolveWindowsMB resolves per-stream and connection receive windows in MiB.
// When streamWinMB <= 0, auto-sizes to max(8, ceil(3 * BDP)).
// When connWinMB <= 0, auto-sizes to 4 * streamMB.
func ResolveWindowsMB(streamWinMB, connWinMB int, rateMbps float64, rtt time.Duration) (streamMB, connMB int) {
	streamMB = streamWinMB
	if streamMB <= 0 {
		bdpBytes := (rateMbps * 1e6 / 8) * rtt.Seconds()
		autoMB := int(math.Ceil(3 * bdpBytes / (1 << 20)))
		streamMB = max(8, autoMB)
	}
	connMB = connWinMB
	if connMB <= 0 {
		connMB = 4 * streamMB
	}
	return streamMB, connMB
}

// MakeUDPSender builds Send and SendBatch callbacks over sock with optional
// sendmmsg and GSO batching. When peerFn is nil, sock is assumed connected
// (DialUDP); otherwise peerFn supplies the current destination UDP address.
func MakeUDPSender(sock *net.UDPConn, sendmmsg, gso bool, counts *BatchCounters, peerFn func() *net.UDPAddr) (send func([]byte) error, sendBatch func([][]byte) error, err error) {
	if peerFn == nil {
		send = func(p []byte) error {
			_, err := sock.Write(p)
			return err
		}
		sendBatch = func(pkts [][]byte) error {
			if len(pkts) == 0 {
				return nil
			}
			if counts != nil {
				counts.BatchCalls.Add(1)
				counts.BatchPkts.Add(int64(len(pkts)))
			}
			for _, p := range pkts {
				if _, err := sock.Write(p); err != nil {
					return err
				}
				if counts != nil {
					counts.BatchSyscalls.Add(1)
				}
			}
			return nil
		}
	} else {
		send = func(p []byte) error {
			addr := peerFn()
			if addr == nil {
				return nil
			}
			_, err := sock.WriteToUDP(p, addr)
			return err
		}
		sendBatch = func(pkts [][]byte) error {
			addr := peerFn()
			if addr == nil || len(pkts) == 0 {
				return nil
			}
			if counts != nil {
				counts.BatchCalls.Add(1)
				counts.BatchPkts.Add(int64(len(pkts)))
			}
			for _, p := range pkts {
				if _, err := sock.WriteToUDP(p, addr); err != nil {
					return err
				}
				if counts != nil {
					counts.BatchSyscalls.Add(1)
				}
			}
			return nil
		}
	}

	if !gso && !sendmmsg {
		return send, sendBatch, nil
	}

	mmsg, err := NewMMSGSender(sock, counts)
	if err != nil {
		return nil, nil, fmt.Errorf("init sendmmsg: %w", err)
	}
	if gso {
		gsoSnd, err := NewGSOSender(sock, mmsg, counts)
		if err != nil {
			return nil, nil, fmt.Errorf("init gso: %w", err)
		}
		if peerFn == nil {
			sendBatch = func(pkts [][]byte) error {
				return gsoSnd.SendBatch(pkts, nil)
			}
		} else {
			sendBatch = func(pkts [][]byte) error {
				addr := peerFn()
				if addr == nil {
					return nil
				}
				return gsoSnd.SendBatch(pkts, addr)
			}
		}
		return send, sendBatch, nil
	}

	if peerFn == nil {
		sendBatch = func(pkts [][]byte) error {
			return mmsg.SendBatch(pkts, nil)
		}
	} else {
		sendBatch = func(pkts [][]byte) error {
			addr := peerFn()
			if addr == nil {
				return nil
			}
			return mmsg.SendBatch(pkts, addr)
		}
	}
	return send, sendBatch, nil
}

// ParseFloatList parses a comma-separated list of finite floating-point values.
func ParseFloatList(s string) ([]float64, error) {
	var out []float64
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		v, err := strconv.ParseFloat(part, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("invalid float %q", part)
		}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, errors.New("empty list")
	}
	return out, nil
}

// ParseInt64List parses a comma-separated list of base-10 int64 values.
func ParseInt64List(s string) ([]int64, error) {
	var out []int64
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		v, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid int64 %q", part)
		}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, errors.New("empty list")
	}
	return out, nil
}

// Percentile returns the q-quantile of a pre-sorted duration slice.
func Percentile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(q*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
