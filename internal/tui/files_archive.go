// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	tea "github.com/charmbracelet/bubbletea"
)

// ============================================================================
// Archive / permission / checksum / duplicate operations
//
// These reuse the existing overlay/prompt machinery and run their heavy I/O off
// the Bubble Tea update loop via tea.Cmd so the UI never blocks. All of them
// resolve a pane's source ("" for Local) and absolute path the same way the rest
// of the file manager does (joinPath honours remote vs local separators).
// ============================================================================

// archiveExts are the file suffixes recognised as extractable archives. They are
// matched case-insensitively against the full name so multi-part suffixes like
// ".tar.gz" work without special-casing.
var archiveExts = []string{
	".zip", ".tar", ".tar.gz", ".tgz", ".tar.bz2", ".tbz2",
	".tar.xz", ".txz", ".tar.zst", ".tar.lz", ".gz", ".bz2", ".xz",
}

// isArchiveName reports whether a file name looks like an archive we can extract.
func isArchiveName(name string) bool {
	low := strings.ToLower(name)
	for _, ext := range archiveExts {
		if strings.HasSuffix(low, ext) {
			return true
		}
	}
	return false
}

// ============================================================================
// Compress (archive a selection)
// ============================================================================

// openCompress opens the format/name overlay for the current selection (the
// multi-selection if any, else the focused row). The default archive name is
// derived from the selection and the default format.
func (m filesModel) openCompress(side int) filesModel {
	items := m.selectionItems(side)
	if len(items) == 0 {
		m.status = "select item(s) to compress"
		return m
	}
	names := make([]string, 0, len(items))
	for _, it := range items {
		names = append(names, it.name)
	}
	m.overlay = overlayCompress
	m.compressSide = side
	m.compressNames = names
	m.compressFormat = 0
	m.compressEditing = false
	m.compressName = defaultArchiveName(names, core.ArchiveFormats()[0], m.paneEntryNames(side)...)
	return m
}

// defaultArchiveName proposes an archive base name for the given selection and
// format, reusing core.SuggestArchiveName so local and server panes agree. The
// names in taken (the pane's entries) are avoided too, so the suggestion does
// not collide with an archive already shown in the folder.
func defaultArchiveName(names []string, format string, taken ...string) string {
	return core.SuggestArchiveName(names, format, taken...)
}

// paneEntryNames lists the names a pane shows, for defaultArchiveName.
func (m filesModel) paneEntryNames(side int) []string {
	entries := m.paneRefConst(side).entries
	names := make([]string, 0, len(entries))
	for _, it := range entries {
		if it.name != ".." {
			names = append(names, it.name)
		}
	}
	return names
}

// cycleCompressFormat advances the chosen format and, while the user hasn't
// hand-edited the name, re-derives the default name so its extension tracks the
// format (e.g. archive.zip → archive.tar.gz).
func (m *filesModel) cycleCompressFormat(delta int) {
	formats := core.ArchiveFormats()
	n := len(formats)
	m.compressFormat = ((m.compressFormat+delta)%n + n) % n
	if !m.compressEditing {
		m.compressName = defaultArchiveName(m.compressNames, formats[m.compressFormat], m.paneEntryNames(m.compressSide)...)
	}
}

// submitCompress kicks off the archive build off the UI thread and refreshes the
// pane when it completes.
func (m filesModel) submitCompress() (tea.Model, tea.Cmd) {
	side := m.compressSide
	formats := core.ArchiveFormats()
	format := formats[m.compressFormat]
	name := strings.TrimSpace(m.compressName)
	names := append([]string(nil), m.compressNames...)
	m.overlay = overlayNone
	if name == "" {
		m.status = "cancelled"
		return m, nil
	}
	pane := m.paneRefConst(side)
	if err := core.ValidateTargetPathComponent(pane.pathStyle, name); err != nil {
		m.status = "invalid archive name: " + err.Error()
		return m, nil
	}
	app := m.app
	source := pane.source
	dir := pane.cwd
	where := pane.label() + ":" + dir
	m.status = fmt.Sprintf("compressing %d item(s) → %s…", len(names), name)
	compress := func(overwrite bool) tea.Msg {
		err := app.CompressPathsWithOptions(source, dir, names, name, format, core.CompressOptions{Overwrite: overwrite})
		return fileOpDoneMsg{side: side, verb: "compressed", what: name, err: err}
	}
	return m, func() tea.Msg {
		msg := compress(false)
		if done, ok := msg.(fileOpDoneMsg); ok && errors.Is(done.err, core.ErrArchiveExists) {
			// The name is taken: ask before replacing it (default no).
			return fileOpDoneMsg{side: side, verb: "compressed", what: name, err: &archiveConfirmRequest{op: &pendingArchiveOp{
				busy: "compressing → " + name + "…",
				text: fmt.Sprintf("'%s' already exists in %s. Replace it with the new archive?", name, where),
				run:  func() tea.Msg { return compress(true) },
			}}}
		}
		return msg
	}
}

