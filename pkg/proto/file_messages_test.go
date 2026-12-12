// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

// The fields added for paging, explicit modes and raw names are optional:
// left unset they do not appear on the wire, so older agents and controllers
// see exactly what they always did.
func TestNewFileFieldsAreOmittedWhenUnset(t *testing.T) {
	for _, v := range []any{
		FileEntry{Name: "a", Path: "/a"},
		FileListPayload{Path: "/"},
		FileListResult{Path: "/", Entries: []FileEntry{}},
		FileOpenWritePayload{Path: "/a", TransferID: "t"},
		FileFinalizePayload{Path: "/a", TransferID: "t"},
		FilePutPayload{Path: "/a"},
	} {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"name_b64", "path_b64", "limit", "cursor", "more", "mode_set"} {
			if strings.Contains(string(data), `"`+field+`"`) {
				t.Fatalf("%T encodes the unset field %s: %s", v, field, data)
			}
		}
	}
}

// FND-0232: a name that is not UTF-8 survives a round trip through its raw
// copy, though the JSON string turns its bad byte into U+FFFD.
func TestFileEntryRawNamesRoundTrip(t *testing.T) {
	in := FileEntry{Name: "caf\xe9", Path: "/d/caf\xe9", NameB64: []byte("caf\xe9"), PathB64: []byte("/d/caf\xe9")}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out FileEntry
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Name != "caf�" {
		t.Fatalf("Name = %q, want the U+FFFD a JSON string carries", out.Name)
	}
	if out.RawName() != "caf\xe9" || out.RawPath() != "/d/caf\xe9" {
		t.Fatalf("raw = %q %q", out.RawName(), out.RawPath())
	}
	// An older agent sends no raw copies: the names are used as they are.
	var old FileEntry
	if err := json.Unmarshal([]byte(`{"name":"b","path":"/b","size":0,"mode":0,"is_dir":false,"mod_time":"2026-01-01T00:00:00Z"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.RawName() != "b" || old.RawPath() != "/b" {
		t.Fatalf("raw of an old entry = %q %q", old.RawName(), old.RawPath())
	}
}
