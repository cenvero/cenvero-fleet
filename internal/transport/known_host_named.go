// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"fmt"
	"os"

	"github.com/cenvero/fleet/internal/fsx"
)

// HasKnownHost reports whether a known_hosts file names the host at address
// ("host:port"), with a key that can be read or not.
func HasKnownHost(path, address string) (bool, error) {
	data, err := fsx.ReadFile(path) // path is the controller-configured known_hosts file
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read known_hosts: %w", err)
	}
	host, port := splitKnownHostsAddress(address)
	return firstEntryFor(data, host, port) > 0, nil
}