// ============================================================================
// Extract (an archive file)
// ============================================================================

// extractFocused extracts the focused archive into its containing directory,
// off the UI thread. It refuses non-archives and directories. Extraction
// replaces existing files with the same names, so it asks first (default no):
// on the Local pane only when a member would replace something that is there,
// as found by core.ExistingArchiveMembers; on a server pane always, since the
// archive's members are only known once the whole archive is downloaded. The
// location is fixed when the action starts, so moving the pane while the
// question is open does not change where the archive is extracted.
func (m filesModel) extractFocused(side int) (tea.Model, tea.Cmd) {
	pane := m.paneRefConst(side)
	it := m.focusedItem(side)
	if it.name == "" || it.name == ".." {
		m.status = "select an archive to extract"
		return m, nil
	}
	if it.isDir {
		m.status = "cannot extract a directory"
		return m, nil
	}
	if !isArchiveName(it.name) {
		m.status = it.name + " is not a recognised archive"
		return m, nil
	}
	full := joinPath(pane.cwd, it.name, pane.pathStyle)
	app := m.app
	source := pane.source
	name := it.name
	where := pane.label() + ":" + pane.cwd
	extract := func() tea.Msg {
		err := app.ExtractArchive(source, full)
		return fileOpDoneMsg{side: side, verb: "extracted", what: name, err: err}
	}
	if source != "" { // a server pane, as ExtractArchive decides
		m = m.openArchiveConfirm(&pendingArchiveOp{
			busy: "extracting " + name + "…",
			text: fmt.Sprintf("Extract '%s' into %s? Files in the archive replace existing files with the same names in this folder.", name, where),
			run:  extract,
		})
		return m, nil
	}
	m.status = "extracting " + name + "…"
	return m, func() tea.Msg {
		existing, err := core.ExistingArchiveMembers(full)
		if err != nil {
			return fileOpDoneMsg{side: side, verb: "extracted", what: name, err: err}
		}
		if len(existing) > 0 {
			return fileOpDoneMsg{side: side, verb: "extracted", what: name, err: &archiveConfirmRequest{op: &pendingArchiveOp{
				busy: "extracting " + name + "…",
				text: fmt.Sprintf("Extracting '%s' replaces %s in %s: %s. Replace them?",
					name, plural(len(existing), "existing item", "existing items"), where, listSome(existing, 5)),
				run: extract,
			}}}
		}
		return extract()
	}
}

// listSome joins up to n names and says how many more there are.
func listSome(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:n], ", ") + fmt.Sprintf(" and %d more", len(names)-n)
}

// pendingArchiveOp is an extract or compress that would replace existing
// files, held while the operator is asked. run is fully bound to the source
// and paths captured when the action started.
type pendingArchiveOp struct {
	text string // the question
	busy string // status while it runs
	run  tea.Cmd
}

// archiveConfirmRequest is returned in a fileOpDoneMsg by an archive action
// that stopped before replacing anything; onFileOpDone asks the operator.
type archiveConfirmRequest struct{ op *pendingArchiveOp }

func (e *archiveConfirmRequest) Error() string {
	return "existing files would be replaced; nothing was changed"
}

// openArchiveConfirm asks whether to run op, which replaces existing files.
// Only "y" runs it; Enter, Esc and n cancel.
func (m filesModel) openArchiveConfirm(op *pendingArchiveOp) filesModel {
	m.overlay = overlayConfirm
	m.confirm = confirmArchiveReplace
	m.confirmText = op.text
	m.pendingArchive = op
	m.status = ""
	return m
}

// handleArchiveConfirmKey answers the replace-existing-files question.
func (m filesModel) handleArchiveConfirmKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "y", "Y":
		op := m.pendingArchive
		m.overlay = overlayNone
		m.pendingArchive = nil
		if op == nil {
			return m, nil
		}
		m.status = op.busy
		return m, op.run
	case "esc", "q", "n", "N", "enter":
		m.overlay = overlayNone
		m.pendingArchive = nil
		m.setStatus(levelWarn, "cancelled — nothing was replaced")
		return m, nil
	}
	return m, nil
}

// ============================================================================
// Permissions (chmod) prompt
// ============================================================================

