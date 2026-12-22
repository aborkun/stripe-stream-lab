// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !(linux && (amd64 || arm64))

package benchio

import "net"

const DefaultSendMmsg = false

// MMSGSender falls back to per-packet UDP writes on non-Linux targets.
type MMSGSender struct {
	sk     *net.UDPConn
	counts *BatchCounters
}

// NewMMSGSender constructs a fallback sender on non-Linux platforms.
func NewMMSGSender(sk *net.UDPConn, counts *BatchCounters) (*MMSGSender, error) {
	return &MMSGSender{sk: sk, counts: counts}, nil
}

// SendBatch writes each packet individually and updates batch counters.
func (s *MMSGSender) SendBatch(ps [][]byte, peer *net.UDPAddr) error {
	if len(ps) == 0 {
		return nil
	}
	if s.counts != nil {
		s.counts.BatchCalls.Add(1)
		s.counts.BatchPkts.Add(int64(len(ps)))
	}
	for _, p := range ps {
		var err error
		if peer == nil {
			_, err = s.sk.Write(p)
		} else {
			_, err = s.sk.WriteToUDP(p, peer)
		}
		if err != nil {
			return err
		}
		if s.counts != nil {
			s.counts.BatchSyscalls.Add(1)
		}
	}
	return nil
}
