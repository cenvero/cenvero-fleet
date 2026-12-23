// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package logs

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/cenvero/fleet/pkg/proto"
)

// Names that differ only in characters a file name cannot hold used to share
// one cache, so a read returned the other service's lines.
func TestServicesWithSimilarNamesDoNotShareACache(t *testing.T) {
	store := NewServiceStore(t.TempDir(), 0, 0, 0)
	names := []string{"api worker", "api_worker", "api:worker", "api/worker", `api\worker`, " api_worker", "api_worker ", "", "unknown", strings.Repeat("x", 400), strings.Repeat("x", 401)}
	names = append(names, serviceSegment("api worker"))
	for _, name := range names {
		if err := store.Append("web-01", name, []proto.LogLine{{Number: 1, Text: "from <" + name + ">"}}); err != nil {
			t.Fatalf("Append(%q): %v", name, err)
		}
	}
	paths := map[string]string{}
	for _, name := range names {
		res, err := store.Read("web-01", name, "", 10)
		if err != nil {
			t.Fatalf("Read(%q): %v", name, err)
		}
		if len(res.Lines) != 1 || res.Lines[0].Text != "from <"+name+">" {
			t.Errorf("Read(%q) = %+v", name, res.Lines)
		}
		if other, taken := paths[res.Path]; taken {
			t.Errorf("%q and %q share %s", name, other, res.Path)
		}
		paths[res.Path] = name
	}
}

// Caches written before must still be found.
func TestOrdinaryServiceNamesKeepTheirCacheFiles(t *testing.T) {
	store := NewServiceStore("root", 0, 0, 0)
	for _, name := range []string{"nginx", "nginx.service", "api_worker", "getty@tty1.service", "dbus-org.freedesktop.network1", "café"} {
		if got, want := store.basePath("web-01", name), filepath.Join("root", "web-01", name+".log"); got != want {
			t.Errorf("basePath(%q) = %s, want %s", name, got, want)
		}
	}
}
