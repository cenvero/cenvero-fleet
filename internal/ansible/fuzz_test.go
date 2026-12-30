// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/cenvero/fleet/internal/safetext"
)

// What a playbook prints has parts that come from servers. It never makes the parser
// panic, and no text that is kept or shown drives a terminal or is endless.
func FuzzParser(f *testing.F) {
	f.Add([]byte(`{"_event":"v2_playbook_on_play_start","play":{"name":"p"}}`+"\n"+`{"_event":"v2_playbook_on_task_start","task":{"id":"1","name":"t","path":"/x/site.yml:3"}}`+"\n"+
		`{"_event":"v2_runner_on_ok","task":{"id":"1"},"hosts":{"web-01":{"changed":true,"stdout":"\u001b[2J","results":[{"item":"a","msg":"b"}],"diff":[{"before":"a","after":"b"}]}}}`), true)
	f.Add([]byte(`{"_event":"v2_playbook_on_stats","stats":{"web-01":{"ok":1,"failures":-9}}}`), true)
	f.Add([]byte("PLAY [p] ****\n\nTASK [t] ****\nchanged: [web-01] => {\n    \"msg\": \"x\"\n}\nfatal: [db-01]: UNREACHABLE! => {\"msg\": \"\\u001b]0;x\\u0007\"}\n\nPLAY RECAP ****\nweb-01 : ok=1 changed=1 unreachable=0 failed=0\n"), false)
	f.Add([]byte("TASK [t] ****\nchanged: [w\x05\xff\xff\x051]\n"), false)
	f.Fuzz(func(t *testing.T, data []byte, asJSON bool) {
		check := func(v any) {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			var read any
			if err := json.Unmarshal(raw, &read); err != nil {
				t.Fatal(err)
			}
			eachText(read, func(s string) {
				if safetext.Terminal(s, true) != s || len(s) > 1<<20 {
					t.Fatalf("%.200q in %.400s", s, raw)
				}
			})
		}
		p := newParser("/x", []string{"web-01", "db-01"}, func(s string) string { return s }, func(e Event) { check(e) }, func(r []Recap) { check(r) })
		for line := range bytes.Lines(data) {
			if asJSON {
				p.jsonLine(line)
			} else {
				p.textLine(line)
			}
		}
		p.finish()
	})
}

func eachText(v any, see func(string)) {
	switch v := v.(type) {
	case string:
		see(v)
	case []any:
		for _, one := range v {
			eachText(one, see)
		}
	case map[string]any:
		for key, one := range v {
			see(key)
			eachText(one, see)
		}
	}
}
