// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import "embed"

//go:embed assets/index.html
var indexHTML []byte

// Every asset the page loads is embedded: the UI never reaches a CDN or any
// external origin, so the CSP names no other host. It allows 'self', plus
// data: images and, on the page itself, a per-load style nonce (see
// contentSecurityPolicy in server.go).
//
// THIRD_PARTY_NOTICES carries the copyright and permission notices of the
// embedded xterm.js files and Lucide icons, which their licences require in
// every copy, the binary included.
//
//go:embed assets/app.js assets/app.css assets/theme.js assets/favicon.svg
//go:embed assets/vendor/xterm.js assets/vendor/xterm-addon-fit.js assets/vendor/xterm-addon-webgl.js assets/vendor/xterm.css
//go:embed assets/THIRD_PARTY_NOTICES
var assets embed.FS
