// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/transport"
	"github.com/cenvero/fleet/internal/update"
)

type client struct {
	t      *testing.T
	server *httptest.Server
	home   string
	app    *core.App

	mu     sync.Mutex
	topics []string
}

func newClient(t *testing.T) *client {
	t.Helper()
	home := testutil.CanonicalTempDir(t)
	testutil.SetHome(t, home)
	configDir := filepath.Join(home, "fleet")
	if _, err := core.Initialize(core.InitOptions{ConfigDir: configDir, Alias: "fleet", DefaultMode: transport.ModeDirect,
		CryptoAlgorithm: "ed25519", UpdateChannel: "stable", UpdatePolicy: update.PolicyNotifyOnly}); err != nil {
		t.Fatal(err)
	}
	app, err := core.Open(configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	for _, name := range []string{"web-01", "web-02", "db-01"} {
		if err := app.AddServer(core.ServerRecord{Name: name, Address: "10.0.0.1", Mode: transport.ModeReverse}); err != nil {
			t.Fatal(err)
		}
	}
	tags := core.NewTagStore(configDir)
	for _, name := range []string{"web-01", "web-02"} {
		if err := tags.SetTags(name, map[string]string{"role": "web"}); err != nil {
			t.Fatal(err)
		}
	}
	c := &client{t: t, home: home, app: app}
	api := New(app, func(topic string) { c.mu.Lock(); c.topics = append(c.topics, topic); c.mu.Unlock() })
	c.server = httptest.NewServer(api)
	t.Cleanup(func() { api.Close(); c.server.Close() })
	return c
}

type m = map[string]any

// do sends a request and checks the status, and the code of an error.
func (c *client) do(method, path string, body any, status int, code ...string) m {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, c.server.URL+Prefix+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		c.t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	var answer m
	if err := json.Unmarshal(data, &answer); err != nil {
		c.t.Fatalf("%s %s: %v in %s", method, path, err, data)
	}
	if response.StatusCode != status {
		c.t.Fatalf("%s %s: %d %s", method, path, response.StatusCode, data)
	}
	if len(code) > 0 {
		if e, _ := answer["error"].(m); e["code"] != code[0] {
			c.t.Fatalf("%s %s: %s; want %s", method, path, data, code[0])
		}
	}
	return answer
}

func (c *client) write(name, text string) string {
	c.t.Helper()
	path := filepath.Join(c.home, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		c.t.Fatal(err)
	}
	return path
}

func open(path string) string { return "playbook?path=" + url.QueryEscape(path) }

func TestLibrary(t *testing.T) {
	c := newClient(t)
	folders := func(answer m) []any { return answer["folders"].([]any) }
	first := folders(c.do("GET", "library", nil, 200))
	own := first[0].(m)
	if len(first) != 1 || own["own"] != true || own["name"] != "My playbooks" || len(own["playbooks"].([]any)) != 0 {
		t.Fatalf("%v", first)
	}
	c.write("fleet/playbooks/broken.yaml", "name: Broken\nsteps:\n  - name: a\n    aply: x\n")
	c.write("books/shop.yml", "name: Shop\nabout: It.\nhosts: role=web\nsteps:\n  - {name: a, package: {name: x}}\n  - {name: b, apply: y}\n  - {name: c, package: {name: z}}\n")
	c.write("books/site.yml", "- hosts: all\n")
	c.write("books/files/x.yml", "name: no playbook\nsteps: []\n")
	c.do("POST", "library", m{"path": "books"}, 400, "bad-request")
	c.do("POST", "library", m{"path": own["path"]}, 400, "bad-request")
	c.do("POST", "library/remove", m{"path": own["path"]}, 400, "bad-request")
	both := folders(c.do("POST", "library", m{"path": filepath.Join(c.home, "books")}, 200))
	broken := both[0].(m)["playbooks"].([]any)[0].(m)
	if broken["title"] != "Broken" || !strings.Contains(broken["error"].(string), "aply") {
		t.Errorf("%v", broken)
	}
	books := both[1].(m)["playbooks"].([]any)
	shop := books[0].(m)
	if len(books) != 1 || shop["title"] != "Shop" || shop["name"] != "shop.yml" || shop["steps"] != 3.0 || shop["hosts"] != "role=web" || shop["error"] != nil || shop["modified_at"] == nil {
		t.Errorf("%v", books)
	}
	if kinds := shop["kinds"].([]any); !slices.Equal(kinds, []any{"package", "command"}) {
		t.Errorf("kinds %v", kinds)
	}
	c.do("GET", open(filepath.Join(c.home, "books", "site.yml")), nil, 200)
	if left := folders(c.do("POST", "library/remove", m{"path": filepath.Join(c.home, "books")}, 200)); len(left) != 1 {
		t.Errorf("%v", left)
	}
	c.do("GET", open(filepath.Join(c.home, "books", "shop.yml")), nil, 400, "bad-request")
}

func TestCatalogAndStarters(t *testing.T) {
	c := newClient(t)
	catalog := c.do("GET", "catalog", nil, 200)
	if len(catalog["steps"].([]any)) != 8 || len(catalog["options"].([]any)) != 6 {
		t.Errorf("%v", catalog)
	}
	starters := c.do("GET", "starters", nil, 200)["starters"].([]any)
	if len(starters) != 5 {
		t.Fatalf("%v", starters)
	}
	for _, s := range starters {
		id := s.(m)["id"].(string)
		view := c.do("POST", "playbook/new", m{"title": "My " + id, "from": id}, 200)
		if view["title"] != "My "+id || view["error"] != nil || view["own"] != true || float64(len(view["steps"].([]any))) != s.(m)["steps"] {
			t.Errorf("%s: %v", id, view)
		}
	}
	c.do("POST", "playbook/new", m{"title": "x", "from": "none"}, 400, "bad-request")
	if err := core.NewSecretStore(c.app.ConfigDir).Set("deploy-token", "very-secret"); err != nil {
		t.Fatal(err)
	}
	if answer := c.do("GET", "secrets", nil, 200); len(answer) != 1 || !slices.Equal(answer["secrets"].([]any), []any{"deploy-token"}) {
		t.Errorf("%v", answer)
	}
}

func TestEditing(t *testing.T) {
	c := newClient(t)
	c.do("POST", "playbook/new", m{"title": " "}, 400, "bad-playbook")
	first := c.do("POST", "playbook/new", m{"title": "Über den Shop!", "from": ""}, 200)
	second := c.do("POST", "playbook/new", m{"title": "ber den Shop"}, 200)
	if first["name"] != "ber-den-shop.yaml" || second["name"] != "ber-den-shop-2.yaml" || len(first["steps"].([]any)) != 0 || first["error"] == nil {
		t.Fatalf("%v\n%v", first, second)
	}
	path := first["path"].(string)
	edited := m{"title": "The shop", "about": "", "hosts": "role=web", "on_fail": "rollback",
		"inputs":  []any{m{"name": "version", "label": "Version", "about": "", "default": "4.12", "choices": []any{}, "required": false, "secret": ""}},
		"rollout": m{"first": 1, "at_once": 2, "stop_after": 0, "pause": ""},
		"steps": []any{
			m{"name": "Install", "kind": "package", "fields": m{"name": []any{"nginx"}, "state": "installed"}, "options": m{"if_changed": []any{}, "timeout": "5m"}},
			m{"name": "Wait", "kind": "wait", "fields": m{"port": 80, "url": "", "for": "1m"}, "options": m{"retry": m{"times": 3, "wait": "5s"}, "systems": []any{"linux", "darwin"}}},
		}}
	saved := c.do("POST", "playbook", m{"path": path, "digest": first["digest"], "playbook": edited}, 200)
	steps := saved["steps"].([]any)
	if saved["title"] != "The shop" || saved["error"] != nil || !slices.Equal(saved["servers"].([]any), []any{"web-01", "web-02"}) || saved["rollout"].(m)["at_once"] != "2" ||
		steps[0].(m)["summary"] != "Installs nginx" || steps[0].(m)["undo"] != true || steps[1].(m)["fields"].(m)["port"] != 80.0 || steps[1].(m)["options"].(m)["retry"].(m)["times"] != 3.0 {
		t.Errorf("%v", saved)
	}
	if info, err := os.Stat(path); err != nil || !testutil.PermIs(info, 0o600) {
		t.Errorf("%v, %v", info, err)
	}

	c.do("POST", "playbook", m{"path": path, "digest": first["digest"], "playbook": edited}, 409, "changed")
	c.do("POST", "playbook", m{"path": path, "playbook": edited}, 400, "bad-request")
	c.do("POST", "playbook", m{"path": path, "digest": saved["digest"]}, 400, "bad-request")
	steps[1].(m)["fields"].(m)["port"] = 99999
	bad := c.do("POST", "playbook", m{"path": path, "digest": saved["digest"], "playbook": m{"title": "x", "steps": steps}}, 400, "bad-playbook")["error"].(m)
	if bad["step"] != 1.0 || bad["field"] != "port" || strings.Contains(bad["message"].(string), "ine ") {
		t.Errorf("%v", bad)
	}
	bad = c.do("POST", "playbook", m{"path": path, "digest": saved["digest"], "playbook": m{"title": "x", "hosts": "web"}}, 400, "bad-playbook")["error"].(m)
	if _, there := bad["step"]; there || bad["field"] != "hosts" {
		t.Errorf("%v", bad)
	}
	bad = c.do("POST", "playbook", m{"path": path, "digest": saved["digest"], "text": "name: x\nstep: 1\n"}, 400, "bad-playbook")["error"].(m)
	if !strings.HasPrefix(bad["message"].(string), "Line 2: ") {
		t.Errorf("%v", bad)
	}
	if text, _ := os.ReadFile(path); string(text) != saved["text"] {
		t.Errorf("what is wrong was saved:\n%s", text)
	}
	text := c.do("POST", "playbook", m{"path": path, "digest": saved["digest"], "text": "# mine\nname: x\nsteps: [{name: a, apply: b}]\n"}, 200)
	if text["comments"] != true || saved["comments"] != false {
		t.Errorf("%v", text)
	}

	// One that is broken can be opened, to repair it.
	broken := c.write("fleet/playbooks/broken.yaml", "name: Broken\nsteps: 5\n")
	if view := c.do("GET", open(broken), nil, 200); view["error"] == nil || view["text"] != "name: Broken\nsteps: 5\n" || view["digest"] == "" {
		t.Errorf("%v", view)
	}

	outside := c.write("other/x.yaml", "name: x\nsteps: [{name: a, apply: b}]\n")
	c.do("GET", open(outside), nil, 400, "bad-request")
	c.do("GET", open(filepath.Join(c.home, "fleet", "playbooks", "none.yaml")), nil, 404, "not-found")
	c.do("GET", open("x.yaml"), nil, 400, "bad-request")
	c.do("GET", open(filepath.Join(c.home, "fleet", "playbooks", "..", "config.toml")), nil, 404, "not-found")
	c.do("POST", "playbook", m{"path": outside, "digest": "x", "text": "name: y"}, 400, "bad-request")
	c.do("POST", "playbook/remove", m{"path": outside}, 400, "bad-request")
	if runtime.GOOS != "windows" {
		link := filepath.Join(c.home, "fleet", "playbooks", "link.yaml")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		c.do("POST", "playbook", m{"path": link, "digest": "x", "text": "name: y"}, 400, "bad-request")
		c.do("POST", "playbook/remove", m{"path": link}, 400, "bad-request")
	}
	c.do("POST", "library", m{"path": filepath.Dir(outside)}, 200)
	c.do("POST", "playbook/remove", m{"path": outside}, 400, "bad-request")
	c.do("POST", "playbook/file", m{"path": outside, "source": outside}, 400, "bad-request")
	c.do("POST", "playbook/remove", m{"path": path}, 200)
	c.do("GET", open(path), nil, 404, "not-found")
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Contains(c.topics, TopicLibrary) {
		t.Errorf("topics %v", c.topics)
	}
}

// Other programs change playbooks, too.
func TestLibraryNoticesOtherPrograms(t *testing.T) {
	c := newClient(t)
	c.write("books/a.yaml", "name: a\nsteps: []\n")
	c.do("POST", "library", m{"path": filepath.Join(c.home, "books")}, 200)
	for what, change := range map[string]func(){
		"a new one":     func() { c.write("fleet/playbooks/new.yaml", "name: new\nsteps: []\n") },
		"a changed one": func() { c.write("books/a.yaml", "name: other\nsteps: []\n") },
	} {
		time.Sleep(2500 * time.Millisecond) // what the request itself caused is over
		count := func() int {
			c.mu.Lock()
			defer c.mu.Unlock()
			return len(slices.DeleteFunc(slices.Clone(c.topics), func(topic string) bool { return topic != TopicLibrary }))
		}
		before := count()
		change()
		for end := time.Now().Add(30 * time.Second); count() == before; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("nobody noticed %s", what)
			}
		}
	}
}