// openChmodPrompt opens a text prompt seeded with the focused item's current
// octal mode (e.g. "755"), reusing the shared prompt overlay.
func (m filesModel) openChmodPrompt(side int) filesModel {
	it := m.focusedItem(side)
	if it.name == "" || it.name == ".." {
		m.status = "select an item to change permissions"
		return m
	}
	if it.symlink || os.FileMode(it.mode)&os.ModeSymlink != 0 {
		// chmod follows the link and would change the file it points to.
		m.setStatus(levelWarn, "cannot change permissions of a symlink: "+fmSanitize(it.name))
		return m
	}
	m.overlay = overlayPrompt
	m.prompt = promptChmod
	m.promptSide = side
	m.promptItem = it
	m.promptLabel = "Permissions for '" + it.name + "' (octal, e.g. 755)"
	m.promptValue = octalModeString(it.mode)
	return m
}

// octalModeString renders a Go os.FileMode (as entries carry it, locally and
// from the agent) as a 3- or 4-digit octal chmod mode suitable for a chmod
// prompt default. The setuid, setgid and sticky bits are kept (4755, 1777),
// so accepting the default does not silently clear them.
func octalModeString(mode uint32) string {
	fm := os.FileMode(mode)
	unix := uint32(fm.Perm())
	if fm&os.ModeSetuid != 0 {
		unix |= 0o4000
	}
	if fm&os.ModeSetgid != 0 {
		unix |= 0o2000
	}
	if fm&os.ModeSticky != 0 {
		unix |= 0o1000
	}
	s := fmt.Sprintf("%o", unix)
	if len(s) < 3 {
		s = strings.Repeat("0", 3-len(s)) + s
	}
	return s
}

// runChmod applies an octal mode to the prompt's item via core.ChmodPath (off
// the UI thread), then reloads the pane. It is called from submitPrompt for
// promptChmod.
func (m filesModel) runChmod(side int, name, mode string) (tea.Model, tea.Cmd) {
	if _, err := strconv.ParseUint(mode, 8, 32); err != nil {
		m.status = "invalid octal mode: " + mode
		return m, nil
	}
	pane := m.paneRefConst(side)
	full := joinPath(pane.cwd, name, pane.pathStyle)
	app := m.app
	source := pane.source
	m.status = fmt.Sprintf("setting %s on %s…", mode, name)
	return m, func() tea.Msg {
		err := app.ChmodPath(source, full, mode)
		return fileOpDoneMsg{side: side, verb: "set " + mode + " on", what: name, err: err}
	}
}

// ============================================================================
// Checksum (SHA-256)
// ============================================================================

// checksumFocused computes the SHA-256 of the focused file off the UI thread.
// The result is shown in the properties overlay (copyable) and the status line.
func (m filesModel) checksumFocused(side int) (tea.Model, tea.Cmd) {
	pane := m.paneRefConst(side)
	it := m.focusedItem(side)
	if it.name == "" || it.name == ".." {
		m.status = "select a file to checksum"
		return m, nil
	}
	if it.isDir {
		m.status = "cannot checksum a directory"
		return m, nil
	}
	full := joinPath(pane.cwd, it.name, pane.pathStyle)
	app := m.app
	source := pane.source
	m.status = "computing SHA-256 of " + it.name + "…"
	return m, func() tea.Msg {
		sum, err := app.ChecksumPath(source, full)
		return checksumDoneMsg{side: side, name: it.name, path: full, sum: sum, err: err}
	}
}

// onChecksumDone surfaces a completed checksum in the properties overlay (so the
// hash is on-screen to copy) and the status line. A hash can take minutes, so
// if something else is open by then (the editor, a prompt, a confirmation) it
// is left alone and the hash goes to the status line only.
func (m filesModel) onChecksumDone(msg checksumDoneMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.status = "checksum failed: " + fmSanitize(msg.err.Error())
		return m, nil
	}
	// Names and paths are untrusted: sanitise every row before joining, so a
	// newline inside one shows as a placeholder instead of forging a row.
	lines := []string{
		fmSanitize("Name:    " + msg.name),
		fmSanitize("Path:    " + msg.path),
		fmSanitize("SHA-256: " + msg.sum),
	}
	m.status = fmSanitize("SHA-256 " + msg.name + ": " + msg.sum)
	if m.overlay != overlayNone && m.overlay != overlayProperties {
		return m, nil
	}
	m.overlay = overlayProperties
	m.propsText = strings.Join(lines, "\n")
	m.propsKey = ""
	return m, nil
}

// ============================================================================
// Duplicate (copy a file to a "<name> copy.<ext>" sibling)
// ============================================================================

