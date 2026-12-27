// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package drift

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/internal/core"
)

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
	if now.Mode == "" { // it was not looked at, or the server does not say
		return out
	}
	if now.Owner != was.Owner {
		out = append(out, "belongs to "+now.Owner+" now, not to "+was.Owner)
	}
	if now.Group != was.Group {
		out = append(out, "belongs to the group "+now.Group+" now, not to "+was.Group)
	}
	return append(out, modeChanges(was.Mode, now.Mode)...)
}

// modeChanges says who may do more now, and what is less when nobody may do
// more.
func modeChanges(was, now string) []string {
	if was == now {
		return nil
	}
	a, err1 := strconv.ParseUint(was, 8, 16)
	b, err2 := strconv.ParseUint(now, 8, 16)
	numbers := fmt.Sprintf(" (%s, before %s)", now, was)
	if err1 != nil || err2 != nil {
		return []string{"has other permissions now" + numbers}
	}
	may := func(bits uint64) string {
		var words []string
		for i, word := range []string{"read it", "write to it", "run it"} {
			if bits&(4>>i) != 0 {
				words = append(words, word)
			}
		}
		return strings.Join(words, " and ")
	}
	var out []string
	more, less := b&^a, a&^b
	if more&0o4000 != 0 {
		out = append(out, "runs with the rights of its owner now, whoever starts it")
	}
	if more&0o2000 != 0 {
		out = append(out, "runs with the rights of its group now, whoever starts it")
	}
	if more&7 != 0 {
		out = append(out, "everybody may "+may(more&7)+" now")
	}
	if more>>3&7 != 0 {
		out = append(out, "its group may "+may(more>>3&7)+" now")
	}
	if more>>6&7 != 0 {
		out = append(out, "its owner may "+may(more>>6&7)+" now")
	}
	if len(out) == 0 {
		switch {
		case less&7 != 0:
			out = append(out, "not everybody may "+strings.ReplaceAll(may(less&7), " and ", " or ")+" any more")
		case less>>3&7 != 0:
			out = append(out, "its group may not "+strings.ReplaceAll(may(less>>3&7), " and ", " or ")+" any more")
		case less>>6&7 != 0:
			out = append(out, "its owner may not "+strings.ReplaceAll(may(less>>6&7), " and ", " or ")+" any more")
		default:
			out = append(out, "has other permissions now")
		}
	}
	out[len(out)-1] += numbers
	return out
}
