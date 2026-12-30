// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"encoding/json"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestHTMLXMLHighlighterEscapesMalformedTags(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	data, err := assets.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	start := strings.Index(src, "function escHTML")
	end := strings.Index(src[start:], "// ----------------------------------------------------------------- editor")
	if start < 0 || end < 0 {
		t.Fatal("could not isolate highlighter functions")
	}
	highlighter := src[start : start+end]
	inputs := []string{
		`<div title='"><img src=x onerror=alert(1)>'>ok</div>`,
		`<svg><g data-x="</span><script>alert(1)</script>">`,
		`<!-- malformed <img src=x onerror=alert(1)>`,
		`<a href="x" <iframe srcdoc='<script>x</script>'>`,
	}
	payload, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}
	script := highlighter + "\nconst inputs=" + string(payload) + "; console.log(JSON.stringify(inputs.map(x => hlXML(x))));\n"
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("run highlighter: %v\n%s", err, out)
	}
	var highlighted []string
	if err := json.Unmarshal(out, &highlighted); err != nil {
		t.Fatalf("decode node output: %v: %s", err, out)
	}
	if len(highlighted) != len(inputs) {
		t.Fatalf("got %d highlighted values, want %d", len(highlighted), len(inputs))
	}
	allowedSpan := regexp.MustCompile(`</?span(?: class="hl-[a-z]+")?>`)
	for i, got := range highlighted {
		withoutFixedMarkup := allowedSpan.ReplaceAllString(got, "")
		if strings.ContainsAny(withoutFixedMarkup, "<>") {
			t.Errorf("case %d introduced a non-highlighter element: %s", i, got)
		}
		for _, dangerous := range []string{"<script", "<img", "<iframe", "<svg", "<div", "<a "} {
			if strings.Contains(strings.ToLower(got), dangerous) {
				t.Errorf("case %d left dangerous literal %q in output: %s", i, dangerous, got)
			}
		}
		if !strings.Contains(got, "&lt;") {
			t.Errorf("case %d did not preserve escaped source markup: %s", i, got)
		}
	}
}

// Whatever is in a file, highlighting adds its own spans and nothing else: without them
// it is the escaped text of the file, letter by letter. Many files of random pieces are
// tried, always the same ones.
func TestHighlightingChangesNothingButTheColours(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	data, err := assets.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	start := strings.Index(src, "const EXT_LANG")
	end := strings.Index(src, "// ----------------------------------------------------------------- editor")
	if start < 0 || end < start {
		t.Fatal("could not isolate the highlighter")
	}
	script := src[start:end] + `
const names = ["a.json", "a.yaml", "a.toml", "a.md", "a.html", "a.css", "a.txt", "a.py", "a.rb", "a.sh", "a.sql", "a.go", "a.js", "a.c", "a.rs", "Dockerfile", "a.conf", "a", "a.constructor"];
const bits = ["<", ">", "&", '"', "'", "` + "`" + `", "</span>", "<script>alert(1)</script>", "<img src=x onerror=alert(1)>", "&lt;", "#", "//", "/*", "*/", '"""', "\n", "\\", "{", "}", "=", ":", " ", "\u2028", "\0", "x", "1", 'class="', "\ud800", "é", "- ", "<!--", "-->", "**", "_", "[a](b)", "` + "```" + `", "key: ", '"k": ', "[s]", "if "];
let seed = 7;
const next = (n) => { seed = (seed + 0x6d2b79f5) | 0; let t = Math.imul(seed ^ (seed >>> 15), 1 | seed); t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t; return ((t ^ (t >>> 14)) >>> 0) % n; };
for (let i = 0; i < 40000; i++) {
  let text = "";
  for (let k = next(40) + 1; k--; ) text += bits[next(bits.length)];
  const name = names[next(names.length)], html = highlightCode(text, langFor(name));
  if (html.replace(/<span class="hl-[a-z]+">|<\/span>/g, "") !== escHTML(text)) { console.log(name, JSON.stringify(text), "became", JSON.stringify(html)); process.exit(1); }
}
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