// duplicateFocused copies the focused file or directory to a uniquely-named
// sibling in the same pane. Directory copies preserve hidden and empty entries
// and refuse symlinks through the core recursive transfer policy.
//
// The copy's name is chosen off the UI thread against the directory itself:
// the pane's entries leave out hidden and filtered-out names, and the copy
// would replace (or, remotely, land inside) whatever already had the name.
func (m filesModel) duplicateFocused(side int) (tea.Model, tea.Cmd) {
	pane := m.paneRefConst(side)
	it := m.focusedItem(side)
	if it.name == "" || it.name == ".." {
		m.status = "select an item to duplicate"
		return m, nil
	}
	app := m.app
	look := lookupFor(app)
	source, style, cwd := pane.source, pane.pathStyle, pane.cwd
	name, isDir := it.name, it.isDir
	m.status = "duplicating " + it.name + "…"
	return m, func() tea.Msg {
		dupName, err := pickDuplicateName(look, source, style, cwd, name)
		if err == nil {
			err = core.ValidateTargetPathComponent(style, dupName)
		}
		if err != nil {
			return fileOpDoneMsg{side: side, verb: "duplicated", what: name, err: err}
		}
		src := joinPath(cwd, name, style)
		dst := joinPath(cwd, dupName, style)
		if source == "" {
			if isDir {
				err = core.CopyLocalTreeAtomic(src, dst)
			} else {
				err = copyLocalFile(src, dst)
			}
		} else if isDir {
			_, err = app.CopyDir(source, src, source, dst, core.FileTransferOptions{}, nil)
		} else {
			_, err = app.CopyFile(source, src, source, dst, core.FileTransferOptions{}, nil)
		}
		return fileOpDoneMsg{side: side, verb: "duplicated", what: dupName, focus: dupName, err: err}
	}
}

// duplicateName builds a Finder-style "<base> copy.<ext>" sibling name, bumping a
// numeric suffix ("<base> copy 2.<ext>", …) until it doesn't collide with any
// existing name in the directory.
func duplicateName(name string, existing map[string]bool, style core.TargetPathStyle) string {
	ext := filepath.Ext(name)
	// Treat multi-part archive suffixes (.tar.gz) as a single extension so the
	// "copy" tag lands before the whole suffix.
	low := strings.ToLower(name)
	for _, multi := range []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst"} {
		if strings.HasSuffix(low, multi) {
			ext = name[len(name)-len(multi):]
			break
		}
	}
	exists := func(candidate string) bool {
		if !style.IsWindows() {
			return existing[candidate]
		}
		for entry := range existing {
			if strings.EqualFold(entry, candidate) {
				return true
			}
		}
		return false
	}
	base := name[:len(name)-len(ext)]
	candidate := base + " copy" + ext
	if !exists(candidate) {
		return candidate
	}
	for i := 2; ; i++ {
		candidate = fmt.Sprintf("%s copy %d%s", base, i, ext)
		if !exists(candidate) {
			return candidate
		}
	}
}

// copyLocalFile copies a single local file's contents (and permission bits) to a
// new path, used by Duplicate for the Local pane.
func copyLocalFile(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	return core.CopyLocalFileAtomic(src, dst, info.Mode())
}

// ============================================================================
// Shared completion handler
// ============================================================================

// onFileOpDone reports a finished single-item operation (compress, extract,
// duplicate, mkdir, rename, chmod, …) and refreshes the owning pane so the
// change shows immediately.
func (m filesModel) onFileOpDone(msg fileOpDoneMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		var taken *nameTakenError
		var ask *archiveConfirmRequest
		switch {
		case errors.As(msg.err, &ask):
			if m.overlay == overlayNone {
				return m.openArchiveConfirm(ask.op), nil
			}
			// Something else is open: do not take it over. Nothing was changed.
			m.setStatus(levelWarn, msg.verb+" "+fmSanitize(msg.what)+" would replace existing files — nothing was changed; run it again to be asked")
			return m, nil
		case errors.As(msg.err, &taken):
			m.setStatus(levelWarn, taken.Error()+" — nothing was changed")
		case msg.verb == "created folder", msg.verb == "created file", msg.verb == "renamed to":
			m.setStatus(levelError, fmt.Sprintf("could not %s %s: %v", failVerb(msg.verb), msg.what, msg.err))
		default:
			m.setStatus(levelError, msg.verb+" failed: "+msg.err.Error())
		}
		m.paneRef(msg.side).focusName = ""
		return m, nil
	}
	if msg.focus != "" {
		m.paneRef(msg.side).focusName = msg.focus
	}
	m.setStatus(levelOK, msg.verb+" "+msg.what)
	return m, m.reload(msg.side)
}

func failVerb(verb string) string {
	switch verb {
	case "created folder":
		return "create folder"
	case "created file":
		return "create file"
	case "renamed to":
		return "rename to"
	}
	return verb
}