func TestAddFile(t *testing.T) {
	c := newClient(t)
	path := c.do("POST", "playbook/new", m{"title": "Shop"}, 200)["path"].(string)
	add := func(source string) string {
		t.Helper()
		return c.do("POST", "playbook/file", m{"path": path, "source": source}, 200)["from"].(string)
	}
	one := c.write("a/shop.conf", "one")
	if got := add(one); got != "files/shop.conf" {
		t.Error(got)
	}
	if got := add(one); got != "files/shop.conf" {
		t.Errorf("the same file again: %s", got)
	}
	if got := add(c.write("b/shop.conf", "two")); got != "files/shop-2.conf" {
		t.Error(got)
	}
	if got := add(c.write("c/shop.conf", "two")); got != "files/shop-2.conf" {
		t.Error(got)
	}
	files := filepath.Join(filepath.Dir(path), "files")
	if data, err := os.ReadFile(filepath.Join(files, "shop.conf")); err != nil || string(data) != "one" {
		t.Errorf("%s, %v", data, err)
	}
	if info, err := os.Stat(filepath.Join(files, "shop-2.conf")); err != nil || !testutil.PermIs(info, 0o600) {
		t.Errorf("%v, %v", info, err)
	}
	refused := func(source string) {
		t.Helper()
		c.do("POST", "playbook/file", m{"path": path, "source": source}, 400, "bad-request")
	}
	refused(filepath.Join(c.home, "a"))
	refused(filepath.Join(c.home, "none"))
	refused("a/shop.conf")
	refused(core.ConfigPath(c.app.ConfigDir)) // Fleet's own
	big := c.write("big", "")
	if err := os.Truncate(big, 9_000_000); err != nil {
		t.Fatal(err)
	}
	refused(big)
	if runtime.GOOS == "windows" {
		return
	}
	// A link in the place of the folder, or of a file in it, leads nowhere.
	elsewhere := filepath.Join(c.home, "elsewhere")
	if err := os.Mkdir(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "x"), filepath.Join(files, "new.conf")); err != nil {
		t.Fatal(err)
	}
	if got := add(c.write("d/new.conf", "x")); got != "files/new-2.conf" {
		t.Error(got)
	}
	if err := os.RemoveAll(files); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, files); err != nil {
		t.Fatal(err)
	}
	refused(one)
	if left, _ := os.ReadDir(elsewhere); len(left) != 0 {
		t.Errorf("written outside: %v", left)
	}
}
