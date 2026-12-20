// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !(linux && (amd64 || arm64))

package main

import "net"

const defaultSendMmsg = false

type mmsgSender struct {
	sk     *net.UDPConn
	counts *batchCounters
}

func newMMSGSender(sk *net.UDPConn, counts *batchCounters) (*mmsgSender, error) {
	return &mmsgSender{sk: sk, counts: counts}, nil
}

func (s *mmsgSender) sendBatch(ps [][]byte, peer *net.UDPAddr) error {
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
