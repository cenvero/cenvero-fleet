// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package cli

import "path/filepath"

// pathResolvers turn an existing path into the one it really leads to; see
// localPathForms.
var pathResolvers = []func(string) (string, error){filepath.EvalSymlinks}
