// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package main

import (
	"os"

	"github.com/cenvero/fleet/internal/ansible/entry"
	"github.com/cenvero/fleet/internal/cli"
)

func main() {
	// During `fleet ansible run`, Ansible calls this binary under other names.
	if code, ok := entry.Main(os.Args); ok {
		os.Exit(code)
	}
	os.Exit(cli.Execute())
}
