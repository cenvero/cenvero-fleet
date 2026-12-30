// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Limits of a project folder whose content is digested. Beyond them the folder
// is most likely not a project but a home directory.
const (
	maxProjectFiles = 20_000
	maxProjectBytes = 1 << 30
	maxPlaybookSize = 4 << 20
)

// project is a playbook and the folder it belongs to.
type project struct {
	dir      string // where Ansible runs: the folder with ansible.cfg, or the playbook's
	playbook string // absolute
	name     string // relative to dir, with slashes
	config   string // the ansible.cfg in force, "" for none
}

// openProject finds the project of a playbook. Ansible reads ansible.cfg from
// the folder it is started in, which by convention is the top folder of the
// project, so the nearest folder above the playbook that has one is it.
func openProject(playbook string) (project, error) {
	path, err := filepath.Abs(playbook)
	if err != nil {
		return project{}, err
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return project{}, fmt.Errorf("there is no playbook %s", playbook)
	case err != nil:
		return project{}, err
	case !info.Mode().IsRegular():
		return project{}, fmt.Errorf("%s is not a playbook file", playbook)
	case info.Size() > maxPlaybookSize:
		return project{}, fmt.Errorf("%s is too large for a playbook", playbook)
	}
	p := project{dir: filepath.Dir(path), playbook: path}
	home, _ := os.UserHomeDir()
	for dir := p.dir; ; dir = filepath.Dir(dir) {
		if config := filepath.Join(dir, "ansible.cfg"); isFile(config) {
			p.dir, p.config = dir, config
			break
		}
		if dir == home || dir == filepath.Dir(dir) {
			break
		}
	}
	p.config = settingsBesides(p.config)
	rel, err := filepath.Rel(p.dir, path)
	if err != nil {
		return project{}, err
	}
	p.name = filepath.ToSlash(rel)
	return p, nil
}

// settingsBesides returns the ansible.cfg in force when own is the one of the
// project, "" for none.
func settingsBesides(own string) string {
	if config := os.Getenv("ANSIBLE_CONFIG"); config != "" {
		return config
	}
	home, _ := os.UserHomeDir()
	for _, config := range []string{own, filepath.Join(home, ".ansible.cfg"), "/etc/ansible/ansible.cfg"} {
		if config != "" && isFile(config) {
			return config
		}
	}
	return ""
}

