// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !tsubasa310

package main

import (
	"net/netip"

	"github.com/AFK-in-RL/tsubasa/relay"
)

const defaultBuildTags = ""

func supportsAlso() bool { return true }

func setClientAlso(cfg *relay.Config, also []netip.AddrPort) error {
	cfg.Also = also
	return nil
}
