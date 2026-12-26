// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package osname

import "testing"

func TestLinux(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ release, debian, want string }{
		{"PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"13\"\nID=debian\n", "", "Debian 13"},
		{"PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"13\"\nID=debian\n", "13.2\n", "Debian 13.2"},
		{"PRETTY_NAME=\"Debian GNU/Linux forky/sid\"\nNAME=\"Debian GNU/Linux\"\nID=debian\n", "forky/sid\n", "Debian"},
		{"NAME=\"Ubuntu\"\nVERSION_ID=\"26.04\"\nID=ubuntu\nID_LIKE=debian\n", "forky/sid\n", "Ubuntu 26.04"},
		{"NAME=\"Fedora Linux\"\nVERSION_ID=43\nID=fedora\n", "", "Fedora 43"},
		{"NAME='Rocky Linux'\nVERSION_ID='9.6'\n", "", "Rocky Linux 9.6"},
		{"NAME=\"Arch Linux\"\nID=arch\n", "", "Arch Linux"},
		{"NAME=\"Arch Linux\"\nID=arch\nVERSION_ID=20261220.0.641360\n", "", "Arch Linux"},
		{"PRETTY_NAME=\"Something\"\n", "", "Something"},
		{"", "", ""},
	} {
		if got := Linux(c.release, DebianVersion(c.release, c.debian)); got != c.want {
			t.Errorf("%q, %q: %q, want %q", c.release, c.debian, got, c.want)
		}
	}
}

func TestMacAndWindows(t *testing.T) {
	t.Parallel()
	if got := Mac("26.2\n"); got != "macOS 26.2" {
		t.Errorf("%q", got)
	}
	for caption, want := range map[string]string{
		"Microsoft Windows Server 2025 Standard":              "Windows Server 2025",
		"Microsoft Windows Server 2022 Datacenter Evaluation": "Windows Server 2022",
		"Microsoft Windows 11 Pro\r\n":                        "Windows 11",
		"Windows Server 2019 Datacenter":                      "Windows Server 2019",
		"":                                                    "",
	} {
		if got := Windows(caption); got != want {
			t.Errorf("%q: %q, want %q", caption, got, want)
		}
	}
}
