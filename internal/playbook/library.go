// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/runs"
)

const (
	ownFolderName = "My playbooks"
	filesFolder   = "files"
	// maxStepFile bounds a file a step puts on a server: what an agent takes
	// in one piece, which it does or does not put in place as a whole.
	maxStepFile = 8_000_000
	// maxStepFiles bounds all files of a playbook, which a run has in memory.
	maxStepFiles = 64_000_000
)

// OwnFolder is the folder Fleet keeps the playbooks in that are made with it.
func OwnFolder(configDir string) string { return filepath.Join(configDir, "playbooks") }

// PlaybookInfo describes a playbook in the library.
type PlaybookInfo struct {
	Path       string        `json:"path"`
	Name       string        `json:"name"` // relative to the folder
	Title      string        `json:"title"`
	About      string        `json:"about"`
	Hosts      string        `json:"hosts"`
	Steps      int           `json:"steps"`
	Kinds      []string      `json:"kinds"` // of the steps, each once
	ModifiedAt time.Time     `json:"modified_at"`
	LastRun    *runs.LastRun `json:"last_run,omitempty"`
	Error      string        `json:"error,omitempty"` // why it cannot be run
}

// Folder is a folder of playbooks.
type Folder = runs.Folder[PlaybookInfo]

// Library returns the own folder, which is made when it is not there, and the
// registered ones, with their playbooks.
func (e *Engine) Library() ([]Folder, error) {
	own := OwnFolder(e.app.ConfigDir)
	if err := os.MkdirAll(own, 0o700); err != nil {
		return nil, err
	}
	registered, err := e.Keeper.Library.Folders()
	if err != nil {
		return nil, err
	}
	last := e.LastRuns()
	folders := []Folder{}
	for i, dir := range append([]string{own}, registered...) {
		folder := runs.Scan(dir, holdsNoPlaybooks, func(file, name string, modified time.Time) (PlaybookInfo, bool) {
			info, ok := describe(file, i == 0, e.app.ConfigDir)
			info.Path, info.Name, info.ModifiedAt, info.LastRun = file, name, modified, last[file]
			return info, ok
		})
		if i == 0 {
			folder.Name, folder.Own = ownFolderName, true
		}
		folders = append(folders, folder)
	}
	return folders, nil
}

// libraryStamp changes when any program changes a playbook of the library.
func (e *Engine) libraryStamp() string {
	folders, _ := e.Keeper.Library.Folders()
	var b strings.Builder
	for _, dir := range append([]string{OwnFolder(e.app.ConfigDir)}, folders...) {
		b.WriteString(runs.Stamp(dir, holdsNoPlaybooks))
	}
	return b.String()
}

// holdsNoPlaybooks names folders that hold files for playbooks, and folders
// that are not worth reading.
func holdsNoPlaybooks(name string) bool {
	switch name {
	case filesFolder, "node_modules", "venv":
		return true
	}
	return strings.HasPrefix(name, ".")
}

var stepsLine = regexp.MustCompile(`(?m)^["']?steps["']?\s*:`)

// describe reads what the library shows of a file. In a folder that is not
// Fleet's own there are other YAML files, too: only what has steps is one of
// Fleet's playbooks.
func describe(file string, own bool, configDir string) (info PlaybookInfo, ok bool) {
	data, err := readFile(file)
	if err != nil {
		info.Kinds, info.Error = []string{}, err.Error()
		return info, own
	}
	pb, _, err := Parse(data)
	info.Title, info.About, info.Hosts, info.Steps = pb.Title, pb.About, pb.Hosts, len(pb.Steps)
	info.Kinds = []string{}
	for _, s := range pb.Steps {
		if !slices.Contains(info.Kinds, s.Kind) {
			info.Kinds = append(info.Kinds, s.Kind)
		}
	}
	info.Error = pb.unusable(file, configDir, err)
	if info.Title == "" {
		info.Title = strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	}
	return info, own || stepsLine.Match(data)
}

