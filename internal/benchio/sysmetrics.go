// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package benchio

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ErrAffinityUnsupported is returned by PinCPU on platforms without CPU affinity support.
var ErrAffinityUnsupported = errors.New("benchio: CPU affinity pinning not supported on this platform")

// UDPSnmp captures UDP MIB counters from Linux /proc/net/snmp.
type UDPSnmp struct {
	InDatagrams  uint64
	OutDatagrams uint64
	InErrors     uint64
	RcvbufErrors uint64
	SndbufErrors uint64
	MemErrors    uint64
}

// ParseUDPSnmp parses the Udp header/value line pair from Linux /proc/net/snmp.
func ParseUDPSnmp(r io.Reader) (UDPSnmp, error) {
	sc := bufio.NewScanner(r)
	var header []string
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "Udp:") {
			continue
		}
		fields := strings.Fields(line[len("Udp:"):])
		if header == nil {
			header = fields
			continue
		}
		if len(fields) < len(header) {
			return UDPSnmp{}, fmt.Errorf("snmp Udp value count %d < header count %d", len(fields), len(header))
		}
		var out UDPSnmp
		for i, name := range header {
			v, err := strconv.ParseUint(fields[i], 10, 64)
			if err != nil {
				return UDPSnmp{}, fmt.Errorf("snmp Udp %s=%q: %w", name, fields[i], err)
			}
			switch name {
			case "InDatagrams":
				out.InDatagrams = v
			case "OutDatagrams":
				out.OutDatagrams = v
			case "InErrors":
				out.InErrors = v
			case "RcvbufErrors":
				out.RcvbufErrors = v
			case "SndbufErrors":
				out.SndbufErrors = v
			case "MemErrors":
				out.MemErrors = v
			}
		}
		return out, nil
	}
	if err := sc.Err(); err != nil {
		return UDPSnmp{}, err
	}
	return UDPSnmp{}, errors.New("snmp: Udp section not found")
}

// DiffUDPSnmp returns saturating counter deltas end - start.
func DiffUDPSnmp(start, end UDPSnmp) UDPSnmp {
	sub := func(a, b uint64) uint64 {
		if b >= a {
			return b - a
		}
		return 0
	}
	return UDPSnmp{
		InDatagrams:  sub(start.InDatagrams, end.InDatagrams),
		OutDatagrams: sub(start.OutDatagrams, end.OutDatagrams),
		InErrors:     sub(start.InErrors, end.InErrors),
		RcvbufErrors: sub(start.RcvbufErrors, end.RcvbufErrors),
		SndbufErrors: sub(start.SndbufErrors, end.SndbufErrors),
		MemErrors:    sub(start.MemErrors, end.MemErrors),
	}
}

// CPUStat captures aggregate jiffies from the first "cpu" line of Linux /proc/stat.
type CPUStat struct {
	Total uint64
	Busy  uint64
	Steal uint64
}

// ParseCPUStat parses the aggregate "cpu" line from Linux /proc/stat.
// Columns: user nice system idle iowait irq softirq steal [guest guest_nice].
// Per Linux proc(5), guest and guest_nice are already included in user/nice,
// so Total sums the first 8 counters (or all present if fewer than 8).
func ParseCPUStat(r io.Reader) (CPUStat, error) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return CPUStat{}, fmt.Errorf("proc/stat cpu line too short: %d fields", len(fields))
		}
		limit := min(len(fields), 9) // fields[1..8] = user..steal
		var vals [8]uint64
		for i := 1; i < limit; i++ {
			v, err := strconv.ParseUint(fields[i], 10, 64)
			if err != nil {
				return CPUStat{}, fmt.Errorf("proc/stat cpu field %d (%q): %w", i, fields[i], err)
			}
			vals[i-1] = v
		}
		var total uint64
		for i := 0; i < limit-1; i++ {
			total += vals[i]
		}
		idle := vals[3] + vals[4] // idle + iowait
		var busy uint64
		if total >= idle {
			busy = total - idle
		}
		return CPUStat{
			Total: total,
			Busy:  busy,
			Steal: vals[7],
		}, nil
	}
	if err := sc.Err(); err != nil {
		return CPUStat{}, err
	}
	return CPUStat{}, errors.New("proc/stat: aggregate cpu line not found")
}

// StealPct returns the host CPU steal percentage over the interval [start, end].
func StealPct(start, end CPUStat) float64 {
	if end.Total <= start.Total || end.Steal < start.Steal {
		return 0
	}
	return 100 * float64(end.Steal-start.Steal) / float64(end.Total-start.Total)
}
