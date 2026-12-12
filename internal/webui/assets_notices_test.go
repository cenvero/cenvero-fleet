// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"embed"
	"strings"
	"testing"
)

// The LICENSE files themselves (not part of the binary): the tests run from a
// temporary working directory, so they are embedded into the test binary.
//
//go:embed assets/vendor/LICENSE-xterm assets/vendor/LICENSE-xterm-addon-fit assets/vendor/LICENSE-xterm-addon-webgl assets/LICENSE-lucide
var licenseFiles embed.FS

// FND-0002: the binary embeds xterm.js, its addons and the Lucide icons, so it
// also carries their licence notices, verbatim from the LICENSE files kept
// next to them (a notice that drifts from its LICENSE file fails here).
func TestEmbeddedThirdPartyNotices(t *testing.T) {
	notices, err := assets.ReadFile("assets/THIRD_PARTY_NOTICES")
	if err != nil {
		t.Fatalf("the licence notices are not embedded: %v", err)
	}
	for _, name := range []string{
		"assets/vendor/LICENSE-xterm",
		"assets/vendor/LICENSE-xterm-addon-fit",
		"assets/vendor/LICENSE-xterm-addon-webgl",
		"assets/LICENSE-lucide",
	} {
		license, err := licenseFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(notices), strings.TrimSpace(string(license))) {
			t.Fatalf("THIRD_PARTY_NOTICES does not carry %s verbatim", name)
		}
	}
}