// unusable says why a playbook cannot be run, or "". err is what Parse said.
func (pb Playbook) unusable(file, configDir string, err error) string {
	if err == nil {
		err = pb.Runnable()
	}
	if err == nil {
		err = pb.checkFiles(file, configDir)
	}
	var problem *Problem
	switch {
	case err == nil:
		return ""
	case errors.As(err, &problem):
		return problem.Whole()
	}
	return err.Error()
}

// Sentence is the problem as an app shows it at the place where it is.
func (p *Problem) Sentence() string {
	if p.Hint != "" && p.Line > 0 { // not even YAML
		return fmt.Sprintf("Line %d cannot be read: %s", p.Line, p.Reason)
	}
	reason := p.Reason
	if r := []rune(reason); len(r) > 0 {
		reason = string(unicode.ToUpper(r[0])) + string(r[1:])
	}
	if p.Line > 0 {
		return fmt.Sprintf("Line %d: %s", p.Line, reason)
	}
	return reason
}

// Whole is the problem as an app shows it for the whole playbook.
func (p *Problem) Whole() string {
	here := *p
	here.Line = 0
	switch {
	case p.Name != "":
		return shortName(p.Name) + ": " + here.Sentence()
	case p.Step >= 0:
		return fmt.Sprintf("Step %d: %s", p.Step+1, here.Sentence())
	}
	return p.Sentence()
}

// AddFolder registers a folder of playbooks.
func (e *Engine) AddFolder(dir string) (string, error) {
	if own := OwnFolder(e.app.ConfigDir); runs.Within(own, dir) {
		return "", errors.New("the playbooks in this folder are in the list already")
	}
	dir, err := e.Keeper.Library.Add(dir)
	if err == nil {
		_ = e.app.Audit("playbook.library.add", dir, "")
	}
	return dir, err
}

// RemoveFolder forgets a folder; its files stay.
func (e *Engine) RemoveFolder(dir string) (string, error) {
	if filepath.Clean(dir) == OwnFolder(e.app.ConfigDir) {
		return "", errors.New("this is Fleet's own folder, which stays in the list")
	}
	dir, err := e.Keeper.Library.Remove(dir)
	if err == nil {
		_ = e.app.Audit("playbook.library.remove", dir, "")
	}
	return dir, err
}

func (e *Engine) isOwn(file string) bool { return runs.Within(OwnFolder(e.app.ConfigDir), file) }

// InLibrary reports whether a playbook is in the own or a registered folder.
func (e *Engine) InLibrary(file string) (bool, error) {
	if e.isOwn(file) {
		return true, nil
	}
	return e.Keeper.Library.Contains(file)
}

// --- the files a playbook names ---

// readStepFile reads a file in the folder dir. Nothing outside it can be
// reached, neither by name nor through a link, and nothing that belongs to the
// controller itself. Without a configDir that is not looked at: the copy of a
// request is in there.
func readStepFile(dir, from, configDir string) ([]byte, error) {
	if err := checkFrom(from); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := filepath.FromSlash(from)
	info, err := root.Stat(name) // before it is opened, which waits for the other end of a pipe
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("there is no file %s in the playbook's folder", from)
	case err != nil:
		return nil, fmt.Errorf("%s cannot be read from the playbook's folder: %w", from, err)
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a file", from)
	case info.Size() > maxStepFile:
		return nil, fmt.Errorf("%s is larger than %d MB", from, maxStepFile/1_000_000)
	}
	if file := filepath.Join(dir, name); configDir != "" && runs.Within(configDir, file) && !runs.Within(OwnFolder(configDir), file) {
		return nil, fmt.Errorf("%s belongs to Fleet itself and is not copied to servers", from)
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info, err = file.Stat(); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", from)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxStepFile+1))
	if err == nil && len(data) > maxStepFile {
		err = fmt.Errorf("%s is larger than %d MB", from, maxStepFile/1_000_000)
	}
	return data, err
}

