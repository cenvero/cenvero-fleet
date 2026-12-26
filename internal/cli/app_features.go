// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/appfeatures"
	"github.com/cenvero/fleet/internal/core"
)

func init() {
	appExtensionGroups = append(appExtensionGroups, func() []appapi.Extension {
		return appfeatures.Extensions(func(configDir string) {
			if helperSupported() {
				_, _ = core.EnsureHelper(configDir, launchHelperProcess)
			}
		})
	})
}
