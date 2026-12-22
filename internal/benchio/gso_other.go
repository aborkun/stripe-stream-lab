// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !(linux && (amd64 || arm64))

package benchio

import "net"

const DefaultGSO = false

// GSOSender delegates directly to MMSGSender on platforms without Linux UDP_SEGMENT.
type GSOSender struct {
	mmsg   *MMSGSender
	counts *BatchCounters
}

// NewGSOSender constructs a fallback GSO sender on non-Linux targets.
func NewGSOSender(sk *net.UDPConn, mmsg *MMSGSender, counts *BatchCounters) (*GSOSender, error) {
	if mmsg == nil {
		var err error
		mmsg, err = NewMMSGSender(sk, counts)
		if err != nil {
			return nil, err
		}
	}
	return &GSOSender{mmsg: mmsg, counts: counts}, nil
}

// SendBatch delegates to MMSGSender.SendBatch.
func (s *GSOSender) SendBatch(ps [][]byte, peer *net.UDPAddr) error {
	return s.mmsg.SendBatch(ps, peer)
}
