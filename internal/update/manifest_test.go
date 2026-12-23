// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"bytes"
	"strings"
	"testing"
)

func TestBinaryForSelectsCurrentTarget(t *testing.T) {
	t.Parallel()

	target := runtimeUpdateTarget()
	manifest := Manifest{
		Channels: map[string]ChannelInfo{
			"stable": {Version: "v1.0.0"},
		},
		Binaries: map[string]map[string]BinaryInfo{
			"v1.0.0": {
				target: {URL: "https://example.com/fleet.tar.gz", SHA256: "abc123"},
			},
		},
	}

	version, binary, err := manifest.BinaryFor("stable", false)
	if err != nil {
		t.Fatalf("BinaryFor() error = %v", err)
	}
	if version != "v1.0.0" {
		t.Fatalf("version = %s, want v1.0.0", version)
	}
	if binary.URL == "" {
		t.Fatalf("binary URL should not be empty")
	}
}

// TestManifestBodyLimitRejectsOversizedResponse proves manifests are bounded
// before JSON decoding without making an insecure network request.
func TestManifestBodyLimitRejectsOversizedResponse(t *testing.T) {
	t.Parallel()
	_, err := readBoundedHTTPBody(bytes.NewReader(make([]byte, maxManifestBytes+1)), maxManifestBytes, "manifest")
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("expected size-limit error, got %v", err)
	}
}

func TestBinaryForTargetCanonicalizesARMv7(t *testing.T) {
	t.Parallel()
	manifest := Manifest{
		Channels: map[string]ChannelInfo{"stable": {Version: "v2.0.0"}},
		Binaries: map[string]map[string]BinaryInfo{"v2.0.0": {
			"linux-armv7": {URL: "https://example.com/fleet_linux_armv7.tar.gz"},
		}},
	}
	for _, arch := range []string{"armv7", "armv7l"} {
		_, binary, err := manifest.BinaryForTarget("stable", false, "linux", arch)
		if err != nil {
			t.Fatalf("BinaryForTarget(linux, %s) error = %v", arch, err)
		}
		if !strings.Contains(binary.URL, "armv7") {
			t.Fatalf("selected URL = %q, want armv7 artifact", binary.URL)
		}
	}
	// FND-0119: neither an older ARM nor an unspecified one gets it.
	for _, arch := range []string{"arm", "armv6", "armv5"} {
		if _, binary, err := manifest.BinaryForTarget("stable", false, "linux", arch); err == nil {
			t.Fatalf("BinaryForTarget(linux, %s) selected %q", arch, binary.URL)
		}
	}
}

func TestBuildUpdateTargetUsesGOARM(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ goarch, goarm, want string }{
		{"arm", "", "linux-armv7"},
		{"arm", "7", "linux-armv7"},
		{"arm", "7,hardfloat", "linux-armv7"},
		{"arm", "6", "linux-armv6"},
		{"arm", "6,softfloat", "linux-armv6"},
		{"arm", "5", "linux-armv5"},
		{"amd64", "", "linux-amd64"},
		{"arm64", "", "linux-arm64"},
	} {
		if got := buildUpdateTarget("linux", tc.goarch, tc.goarm); got != tc.want {
			t.Errorf("buildUpdateTarget(linux, %s, %q) = %q, want %q", tc.goarch, tc.goarm, got, tc.want)
		}
	}
}

func TestPolicyValidate(t *testing.T) {
	t.Parallel()
	for _, policy := range []Policy{PolicyAutoUpdate, PolicyNotifyOnly, PolicyDisabled} {
		if err := policy.Validate(); err != nil {
			t.Errorf("Validate(%q) = %v", policy, err)
		}
	}
	for _, policy := range []Policy{"", "Disabled", "off", "none", "auto", " disabled"} {
		if err := policy.Validate(); err == nil {
			t.Errorf("Validate(%q) accepted a misspelled policy", policy)
		}
	}
}
