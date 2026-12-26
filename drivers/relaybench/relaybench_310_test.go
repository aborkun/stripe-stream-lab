// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build tsubasa310

package main

import (
	"bytes"
	"testing"
)

func TestDisjointTwoPathsRefusedOn310(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-workload", "bulk_dl",
		"-seed", "501",
		"-paths", "2",
		"-path-mode", "disjoint",
		"-duration", "2500ms",
		"-down-rate-mbps", "20",
		"-up-delay-ms", "5",
		"-down-delay-ms", "5",
		"-json",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit for disjoint multipath on tsubasa310, got 0; stdout=%s", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr on -json capability error: %q", stderr.String())
	}
	res, _ := parseSingleJSONLine(t, stdout.String())
	if res.Status != "error" || res.FailStage != "capability" {
		t.Fatalf("want status=error fail_stage=capability on tsubasa310, got status=%q stage=%q err=%q",
			res.Status, res.FailStage, res.Error)
	}
	if res.BuildTags != "tsubasa310" {
		t.Fatalf("expected build_tags=tsubasa310, got %q", res.BuildTags)
	}
	if res.BytesVerified || res.AppBytes != 0 {
		t.Fatalf("expected 0 unverified bytes on refused multipath, got bytes=%d verified=%v", res.AppBytes, res.BytesVerified)
	}
}

func TestSharedTwoPathsRefusedOn310(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-workload", "bulk_dl",
		"-seed", "502",
		"-paths", "2",
		"-path-mode", "shared",
		"-duration", "2200ms",
		"-down-rate-mbps", "20",
		"-up-delay-ms", "5",
		"-down-delay-ms", "5",
		"-json",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit for shared multipath on tsubasa310, got 0; stdout=%s", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr on -json capability error: %q", stderr.String())
	}
	res, _ := parseSingleJSONLine(t, stdout.String())
	if res.Status != "error" || res.FailStage != "capability" {
		t.Fatalf("want status=error fail_stage=capability on tsubasa310, got status=%q stage=%q err=%q",
			res.Status, res.FailStage, res.Error)
	}
	if res.BuildTags != "tsubasa310" {
		t.Fatalf("expected build_tags=tsubasa310, got %q", res.BuildTags)
	}
	if res.BytesVerified || res.AppBytes != 0 {
		t.Fatalf("expected 0 unverified bytes on refused multipath, got bytes=%d verified=%v", res.AppBytes, res.BytesVerified)
	}
}
