// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package core

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const consoleSizesEnv = "FLEET_TEST_CONSOLE_SIZES"

// TestHelperConsoleSizes is not a test: run in a console by the test below, it
// writes the size it opens with and the next one it sees to a file.
func TestHelperConsoleSizes(t *testing.T) {
	path := os.Getenv(consoleSizesEnv)
	if path == "" {
		t.Skip("run by TestLocalWindowSizeFollowsTheConsole")
	}
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	changed, stop := windowChanges()
	defer stop()
	last := localWindowSize()
	fmt.Fprintf(out, "%dx%d\n", last.cols, last.rows)
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); <-changed {
		if now := localWindowSize(); now != last {
			fmt.Fprintf(out, "%dx%d\n", now.cols, now.rows)
			return
		}
	}
}

// #97: on Windows the size of the console was asked for through standard
// input, which has none, and nothing followed a resize: every remote terminal
// was 80 columns wide.
func TestLocalWindowSizeFollowsTheConsole(t *testing.T) {
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		t.Fatal(err)
	}
	var console windows.Handle
	if err := windows.CreatePseudoConsole(windows.Coord{X: 216, Y: 60}, inR, outW, 0, &console); err != nil {
		t.Fatalf("CreatePseudoConsole: %v", err)
	}
	_ = windows.CloseHandle(inR)
	_ = windows.CloseHandle(outW)
	drained := make(chan struct{})
	go func() { // the console stops when nobody reads its output
		defer close(drained)
		f := os.NewFile(uintptr(outR), "console output")
		defer f.Close()
		_, _ = io.Copy(io.Discard, f)
	}()
	defer func() {
		windows.ClosePseudoConsole(console)
		_ = windows.CloseHandle(inW)
		<-drained
	}()

	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatal(err)
	}
	defer attributes.Delete()
	// The attribute's value is the console handle itself, not a pointer to it.
	if err := attributes.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&console)), unsafe.Sizeof(console)); err != nil {
		t.Fatal(err)
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attributes.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	// Without this the child gets this test's own redirected output.
	startup.Flags = windows.STARTF_USESTDHANDLES

	sizes := filepath.Join(t.TempDir(), "sizes")
	t.Setenv(consoleSizesEnv, sizes) // the child inherits this environment
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command, err := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{exe, "-test.run=^TestHelperConsoleSizes$"}))
	if err != nil {
		t.Fatal(err)
	}
	var process windows.ProcessInformation
	if err := windows.CreateProcess(nil, command, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT, nil, nil, &startup.StartupInfo, &process); err != nil {
		t.Fatalf("CreateProcess: %v", err)
	}
	defer windows.CloseHandle(process.Process)
	defer windows.CloseHandle(process.Thread)

	waitSizes := func(want string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			got, _ := os.ReadFile(sizes)
			if strings.TrimSpace(strings.ReplaceAll(string(got), "\n", " ")) == want {
				return
			}
			if time.Now().After(deadline) {
				_ = windows.TerminateProcess(process.Process, 1)
				t.Fatalf("sizes seen = %q, want %q", got, want)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	waitSizes("216x60")
	if err := windows.ResizePseudoConsole(console, windows.Coord{X: 120, Y: 40}); err != nil {
		t.Fatalf("ResizePseudoConsole: %v", err)
	}
	waitSizes("216x60 120x40")
	if _, err := windows.WaitForSingleObject(process.Process, 20000); err != nil {
		t.Fatal(err)
	}
}
