// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// The probe script exits 0 even when its commands failed, so a server that
// answered nothing usable used to be reported healthy.
func TestEvaluateHealthUnknownReadingsAreNotHealthy(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	epoch := fmt.Sprint(now.Unix())
	all := []string{"swap", "disk", "reboot", "load", "clock"}
	for name, tc := range map[string]struct {
		stdout string
		want   []string
	}{
		"nothing at all": {"", all},
		"no such tools":  {"EPOCH=\nSWAPKB=\nDISK=\nREBOOT=0\nLOAD1=\nNPROC=\n", []string{"swap", "disk", "load", "clock"}},
		"garbled":        {"EPOCH=x\nSWAPKB=-\nDISK=use%\nREBOOT=?\nLOAD1=NaN\nNPROC=many\n", all},
		"only disk":      {"EPOCH=" + epoch + "\nSWAPKB=1024\nDISK=\nREBOOT=0\nLOAD1=0.1\nNPROC=2\n", []string{"disk"}},
		"complete":       {probeStdout(now.Unix(), 1024, "10", 0, "0.1", 2), nil},
	} {
		report := EvaluateHealth(fakeHealthExec(map[string]string{"s": tc.stdout}, nil), []string{"s"}, DefaultHealthThresholds(), now)
		r := report.Results[0]
		if !reflect.DeepEqual(r.Unknown, tc.want) || r.Healthy != (tc.want == nil) || !r.Reachable {
			t.Errorf("%s: unknown=%v healthy=%v reachable=%v, want unknown=%v", name, r.Unknown, r.Healthy, r.Reachable, tc.want)
		}
	}

	// A check that is turned off needs no reading.
	r := EvaluateHealth(fakeHealthExec(map[string]string{"s": "EPOCH=" + epoch + "\nSWAPKB=1024\nREBOOT=0\n"}, nil),
		[]string{"s"}, HealthThresholds{}, now).Results[0]
	if !r.Healthy {
		t.Errorf("disk and load checks are off, but: %v %v", r.Problems(), r.Unknown)
	}
}

// encoding/json refuses NaN and infinity, so one server could blank the whole
// --json report.
func TestEvaluateHealthReportStaysEncodable(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	for _, bad := range []string{"NaN", "Inf", "-Inf", "+infinity", "1e999", "-5"} {
		out := map[string]string{
			"bad":  probeStdout(now.Unix(), 1024, bad, 0, bad, 2),
			"good": probeStdout(now.Unix(), 1024, "10", 0, "0.1", 2),
		}
		report := EvaluateHealth(fakeHealthExec(out, nil), []string{"bad", "good"}, DefaultHealthThresholds(), now)
		if _, err := json.Marshal(report); err != nil {
			t.Fatalf("%s: %v", bad, err)
		}
		if report.Results[0].Healthy || !report.Results[1].Healthy {
			t.Fatalf("%s: %+v", bad, report.Results)
		}
	}
}
