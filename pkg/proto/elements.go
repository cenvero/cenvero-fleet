// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package proto

import (
	"encoding/json"
	"fmt"
)

// An envelope is at most MaxEnvelopeSize large, but a list in it can become much
// larger in memory than it was on the wire: `0,` or `{},` is an element of a few
// hundred bytes. Checking the length of a list that has been read is too late, so
// the elements are counted before.

// freeElements is how many elements every payload may have, however small it is, and
// bytesPerElement how large the others have to be on average. What fleet sends has
// names in it, and is far from both.
const (
	freeElements    = 250_000
	bytesPerElement = 16
)

// checkElements refuses a payload whose lists would take far more memory than itself.
func checkElements(raw []byte) error {
	if len(raw)/2 <= freeElements { // "0," is the shortest one
		return nil
	}
	return limitElements(raw, freeElements+len(raw)/bytesPerElement)
}

// limitElements refuses JSON that has more than most elements in all its lists.
func limitElements(raw []byte, most int) error {
	n, inString := 0, false
	var lists []bool // of what is open: whether it is a list
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inString {
			switch c {
			case '\\':
				i++
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '[', '{':
			lists = append(lists, c == '[')
			if c != '[' {
				continue
			}
			n++ // its first one
		case ']', '}':
			if len(lists) > 0 {
				lists = lists[:len(lists)-1]
			}
			continue
		case ',':
			if len(lists) == 0 || !lists[len(lists)-1] {
				continue
			}
			n++
		default:
			continue
		}
		if n > most {
			return fmt.Errorf("the payload has more than %d elements in its lists", most)
		}
	}
	return nil
}

// DecodeList is DecodePayload for a payload that is a list, or has one, with at most
// most elements. (One with a few more passes when it has other lists, so callers that
// need the exact number look at it, too.)
func DecodeList[T any](payload any, most int) (T, error) {
	if raw, ok := payload.(json.RawMessage); ok {
		if err := limitElements(raw, most); err != nil {
			var none T
			return none, err
		}
	}
	return DecodePayload[T](payload)
}
