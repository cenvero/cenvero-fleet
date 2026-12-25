// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/spf13/cobra"
)

// closedStdout makes os.Stdout a pipe whose reader has gone.
func closedStdout(t *testing.T) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	t.Cleanup(func() {
		os.Stdout = orig
		_ = w.Close()
	})
}

// #98: `fleet file cat big | head` stops reading from the server, prints no
// error, and exits like any program that SIGPIPE ended.
func TestClosedStdoutEndsACommandQuietly(t *testing.T) {
	dir, fake := setupRecordingAgent(t, "", map[string]string{"web": "linux"})
	fake.content = bytes.Repeat([]byte("0123456789abcde\n"), 1<<20) // 16 MiB, several chunks
	closedStdout(t)
	for _, args := range [][]string{
		{"file", "cat", "web", "/big"},
		{"file", "stat", "web", "/big"},
		{"context", "--summary"},
	} {
		var stderr bytes.Buffer
		root := NewRootCommand()
		root.SetErr(&stderr)
		root.SetArgs(append([]string{"--config-dir", dir}, args...))
		if code := exitStatus(root.Execute()); code != 141 {
			t.Errorf("%v: exit status %d, want 141", args, code)
		}
		if stderr.Len() != 0 {
			t.Errorf("%v: stderr %q, want nothing", args, stderr.String())
		}
	}
	// The first write already fails, so the rest of the file is not fetched.
	if fake.reads != 1 {
		t.Errorf("%d chunks were read from the server, want 1", fake.reads)
	}
}

// Only this process's own stdout ends quietly. The same error from a
// connection, a local file or another pipe is a failure.
func TestOtherBrokenPipesAreStillReported(t *testing.T) {
	closedStdout(t)
	_, stdoutErr := os.Stdout.Write([]byte("x"))
	if stdoutErr == nil {
		t.Fatal("writing to a pipe without a reader worked")
	}
	var errno syscall.Errno
	if !errors.As(stdoutErr, &errno) {
		t.Fatalf("no errno in %v", stdoutErr)
	}
	for _, c := range []struct {
		name string
		err  error
		code int
	}{
		{"no error", nil, 0},
		{"stdout", stdoutErr, 141},
		{"stdout, wrapped", fmt.Errorf("print: %w", stdoutErr), 141},
		{"connection", &net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", errno)}, 1},
		{"another file", &fs.PathError{Op: "write", Path: "/srv/fifo", Err: errno}, 1},
		{"stdout, disk full", &fs.PathError{Op: "write", Path: os.Stdout.Name(), Err: syscall.ENOSPC}, 1},
		{"a server's message", errors.New("write /dev/stdout: broken pipe"), 1},
	} {
		if code := exitStatus(c.err); code != c.code {
			t.Errorf("%s: exit status %d, want %d", c.name, code, c.code)
		}
	}

	// A command that fails that way still prints its error.
	remote := &net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", errno)}
	var stderr bytes.Buffer
	cmd := &cobra.Command{Use: "x", SilenceUsage: true, RunE: func(*cobra.Command, []string) error { return remote }}
	installClosedStdoutCheck(cmd)
	cmd.SetErr(&stderr)
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err == nil || !strings.Contains(stderr.String(), "Error: write tcp") {
		t.Errorf("err %v, stderr %q; want the error printed", err, stderr.String())
	}
}

// A command that keeps going, such as a live mirror, is told to stop.
func TestClosedStdoutWriterStops(t *testing.T) {
	stopped := 0
	w := &closedStdoutWriter{Writer: io.Discard, stop: func() { stopped++ }}
	if _, err := io.WriteString(w, "x"); err != nil || stopped != 0 {
		t.Fatalf("a good write: err %v, stopped %d", err, stopped)
	}
	closedStdout(t)
	w.Writer = os.Stdout
	if _, err := io.WriteString(w, "x"); err == nil || stopped != 1 || !stdoutClosed(w.err) {
		t.Fatalf("a closed stdout: err %v, stopped %d, kept %v", err, stopped, w.err)
	}
}

// Following a journal ends with the first line nobody reads.
func TestJournalFollowStopsWhenItsReaderHasGone(t *testing.T) {
	closedStdout(t)
	if err := printJournalLines(os.Stdout, []string{"one", "two"}, ""); !stdoutClosed(err) {
		t.Fatalf("err = %v, want the closed stdout", err)
	}
}
