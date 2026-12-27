// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package drift

import "github.com/cenvero/fleet/internal/core"

// changes says what is different about a file besides its content. An entry that
// has nothing but the content does not tell.
func changes(was core.BaselineEntry, now Seen) []string {
	if !was.Whole() {
		return nil
	}
	var out []string
	switch {
	case now.Link == was.Link:
	case was.Link == "":
		out = append(out, "is a link to "+now.Link+" now")
	case now.Link == "":
		out = append(out, "is no link any more; it led to "+was.Link)
	default:
		out = append(out, "is a link to "+now.Link+" now, not to "+was.Link)
	}
	return out
}
