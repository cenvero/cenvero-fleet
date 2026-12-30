// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

// Elements are counted in lists only, in all of them, and not in texts.
func TestDecodeListCountsElements(t *testing.T) {
	for _, c := range []struct {
		raw string
		n   int
	}{
		{`[]`, 1}, {`[1]`, 1}, {`[1,2,3]`, 3}, {`{"a":1,"b":2}`, 0}, {`{"a":[{"x":1,"y":2},{}],"b":[1,2]}`, 4},
		{`["a,b","\",[",""]`, 3}, {`[[],[],[1,2]]`, 7}, {`"[1,2,3"`, 0}, {`null`, 0},
	} {
		if _, err := DecodeList[any](json.RawMessage(c.raw), c.n); err != nil {
			t.Errorf("%s with %d allowed: %v", c.raw, c.n, err)
		}
		if _, err := DecodeList[any](json.RawMessage(c.raw), c.n-1); c.n > 0 && err == nil {
			t.Errorf("%s with %d allowed was taken", c.raw, c.n-1)
		}
	}
}

// Every payload has a limit that nothing fleet sends comes near to.
func TestDecodePayloadRefusesListsOfNothing(t *testing.T) {
	for _, one := range []string{"0,", "{},", "[],", "null,"} {
		raw := "[" + strings.Repeat(one, 8<<20/len(one)) + "0]"
		if _, err := DecodePayload[[]ServiceInfo](json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), "elements") {
			t.Errorf("%d MiB of %q: %v", len(raw)>>20, one, err)
		}
	}
	entry := `{"name":"file-000001.txt","size":123456,"mode":420},`
	raw := "[" + strings.Repeat(entry, 15<<20/len(entry)) + `{"name":"last"}]`
	if got, err := DecodePayload[[]FileEntry](json.RawMessage(raw)); err != nil || got[len(got)-1].Name != "last" {
		t.Errorf("a full listing: %d entries, %v", len(got), err)
	}
}
