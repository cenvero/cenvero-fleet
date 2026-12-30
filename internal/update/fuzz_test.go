// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// A signature file is read strictly: what is accepted has one form only.
func FuzzParsePQSignature(f *testing.F) {
	key, trusted := newTestPQKey(f, KeyStatusCurrent)
	good, err := SignPQ(key, "release-archive", "fleet", []byte("x"))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good)
	f.Add([]byte(strings.Replace(string(good), "name: fleet", "name: fleet\r", 1)))
	f.Fuzz(func(t *testing.T, data []byte) {
		sig, err := ParsePQSignature(data)
		if err == nil {
			text, err := sig.MarshalText()
			if err != nil {
				return // it is not one that fleet would write
			}
			if again, err := ParsePQSignature(text); err != nil || !reflect.DeepEqual(again, sig) {
				t.Fatalf("%+v became %+v, %v", sig, again, err)
			}
		}
		if err := VerifyPQ([]TrustedKey{trusted}, "release-archive", "fleet", []byte("another"), data); err == nil {
			t.Fatal("a signature of something else was accepted")
		}
	})
}

// Nothing is read out of a manifest that is not signed.
func FuzzVerifyManifest(f *testing.F) {
	f.Add([]byte(`{"version":1,"channels":{"stable":{"version":"v3.0.0"}}}`), []byte("untrusted comment: x\nAAAA\n"), []byte("x"))
	f.Add([]byte(`{}`), []byte(""), []byte(""))
	f.Fuzz(func(t *testing.T, body, minisig, pq []byte) {
		if m, err := VerifyManifest(body, minisig, pq, time.Unix(1, 0), true); err == nil {
			t.Fatalf("accepted without a signature: %+v", m)
		}
	})
}
