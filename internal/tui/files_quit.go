// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"fmt"
	"strings"
	"sync/atomic"

	tea "github.com/charmbracelet/bubbletea"
)

// ============================================================================
// Quitting while transfers run
//
// A running transfer cannot be stopped cleanly, and the ones still queued have
// not started, so quitting asks first: wait for everything to finish and quit
// then, or quit now and cut the work off. Quitting now never waits for a
// worker, so a transfer that hangs cannot keep the file manager open.
// ============================================================================

// transferWorkers counts the transfer goroutines that still use the App. It
// outlives the model, which Bubble Tea copies on every update.
type transferWorkers struct{ n atomic.Int64 }

func (w *transferWorkers) start() {
	if w != nil {
		w.n.Add(1)
	}
}

func (w *transferWorkers) finish() {
	if w != nil {
		w.n.Add(-1)
	}
}

func (w *transferWorkers) running() int64 {
	if w == nil {
		return 0
	}
	return w.n.Load()
}

// requestQuit quits, or asks first while transfers are running or queued.
func (m filesModel) requestQuit() (tea.Model, tea.Cmd) {
	if !m.transfersActive() {
		return m, tea.Quit
	}
	m.overlay = overlayConfirm
	m.confirm = confirmQuit
	m.status = ""
	return m, nil
}

// handleQuitKey answers the quit question.
func (m filesModel) handleQuitKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "y", "Y", "ctrl+c":
		return m, tea.Quit
	case "w", "W", "enter":
		m.overlay = overlayNone
		if !m.transfersActive() {
			return m, tea.Quit // they finished while the question was open
		}
		m.quitWhenDone = true
		m.setStatus(levelInfo, "will quit when the transfers have finished — q for other choices")
		return m, nil
	case "esc", "q", "n", "N":
		m.overlay = overlayNone
		m.quitWhenDone = false
		m.setStatus(levelInfo, "not quitting")
		return m, nil
	}
	return m, nil
}

// quitAfterTransfers is called when the last transfer ends. It reports whether
// to quit now; with failures it stays, so that they can be read and retried.
func (m *filesModel) quitAfterTransfers(failed int) bool {
	if !m.quitWhenDone {
		return false
	}
	m.quitWhenDone = false
	if m.overlay != overlayNone {
		// Something was opened meanwhile, perhaps an editor with changes.
		m.setStatus(levelWarn, "the transfers have finished; not quitting while a dialog or editor is open")
		return false
	}
	if failed > 0 {
		m.setStatus(levelError, fmt.Sprintf("not quitting: %s failed — t to review, r to retry, q to quit",
			plural(failed, "transfer", "transfers")))
		return false
	}
	return true
}

// activeCounts is how many transfers run and how many wait for a slot.
func (m filesModel) activeCounts() (running, queued int) {
	for _, t := range m.transfers {
		switch t.state() {
		case xferRunning:
			running++
		case xferQueued:
			queued++
		}
	}
	return running, queued
}

// activeText is "2 transfers running, 3 queued".
func (m filesModel) activeText() string {
	running, queued := m.activeCounts()
	var parts []string
	if running > 0 {
		parts = append(parts, plural(running, "transfer", "transfers")+" running")
	}
	if queued > 0 {
		if running > 0 {
			parts = append(parts, fmt.Sprintf("%d queued", queued))
		} else {
			parts = append(parts, plural(queued, "transfer", "transfers")+" queued")
		}
	}
	if len(parts) == 0 {
		return "All transfers have finished"
	}
	return strings.Join(parts, ", ")
}

func (m filesModel) renderQuitConfirm() string {
	dw := m.dialogWidth(64)
	var b strings.Builder
	// A small terminal has room for the question and its keys only.
	small := m.height < 20
	if !small {
		b.WriteString(fmWarnSty.Render("⚠  Quit?"))
		b.WriteString("\n\n")
	}
	line := func(text string) {
		for _, ln := range fmWrap(text, dw) {
			b.WriteString(fmTextSty.Render(ln))
			b.WriteString("\n")
		}
	}
	line(m.activeText() + ".")
	if running, queued := m.activeCounts(); !small {
		if running > 0 {
			line("Quitting now cuts the running ones off: a file may be copied in part, and a move may have copied without removing the original.")
		}
		if queued > 0 {
			line("The queued ones will not start.")
		}
		b.WriteString("\n")
	}
	keys := []struct{ key, label string }{
		{"Enter/w", "wait, then quit"}, {"y", "quit now"}, {"Esc/n", "stay"},
	}
	x := 0
	for i, k := range keys {
		w := fmWidth(k.key) + 1 + fmWidth(k.label)
		if i > 0 {
			if x+3+w > dw {
				b.WriteString("\n")
				x = 0
			} else {
				b.WriteString(fmStatusSty.Render("   "))
				x += 3
			}
		}
		sty := fmDoneSty
		if k.key == "y" {
			sty = fmErrSty
		}
		b.WriteString(sty.Render(k.key) + fmStatusSty.Render(" "+k.label))
		x += w
	}
	return fmOverlayBox.BorderForeground(fmWarnC).Render(b.String())
}

// unfinishedTransfers lists what was cut off or never started, for the
// terminal the operator returns to: the panel that showed it is gone.
func (m filesModel) unfinishedTransfers() []string {
	var out []string
	for _, t := range m.transferOrder() {
		what := ""
		switch t.state() {
		case xferRunning:
			what = "cut off"
		case xferQueued:
			what = "not started"
		default:
			continue
		}
		verb := "copy"
		if t.kind == dtMove {
			verb = "move"
		}
		out = append(out, fmt.Sprintf("%s: %s %s → %s", what, verb, fmSanitize(t.name), fmSanitize(t.route)))
	}
	return out
}
