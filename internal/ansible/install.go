// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"bufio"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/fsx"
)

// The versions `fleet ansible install` asks for, with the SHA-256 of every
// file, made by scripts/update-ansible-requirements.py. These lists are all
// there is of Ansible in Fleet: names and checksums.
//
//go:embed requirements
var requirements embed.FS

// pythonVersions are the versions of Python looked for, best first, and the
// list for each.
var pythonVersions = []struct{ version, list string }{
	{"3.13", "python3.13.txt"}, {"3.14", "python3.13.txt"}, {"3.12", "python3.12.txt"}, {"3.11", "python3.11.txt"},
}

const (
	installTimeout     = 15 * time.Minute
	maxCollectionBytes = 32 << 20
)

type python struct{ path, version, list string }

var pythonPattern = regexp.MustCompile(`^(3\.[0-9]+)\.[0-9]+`)

// findPython looks for a Python that ansible-core supports and that can make a
// private environment.
func findPython(ctx context.Context) (python, error) {
	var unusable []string
	tried := map[string]bool{}
	for _, want := range pythonVersions {
		for _, name := range []string{"python" + want.version, "python3"} {
			path := findProgram(name)
			if path == "" || tried[path+want.version] {
				continue
			}
			tried[path+want.version] = true
			// macOS puts a stub in /usr/bin that asks to install developer tools.
			out, _, err := runIn(ctx, place{dir: "/"}, path, "-I", "-c", "import platform; print(platform.python_version())")
			match := pythonPattern.FindStringSubmatch(strings.TrimSpace(out))
			if err != nil || match == nil || match[1] != want.version {
				continue
			}
			if _, _, err := runIn(ctx, place{dir: "/"}, path, "-I", "-c", "import venv, ensurepip"); err != nil {
				unusable = append(unusable, fmt.Sprintf("%s (Python %s) cannot make environments; on Debian and Ubuntu install the package python%s-venv", path, match[1], match[1]))
				continue
			}
			return python{path: path, version: strings.TrimSpace(out), list: want.list}, nil
		}
	}
	if len(unusable) > 0 {
		return python{}, errors.New(unusable[0])
	}
	return python{}, errors.New("no suitable Python was found; install Python 3.11 or later (3.13 is best), for example from your package manager or python.org")
}

// ErrInstalling: another installation is going on.
var ErrInstalling = errors.New("an installation is already going on")

// Install creates a private environment under the config dir and installs
// ansible-core from PyPI into it, and the collection with the JSON output from
// Ansible Galaxy. Every file is checked against the checksums in Fleet. It
// replaces an environment made earlier. say is given each line of progress.
func (e *Engine) Install(ctx context.Context, say func(string)) (Installation, error) {
	if !supported() {
		return Installation{}, ErrUnsupported
	}
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		return Installation{}, err
	}
	lock, err := os.OpenFile(filepath.Join(e.dir, "install.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return Installation{}, err
	}
	if ok, err := fsx.TryLock(lock); err != nil || !ok {
		_ = lock.Close()
		return Installation{}, ErrInstalling
	}
	defer func() { _ = fsx.Unlock(lock) }()
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()

	interpreter, err := findPython(ctx)
	if err != nil {
		return Installation{}, err
	}
	say(fmt.Sprintf("Python %s at %s", interpreter.version, interpreter.path))
	previous, had := e.privateEnvironment()

	dir, err := os.MkdirTemp(e.dir, "env-") // 0700
	if err != nil {
		return Installation{}, err
	}
	done := false
	defer func() {
		if !done {
			_ = os.RemoveAll(dir)
		}
	}()
	env := environment{Dir: dir, Python: interpreter.version}
	if err := runLogged(ctx, say, interpreter.path, "-I", "-m", "venv", dir); err != nil {
		return Installation{}, fmt.Errorf("make the environment: %w", err)
	}
	list, err := requirements.ReadFile("requirements/" + interpreter.list)
	if err != nil {
		return Installation{}, err
	}
	listFile := filepath.Join(dir, "requirements.txt")
	if err := os.WriteFile(listFile, list, 0o600); err != nil {
		return Installation{}, err
	}
	say("Fetching ansible-core from PyPI")
	if err := runLogged(ctx, say, env.program("python3"), "-I", "-m", "pip", "install",
		"--disable-pip-version-check", "--no-input", "--progress-bar", "off",
		"--require-hashes", "--only-binary", ":all:", "-r", listFile); err != nil {
		return Installation{}, fmt.Errorf("install ansible-core: %w", err)
	}
	if err := e.installCollection(ctx, env, say); err != nil {
		// Playbooks run without it; only the way results are read differs.
		say("Note: " + err.Error() + ". Results will be read from Ansible's ordinary output instead.")
	}
	found, err := e.probe(ctx, env.program("ansible-playbook"), place{dir: e.dir}, askAgain)
	if err != nil {
		return Installation{}, err
	}
	env.Version = found.Version
	if err := writePrivate(e.environmentFile(), mustJSON(env)); err != nil {
		return Installation{}, err
	}
	done = true
	if had {
		_ = os.RemoveAll(previous.Dir)
	}
	say("Installed ansible-core " + env.Version)
	return Installation{Path: env.program("ansible-playbook"), Version: found.Version, Origin: "fleet", Structured: found.Structured}, nil
}