// readFiles reads all files the playbook at file names.
func (pb Playbook) readFiles(file, configDir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	size := 0
	for i, s := range pb.Steps {
		from := s.text("from")
		if s.Kind != KindFile || from == "" {
			continue
		}
		fail := func(err error) error {
			return &Problem{Title: pb.Title, Step: i, Name: s.Name, Field: "from", Reason: err.Error()}
		}
		data, known := files[from]
		if !known {
			var err error
			if data, err = readStepFile(filepath.Dir(file), from, configDir); err != nil {
				return nil, fail(err)
			}
			if size += len(data); size > maxStepFiles {
				return nil, fail(fmt.Errorf("the files of this playbook are larger than %d MB together", maxStepFiles/1_000_000))
			}
			files[from] = data
		}
		if on, _ := s.toggle("values"); on {
			if bytes.IndexByte(data, 0) >= 0 {
				return nil, fail(fmt.Errorf("%s is not a text, so no values can be filled in", from))
			}
			if err := pb.checkNames(string(data), true); err != nil {
				return nil, fail(fmt.Errorf("%s: %w", from, err))
			}
		}
	}
	return files, nil
}

func (pb Playbook) checkFiles(file, configDir string) error {
	_, err := pb.readFiles(file, configDir)
	return err
}

// digest is the SHA-256 over a playbook and the files it names: what an
// approval covers.
func digest(data []byte, files map[string][]byte) string {
	sum := sha256.New()
	add := func(name string, content []byte) {
		fmt.Fprintf(sum, "%d:%s %d:", len(name), name, len(content))
		_, _ = sum.Write(content)
	}
	add("", data)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		add(name, files[name])
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// --- reading and saving ---

// View is a playbook as the apps' editor gets it.
type View struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	Digest string `json:"digest"` // of this file alone
	Document
	Servers  []string `json:"servers"` // the ones Hosts means now
	Text     string   `json:"text"`
	Comments bool     `json:"comments"`
	Own      bool     `json:"own"`
	Error    string   `json:"error,omitempty"` // why it cannot be run
}

// Errors of saving.
var (
	ErrChanged   = errors.New("the playbook was changed meanwhile")
	ErrNotInside = errors.New("the playbook is not in a folder of the playbook library")
	ErrNotOwn    = errors.New("only playbooks in Fleet's own folder can be changed this way")
	ErrGone      = errors.New("there is no such playbook")
)

// find checks that a path is that of a playbook in the library.
func (e *Engine) find(file string) error {
	if !filepath.IsAbs(file) {
		return errors.New("the playbook must be an absolute path")
	}
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() || !playbookName(file) {
		return ErrGone
	}
	if inside, err := e.InLibrary(file); err != nil {
		return err
	} else if !inside {
		return ErrNotInside
	}
	return nil
}

func playbookName(file string) bool {
	ext := strings.ToLower(filepath.Ext(file))
	return ext == ".yaml" || ext == ".yml"
}

// Open returns a playbook of the library. One that cannot be read as a
// playbook is returned as its text, with the error in it.
func (e *Engine) Open(file string) (View, error) {
	if err := e.find(file); err != nil {
		return View{}, err
	}
	data, err := readFile(file)
	if err != nil {
		return View{}, err
	}
	pb, comments, err := Parse(data)
	v := View{Path: file, Name: filepath.Base(file), Digest: digestOf(data), Document: pb.Document(), Servers: []string{}, Text: string(data), Comments: comments, Own: e.isOwn(file)}
	v.Error = pb.unusable(file, e.app.ConfigDir, err)
	if pb.Hosts != "" {
		if servers, err := e.resolve(Request{Group: pb.Hosts}, pb); err == nil {
			v.Servers = servers
		}
	}
	return v, nil
}

