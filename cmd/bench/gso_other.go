// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !(linux && (amd64 || arm64))

package main

import "net"

const defaultGSO = false

type gsoSender struct {
	mmsg   *mmsgSender
	counts *batchCounters
}

func newGSOSender(sk *net.UDPConn, mmsg *mmsgSender, counts *batchCounters) (*gsoSender, error) {
	if mmsg == nil {
		var err error
		mmsg, err = newMMSGSender(sk, counts)
		if err != nil {
			return nil, err
		}
	}
	return &gsoSender{mmsg: mmsg, counts: counts}, nil
}

func (s *gsoSender) sendBatch(ps [][]byte, peer *net.UDPAddr) error {
	return s.mmsg.sendBatch(ps, peer)
}
