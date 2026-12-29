// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"github.com/BurntSushi/toml"

	"github.com/cenvero/fleet/internal/fsx"
)

// decodeTOMLFile is toml.DecodeFile for a file that another fleet process may be
// replacing right now (see fsx.ReadFile).
func decodeTOMLFile(path string, into any) (toml.MetaData, error) {
	data, err := fsx.ReadFile(path)
	if err != nil {
		return toml.MetaData{}, err
	}
	return toml.Decode(string(data), into)
}
