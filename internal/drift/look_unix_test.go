// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build !windows

package drift

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cenvero/fleet/internal/core"
)

// both runs a test with an agent of this release and with one of v2.7.
func both(t *testing.T, test func(t *testing.T, s *server)) {
	for name, old := range map[string]bool{"a new agent": false, "an agent of v2.7": true} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t)
			s.old = old
			test(t, s)
		})
	}
}

func (s *server) capture(path string) core.BaselineEntry {
	s.t.Helper()
	entry, err := Capture(s.t.Context(), s.app, "web-01", path)
	if err != nil {
		s.t.Fatal(err)
	}
	return entry
}

func (s *server) look(path string, entry core.BaselineEntry) File {
	s.t.Helper()
	file, err := Look(s.t.Context(), s.app, "web-01", path, entry)
	if err != nil {
		s.t.Fatal(err)
	}
	return file
}

func (s *server) expect(path string, entry core.BaselineEntry, state string, changes ...string) File {
	s.t.Helper()
	file := s.look(path, entry)
	if file.State != state || !slices.Equal(file.Changes, changes) {
		s.t.Errorf("%s is %s, %q (%s); want %s, %q", path, file.State, file.Changes, file.Why, state, changes)
	}
	return file
}

func (s *server) chmod(path string, mode os.FileMode) {
	s.t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) link(target, path string) {
	s.t.Helper()
	_ = os.Remove(path)
	if err := os.Symlink(target, path); err != nil {
		s.t.Fatal(err)
	}
}

func TestAFileThatIsLookedAfter(t *testing.T) {
	both(t, func(t *testing.T, s *server) {
		path := filepath.Join(s.home, "it's here.conf")
		s.write(path, "one\n", 0o640)
		entry := s.capture(path)
		if entry.Content != "one\n" || entry.SHA256 != core.HashContent("one\n") || entry.Mode != "0640" || entry.Owner == "" || entry.Group == "" || entry.Link != "" {
			t.Fatalf("%+v", entry)
		}
		s.expect(path, entry, Unchanged)
		s.write(path, "two\n", 0o640)
		if file := s.expect(path, entry, Changed); file.SameContent || file.Content != "two\n" {
			t.Errorf("%+v", file)
		}
		// What was captured by a release up to v2.7 goes on as it did.
		old := content("one\n")
		s.write(path, "one\n", 0o777)
		s.expect(path, old, Unchanged)
		s.write(path, "two\n", 0o777)
		s.expect(path, old, Changed)
		_ = os.Remove(path)
		for _, e := range []core.BaselineEntry{old, entry} {
			if file := s.expect(path, e, Missing); !strings.Contains(file.Why, "there is no ") {
				t.Errorf("%q", file.Why)
			}
		}
		if _, err := Capture(t.Context(), s.app, "web-01", path); err == nil || !strings.Contains(err.Error(), "there is no ") {
			t.Errorf("%v", err)
		}
		if _, err := Capture(t.Context(), s.app, "web-01", s.home); err == nil {
			t.Error("a folder was captured")
		}
	})
}

// Large files and such that are no text are compared by their hash.
func TestAFileThatIsNoText(t *testing.T) {
	both(t, func(t *testing.T, s *server) {
		path := filepath.Join(s.home, "latin")
		s.write(path, "caf\xe9\n", 0o600)
		entry := s.capture(path)
		if entry.Content != "caf\uFFFD\n" || entry.SHA256 != core.HashContent("caf\xe9\n") {
			t.Errorf("%+v", entry)
		}
		s.expect(path, entry, Unchanged)
		s.write(path, "caf\xe8\n", 0o600)
		s.expect(path, entry, Changed)
		// An older fleet hashed what it had received.
		if file := s.expect(path, content("caf\uFFFD\n"), Unchanged); !file.Partial {
			t.Error("it is not said that this is only a part")
		}
		big := strings.Repeat("0123456789abcde\n", (MaxText+4096)/16)
		s.write(path, big, 0o600)
		s.expect(path, content(big[:MaxText-100]+"\n"+CutText), Unchanged)
		s.expect(path, content("X"+big[1:MaxText-100]+"\n"+CutText), Changed)
		entry = s.capture(path)
		if Exact(entry.Content) || entry.SHA256 != core.HashContent(big) {
			t.Errorf("%d bytes, %s", len(entry.Content), entry.SHA256)
		}
		s.expect(path, entry, Unchanged)
	})
}