func digestOf(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

// Save replaces a playbook of the library, provided it still has the digest.
// What is wrong with the new text is a *Problem, and nothing is saved then.
func (e *Engine) Save(file, digest string, data []byte) (View, error) {
	if err := e.find(file); err != nil {
		return View{}, err
	}
	pb, _, err := Parse(data)
	if err != nil {
		return View{}, err
	}
	if pb.Hosts != "" && core.CheckTagExpr(pb.Hosts) != nil {
		return View{}, &Problem{Title: pb.Title, Step: -1, Field: "hosts", Reason: fmt.Sprintf("%q is not a tag expression; write it like role=web", pb.Hosts)}
	}
	e.saving.Lock()
	defer e.saving.Unlock()
	target, err := filepath.EvalSymlinks(file) // a link stays one
	if err != nil {
		return View{}, err
	}
	before, err := readFile(target)
	if err != nil {
		return View{}, err
	}
	if digestOf(before) != digest {
		return View{}, ErrChanged
	}
	mode := fs.FileMode(0o600)
	if info, err := os.Stat(target); err == nil && !e.isOwn(file) {
		mode = info.Mode().Perm()
	}
	if err := writeAtomic(target, data, mode); err != nil {
		return View{}, err
	}
	_ = e.app.Audit("playbook.save", file, "sha256="+digestOf(data))
	return e.Open(file)
}

func writeAtomic(file string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), ".playbook-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return fsx.Replace(tmp.Name(), file)
}

// Create makes a playbook in the own folder, from a starter or an empty one,
// and returns its path.
func (e *Engine) Create(title, starter string) (string, error) {
	title = shortName(title)
	if title == "" {
		return "", &Problem{Step: -1, Field: "title", Reason: "the playbook needs a name"}
	}
	d := Document{}
	if starter != "" {
		i := slices.IndexFunc(Starters(), func(s Starter) bool { return s.ID == starter })
		if i < 0 {
			return "", fmt.Errorf("there is no starter %q", starter)
		}
		pb, _, err := Parse(Starters()[i].Text)
		if err != nil {
			return "", err
		}
		d = pb.Document()
	}
	d.Title = title
	data, err := Write(d)
	if err != nil {
		return "", err
	}
	own := OwnFolder(e.app.ConfigDir)
	if err := os.MkdirAll(own, 0o700); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(own)
	if err != nil {
		return "", err
	}
	defer root.Close()
	name, err := createNew(root, fileName(title), ".yaml", data, false)
	if err != nil {
		return "", err
	}
	file := filepath.Join(own, name)
	return file, e.app.Audit("playbook.create", file, "sha256="+digestOf(data))
}

// createNew writes a new file, named stem or stem-2 and so on, 0600. With
// reuse, one that has this content already will do.
func createNew(root *os.Root, stem, ext string, data []byte, reuse bool) (string, error) {
	for n := 1; n < 1000; n++ {
		name := stem + ext
		if n > 1 {
			name = fmt.Sprintf("%s-%d%s", stem, n, ext)
		}
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			if there, err := root.Lstat(name); reuse && err == nil && there.Mode().IsRegular() && there.Size() == int64(len(data)) {
				if same, err := root.ReadFile(name); err == nil && bytes.Equal(same, data) {
					return name, nil
				}
			}
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = file.Write(data)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = root.Remove(name)
			return "", err
		}
		return name, nil
	}
	return "", errors.New("there are too many files with this name")
}

// fileName makes a name for a file of a title: "Release the shop" is
// release-the-shop.
func fileName(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	name := b.String()
	name = strings.Trim(name[:min(len(name), 60)], "-")
	if name == "" || reservedName.MatchString(name) {
		return strings.TrimSuffix("playbook-"+name, "-")
	}
	return name
}