// contains reports whether a file is in the project folder.
func (p project) contains(path string) bool {
	rel, err := filepath.Rel(p.dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// standsAlone refuses a project whose settings lead from a copy of it back to the
// original, which an approval does not cover: by the whole path of a place in it,
// or by a relative one that climbs out. dir is the project's folder or a copy.
// notCovered are the settings that name other places, which whoever approves has to
// know about.
func (p project) standsAlone(dir string) (notCovered []string, err error) {
	files := []string{filepath.Join(dir, "ansible.cfg")}
	if config := p.config; config != "" {
		if !filepath.IsAbs(config) {
			config = filepath.Join(dir, config)
		} else if rel, ok := within(p.dir, config); ok {
			config = filepath.Join(dir, rel)
		}
		if info, err := os.Stat(config); err == nil && info.IsDir() {
			config = filepath.Join(config, "ansible.cfg")
		}
		if config != files[0] {
			files = append(files, config)
		}
	}
	for i, file := range files {
		data, err := readSmall(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		base := "" // relative paths in the project's own settings stay in the copy
		if i > 0 {
			base = filepath.Dir(file)
		}
		for _, place := range placesIn(string(data)) {
			switch {
			case leadsBack(p.dir, base, place.path):
				return nil, fmt.Errorf("the setting %s in %s leads out of the copy that an approval covers; write it relative to ansible.cfg and inside the playbook's folder, like ./roles", place.setting, filepath.Base(file))
			case i == 0 && filepath.IsAbs(expanded(place.path)):
				notCovered = append(notCovered, place.setting+" = "+place.path)
			}
		}
	}
	return notCovered, nil
}

// leadsBack reports whether a path in a setting leads from a copy of the project in
// dir to something in dir itself, or to nobody knows where. Relative paths are meant
// from base, "" for the copy.
func leadsBack(dir, base, path string) bool {
	path = expanded(path)
	if rest, ok := strings.CutPrefix(path, "{{CWD}}"); ok { // where Ansible is started: the copy
		return !filepath.IsLocal("." + rest)
	}
	if !filepath.IsAbs(path) {
		if base == "" {
			// Judged by its text: what is there now can be something else later.
			return !filepath.IsLocal(path)
		}
		path = filepath.Join(base, path)
	}
	_, back := within(dir, path)
	return back
}

// harmlessPaths are settings that name what Ansible writes, or what Fleet
// replaces, and not what it loads.
var harmlessPaths = map[string]bool{"log_path": true, "retry_files_save_path": true, "local_tmp": true, "remote_tmp": true, "control_path": true, "control_path_dir": true, "inventory": true}

type settingPlace struct{ setting, path string }

// placesIn returns the values in an ansible.cfg that could be paths.
func placesIn(config string) []settingPlace {
	var places []settingPlace
	setting := ""
	for line := range strings.Lines(config) {
		value := strings.TrimSpace(line)
		if value == "" || value[0] == '#' || value[0] == ';' || value[0] == '[' {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' { // else it goes on with the value before
			end := strings.IndexAny(value, "=:")
			if end < 0 {
				continue
			}
			setting, value = strings.ToLower(strings.TrimSpace(value[:end])), value[end+1:]
		}
		if harmlessPaths[setting] {
			continue
		}
		for _, path := range strings.FieldsFunc(value, func(r rune) bool { return r == ':' || r == ',' }) {
			path = path[strings.LastIndex(path, "@")+1:] // name@file, of a vault password
			if path = strings.Trim(path, " \t\r\n\"'"); path != "" {
				places = append(places, settingPlace{setting, path})
			}
		}
	}
	return places
}

// writeNew writes a file that is not there yet, and through no link.
func writeNew(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- a new file in the private copy
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

// readSmall reads a file with variables or settings.
func readSmall(path string) ([]byte, error) {
	file, err := os.Open(path) // #nosec G304 -- a file the user names on the command line
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxPlaybookSize+1))
	if err == nil && len(data) > maxPlaybookSize {
		err = fmt.Errorf("%s is too large", path)
	}
	return data, err
}

func hashStrings(parts ...string) string {
	sum := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(sum, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// errProjectTooLarge is why a folder has no digest.
var errProjectTooLarge = fmt.Errorf("the folder is too large (more than %d files or %d MiB); keep the playbook in a folder of its own", maxProjectFiles, maxProjectBytes>>20)

// skipInDigest reports whether a folder has nothing to do with what a playbook
// does.
func skipInDigest(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", "__pycache__", ".DS_Store":
		return true
	}
	return false
}

// digest is the SHA-256 over the names, kinds and contents of everything in
// the project folder, version control data aside. With into set it copies the
// folder there on the way. whole is for an approval: a folder with a link that
// leads out of it is refused, as a copy would not hold what is there.
func (p project) digest(into string, whole bool) (string, error) {
	root, err := os.OpenRoot(p.dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	sum := sha256.New()
	record := func(kind, name string, content []byte) {
		fmt.Fprintf(sum, "%s %d:%s %d:", kind, len(name), name, len(content))
		_, _ = sum.Write(content)
	}
	files, size := 0, int64(0)
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != "." && skipInDigest(entry.Name()) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if files++; files > maxProjectFiles {
			return errProjectTooLarge
		}
		target := filepath.Join(into, filepath.FromSlash(path))
		switch {
		case entry.IsDir():
			record("dir", path, nil)
			if into != "" && path != "." {
				return os.Mkdir(target, 0o700)
			}
		case entry.Type()&fs.ModeSymlink != 0:
			link, err := root.Readlink(filepath.FromSlash(path))
			if err != nil {
				return err
			}
			if whole && leavesFolder(root, filepath.FromSlash(path), link) {
				return fmt.Errorf("%s is a link that leads out of the playbook's folder, where an approval cannot cover it; put a copy in its place", path)
			}
			content := ""
			if !whole {
				// What a link outside the folder leads to is part of what runs.
				if content, err = linkedContent(filepath.Join(p.dir, filepath.FromSlash(path)), p.dir); err != nil {
					return err
				}
			}
			record("link", path, []byte(link+"\x00"+content))
			if into != "" {
				return os.Symlink(link, target) // #nosec G122 -- a new name in the private copy
			}
		case entry.Type().IsRegular():
			hash, n, mode, err := hashFile(root, filepath.FromSlash(path), into, target, maxProjectBytes-size)
			if err != nil {
				return err
			}
			size += n
			kind := "file"
			if mode&0o111 != 0 {
				kind = "program"
			}
			record(kind, path, hash)
		case !whole:
			record("other", path, nil) // a socket or a device: Ansible cannot use it, and it is not copied
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// leavesFolder reports whether a link in root leads out of it. Its text decides,
// whether or not something is there now; and then the way there, which can go
// through other links.
func leavesFolder(root *os.Root, name, link string) bool {
	if filepath.IsAbs(link) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), link)) {
		return true
	}
	_, err := root.Stat(name)
	return err != nil && !errors.Is(err, fs.ErrNotExist)
}

func hashFile(root *os.Root, name, into, target string, limit int64) (hash []byte, n int64, mode fs.FileMode, err error) {
	in, err := root.Open(name)
	if err != nil {
		return nil, 0, 0, err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return nil, 0, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, 0, fmt.Errorf("%s changed while it was read", name)
	}
	sum := sha256.New()
	var out io.Writer = sum
	if into != "" {
		// #nosec G304 -- a new file in the private copy
		perm := fs.FileMode(0o600)
		if info.Mode()&0o111 != 0 {
			perm = 0o700
		}
		file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			return nil, 0, 0, err
		}
		defer func() {
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
		}()
		out = io.MultiWriter(sum, file)
	}
	n, err = io.Copy(out, io.LimitReader(in, limit+1))
	if err == nil && n > limit {
		err = errProjectTooLarge
	}
	return sum.Sum(nil), n, info.Mode(), err
}

// linkedContent is a hash of the file or folder that the link at path leads to
// if that is outside dir, and "" if it is not.
func linkedContent(path, dir string) (string, error) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil // it leads nowhere
	}
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(base, target); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", nil
	}
	sum := sha256.New()
	seen, size := 0, int64(0)
	err = filepath.WalkDir(target, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if seen++; seen > maxProjectFiles {
			return errProjectTooLarge
		}
		fmt.Fprintf(sum, "%s\x00%s\x00", path, entry.Type())
		if !entry.Type().IsRegular() {
			return nil
		}
		file, err := os.Open(path) // #nosec G304,G122 -- reads what Ansible would read; nothing is written
		if err != nil {
			return err
		}
		defer file.Close()
		n, err := io.Copy(sum, io.LimitReader(file, maxProjectBytes-size+1))
		if size += n; err == nil && size > maxProjectBytes {
			err = errProjectTooLarge
		}
		return err
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// playInfo is what the library shows of a play.
type playInfo struct {
	Name  string `json:"name"`
	Hosts string `json:"hosts"`
}

// readPlays reads the plays of a playbook. ok is false for a YAML file that is
// something else, such as a task list.
func readPlays(path string) (plays []playInfo, prompts, ok bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxPlaybookSize {
		return nil, false, false
	}
	data, err := os.ReadFile(path) // #nosec G304 -- a playbook in a folder the user registered
	if err != nil {
		return nil, false, false
	}
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.SequenceNode {
		return nil, false, false
	}
	for _, item := range doc.Content[0].Content {
		play := playInfo{}
		isPlay := false
		for i := 0; item.Kind == yaml.MappingNode && i+1 < len(item.Content); i += 2 {
			key, value := item.Content[i].Value, item.Content[i+1]
			switch key {
			case "name":
				play.Name = value.Value
			case "hosts":
				isPlay = true
				play.Hosts = value.Value
				if value.Kind == yaml.SequenceNode {
					names := make([]string, 0, len(value.Content))
					for _, host := range value.Content {
						names = append(names, host.Value)
					}
					play.Hosts = strings.Join(names, ",")
				}
			case "import_playbook", "ansible.builtin.import_playbook":
				isPlay = true
				if play.Name == "" {
					play.Name = value.Value
				}
			case "vars_prompt":
				prompts = true
			}
		}
		if !isPlay {
			return nil, false, false
		}
		plays = append(plays, play)
	}
	return plays, prompts, len(plays) > 0
}
