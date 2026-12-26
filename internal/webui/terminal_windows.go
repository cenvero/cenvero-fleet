// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

//go:build windows

package webui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// termSupported reports whether this controller can host terminals: Windows has
// pseudo consoles since Windows 10 1809.
var termSupported = windows.NewLazySystemDLL("kernel32.dll").NewProc("CreatePseudoConsole").Find() == nil

// conPTY is a program in a Windows pseudo console (Windows 10 1809 and later).
type conPTY struct {
	console windows.Handle
	in      *os.File // what the user types
	out     *os.File // what the program shows
	process windows.Handle
	job     windows.Handle

	mu     sync.Mutex
	closed bool // the pseudo console is gone, or going

	done chan struct{} // closed when the program has ended
	code uint32
	err  error
}

// startTermPTY starts cmd in a new pseudo console. os/exec cannot do that, so
// cmd only says what to start; when ctx ends, so does the program.
func startTermPTY(ctx context.Context, cmd *exec.Cmd, cols, rows int) (_ termPTY, err error) {
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	var inRead, inWrite, outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return nil, fmt.Errorf("create a pipe: %w", err)
	}
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		closeHandles(inRead, inWrite)
		return nil, fmt.Errorf("create a pipe: %w", err)
	}
	p := &conPTY{done: make(chan struct{})}
	err = windows.CreatePseudoConsole(consoleSize(cols, rows), inRead, outWrite, 0, &p.console)
	closeHandles(inRead, outWrite) // the console has its own
	if err != nil {
		closeHandles(inWrite, outRead)
		return nil, fmt.Errorf("create a pseudo console: %w", err)
	}
	if err := p.start(cmd); err != nil {
		// Nothing was written to the console yet, so this does not wait for
		// somebody to read.
		windows.ClosePseudoConsole(p.console)
		closeHandles(inWrite, outRead)
		return nil, err
	}
	p.in, p.out = os.NewFile(uintptr(inWrite), "terminal input"), os.NewFile(uintptr(outRead), "terminal output")
	go p.wait()
	go p.stopWith(ctx)
	return p, nil
}

func closeHandles(handles ...windows.Handle) {
	for _, h := range handles {
		_ = windows.CloseHandle(h)
	}
}

func consoleSize(cols, rows int) windows.Coord {
	return windows.Coord{X: int16(cols), Y: int16(rows)} // #nosec G115 -- clamped to termMaxDimension
}

// start creates the process inside the console and inside a job, so that
// nothing it starts outlives the session.
func (p *conPTY) start(cmd *exec.Cmd) error {
	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return err
	}
	defer attributes.Delete()
	// The attribute is the console's handle itself, not a pointer to it.
	if err := attributes.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&p.console)), unsafe.Sizeof(p.console)); err != nil { // #nosec G103 -- see above
		return err
	}
	info := windows.StartupInfoEx{ProcThreadAttributeList: attributes.List()}
	info.Cb = uint32(unsafe.Sizeof(info)) // #nosec G115 -- a constant size
	// Without this the program gets this process's own standard handles where
	// they are redirected, as a daemon's are, and not the console.
	info.Flags = windows.STARTF_USESTDHANDLES
	program, err := windows.UTF16PtrFromString(cmd.Path)
	if err != nil {
		return err
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(cmd.Args))
	if err != nil {
		return err
	}
	var dir *uint16
	if cmd.Dir != "" {
		if dir, err = windows.UTF16PtrFromString(cmd.Dir); err != nil {
			return err
		}
	}
	environment, err := environmentBlock(cmd.Environ())
	if err != nil {
		return err
	}
	if p.job, err = newKillJob(); err != nil {
		return err
	}
	var process windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	if err := windows.CreateProcess(program, line, nil, nil, false, flags, &environment[0], dir, &info.StartupInfo, &process); err != nil {
		closeHandles(p.job)
		return fmt.Errorf("start %s: %w", cmd.Path, err)
	}
	defer closeHandles(process.Thread)
	err = windows.AssignProcessToJobObject(p.job, process.Process)
	if err == nil {
		_, err = windows.ResumeThread(process.Thread)
	}
	if err != nil {
		_ = windows.TerminateProcess(process.Process, 1)
		closeHandles(process.Process, p.job)
		return fmt.Errorf("start %s: %w", cmd.Path, err)
	}
	p.process = process.Process
	return nil
}

// newKillJob returns a job whose processes end when its handle is closed.
func newKillJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE}}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil { // #nosec G103 G115 -- the documented way to pass the limits
		closeHandles(job)
		return 0, err
	}
	return job, nil
}

// environmentBlock is env as CreateProcess wants it: every entry ends with a
// NUL, and one more ends them all.
func environmentBlock(env []string) ([]uint16, error) {
	var block []uint16
	for _, entry := range env {
		text, err := windows.UTF16FromString(entry)
		if err != nil {
			return nil, errors.New("an environment variable contains a NUL")
		}
		block = append(block, text...)
	}
	if len(block) == 0 {
		block = append(block, 0)
	}
	return append(block, 0), nil
}

// wait notes how the program ended and then ends its console. That flushes what
// it printed last, and the reader gets an end of file.
func (p *conPTY) wait() {
	if _, err := windows.WaitForSingleObject(p.process, windows.INFINITE); err != nil {
		p.err = err
	} else if err := windows.GetExitCodeProcess(p.process, &p.code); err != nil {
		p.err = err
	}
	close(p.done)
	p.hangUp()
	p.mu.Lock()
	defer p.mu.Unlock()
	closeHandles(p.job) // ends whatever the program left behind
	p.job = 0
}

// stopWith ends the program when ctx does. Closing the console tells it so, as
// closing a window would: `fleet ssh` takes that as the operator leaving and
// ends the remote shell. It is killed if it is still there termStopDelay later.
func (p *conPTY) stopWith(ctx context.Context) {
	select {
	case <-p.done:
		return
	case <-ctx.Done():
	}
	go p.hangUp() // waits until everything the program printed was read
	select {
	case <-p.done:
	case <-time.After(termStopDelay):
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.job != 0 {
			_ = windows.TerminateJobObject(p.job, 1)
		}
	}
}

func (p *conPTY) hangUp() {
	p.mu.Lock()
	first := !p.closed
	p.closed = true
	p.mu.Unlock()
	if first {
		windows.ClosePseudoConsole(p.console)
	}
}

func (p *conPTY) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *conPTY) Write(b []byte) (int, error) { return p.in.Write(b) }

// Resize sets the window size; the program sees it as a resized window.
func (p *conPTY) Resize(cols, rows int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return os.ErrClosed
	}
	return windows.ResizePseudoConsole(p.console, consoleSize(cols, rows))
}

func (p *conPTY) Wait() (int, error) {
	<-p.done
	if p.err != nil {
		return -1, p.err
	}
	return int(p.code), nil
}

// Close frees what is left. It is called once the program has ended and its
// output was read to the end.
func (p *conPTY) Close() error {
	err := errors.Join(p.in.Close(), p.out.Close())
	closeHandles(p.process)
	return err
}
