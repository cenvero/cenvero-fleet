// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ports

import (
	"testing"

	"github.com/cenvero/fleet/internal/core"
)

// The list of open ports is written by the server. It never makes the parser panic,
// and every port in it is one.
func FuzzParseListeners(f *testing.F) {
	f.Add("tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:((\"sshd\",pid=1,fd=3))\nudp UNCONN 0 0 [::]:68 [::]:*\n")
	f.Add("tcp6 0 0 :::443 :::* LISTEN 12/nginx: master\n")
	f.Add("p1\ncsshd\nPTCP\nn*:22\nn[::1]:631\n")
	f.Fuzz(func(t *testing.T, output string) {
		listeners, err := parseListeners(output)
		if err != nil {
			return
		}
		for _, l := range listeners {
			if l.port < 1 || l.port > 65535 {
				t.Fatalf("%+v", l)
			}
		}
		describe(listeners, core.FirewallView{}, false)
	})
}