// Uninstall removes the private environment. It reports false if there is none.
func (e *Engine) Uninstall() (bool, error) {
	env, ok := e.privateEnvironment()
	if !ok {
		return false, nil
	}
	if err := os.Remove(e.environmentFile()); err != nil {
		return false, err
	}
	return true, os.RemoveAll(env.Dir)
}

// installCollection fetches the ansible.posix collection and has the new
// ansible-galaxy unpack it next to ansible-core, where Ansible looks for
// collections without any setting.
func (e *Engine) installCollection(ctx context.Context, env environment, say func(string)) error {
	var posix struct{ Version, URL, SHA256 string }
	data, err := requirements.ReadFile("requirements/posix.json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &posix); err != nil {
		return err
	}
	say("Fetching the collection ansible.posix " + posix.Version + " from Ansible Galaxy")
	archive := filepath.Join(env.Dir, "ansible-posix-"+posix.Version+".tar.gz")
	if err := download(ctx, posix.URL, archive, posix.SHA256); err != nil {
		return fmt.Errorf("could not fetch the collection ansible.posix: %w", err)
	}
	defer os.Remove(archive)
	site, _, err := runIn(ctx, place{dir: env.Dir}, env.program("python3"), "-I", "-c", "import sysconfig; print(sysconfig.get_paths()['purelib'])")
	if err != nil {
		return err
	}
	if err := runLogged(ctx, func(string) {}, env.program("ansible-galaxy"), "collection", "install",
		"--offline", "--no-deps", "-p", strings.TrimSpace(site), archive); err != nil {
		return fmt.Errorf("could not install the collection ansible.posix: %w", err)
	}
	return nil
}

func download(ctx context.Context, url, path, wantSHA256 string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := (&http.Client{Timeout: 5 * time.Minute}).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", url, response.Status)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- a new file in the private environment
	if err != nil {
		return err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, sum), io.LimitReader(response.Body, maxCollectionBytes+1))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	switch {
	case err != nil:
	case n > maxCollectionBytes:
		err = errors.New("it is larger than expected")
	case hex.EncodeToString(sum.Sum(nil)) != wantSHA256:
		err = errors.New("its checksum is not the expected one, so it was not used")
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// runLogged runs a program of the installation and passes its output on line
// by line. The error has its last lines.
func runLogged(ctx context.Context, say func(string), path string, args ...string) error {
	cmd := exec.CommandContext(ctx, path, args...) // #nosec G204 -- python and pip with fixed arguments
	cmd.Env = childEnvironment(map[string]string{"PYTHONUNBUFFERED": "1", "PYTHONWARNINGS": "ignore"})
	cmd.Dir = "/"
	cmd.WaitDelay = time.Second
	reader, writer := io.Pipe()
	cmd.Stdout, cmd.Stderr = writer, writer
	var last []string
	read := make(chan struct{})
	go func() {
		defer close(read)
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(nil, 1<<20)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			say(line)
			if last = append(last, line); len(last) > 5 {
				last = last[1:]
			}
		}
		_, _ = io.Copy(io.Discard, reader)
	}()
	err := cmd.Run()
	_ = writer.Close()
	<-read
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%w: %s", err, whatFailed(last))
	}
	return nil
}

// whatFailed is the last error among the last lines a program printed, as pip
// marks it, or all of them. The progress has everything.
func whatFailed(last []string) string {
	for _, line := range slices.Backward(last) {
		if text, ok := strings.CutPrefix(line, "ERROR: "); ok {
			return text
		}
	}
	return strings.Join(last, " / ")
}