// reservedName are names that stand for devices on Windows.
var reservedName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])$`)

// Delete deletes a playbook of the own folder. The files beside it stay.
func (e *Engine) Delete(file string) error {
	if err := e.find(file); err != nil {
		return err
	}
	if !e.isOwn(file) {
		return ErrNotOwn
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	return e.app.Audit("playbook.delete", file, "")
}

// AddFile copies a file of this computer beside a playbook of the own folder
// and returns its name there, as a step's from has it.
func (e *Engine) AddFile(file, source string) (from string, err error) {
	if err := e.find(file); err != nil {
		return "", err
	}
	if !e.isOwn(file) {
		return "", ErrNotOwn
	}
	if !filepath.IsAbs(source) {
		return "", errors.New("the file must be an absolute path")
	}
	data, err := readSource(source, e.app.ConfigDir)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.Mkdir(filesFolder, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	// A link would lead somewhere else, even if that were in the folder.
	if info, err := root.Lstat(filesFolder); err != nil {
		return "", err
	} else if !info.IsDir() {
		return "", fmt.Errorf("%s beside the playbook is not a folder", filesFolder)
	}
	files, err := root.OpenRoot(filesFolder)
	if err != nil {
		return "", err
	}
	defer files.Close()
	base := safeFileName(filepath.Base(source))
	ext := path.Ext(base)
	name, err := createNew(files, strings.TrimSuffix(base, ext), ext, data, true)
	if err != nil {
		return "", err
	}
	_ = e.app.Audit("playbook.addfile", file, fmt.Sprintf("from=%q sha256=%s", name, digestOf(data)))
	return filesFolder + "/" + name, nil
}

func readSource(source, configDir string) ([]byte, error) {
	info, err := os.Stat(source)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, errors.New("this file does not exist")
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular():
		return nil, errors.New("only files can be copied, not folders")
	case info.Size() > maxStepFile:
		return nil, fmt.Errorf("the file is larger than %d MB", maxStepFile/1_000_000)
	case runs.Within(configDir, source) && !runs.Within(OwnFolder(configDir), source):
		return nil, errors.New("this file belongs to Fleet itself and is not copied to servers")
	}
	file, err := os.Open(source) // #nosec G304 -- the file the user chose
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxStepFile+1))
	if err == nil && len(data) > maxStepFile {
		err = fmt.Errorf("the file is larger than %d MB", maxStepFile/1_000_000)
	}
	return data, err
}

// safeFileName keeps of a name what is good on every system.
func safeFileName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`<>:"/\|?*{}`, r) {
			return '-'
		}
		return r
	}, strings.ToValidUTF8(name, "-"))
	name = strings.TrimRight(name, ". ")
	if len(name) > 200 {
		name = strings.ToValidUTF8(name[len(name)-200:], "")
	}
	if strings.Trim(name, ".- ") == "" || reservedName.MatchString(strings.TrimSuffix(name, path.Ext(name))) {
		return "file" + path.Ext(name)
	}
	return name
}

// Secrets returns the names in Fleet's secret store.
func (e *Engine) Secrets() ([]string, error) {
	list, err := core.NewSecretStore(e.app.ConfigDir).List()
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, secret := range list {
		names = append(names, secret.Name)
	}
	slices.Sort(names)
	return names, nil
}

// --- starters ---

//go:embed starters/*.yaml
var starterFiles embed.FS

// Starter is a playbook that comes with Fleet, to begin with.
type Starter struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	About string `json:"about"`
	Steps int    `json:"steps"`
	Text  []byte `json:"-"`
}

// Starters returns them in the order of display.
func Starters() []Starter {
	starters := []Starter{}
	for _, id := range []string{"update-all", "web-server", "new-version", "free-space", "add-person"} {
		data, err := starterFiles.ReadFile("starters/" + id + ".yaml")
		if err != nil {
			panic(err) // it is embedded
		}
		pb, _, err := Parse(data)
		if err != nil {
			panic(err)
		}
		starters = append(starters, Starter{ID: id, Title: pb.Title, About: pb.About, Steps: len(pb.Steps), Text: data})
	}
	return starters
}
