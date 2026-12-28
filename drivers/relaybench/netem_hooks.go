// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"errors"
	"reflect"

	netem "github.com/aborkun/netem-udp"
)

type scheduleClockResetter interface {
	ResetScheduleClock()
}

var (
	netemConfigType   = reflect.TypeOf(netem.Config{})
	netemDirStatsType = reflect.TypeOf(netem.DirStats{})
)

func netemSupportsMaxBytes() bool {
	fUp, okUp := netemConfigType.FieldByName("UpMaxBytes")
	fDown, okDown := netemConfigType.FieldByName("DownMaxBytes")
	return okUp && okDown && fUp.Type.Kind() == reflect.Int && fDown.Type.Kind() == reflect.Int
}

func netemSupportsFixedRouteSkew() bool {
	f, ok := netemConfigType.FieldByName("FixedRouteSkew")
	return ok && f.Type.Kind() == reflect.Bool
}

func netemSupportsResetScheduleClock() bool {
	_, ok := any((*netem.Emulator)(nil)).(scheduleClockResetter)
	return ok
}

func applyNetemV313Config(ncfg *netem.Config, upMTU, downMTU int, fixedRouteSkew bool) error {
	v := reflect.ValueOf(ncfg).Elem()
	if upMTU > 0 || downMTU > 0 {
		if !netemSupportsMaxBytes() {
			return errors.New("netem-udp does not support UpMaxBytes/DownMaxBytes (upgrade netem-udp for -up-mtu/-down-mtu)")
		}
		v.FieldByName("UpMaxBytes").SetInt(int64(upMTU))
		v.FieldByName("DownMaxBytes").SetInt(int64(downMTU))
	}
	if fixedRouteSkew {
		if !netemSupportsFixedRouteSkew() {
			return errors.New("netem-udp does not support FixedRouteSkew (upgrade netem-udp for -route-skew fixed)")
		}
		v.FieldByName("FixedRouteSkew").SetBool(true)
	}
	return nil
}

func readNetemMTUDrops(ds netem.DirStats) uint64 {
	if _, ok := netemDirStatsType.FieldByName("MTUDrops"); !ok {
		return 0
	}
	f := reflect.ValueOf(ds).FieldByName("MTUDrops")
	if !f.IsValid() || f.Kind() != reflect.Uint64 {
		return 0
	}
	return f.Uint()
}

func resetNetemScheduleClock(em *netem.Emulator) bool {
	if em == nil {
		return false
	}
	r, ok := any(em).(scheduleClockResetter)
	if !ok {
		return false
	}
	r.ResetScheduleClock()
	return true
}
