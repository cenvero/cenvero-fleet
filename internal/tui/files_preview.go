// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package tui

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cenvero/fleet/internal/core"
	tea "github.com/charmbracelet/bubbletea"
)

// ============================================================================
// Preview pane
//
// The preview follows the focused entry of the focused pane. Loads are
// debounced (holding ↓ through a big directory does not issue a read per row),
// run off the UI thread, and are strictly size-capped: local files are read
// through a LimitReader, small remote files through a bounded writer, and
// large remote text files through the agent's memory-bounded tail reader, of
// which only the end is kept. A huge or binary file is never pulled into
// memory — binaries get a short hex dump of their first bytes. Whatever was
// left out is said in the note above the content.
// ============================================================================

const (
	previewMaxBytes     = 64 << 10  // bytes of a local file read for preview
	previewRemoteMax    = 256 << 10 // remote files up to this size are fetched whole
	previewMaxLines     = 400       // highlighted lines kept per preview
	previewMaxLineBytes = 4 << 10   // bytes kept of one line
	previewTailLines    = 200       // lines fetched from the end of large remote text files
	previewDirEntries   = 200       // local folder entries listed
	previewDebounce     = 90 * time.Millisecond
	previewCacheEntries = 32
)

type previewState struct {
	on      bool
	seq     int
	key     string
	target  string // the entry data belongs to: the key without its attributes
	loading bool
	data    *previewData
	cache   *previewCache
	scroll  int
}

type previewData struct {
	key     string
	name    string
	glyph   string
	kind    fmIconKind
	meta    [][2]string
	lines   []string // styled content lines
	note    string   // e.g. "first 64 KiB of 200 MB"
	errText string
}

type previewCache struct {
	mu    sync.Mutex
	order []string
	items map[string]*previewData
}

func (c *previewCache) get(key string) *previewData {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.items[key]
}

func (c *previewCache) put(d *previewData) {
	if c == nil || d == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string]*previewData{}
	}
	if _, ok := c.items[d.key]; !ok {
		c.order = append(c.order, d.key)
	}
	c.items[d.key] = d
	for len(c.order) > previewCacheEntries {
		delete(c.items, c.order[0])
		c.order = c.order[1:]
	}
}

type previewDebounceMsg struct{ seq int }

type previewLoadedMsg struct {
	key   string
	data  *previewData
	cache *previewCache // the cache in use when the load started
}

// previewKey identifies what the preview should show for the focused entry:
// target names it, key adds the listed attributes, so an edited file or one
// with a new mode is re-read.
func (m filesModel) previewKey() (key, target string) {
	pane := m.paneRefConst(m.focus)
	it := m.focusedItem(m.focus)
	if it.name == "" || it.name == ".." {
		target = "dir\x00" + pane.source + "\x00" + pane.cwd
		return target, target
	}
	target = pane.source + "\x00" + joinPath(pane.cwd, it.name, pane.pathStyle)
	return target + "\x00" + strconv.FormatInt(it.size, 10) + "\x00" +
		strconv.FormatInt(it.modTime.UnixNano(), 10) + "\x00" + strconv.FormatUint(uint64(it.mode), 8), target
}

// forgetPreviews drops every loaded preview, so the entry in focus is read
// again. A listing shows only some changes (not an owner, say), so a reload
// of a folder and turning the preview on start afresh.
func (m *filesModel) forgetPreviews() {
	m.preview.cache = &previewCache{}
	m.preview.key = ""
}

// syncPreview is called after every update: when the focused entry changed it
// serves the preview from cache or schedules a debounced load.
func (m *filesModel) syncPreview() tea.Cmd {
	if !m.preview.on {
		return nil
	}
	if m.preview.cache == nil {
		m.preview.cache = &previewCache{}
	}
	key, target := m.previewKey()
	if key == m.preview.key {
		return nil
	}
	// The same entry read again keeps its place and what is shown meanwhile.
	again := target == m.preview.target && m.preview.data != nil && !m.preview.loading
	m.preview.key, m.preview.target = key, target
	m.preview.seq++
	if !again {
		m.preview.scroll = 0
	}
	if d := m.preview.cache.get(key); d != nil {
		m.preview.data, m.preview.loading = d, false
		return nil
	}
	m.preview.loading = !again
	seq := m.preview.seq
	return tea.Tick(previewDebounce, func(time.Time) tea.Msg { return previewDebounceMsg{seq: seq} })
}

