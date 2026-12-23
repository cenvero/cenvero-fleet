// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package proto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestEncodeDecodeRoundTrip(t *testing.T) {
	t.Parallel()

	original := Envelope{
		Type:              EnvelopeTypeRequest,
		ProtocolVersion:   CurrentProtocolVersion,
		RequestID:         "req-1",
		Action:            "service.restart",
		Capabilities:      []string{"service.manage"},
		DeadlineUnixMilli: 1893456000123,
		Payload: map[string]any{
			"server":  "web-01",
			"service": "nginx",
		},
	}

	var buf bytes.Buffer
	if err := Encode(&buf, original); err != nil {
		t.Fatalf("Encode() error = %v", err)
	}

	decoded, err := Decode(&buf)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}

	if decoded.Action != original.Action {
		t.Fatalf("decoded action = %s, want %s", decoded.Action, original.Action)
	}
	if decoded.RequestID != original.RequestID {
		t.Fatalf("decoded request id = %s, want %s", decoded.RequestID, original.RequestID)
	}
	if decoded.DeadlineUnixMilli != original.DeadlineUnixMilli {
		t.Fatalf("decoded deadline = %d, want %d", decoded.DeadlineUnixMilli, original.DeadlineUnixMilli)
	}
}

// rawFrame is a length prefix followed by body, whatever either says.
func rawFrame(header uint32, body string) []byte {
	return append(binary.BigEndian.AppendUint32(nil, header), body...)
}

// Decode is the first parser of a peer's bytes: each kind of bad frame is
// refused for its own reason.
func TestDecodeRefusesBadFrames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		frame []byte
		want  string
	}{
		{"zero length", rawFrame(0, ""), "greater than zero"},
		{"zero length, framed", rawFrame(binaryFrameFlag, ""), "greater than zero"},
		{"one byte over the limit", rawFrame(MaxEnvelopeSize+1, ""), "exceeds maximum allowed size"},
		{"largest length", rawFrame(0x7fffffff, ""), "exceeds maximum allowed size"},
		{"not JSON", rawFrame(5, "hello"), "unmarshal envelope"},
		{"neither action nor type", rawFrame(2, "{}"), "both action and type are empty"},
		{"no attachment length", rawFrame(uint32(len(`{"action":"x"}`))|binaryFrameFlag, `{"action":"x"}`), "read binary frame length"},
	} {
		if _, err := Decode(bytes.NewReader(c.frame)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Decode() error = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestEncodeRefusesOversizedMessages(t *testing.T) {
	t.Parallel()
	for name, env := range map[string]Envelope{
		"body":       {Action: "x", Payload: strings.Repeat("a", MaxEnvelopeSize)},
		"attachment": {Action: "x", Binary: make([]byte, MaxBinaryFrameBytes+1)},
	} {
		var buf bytes.Buffer
		if err := Encode(&buf, env); err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
			t.Errorf("%s: Encode() error = %v, want the size limit", name, err)
		}
		if buf.Len() != 0 {
			t.Errorf("%s: %d bytes were written before the refusal", name, buf.Len())
		}
	}
}

// largestRead records the largest buffer its reader was asked to fill.
type largestRead struct {
	r       io.Reader
	largest int
}

func (l *largestRead) Read(p []byte) (int, error) {
	l.largest = max(l.largest, len(p))
	return l.r.Read(p)
}

// FND-0231: a peer that announces 16 MiB and sends nothing gets a small
// buffer, for the envelope and for the attachment alike.
func TestDecodeAllocatesAsBytesArrive(t *testing.T) {
	t.Parallel()
	body := `{"action":"x"}`
	blobHeader := binary.BigEndian.AppendUint32(rawFrame(uint32(len(body))|binaryFrameFlag, body), MaxBinaryFrameBytes)
	for name, frame := range map[string][]byte{
		"envelope":   rawFrame(MaxEnvelopeSize, ""),
		"attachment": blobHeader,
	} {
		r := &largestRead{r: bytes.NewReader(frame)}
		if _, err := Decode(r); err == nil {
			t.Fatalf("%s: a truncated message decoded", name)
		}
		// A pooled buffer may already be larger than the first step.
		if r.largest > maxPooledCodecBuffer {
			t.Errorf("%s: %d bytes were allocated for a message that never came", name, r.largest)
		}
	}
}

// Messages larger than the first read step are put together correctly.
func TestLargeMessagesRoundTrip(t *testing.T) {
	t.Parallel()
	for _, size := range []int{firstReadBytes - 1, firstReadBytes, firstReadBytes + 1, 4*firstReadBytes + 1, 5 << 20} {
		blob := make([]byte, size)
		for i := range blob {
			blob[i] = byte(i * 31 >> 3)
		}
		text := strings.Repeat("0123456789abcdef", size/16)
		var buf bytes.Buffer
		if err := Encode(&buf, Envelope{Action: "x", Payload: text, Binary: blob}); err != nil {
			t.Fatal(err)
		}
		got, err := Decode(&buf)
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		payload, err := DecodePayload[string](got.Payload)
		if err != nil || payload != text || !bytes.Equal(got.Binary, blob) {
			t.Fatalf("size %d: the message changed on the way (payload error %v)", size, err)
		}
	}
}

// FND-0233: a file whose mtime JSON cannot express must not make the listing
// it is in unencodable; every other mtime is sent as it is.
func TestFileEntryModTimeOutsideJSONRangeIsClamped(t *testing.T) {
	t.Parallel()
	normal := time.Date(2026, 5, 4, 3, 2, 1, 987654321, time.UTC)
	first, last := time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	for _, c := range []struct{ mtime, want time.Time }{
		{normal, normal},
		{first, first},
		{last, last},
		{time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), last},
		{time.Unix(1<<40, 0).UTC(), last},
		{time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC), first},
	} {
		listing := FileListResult{Entries: []FileEntry{{Name: "x", Size: 3, ModTime: c.mtime, NameB64: []byte{0xff}}}}
		data, err := json.Marshal(listing)
		if err != nil {
			t.Fatalf("mtime %s: %v", c.mtime, err)
		}
		var got FileListResult
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		entry := got.Entries[0]
		if !entry.ModTime.Equal(c.want) || entry.Name != "x" || entry.Size != 3 || !bytes.Equal(entry.NameB64, []byte{0xff}) {
			t.Errorf("mtime %s arrives as %+v, want %s", c.mtime, entry, c.want)
		}
	}
}
