// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/testutil"
	"github.com/cenvero/fleet/internal/webui"
)

// limitsRig has a home folder and a controller with something to protect. up is
// an ordinary folder with in/f and in/sub/g, and each protected folder has the
// same names, so that up can be put in the place of either.
type limitsRig struct {
	t             *testing.T
	home, dir, up string
	protected     []string
	limits        *localLimits
	fake          *fakeExecRPC
}

const ordinary, secret = "ordinary\n", "TOP-SECRET-"

func newLimitsRig(t *testing.T) *limitsRig {
	t.Helper()
	operator := actingOperator
	t.Cleanup(func() { actingOperator = operator })
	r := &limitsRig{t: t, home: testutil.CanonicalTempDir(t)}
	testutil.SetHome(t, r.home)
	r.dir, r.fake = setupExecFanout(t, map[string]fakeExecBehavior{"srv-01": {}}, nil)
	r.up = filepath.Join(testutil.CanonicalTempDir(t), "up")
	r.protected = []string{filepath.Join(r.home, ".ssh"), filepath.Join(r.dir, "keys")}
	for _, folder := range append([]string{r.up}, r.protected...) {
		if err := os.MkdirAll(filepath.Join(folder, "in", "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		text := ordinary
		if folder != r.up {
			text = secret + "\n"
		}
		mustWrite(t, filepath.Join(folder, "in", "f"), text, 0o600)
		mustWrite(t, filepath.Join(folder, "in", "sub", "g"), text, 0o600)
	}
	app, err := core.Open(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	r.limits = &localLimits{guard: webui.NewPathGuard(app), configDir: r.dir, command: "test", operator: "token:agent", who: "a scoped token"}
	return r
}

func (r *limitsRig) link(target, name string) {
	r.t.Helper()
	if err := os.Symlink(target, name); err != nil {
		r.t.Skipf("no links here: %v", err)
	}
}

// swap puts a link to folder in the place of up.
func (r *limitsRig) swap(folder string) {
	r.t.Helper()
	if err := os.Rename(r.up, r.up+".old"); err != nil {
		r.t.Fatal(err)
	}
	r.link(folder, r.up)
}

func (r *limitsRig) back() {
	r.t.Helper()
	if err := errors.Join(os.Remove(r.up), os.Rename(r.up+".old", r.up)); err != nil {
		r.t.Fatal(err)
	}
}

// intact reports a change in the protected folders.
func (r *limitsRig) intact() {
	r.t.Helper()
	for _, folder := range r.protected {
		for _, name := range []string{"f", filepath.Join("sub", "g")} {
			if data, err := os.ReadFile(filepath.Join(folder, "in", name)); err != nil || string(data) != secret+"\n" {
				r.t.Errorf("%s was changed: %q, %v", name, data, err)
			}
		}
		if entries, err := os.ReadDir(filepath.Join(folder, "in")); err != nil || len(entries) != 2 {
			r.t.Errorf("something was made in %s: %v, %v", folder, entries, err)
		}
	}
}

func refusedByLimits(err error) bool {
	return err != nil && strings.Contains(err.Error(), "denied: a scoped token cannot read or write")
}

// A path that was fine can lead to a key a moment later. What a scoped token
// reads is what was looked at.
func TestAScopedTokenGetsNothingThatIsSwappedIn(t *testing.T) {
	r := newLimitsRig(t)
	tok, err := core.NewTokenStore(r.dir).Create(core.Token{Name: "agent", Servers: []string{"srv-01"}, DestructiveAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_TOKEN", tok.ID)
	t.Cleanup(func() { testHookPathChecked = nil })
	file, tree := filepath.Join(r.up, "in", "f"), filepath.Join(r.up, "in")
	for name, args := range map[string][]string{
		"upload":       {"file", "upload", "srv-01", file, "/tmp/x"},
		"upload -r":    {"file", "upload", "-r", "srv-01", tree, "/tmp/x"},
		"sync":         {"sync", "srv-01", tree, "/tmp/x", "--dry-run"},
		"script":       {"exec", "srv-01", "--script", file},
		"secret file":  {"exec", "srv-01", "--secret-file", "KEY=" + file, "env"},
		"edit content": {"file", "edit", "srv-01", "/tmp/x", "--content", file, "--create"},
		"edit list":    {"file", "edit", "srv-01", "/tmp/x", "--edits", file},
	} {
		for _, folder := range r.protected {
			t.Run(name+" "+filepath.Base(folder), func(t *testing.T) {
				swapped := false
				testHookPathChecked = func(string) {
					if !swapped {
						swapped = true
						r.swap(folder)
					}
				}
				calls := r.fake.calls.Load()
				res := runExecFleet(t, r.dir, args...)
				if swapped {
					r.back()
				}
				if !swapped || !refusedByLimits(res.err) || strings.Contains(res.combined, secret) {
					t.Errorf("%v\n%s", res.err, res.combined)
				}
				if r.fake.calls.Load() != calls {
					t.Error("something was sent to the server")
				}
			})
		}
	}
	testHookPathChecked = nil
	audit, err := os.ReadFile(filepath.Join(r.dir, "logs", "_audit.log"))
	if err != nil || !strings.Contains(string(audit), "protected controller location") {
		t.Errorf("the audit log says nothing about it: %v", err)
	}
	// Left alone, the same files are read.
	if res := runExecFleet(t, r.dir, "exec", "srv-01", "--secret-file", "KEY="+file, "env"); res.err != nil {
		t.Errorf("%v", res.err)
	}
}

func TestLimitsOnFoldersToWriteIn(t *testing.T) {
	r := newLimitsRig(t)
	for _, folder := range r.protected {
		r.swap(folder)
		for name, open := range map[string]func() (*os.Root, error){
			"parent":            func() (*os.Root, error) { return r.limits.OpenParent(filepath.Join(r.up, "in", "new")) },
			"parent, not there": func() (*os.Root, error) { return r.limits.OpenParent(filepath.Join(r.up, "in", "a", "b", "new")) },
			"tree":              func() (*os.Root, error) { return r.limits.OpenTree(filepath.Join(r.up, "in"), 0o700, false) },
			"tree, not there":   func() (*os.Root, error) { return r.limits.OpenTree(filepath.Join(r.up, "in", "a", "b"), 0o700, true) },
		} {
			if dir, err := open(); !refusedByLimits(err) {
				t.Errorf("%s: %v, %v", name, dir, err)
			}
		}
		r.intact()
		r.back()
	}
	// A folder with something to protect in it is refused as a whole.
	for _, folder := range []string{r.home, filepath.Dir(r.home), r.dir, filepath.Dir(r.dir)} {
		if dir, err := r.limits.OpenTree(folder, 0o700, false); !refusedByLimits(err) {
			t.Errorf("%s: %v, %v", folder, dir, err)
		}
	}
	// The rest of the home folder is not.
	for _, path := range []string{filepath.Join(r.home, "new"), filepath.Join(r.up, "a", "b", "new"), filepath.Join(r.up, "in", "f")} {
		dir, err := r.limits.OpenParent(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		_ = dir.Close()
	}
	if _, err := r.limits.OpenParent(filepath.Join(r.home, ".new")); !refusedByLimits(err) {
		t.Errorf("a new file of the settings: %v", err)
	}
	made := filepath.Join(r.up, "c", "d")
	dir, err := r.limits.OpenTree(made, 0o500, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = dir.Close()
	if info, err := os.Stat(filepath.Dir(made)); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0o700 != 0o700) {
		t.Errorf("the folder above it: %v, %v", info, err)
	}
	if _, err := r.limits.OpenTree(filepath.Join(r.up, "none"), 0, false); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a folder that is not there: %v", err)
	}
}

func TestLimitsOnAnExport(t *testing.T) {
	r := newLimitsRig(t)
	for _, folder := range r.protected {
		r.swap(folder)
		for _, name := range []string{"f", "new", filepath.Join("sub", "g")} {
			for _, appending := range []bool{false, true} {
				if err := r.limits.writeExport(filepath.Join(r.up, "in", name), []byte("x"), appending); !refusedByLimits(err) {
					t.Errorf("%s: %v", name, err)
				}
			}
		}
		r.intact()
		r.back()
	}
	for i, target := range []string{filepath.Join(r.protected[0], "in", "f"), filepath.Join(r.protected[1], "in", "f"), filepath.Join(r.home, ".new")} {
		link := filepath.Join(r.up, "link"+string(rune('0'+i)))
		r.link(target, link)
		if err := r.limits.writeExport(link, []byte("x"), false); err == nil {
			t.Errorf("written through a link to %s", target)
		}
	}
	r.intact()
	if _, err := os.Lstat(filepath.Join(r.home, ".new")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file was made: %v", err)
	}

	// With limits or without, an export is written as before.
	r.link(filepath.Join(r.up, "in", "f"), filepath.Join(r.up, "fine"))
	for _, limits := range []*localLimits{nil, r.limits} {
		for _, name := range []string{"export", "fine"} {
			path := filepath.Join(r.up, name)
			if err := errors.Join(limits.writeExport(path, []byte("a longer text\n"), false), limits.writeExport(path, []byte("one\n"), false), limits.writeExport(path, []byte("two\n"), true)); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "one\ntwo\n" {
				t.Errorf("%q, %v", data, err)
			}
		}
		if err := limits.writeExport(filepath.Join(r.up, "none"), []byte("x"), true); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%v", err)
		}
		if err := limits.writeExport(os.DevNull, []byte("x"), false); err != nil {
			t.Error(err)
		}
	}
	if info, err := os.Stat(filepath.Join(r.up, "export")); err != nil || !testutil.PermIs(info, 0o600) {
		t.Errorf("%v, %v", info, err)
	}
}

// Another name of a key is the key.
func TestLimitsSeeAKeyUnderAnotherName(t *testing.T) {
	r := newLimitsRig(t)
	other := filepath.Join(r.up, "other")
	if err := os.Link(filepath.Join(r.dir, "keys", "in", "f"), other); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	info, err := os.Stat(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.limits.CheckSource(other, info); !refusedByLimits(err) {
		t.Errorf("%v", err)
	}
	if err := r.limits.writeExport(other, []byte("x"), false); !refusedByLimits(err) {
		t.Errorf("%v", err)
	}
	r.intact()
	// What was opened is not what the path leads to now.
	if info, err = os.Stat(filepath.Join(r.protected[0], "in", "f")); err != nil {
		t.Fatal(err)
	}
	if err := r.limits.CheckSource(filepath.Join(r.up, "in", "f"), info); err == nil || !strings.Contains(err.Error(), "changed while it was opened") {
		t.Errorf("%v", err)
	}
}