func (m filesModel) onPreviewDebounce(msg previewDebounceMsg) (tea.Model, tea.Cmd) {
	if !m.preview.on || msg.seq != m.preview.seq {
		return m, nil
	}
	pane := m.paneRefConst(m.focus)
	it := m.focusedItem(m.focus)
	key := m.preview.key
	app := m.app
	cache := m.preview.cache
	return m, func() tea.Msg {
		return previewLoadedMsg{key: key, data: buildPreview(app, pane, it, key), cache: cache}
	}
}

func (m filesModel) onPreviewLoaded(msg previewLoadedMsg) (tea.Model, tea.Cmd) {
	if msg.cache != nil && msg.cache != m.preview.cache {
		return m, nil // read before a reload; a newer load is on its way
	}
	// A failure is not kept: the cause may be gone at the next visit.
	if msg.data != nil && msg.data.errText == "" {
		m.preview.cache.put(msg.data)
	}
	if msg.key == m.preview.key {
		m.preview.data = msg.data
		m.preview.loading = false
	}
	return m, nil
}

func (m filesModel) togglePreview() (tea.Model, tea.Cmd) {
	m.preview.on = !m.preview.on
	m.forgetPreviews()
	m.preview.target = ""
	if m.preview.on {
		m.setStatus(levelInfo, "preview on — P or F3 to hide")
	} else {
		m.setStatus(levelInfo, "preview off")
	}
	m.clampScroll(0)
	m.clampScroll(1)
	return m, m.syncPreview()
}

// buildPreview gathers metadata and (size-capped) content for one entry. It
// runs on a tea.Cmd goroutine.
func buildPreview(app *core.App, pane paneState, it fileItem, key string) *previewData {
	d := &previewData{key: key}
	if it.name == "" || it.name == ".." {
		d.name = pane.label()
		d.glyph, d.kind = sourceGlyph(pane.remote), iconKindDir
		d.meta = [][2]string{{"Location", pane.cwd}, {"Items", strconv.Itoa(realCountFast(pane.entries))}}
		return d
	}
	full := joinPath(pane.cwd, it.name, pane.pathStyle)
	d.name = it.name
	d.glyph, d.kind = iconKindFor(it)
	kind := "File"
	switch {
	case it.isDir:
		kind = "Folder"
	case it.symlink && it.linkDir:
		kind = "Symlink → folder"
	case it.symlink:
		kind = "Symlink"
	case it.mode&0o111 != 0:
		kind = "Executable"
	}
	d.meta = append(d.meta, [2]string{"Kind", kind})
	if !it.isDir {
		d.meta = append(d.meta, [2]string{"Size", fmt.Sprintf("%s (%s bytes)", humanSize(it.size), groupThousands(it.size))})
	}
	if !it.modTime.IsZero() {
		d.meta = append(d.meta, [2]string{"Modified", it.modTime.Format("2006-01-02 15:04:05") + "  (" + fmRelTime(it.modTime) + ")"})
	}
	if it.mode != 0 {
		d.meta = append(d.meta, [2]string{"Mode", os.FileMode(it.mode).String() + "  " + octalModeString(it.mode)})
	}
	if !pane.remote {
		if fi, err := os.Lstat(full); err == nil {
			if owner := fileOwner(fi); owner != "" {
				d.meta = append(d.meta, [2]string{"Owner", owner})
			}
		}
		if it.symlink {
			if target, err := os.Readlink(full); err == nil {
				t := target
				if _, err := os.Stat(full); err != nil {
					t += "  (broken)"
				}
				d.meta = append(d.meta, [2]string{"Target", t})
			}
		}
	}
	d.meta = append(d.meta, [2]string{"Where", pane.label() + ":" + full})

	switch {
	case it.isDir || it.linkDir:
		if pane.remote {
			d.note = "↵ open folder"
			return d
		}
		previewLocalDir(d, full)
	case pane.remote:
		previewRemoteFile(d, app, pane.source, full, it)
	default:
		previewLocalFile(d, full, it)
	}
	return d
}

