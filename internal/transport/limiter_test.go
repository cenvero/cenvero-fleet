// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"net"
	"testing"
)

// Connections are counted by host. A host has a whole /64 of IPv6 addresses.
func TestSourceOf(t *testing.T) {
	for address, want := range map[string]string{
		"192.0.2.7:1000": "192.0.2.7", "[::ffff:192.0.2.7]:1": "192.0.2.7",
		"[2001:db8:1:2:3:4:5:6]:1": "2001:db8:1:2::/64", "[2001:db8:1:2::9]:2": "2001:db8:1:2::/64", "[2001:db8:1:3::9]:2": "2001:db8:1:3::/64",
		"[fe80::1%en0]:5": "fe80::/64",
	} {
		addr, err := net.ResolveTCPAddr("tcp", address)
		if err != nil && address != "[fe80::1%en0]:5" {
			t.Fatal(err)
		}
		if addr == nil {
			addr = &net.TCPAddr{IP: net.ParseIP("fe80::1"), Zone: "en0", Port: 5}
		}
		if got := SourceOf(addr); got != want {
			t.Errorf("SourceOf(%s) = %q, want %q", address, got, want)
		}
	}
	if got := SourceOf(nil); got == "" {
		t.Error("an unknown source has no name, so it would not be counted")
	}
}
