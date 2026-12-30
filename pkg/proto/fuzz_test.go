// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package proto

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// What the other side of a connection sends is read without trust: it never makes
// Decode panic, and what it does read can be sent again and means the same.
func FuzzDecode(f *testing.F) {
	frame := func(header uint32, body string) []byte {
		return append(binary.BigEndian.AppendUint32(nil, header), body...)
	}
	f.Add(frame(2, "{}"))
	f.Add(frame(1<<31|2, "{}"))
	f.Add(frame(0, ""))
	f.Add(frame(^uint32(0), "x"))
	f.Add(frame(MaxEnvelopeSize, "{"))
	for _, env := range []Envelope{
		{Type: EnvelopeTypeRequest, RequestID: "1", Action: "hello", Payload: HelloPayload{}},
		{Type: EnvelopeTypeResponse, RequestID: "2", Payload: map[string]any{"a": []any{1.5, nil, "x"}}},
	} {
		var b bytes.Buffer
		if err := Encode(&b, env); err != nil {
			f.Fatal(err)
		}
		f.Add(b.Bytes())
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		env, err := Decode(bytes.NewReader(data))
		if err != nil {
			return
		}
		_, _ = DecodeHelloPayload(env.Payload)
		var b bytes.Buffer
		if err := Encode(&b, env); err != nil {
			return // larger when it is written again, for one
		}
		again, err := Decode(&b)
		if err != nil || again.Type != env.Type || again.RequestID != env.RequestID || again.Action != env.Action {
			t.Fatalf("%+v became %+v, %v", env, again, err)
		}
	})
}