func previewLocalDir(d *previewData, full string) {
	f, err := os.Open(full) // #nosec G304 -- operator-selected local path
	if err != nil {
		d.errText = err.Error()
		return
	}
	defer f.Close()
	entries, err := f.ReadDir(previewDirEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		d.errText = err.Error()
		return
	}
	more := len(entries) > previewDirEntries
	if more {
		entries = entries[:previewDirEntries]
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir() != entries[j].IsDir() {
			return entries[i].IsDir()
		}
		return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name())
	})
	p := fmPal()
	for _, e := range entries {
		it := fileItem{name: e.Name(), isDir: e.IsDir()}
		if info, err := e.Info(); err == nil {
			it.mode = uint32(info.Mode())
			it.symlink = info.Mode()&os.ModeSymlink != 0
		}
		glyph, kind := iconKindFor(it)
		name := fmSanitize(it.name)
		np := p.base
		if it.isDir {
			name += "/"
			np = p.dir
		}
		d.lines = append(d.lines, p.icons[kind].s(glyph)+p.base.s(" ")+np.s(name))
	}
	switch {
	case len(entries) == 0:
		d.note = "empty folder"
	case more:
		d.note = fmt.Sprintf("first %d entries", previewDirEntries)
	default:
		d.note = plural(len(entries), "entry", "entries")
	}
}

func previewLocalFile(d *previewData, full string, it fileItem) {
	buf, size, err := readLocalRegular(full, previewMaxBytes)
	if errors.Is(err, errNotRegularFile) {
		d.note = "not a regular file · not read for preview"
		return
	}
	if err != nil {
		d.errText = err.Error()
		return
	}
	previewContent(d, it.name, buf, size > int64(len(buf)), size)
}

// errNotRegularFile refuses a local path that is not a regular file.
var errNotRegularFile = errors.New("not a regular file")

// readLocalRegular reads at most limit bytes of the local regular file at full
// (following symlinks) and returns them with the file's size.
//
// The preview and the editor open whatever the cursor rests on, and a name
// can be a FIFO, a device, or a link to one (another user can plant
// `ln -s /dev/tty notes.txt` in a shared folder). Opening a FIFO blocks until
// a writer appears, /dev/tty would compete with the TUI for keystrokes, and
// /dev/zero never ends. So the path must stat as a regular file before it is
// opened at all (opening some devices has effects of its own), it is opened
// non-blocking in case it was swapped for a FIFO meanwhile, the open file
// must still be regular, and the read stops at limit whatever the size claims.
func readLocalRegular(full string, limit int64) ([]byte, int64, error) {
	fi, err := os.Stat(full)
	if err != nil {
		return nil, 0, err
	}
	if !fi.Mode().IsRegular() {
		return nil, 0, errNotRegularFile
	}
	flags := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flags |= syscall.O_NONBLOCK // Windows has no FIFOs in the file system
	}
	f, err := os.OpenFile(full, flags, 0) // #nosec G304 -- operator-selected local path
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	fi, err = f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !fi.Mode().IsRegular() {
		return nil, 0, errNotRegularFile
	}
	buf, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil, 0, err
	}
	return buf, fi.Size(), nil
}

func previewRemoteFile(d *previewData, app *core.App, server, full string, it fileItem) {
	if it.size > previewRemoteMax && !looksTextual(it.name) {
		d.note = "large remote file · not fetched for preview"
		return
	}
	if app == nil {
		return
	}
	if it.size <= previewRemoteMax {
		var hb headBuffer
		hb.limit = previewRemoteMax
		if _, err := app.CatRemoteFile(server, full, &hb); err != nil && !hb.full {
			d.errText = err.Error()
			return
		}
		previewContent(d, it.name, hb.Bytes(), hb.full, it.size)
		return
	}
	res, err := app.TailRemoteFile(server, full, previewTailLines, "")
	if err != nil {
		d.errText = err.Error()
		return
	}
	lines := make([]string, 0, len(res.Lines))
	for _, ln := range res.Lines {
		lines = append(lines, ln.Text)
	}
	previewTail(d, it.name, lines, it.size)
}

// previewTail shows the last lines of a file of the given size, as many as fit
// in previewMaxBytes. A single line can be a megabyte long.
func previewTail(d *previewData, name string, lines []string, size int64) {
	long := false
	kept, start := 0, len(lines)
	for start > 0 {
		ln := lines[start-1]
		if len(ln) > previewMaxLineBytes {
			ln = fmClipBytes(ln, previewMaxLineBytes)
			long = true
		}
		if kept+len(ln)+1 > previewMaxBytes {
			break
		}
		kept += len(ln) + 1
		start--
		lines[start] = ln
	}
	lines = lines[start:]
	text := strings.Join(lines, "\n")
	if isBinary([]byte(text)) {
		d.note = "binary file"
		return
	}
	d.lines = highlightLines(name, text)
	d.note = fmt.Sprintf("last %s of %s", plural(len(lines), "line", "lines"), humanSize(size))
	if long {
		d.note += longLinesNote
	}
}

