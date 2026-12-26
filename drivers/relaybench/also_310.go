// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build tsubasa310

package main

import (
	"errors"
	"net/netip"

	"github.com/AFK-in-RL/tsubasa/relay"
)

const defaultBuildTags = "tsubasa310"

func supportsAlso() bool { return false }

func setClientAlso(_ *relay.Config, also []netip.AddrPort) error {
	if len(also) > 0 {
		return errors.New("relay.Config.Also is not supported by this upstream version (requires v312+)")
	}
	return nil
}
