// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !(linux && (amd64 || arm64))

package main

import "net"

const defaultSendMmsg = false

type batchCounters struct{}

type mmsgSender struct {
	sk *net.UDPConn
}

func newMMSGSender(sk *net.UDPConn, _ *batchCounters) (*mmsgSender, error) {
	return &mmsgSender{sk: sk}, nil
}

func (s *mmsgSender) sendBatch(ps [][]byte, peer *net.UDPAddr) error {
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
	}
	return nil
}