const longLinesNote = " · long lines cut"

// previewContent turns a capped byte slice into highlighted lines or a hex dump.
// truncated says the file goes on after data.
func previewContent(d *previewData, name string, data []byte, truncated bool, size int64) {
	if isBinary(data) {
		d.lines = hexDumpLines(data, 256)
		d.note = "binary file · first 256 bytes"
		return
	}
	text := string(data)
	if i := strings.LastIndexByte(text, '\n'); i >= 0 && truncated {
		text = text[:i] // the last line may be cut
	}
	text = strings.TrimRight(text, "\n")
	total := strings.Count(text, "\n") + 1
	lines := strings.SplitN(text, "\n", previewMaxLines+1)
	switch {
	case total > previewMaxLines && truncated:
		d.note = fmt.Sprintf("first %d lines of %s", previewMaxLines, humanSize(size))
	case total > previewMaxLines:
		d.note = fmt.Sprintf("first %d of %s lines", previewMaxLines, groupThousands(int64(total)))
	case truncated:
		d.note = fmt.Sprintf("first %s of %s", humanSize(int64(len(data))), humanSize(size))
	}
	if total > previewMaxLines {
		lines = lines[:previewMaxLines]
	}
	long := false
	for i, ln := range lines {
		if len(ln) > previewMaxLineBytes {
			lines[i] = fmClipBytes(ln, previewMaxLineBytes)
			long = true
		}
	}
	if long {
		d.note = strings.TrimPrefix(d.note+longLinesNote, " · ")
	}
	d.lines = highlightLines(name, strings.Join(lines, "\n"))
}

// hexDumpLines renders up to n bytes as "offset  hex  |ascii|" lines (16 bytes
// per line; the renderer drops columns that do not fit).
func hexDumpLines(data []byte, n int) []string {
	if len(data) > n {
		data = data[:n]
	}
	p := fmPal()
	var out []string
	for off := 0; off < len(data); off += 16 {
		end := off + 16
		if end > len(data) {
			end = len(data)
		}
		chunk := data[off:end]
		var hex strings.Builder
		for i := range 16 {
			if i < len(chunk) {
				fmt.Fprintf(&hex, "%02x ", chunk[i])
			} else {
				hex.WriteString("   ")
			}
			if i == 7 {
				hex.WriteByte(' ')
			}
		}
		var asc strings.Builder
		for _, c := range chunk {
			if c >= 0x20 && c < 0x7f {
				asc.WriteByte(c)
			} else {
				asc.WriteByte('.')
			}
		}
		out = append(out, p.dim.s(fmt.Sprintf("%08x  ", off))+p.base.s(hex.String())+p.muted.s("|"+asc.String()+"|"))
	}
	return out
}

// headBuffer keeps the first `limit` bytes written to it and then refuses more,
// which makes a streaming reader (CatRemoteFile) stop early.
type headBuffer struct {
	bytes.Buffer
	limit int
	full  bool
}

var errPreviewFull = errors.New("preview limit reached")

func (b *headBuffer) Write(p []byte) (int, error) {
	room := b.limit - b.Len()
	if room <= 0 {
		b.full = true
		return 0, errPreviewFull
	}
	if len(p) > room {
		b.Buffer.Write(p[:room])
		b.full = true
		return room, errPreviewFull
	}
	return b.Buffer.Write(p)
}

// looksTextual guesses from the name whether tailing a large file is useful.
func looksTextual(name string) bool {
	low := strings.ToLower(name)
	for _, ext := range []string{".log", ".txt", ".md", ".csv", ".tsv", ".json", ".jsonl", ".ndjson",
		".yaml", ".yml", ".xml", ".conf", ".cfg", ".ini", ".toml", ".out", ".err", ".sql", ".html"} {
		if strings.HasSuffix(low, ext) {
			return true
		}
	}
	// Rotated logs: syslog.1, access.log.2
	return strings.Contains(low, ".log.") || !strings.Contains(low, ".")
}

// ---- rendering ----