// A link that nobody else can change is part of what is captured, and so is the
// file behind it.
func TestAFileBehindALink(t *testing.T) {
	both(t, func(t *testing.T, s *server) {
		path, available := filepath.Join(s.home, "enabled"), filepath.Join(s.home, "available")
		s.write(available, "one\n", 0o644)
		s.write(filepath.Join(s.home, "other"), "one\n", 0o644)
		s.link("available", path)
		entry := s.capture(path)
		if entry.Link != "available" || entry.Content != "one\n" || entry.Mode != "0644" {
			t.Fatalf("%+v", entry)
		}
		s.expect(path, entry, Unchanged)
		// The same through a link above it, which is not what the path itself is.
		s.link(s.home, filepath.Join(s.home, "up"))
		if through := s.capture(filepath.Join(s.home, "up", "available")); through.Link != "" {
			t.Errorf("%+v", through)
		}
		if through := s.capture(filepath.Join(s.home, "up", "enabled")); through.Link != "available" {
			t.Errorf("%+v", through)
		}
		s.write(available, "two\n", 0o644)
		s.expect(path, entry, Changed)
		s.write(available, "one\n", 0o644)
		s.link("other", path)
		if file := s.expect(path, entry, Changed, "is a link to other now, not to available"); !file.SameContent {
			t.Error("the content is the same")
		}
		_ = os.Remove(path)
		s.write(path, "one\n", 0o644)
		s.expect(path, entry, Changed, "is no link any more; it led to available")
		file := s.capture(path)
		s.link("available", path)
		s.expect(path, file, Changed, "is a link to available now")
		s.expect(path, content("one\n"), Unchanged)

		// Of these only a person can put the first right.
		var byHand *NotRestoredError
		if _, err := Restore(t.Context(), s.app, s.guards, "web-01", path, file, time.Hour); !errors.As(err, &byHand) || !strings.Contains(err.Error(), "there is a link to available in its place now") {
			t.Errorf("%v", err)
		}
		s.link("nowhere", path)
		if s.old {
			s.expect(path, entry, Missing)
		} else {
			s.expect(path, entry, Changed, "is a link to nowhere now, not to available")
		}
		_ = os.Remove(path)
		s.expect(path, entry, Missing)
		if _, err := Restore(t.Context(), s.app, s.guards, "web-01", path, entry, time.Hour); !errors.As(err, &byHand) || !strings.Contains(err.Error(), "it was a link to available") {
			t.Errorf("%v", err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("something was made: %v", err)
		}
	})
}

// Whoever can write to a folder decides what a name in it leads to. That is not
// read, and it is not recorded.
func TestAFileThatSomebodyCanLeadElsewhere(t *testing.T) {
	both(t, func(t *testing.T, s *server) {
		shared, secret := filepath.Join(s.home, "shared"), filepath.Join(s.home, "secret")
		if err := os.Mkdir(shared, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(shared, "app.conf")
		s.write(path, "one\n", 0o644)
		entry := s.capture(path)
		s.write(secret, "TOP-SECRET", 0o600)
		s.chmod(shared, 0o777)
		if s.old {
			// It cannot look without somebody being able to swap the file.
			file := s.expect(path, entry, Unknown)
			if !strings.Contains(file.Why, "shared is a folder that another user can change") || !strings.Contains(file.Why, "fleet agent update web-01") {
				t.Errorf("%q", file.Why)
			}
			if _, err := Capture(t.Context(), s.app, "web-01", path); err == nil || !strings.Contains(err.Error(), "too old to read a file safely") {
				t.Errorf("%v", err)
			}
		} else {
			s.expect(path, entry, Unchanged)
		}
		s.link(secret, path)
		file := s.look(path, entry)
		switch {
		case strings.Contains(fmt.Sprintf("%+v", file), "TOP-SECRET"):
			t.Errorf("it was read: %+v", file)
		case s.old && file.State != Unknown:
			t.Errorf("%+v", file)
		case !s.old && (file.State != Changed || !slices.Equal(file.Changes, []string{"is a link to " + secret + " now"}) || !strings.Contains(file.Why, "another user can change")):
			t.Errorf("%+v", file)
		}
		// Nothing says whether it was so when an older release captured it.
		s.expect(path, content("one\n"), Unknown)
		if _, err := Capture(t.Context(), s.app, "web-01", path); err == nil || !strings.Contains(err.Error(), "another user can change") {
			t.Errorf("%v", err)
		}
		if _, err := Restore(t.Context(), s.app, s.guards, "web-01", path, entry, time.Hour); err == nil {
			t.Error("something was written")
		}
		// A link above it.
		s.link(s.home, filepath.Join(shared, "up"))
		through := filepath.Join(shared, "up", "secret")
		s.expect(through, content("one\n"), Unknown)
		if !s.old {
			s.expect(through, entry, Missing) // it was safe when it was captured
		}
		s.is(secret, "TOP-SECRET", 0o600)
	})
}

// A folder like /tmp, where everybody has their own files.
func TestAFileAmongThoseOfOthers(t *testing.T) {
	both(t, func(t *testing.T, s *server) {
		s.chmod(s.home, 0o777|os.ModeSticky)
		path := filepath.Join(s.home, "mine")
		s.write(path, "one\n", 0o600)
		s.expect(path, s.capture(path), Unchanged)
		if _, err := Capture(t.Context(), s.app, "web-01", "/dev/null"); err == nil || !strings.Contains(err.Error(), "is not a file") {
			t.Errorf("a device: %v", err)
		}
	})
}