func (m filesModel) renderPreviewBox(l fmLayout, p *fmPalette) []string {
	w := l.previewW
	cw := w - 2
	if cw < 4 {
		cw = 4
	}
	border := p.paneRule
	out := make([]string, 0, l.boxH)

	title := " ◧ Preview "
	fill := w - 3 - fmWidth(title) - 1
	if fill < 0 {
		fill = 0
	}
	out = append(out, border.s("╭─")+p.muted.s(title)+border.s(strings.Repeat("─", fill)+"─╮"))

	d := m.preview.data
	body := make([]string, 0, l.boxH-2)
	line := func(s string) { body = append(body, s) }
	switch {
	case d == nil && m.preview.loading:
		line(p.pad(1) + p.muted.s(fmPadRight("Loading…", cw-1)))
	case d == nil:
		line(p.pad(1) + p.dim.s(fmPadRight("Nothing selected", cw-1)))
	default:
		name := fmFitName(fmSanitize(d.name), cw-3)
		line(p.pad(1) + p.icons[d.kind].s(d.glyph) + p.pad(1) + p.accentB.s(name) + p.pad(cw-3-fmWidth(name)))
		line(p.pad(cw))
		labelW := 9
		for _, kv := range d.meta {
			var vals []string
			switch kv[0] {
			case "Where", "Target", "Location":
				// Paths: keep the informative end on one line.
				vals = []string{fmFitPathLeft(fmSanitize(kv[1]), cw-labelW-2)}
			default:
				vals = fmWrap(fmSanitize(kv[1]), cw-labelW-2)
			}
			for i, v := range vals {
				lab := ""
				if i == 0 {
					lab = kv[0]
				}
				line(p.pad(1) + p.dim.s(fmPadRight(lab, labelW)) + p.base.s(" "+fmPadRight(v, cw-labelW-2)))
			}
		}
		if d.errText != "" {
			line(p.pad(cw))
			for _, v := range fmWrap("⚠ "+fmSanitize(fmClipBytes(d.errText, fmMaxMessage)), cw-2) {
				line(p.pad(1) + p.danger.s(fmPadRight(v, cw-1)))
			}
		}
		if len(d.lines) > 0 || d.note != "" {
			line(previewRule(d.note, cw, p))
		}
		if m.preview.loading {
			line(p.pad(1) + p.muted.s(fmPadRight("Loading…", cw-1)))
		}
		gutter := 0
		if cw >= 40 && len(d.lines) > 0 && !strings.HasPrefix(d.note, "binary") && d.kind != iconKindDir {
			gutter = len(strconv.Itoa(len(d.lines))) + 1
		}
		start := m.preview.scroll
		if start > len(d.lines) {
			start = len(d.lines)
		}
		for i := start; i < len(d.lines) && len(body) < l.boxH-2; i++ {
			content := d.lines[i]
			var b strings.Builder
			b.WriteString(p.pad(1))
			if gutter > 0 {
				b.WriteString(p.dim.s(fmPadLeft(strconv.Itoa(i+1), gutter-1) + " "))
			}
			avail := cw - 1 - gutter
			t := truncateANSI(content, avail)
			b.WriteString(t)
			if tw := ansiWidth(t); tw < avail {
				b.WriteString(p.pad(avail - tw))
			}
			line(b.String())
		}
	}
	for len(body) < l.boxH-2 {
		body = append(body, p.pad(cw))
	}
	body = body[:l.boxH-2]
	side := border.s("│")
	for _, b := range body {
		out = append(out, side+b+side)
	}
	out = append(out, border.s("╰"+strings.Repeat("─", w-2)+"╯"))
	return out
}

// previewRule is a full-width separator with an optional caption:
// "── first 64.0K of 200.0M ─────".
func previewRule(note string, cw int, p *fmPalette) string {
	if note == "" {
		return p.paneRule.s(strings.Repeat("─", cw))
	}
	caption := " " + fmFit(fmSanitize(note), cw-6) + " "
	rest := cw - 2 - fmWidth(caption)
	if rest < 0 {
		rest = 0
	}
	return p.paneRule.s("──") + p.dim.s(caption) + p.paneRule.s(strings.Repeat("─", rest))
}

// ansiWidth is the display width of a string that may contain ANSI styling.
func ansiWidth(s string) int {
	if !strings.ContainsRune(s, '\x1b') {
		return fmWidth(s)
	}
	return fmWidth(stripANSIString(s))
}

// stripANSIString removes CSI escape sequences.
func stripANSIString(s string) string {
	var b strings.Builder
	inEsc := false
	for _, r := range s {
		if r == '\x1b' {
			inEsc = true
			continue
		}
		if inEsc {
			if isCSIFinal(r) {
				inEsc = false
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
