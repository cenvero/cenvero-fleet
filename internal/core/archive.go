// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/pkg/proto"
)

// ChmodPath sets octal permissions (e.g. "755", or "2775" with the setuid,
// setgid and sticky bits) on a path. server=="" → local. A symlink is refused:
// chmod would change whatever the link points at, not the link.
//
// A remote target is checked first through the file.stat RPC (see
// remoteChmodTarget: the agent's --file-root and blocked paths apply, and a
// symlink is refused), the command policy's deny list is applied to the chmod
// command it amounts to, and the change is audited. The agent then changes the
// path it reported, and refuses it if a symlink has taken its place meanwhile.
// An agent older than file.chmod is sent chmod(1) through its shell instead,
// which would follow such a link.
func (a *App) ChmodPath(server, p, octalMode string) error {
	m, err := parseChmodMode(octalMode)
	if err != nil {
		return err
	}
	if server == "" {
		// Security: p is an operator-chosen controller path (CLI/TUI argument,
		// or a web UI path the caller already vetted with cleanLocalWrite and
		// the protected-path guard); changing its mode is the requested action.
		// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errChmodSymlink(p)
		}
		// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
		if err := os.Chmod(p, chmodFileMode(m)); err != nil { // #nosec G302 -- operator-chosen mode
			return err
		}
		a.auditArchive("file.chmod", server, fmt.Sprintf("%s mode %04o", p, m))
		return nil
	}
	record, err := a.serverForPaths(context.Background(), server, p)
	if err != nil {
		return err
	}
	if TargetPathStyleForServer(record).IsWindows() {
		return fmt.Errorf("chmod is unsupported on Windows managed nodes")
	}
	target, err := a.remoteChmodTarget(server, p)
	if err != nil {
		return err
	}
	// "--" goes before the mode: BSD chmod stops reading options at the mode.
	command := fmt.Sprintf("chmod -- %04o %s", m, shellQuote(target))
	policy, err := NewCmdPolicyStore(a.ConfigDir)
	if err != nil {
		return fmt.Errorf("load command policy: %w", err)
	}
	if denied, pattern := policy.MatchDeny(command); denied {
		return fmt.Errorf("chmod blocked by cmd-policy deny pattern %q", pattern)
	}
	resp, err := a.callRPC(record, proto.Envelope{Action: proto.ActionFileChmod, Payload: proto.FileChmodPayload{Path: target, Mode: m}})
	switch {
	case err == nil && resp.Error == nil:
	case err == nil && resp.Error.Code == errCodeUnsupportedAction:
		err = a.runRemoteShell(server, command)
	case err == nil && resp.Error.Code == "is_symlink":
		err = errChmodSymlink(p)
	case err == nil:
		err = remoteErr(resp.Error)
	}
	if err != nil {
		return err
	}
	a.auditArchive("file.chmod", server, fmt.Sprintf("%s mode %04o", p, m))
	return nil
}

// ChmodLocalEntry is ChmodPath for the entry name of an opened controller
// folder. path is what errors and the audit entry call it. vet sees the entry
// first and can refuse it; the mode is then changed on that entry only, never
// through a link that has taken its place.
func (a *App) ChmodLocalEntry(dir *os.Root, name, path, octalMode string, vet func(os.FileInfo) error) error {
	m, err := parseChmodMode(octalMode)
	if err != nil {
		return err
	}
	info, err := dir.Lstat(name)
	if err != nil {
		return LocalPathError("lstat", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errChmodSymlink(path)
	}
	if err := vet(info); err != nil {
		return err
	}
	if err := chmodLocalEntry(dir, name, info, m); err != nil {
		return &os.PathError{Op: "chmod", Path: path, Err: err}
	}
	a.auditArchive("file.chmod", "", fmt.Sprintf("%s mode %04o", path, m))
	return nil
}

// remoteChmodTarget checks a remote chmod target through the file.stat RPC and
// returns the path chmod(1) should be given. The agent resolves symlinks,
// refuses blocked and out-of-root paths, and reports the resolved path; the
// target is refused when its own final component resolves somewhere other
// than its parent directory, i.e. when it is a symlink. chmod is then given
// the resolved path, so it only follows a link that appears after the check.
// The parent directory may be a symlink; only what it leads to matters.
func (a *App) remoteChmodTarget(server, p string) (string, error) {
	record, err := a.GetServer(server)
	if err != nil {
		return "", err
	}
	clean := path.Clean(p)
	stat, err := a.StatRemoteFile(server, clean)
	if err != nil {
		return "", fmt.Errorf("chmod %s: %w", p, err)
	}
	if stat.Entry.IsSymlink || stat.Entry.Type == proto.FileEntryTypeSymlink || os.FileMode(stat.Entry.Mode)&os.ModeSymlink != 0 {
		return "", errChmodSymlink(p)
	}
	resolved := stat.Entry.RawPath()
	if clean == "/" {
		if resolved != "/" {
			return "", fmt.Errorf("chmod %s: the agent reported %q", p, resolved)
		}
		return resolved, nil
	}
	parent, err := a.statRemoteFollowing(record, path.Dir(clean))
	if err != nil {
		return "", fmt.Errorf("chmod %s: %w", p, err)
	}
	parentPath := parent.Entry.RawPath()
	if resolved == "" || parentPath == "" || !path.IsAbs(resolved) {
		return "", fmt.Errorf("chmod %s: the agent did not report where the path resolves", p)
	}
	if resolved != path.Join(parentPath, path.Base(clean)) {
		return "", errChmodSymlink(p)
	}
	return resolved, nil
}

// parseChmodMode reads an octal chmod mode of at most four digits (0-7777).
func parseChmodMode(octalMode string) (uint32, error) {
	s := strings.TrimSpace(octalMode)
	m, err := strconv.ParseUint(s, 8, 32)
	if err != nil || m > 0o7777 {
		return 0, fmt.Errorf("invalid mode %q: use octal 0-7777, e.g. 755", octalMode)
	}
	return uint32(m), nil
}

// chmodFileMode turns a Unix mode (with 04000 setuid, 02000 setgid and 01000
// sticky) into the os.FileMode os.Chmod understands: Go keeps those bits
// outside Perm(), so a plain os.FileMode(m) would drop them silently.
func chmodFileMode(m uint32) os.FileMode {
	mode := os.FileMode(m & 0o777)
	if m&0o4000 != 0 {
		mode |= os.ModeSetuid
	}
	if m&0o2000 != 0 {
		mode |= os.ModeSetgid
	}
	if m&0o1000 != 0 {
		mode |= os.ModeSticky
	}
	return mode
}

func errChmodSymlink(p string) error {
	return fmt.Errorf("refusing to chmod %s: it is a symlink, and chmod would change the file it points to", p)
}

// ChecksumPath returns the SHA-256 of a file. server=="" → local.
func (a *App) ChecksumPath(server, p string) (string, error) {
	if server == "" {
		// Security: operator-chosen controller path (web UI callers vet it
		// with cleanLocal and the protected-path guard first).
		// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
		f, err := os.Open(p) // #nosec G304 -- operator-chosen path
		if err != nil {
			return "", err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	return a.remoteFileSHA256(server, p)
}

// remoteFileSHA256 hashes a bounded, stat-sized stream of file.read RPCs. It
// avoids depending on sha256sum, PowerShell, or any target shell utility.
func (a *App) remoteFileSHA256(serverName, remotePath string) (string, error) {
	server, err := a.GetServer(serverName)
	if err != nil {
		return "", err
	}
	stat, err := a.statRemoteFollowing(server, remotePath)
	if err != nil {
		return "", err
	}
	if err := requireRemoteRegular(stat.Entry, remotePath); err != nil {
		return "", err
	}
	if stat.Entry.Size < 0 || stat.Entry.Size > maxTransferFileBytes {
		return "", fmt.Errorf("invalid remote file size %d", stat.Entry.Size)
	}
	h := sha256.New()
	for offset := int64(0); offset < stat.Entry.Size; {
		length := min(int64(proto.MaxRawChunkBytes), stat.Entry.Size-offset)
		resp, err := a.callRPC(server, proto.Envelope{
			Action: proto.ActionFileRead,
			Payload: proto.FileReadPayload{
				Path: remotePath, Offset: offset, Length: length,
				Binary: serverSupportsBinaryFrames(server),
			},
		})
		if err != nil {
			return "", err
		}
		if resp.Error != nil {
			return "", fmt.Errorf("%s: %s", resp.Error.Code, resp.Error.Message)
		}
		chunk, err := proto.DecodePayload[proto.FileReadResult](resp.Payload)
		if err != nil {
			return "", err
		}
		proto.AttachBinary(&chunk, resp)
		if int64(len(chunk.Data)) != length {
			return "", fmt.Errorf("remote checksum read at %d returned %d bytes, want %d", offset, len(chunk.Data), length)
		}
		sum := sha256.Sum256(chunk.Data)
		if chunk.SHA256 != "" && hex.EncodeToString(sum[:]) != chunk.SHA256 {
			return "", fmt.Errorf("remote checksum chunk mismatch at offset %d", offset)
		}
		if _, err := h.Write(chunk.Data); err != nil {
			return "", err
		}
		offset += length
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ArchiveFormats are the compression formats offered by the file managers.
func ArchiveFormats() []string { return []string{"zip", "tar.gz", "tar.bz2", "tar.xz", "tar"} }

// FormatFromName infers a compression format from an archive file name.
func FormatFromName(name string) string {
	low := strings.ToLower(name)
	switch {
	case strings.HasSuffix(low, ".zip"):
		return "zip"
	case strings.HasSuffix(low, ".tar.gz"), strings.HasSuffix(low, ".tgz"):
		return "tar.gz"
	case strings.HasSuffix(low, ".tar.bz2"):
		return "tar.bz2"
	case strings.HasSuffix(low, ".tar.xz"):
		return "tar.xz"
	case strings.HasSuffix(low, ".tar"):
		return "tar"
	default:
		return "tar.gz"
	}
}

func archiveFormatExtension(format string) string {
	switch format {
	case "zip":
		return ".zip"
	case "tar.gz", "tgz":
		return ".tar.gz"
	case "tar.bz2":
		return ".tar.bz2"
	case "tar.xz":
		return ".tar.xz"
	case "tar":
		return ".tar"
	default:
		return ".tar"
	}
}

func archiveNameExtension(name string) string {
	low := strings.ToLower(name)
	for _, suffix := range []string{".tar.bz2", ".tar.gz", ".tar.xz", ".tgz", ".zip", ".tar"} {
		if strings.HasSuffix(low, suffix) {
			return suffix
		}
	}
	return ".tar"
}

// compressCmd builds the shell command that creates `archive` (a bare name) under
// `dir` from the given base `names`, all shell-quoted so file names can't inject.
func compressCmd(dir string, names []string, archive, format string) (string, error) {
	if len(names) == 0 {
		return "", fmt.Errorf("nothing selected to compress")
	}
	// Prefix every operand with "./" so a file literally named like a flag
	// (e.g. "--checkpoint-action=exec=...") is treated by tar/zip as a path, not
	// an option. Shell-quoting alone blocks shell injection but not this
	// argument-level option injection.
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = shellQuote("./" + path.Base(n))
	}
	items := strings.Join(quoted, " ")
	d := shellQuote(dir)
	out := shellQuote("./" + path.Base(archive))
	switch format {
	case "zip":
		return fmt.Sprintf("cd %s && rm -f %s && zip -r -q %s %s", d, out, out, items), nil
	case "tar.gz", "tgz":
		return fmt.Sprintf("cd %s && tar -czf %s %s", d, out, items), nil
	case "tar.bz2":
		return fmt.Sprintf("cd %s && tar -cjf %s %s", d, out, items), nil
	case "tar.xz":
		return fmt.Sprintf("cd %s && tar -cJf %s %s", d, out, items), nil
	case "tar":
		return fmt.Sprintf("cd %s && tar -cf %s %s", d, out, items), nil
	default:
		return "", fmt.Errorf("unsupported archive format %q", format)
	}
}

// extractCmd builds the shell command that extracts `archive` (full path) into its
// own directory.
func extractCmd(archivePath string) string {
	return extractCmdToDir(archivePath, path.Dir(archivePath))
}

// extractCmdToDir builds the shell command that extracts archiveFile into destDir.
// The archive format is detected from archiveFile's extension (so a staged copy
// must preserve the original base name). Both operands are shell-quoted.
func extractCmdToDir(archiveFile, destDir string) string {
	a := shellQuote(archiveFile)
	d := shellQuote(destDir)
	if strings.HasSuffix(strings.ToLower(archiveFile), ".zip") {
		return fmt.Sprintf("unzip -o -q %s -d %s", a, d)
	}
	// GNU/BSD tar auto-detect gzip/bzip2/xz from the stream with -xf.
	return fmt.Sprintf("tar -xf %s -C %s", a, d)
}

// compressArgv builds the (tool, args) for creating `archive` from base `names`
// in the working directory. tool is always a constant ("tar"/"zip"); operands are
// "./"-prefixed and tar gets a "--" terminator so a flag-shaped file name is
// always treated as a path, never an option.
func compressArgv(names []string, archive, format string) (tool string, args []string, err error) {
	return compressArgvOut(names, "./"+path.Base(archive), format)
}

// zipStoresSymlinks reports whether zip is run with -y (store symbolic links as
// links). Info-ZIP documents -y for Unix-like systems only, so on Windows it is
// not passed and the selection is checked for links before zip runs instead
// (refuseLocalArchiveLinks).
var zipStoresSymlinks = runtime.GOOS != "windows"

// compressArgvOut is compressArgv with the output operand given verbatim. out
// must be a relative path that starts with "./" or "../", so it can never be
// read as an option or, by GNU tar, as a host:file remote archive.
func compressArgvOut(names []string, out, format string) (tool string, args []string, err error) {
	if len(names) == 0 {
		return "", nil, fmt.Errorf("nothing selected to compress")
	}
	ops := make([]string, 0, len(names))
	for _, n := range names {
		ops = append(ops, "./"+path.Base(n))
	}
	switch format {
	case "zip":
		// Without -y, zip -r follows symlinks in the selection and stores the
		// contents of whatever they point at, outside the selection. tar stores
		// links as links by default (no -h), so it needs no flag.
		flags := []string{"-r", "-q"}
		if zipStoresSymlinks {
			flags = append(flags, "-y")
		}
		return "zip", append(append(flags, out), ops...), nil
	case "tar.gz", "tgz":
		return "tar", append([]string{"-czf", out, "--"}, ops...), nil
	case "tar.bz2":
		return "tar", append([]string{"-cjf", out, "--"}, ops...), nil
	case "tar.xz":
		return "tar", append([]string{"-cJf", out, "--"}, ops...), nil
	case "tar":
		return "tar", append([]string{"-cf", out, "--"}, ops...), nil
	default:
		return "", nil, fmt.Errorf("unsupported archive format %q", format)
	}
}

// CompressOptions controls CompressPathsWithOptions.
type CompressOptions struct {
	// Overwrite lets the new archive replace an existing entry with the same
	// name. An archive name that is one of the selected items is refused even
	// with Overwrite.
	Overwrite bool
}

// CompressPaths creates an archive of `names` inside `dir`. It refuses an
// archive name that already exists there or that is one of the selected items;
// see CompressPathsWithOptions to replace an existing archive.
func (a *App) CompressPaths(server, dir string, names []string, archiveName, format string) error {
	return a.CompressPathsWithOptions(server, dir, names, archiveName, format, CompressOptions{})
}

// CompressPathsWithOptions creates an archive of `names` inside `dir`. Local
// archives use controller tools directly; remote archives relay selected
// members through a private controller directory so no target shell or POSIX
// utility is required. Either way the archive is built away from the selected
// items and only then put in place, so no input is ever truncated or removed.
func (a *App) CompressPathsWithOptions(server, dir string, names []string, archiveName, format string, opts CompressOptions) error {
	if server == "" {
		root, err := os.OpenRoot(filepath.Clean(dir))
		if err != nil {
			return fmt.Errorf("prepare archive staging directory: %w", err)
		}
		defer root.Close()
		return a.CompressLocalFolder(root, dir, names, archiveName, format, opts)
	}

	record, err := a.serverForPaths(context.Background(), server, dir)
	if err != nil {
		return err
	}
	style := TargetPathStyleForServer(record)
	listing, err := a.ListRemoteDirHidden(server, dir, true)
	if err != nil {
		return fmt.Errorf("list remote archive directory %s: %w", dir, err)
	}
	listed := make(map[string]proto.FileEntry, len(listing.Entries))
	archiveKey := func(name string) string {
		if style.IsWindows() {
			return strings.ToLower(name)
		}
		return name
	}
	for _, entry := range listing.Entries {
		listed[archiveKey(entry.Name)] = entry
	}
	type selectedArchiveMember struct {
		base       string
		remotePath string
		isDir      bool
	}
	selected := make([]selectedArchiveMember, 0, len(names))
	stageEntries := make(map[string]fileMeta)
	selectedKeys := make(map[string]bool)
	localNames := make([]string, 0, len(names))
	for _, name := range names {
		base := style.Base(name)
		if err := ValidateTargetPathComponent(style, base); err != nil {
			return fmt.Errorf("invalid archive member name %q: %w", name, err)
		}
		key := archiveKey(base)
		if selectedKeys[key] {
			return fmt.Errorf("duplicate archive member name %q", base)
		}
		selectedKeys[key] = true
		remotePath := style.Join(dir, base)
		if entry, ok := listed[key]; ok && (entry.IsSymlink || entry.Type == proto.FileEntryTypeSymlink) {
			return fmt.Errorf("refusing symlink archive member %s", remotePath)
		}
		stat, err := a.StatRemoteFile(server, remotePath)
		if err != nil {
			return fmt.Errorf("stat archive member %s: %w", remotePath, err)
		}
		if stat.Entry.Type == "" {
			return fmt.Errorf("refusing unclassified archive member %s: agent must be updated to report file types", remotePath)
		}
		if stat.Entry.IsSymlink || stat.Entry.Type == proto.FileEntryTypeSymlink || stat.Entry.Type == proto.FileEntryTypeOther {
			return fmt.Errorf("refusing non-regular archive member %s", remotePath)
		}
		kind := fileKindRegular
		if stat.Entry.IsDir || stat.Entry.Type == proto.FileEntryTypeDirectory {
			kind = fileKindDirectory
		}
		stageEntries[base] = fileMeta{kind: kind}
		if kind == fileKindDirectory {
			tree, err := a.scanRemoteDir(server, remotePath)
			if err != nil {
				return fmt.Errorf("scan archive directory %s: %w", remotePath, err)
			}
			for rel, meta := range tree {
				stageEntries[path.Join(base, rel)] = meta
			}
		}
		selected = append(selected, selectedArchiveMember{base: base, remotePath: remotePath, isDir: kind == fileKindDirectory})
		localNames = append(localNames, base)
	}
	if err := validateTreeForLocalDestination(stageEntries, os.TempDir()); err != nil {
		return fmt.Errorf("controller staging cannot represent selected archive members: %w", err)
	}
	localArchiveName := style.Base(archiveName)
	if err := ValidateTargetPathComponent(style, localArchiveName); err != nil {
		return fmt.Errorf("invalid archive name: %w", err)
	}
	remoteArchive := style.Join(dir, localArchiveName)
	if selectedKeys[archiveKey(localArchiveName)] {
		return errArchiveIsSelected(localArchiveName)
	}
	if !opts.Overwrite {
		// The listing covers the common case; the stat also catches a name
		// that differs only in case on a case-insensitive target filesystem.
		_, exists := listed[archiveKey(localArchiveName)]
		if !exists {
			_, statErr := a.StatRemoteFile(server, remoteArchive)
			exists = statErr == nil
		}
		if exists {
			return errArchiveExists(remoteArchive)
		}
	}

	stageDir, err := os.MkdirTemp("", "fleet-remote-compress-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)
	// Members are staged in their own subdirectory and the archive is built
	// beside it, so a member that happens to share the archive's staging name
	// can never be the tool's output.
	membersDir := filepath.Join(stageDir, "members")
	if err := os.Mkdir(membersDir, 0o700); err != nil {
		return err
	}
	for _, member := range selected {
		localPath := filepath.Join(membersDir, member.base)
		if member.isDir {
			if _, err := a.DownloadDir(server, member.remotePath, localPath, FileTransferOptions{keepRemoteMode: true}, nil); err != nil {
				return fmt.Errorf("download archive directory %s: %w", member.remotePath, err)
			}
		} else if _, err := a.DownloadFile(server, member.remotePath, localPath, FileTransferOptions{keepRemoteMode: true}, nil); err != nil {
			return fmt.Errorf("download archive member %s: %w", member.remotePath, err)
		}
	}

	localOutputName := "fleet-archive" + archiveFormatExtension(format)
	tool, args, err := compressArgvOut(localNames, "../"+localOutputName, format)
	if err != nil {
		return err
	}
	if err := runLocalTool(membersDir, tool, args); err != nil {
		return err
	}
	if _, err := a.UploadFile(server, filepath.Join(stageDir, localOutputName), remoteArchive, FileTransferOptions{}, nil); err != nil {
		return fmt.Errorf("upload remote archive: %w", err)
	}
	a.auditArchive("file.compress", server, remoteArchive)
	return nil
}

func errArchiveIsSelected(name string) error {
	return fmt.Errorf("archive name %q is one of the selected items; choose another name", name)
}

// ErrArchiveExists is matched (errors.Is) by the error CompressPaths returns
// when the archive name is already taken in the directory, so a caller can
// ask whether to replace it and retry with CompressOptions.Overwrite.
var ErrArchiveExists = errors.New("archive already exists")

type archiveExistsError struct{ path string }

func (e *archiveExistsError) Error() string {
	return e.path + " already exists; choose another archive name"
}

func (e *archiveExistsError) Is(target error) bool { return target == ErrArchiveExists }

func errArchiveExists(p string) error {
	return &archiveExistsError{path: p}
}

// CompressLocalFolder is CompressPathsWithOptions for an opened controller
// folder. dir is its path, for messages and the audit entry.
func (a *App) CompressLocalFolder(root *os.Root, dir string, names []string, archiveName, format string, opts CompressOptions) error {
	final, err := compressLocal(root, dir, names, archiveName, format, opts.Overwrite)
	if err != nil {
		return err
	}
	a.auditArchive("file.compress", "", final)
	return nil
}

// compressLocal builds an archive of names, entries of the opened folder root,
// and returns the archive's final path. The tool writes into a private
// directory created inside dir, never onto an existing entry; the finished
// archive is then linked into place, which fails rather than replace anything
// unless overwrite is set. A selected item is never replaced. dir is the
// folder's path; everything is done through root, whatever dir leads to by now
// (see toolWorkDir for the tool itself).
func compressLocal(root *os.Root, dir string, names []string, archiveName, format string, overwrite bool) (string, error) {
	base := filepath.Base(archiveName)
	if base == "." || base == ".." || base == string(filepath.Separator) {
		return "", fmt.Errorf("invalid archive name %q", archiveName)
	}
	stagedName := "fleet-archive" + archiveFormatExtension(format)
	if _, _, err := compressArgv(names, stagedName, format); err != nil {
		return "", err
	}
	final := filepath.Join(dir, base)
	for _, n := range names {
		switch filepath.Base(n) {
		case ".", "..", string(filepath.Separator):
			return "", fmt.Errorf("invalid archive member name %q", n)
		case base:
			return "", errArchiveIsSelected(base)
		}
	}
	if existing, err := root.Lstat(base); err == nil {
		// Also catches a name that differs from a selected item only in case
		// on a case-insensitive filesystem.
		for _, n := range names {
			if member, err := root.Lstat(filepath.Base(n)); err == nil && os.SameFile(existing, member) {
				return "", errArchiveIsSelected(base)
			}
		}
		if !overwrite {
			return "", errArchiveExists(final)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if format == "zip" && !zipStoresSymlinks {
		if err := refuseLocalArchiveLinks(dir, names); err != nil {
			return "", err
		}
	}

	id, err := randomLocalTransferID()
	if err != nil {
		return "", err
	}
	stageDir := ".fleet-compress-" + id
	if err := root.Mkdir(stageDir, 0o700); err != nil {
		return "", fmt.Errorf("prepare archive staging directory: %w", LocalPathError("mkdir", filepath.Join(dir, stageDir), err))
	}
	defer root.RemoveAll(stageDir)
	tool, args, err := compressArgvOut(names, "./"+stageDir+"/"+stagedName, format)
	if err != nil {
		return "", err
	}
	folder, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer folder.Close() // open while the tool runs: its working directory may be named by it
	work, err := toolWorkDir(folder, dir)
	if err != nil {
		return "", err
	}
	if err := runLocalTool(work, tool, args); err != nil {
		return "", err
	}
	staged := filepath.Join(stageDir, stagedName)
	if overwrite {
		if err := root.Rename(staged, base); err != nil {
			return "", fmt.Errorf("place archive %s: %w", final, err)
		}
		return final, nil
	}
	if err := root.Link(staged, base); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", errArchiveExists(final)
		}
		// No hard links on this filesystem: claim the name exclusively and copy.
		if err := copyLocalFileExclusive(root, staged, base, final); err != nil {
			return "", err
		}
	}
	return final, nil
}

// toolWorkDir returns the path an external tool is started in to work in the
// opened folder f, whose path was dir. Where the system has a path for an open
// folder that is used, so the tool cannot end up in another folder that has
// been given the name dir since. Elsewhere it is dir, checked right before.
func toolWorkDir(f *os.File, dir string) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	for _, p := range []string{openedFolderPath(f), dir} {
		if p == "" {
			continue
		}
		// codeql[go/path-injection] only the identity of the operator-chosen directory is compared
		if got, err := os.Stat(p); err == nil && os.SameFile(got, info) {
			return p, nil
		}
	}
	return "", fmt.Errorf("folder %s was replaced while it was being archived", dir)
}

// copyLocalFileExclusive copies src to dst, both below root. dst must not exist
// yet: O_EXCL refuses any existing entry, including a symlink, so nothing is
// replaced. final is what errors call dst.
func copyLocalFileExclusive(root *os.Root, src, dst, final string) error {
	in, err := root.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := root.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return errArchiveExists(final)
		}
		return fmt.Errorf("place archive %s: %w", final, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = root.Remove(dst)
		return fmt.Errorf("place archive %s: %w", final, err)
	}
	if err := out.Close(); err != nil {
		_ = root.Remove(dst)
		return fmt.Errorf("place archive %s: %w", final, err)
	}
	return nil
}

// refuseLocalArchiveLinks refuses a selection that contains a symlink or other
// non-regular entry anywhere in its trees. It stands in for zip -y where the
// controller's zip lacks it, so zip never follows a link out of the selection.
func refuseLocalArchiveLinks(dir string, names []string) error {
	for _, n := range names {
		root := filepath.Join(dir, filepath.Base(n))
		// WalkDir never follows links, including at the root.
		if err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() && !d.Type().IsRegular() {
				return fmt.Errorf("refusing to zip %s: links and special files would be followed; use a tar format", p)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// ExtractArchive extracts an archive (full path) into its containing directory.
//
// SECURITY: archive members are attacker-controlled. A member named "../evil"
// or "/etc/cron.d/x" (zip-slip / absolute-path traversal) must not be written
// outside the destination directory, on the controller or on a server:
//   - Before anything is written the whole member list is read and checked
//     (archiveNamespaceEntries): absolute names, ".." components, links,
//     special files, conflicting names and archives over the extraction limits
//     are refused.
//   - zip, tar, tar.gz and tar.bz2 are then extracted by this process, through
//     an os.Root opened on the destination, which cannot be left through a
//     name or a symlink.
//   - tar.xz has no reader in the standard library, so the system tar extracts
//     it (run directly, no shell) into a private directory; what it wrote is
//     checked again and merged through an os.Root (extractTarXZBounded).
//   - An archive on a server is downloaded, extracted that way into a private
//     directory on the controller, and uploaded file by file through the file
//     RPCs, so the agent's --file-root and blocked paths apply. No command runs
//     on the server.
func (a *App) ExtractArchive(server, archivePath string) error {
	if server == "" {
		destDir := filepath.Dir(archivePath)
		if err := validateArchiveNamespaceForLocal(archivePath, destDir); err != nil {
			return describeNotArchive(archivePath, err)
		}
		if err := a.extractLocal(archivePath, destDir); err != nil {
			return err
		}
	} else {
		record, err := a.serverForPaths(context.Background(), server, archivePath)
		if err != nil {
			return err
		}
		style := TargetPathStyleForServer(record)
		destDir := style.Dir(archivePath)
		// Remote extraction is relayed through the hardened file RPC surface rather
		// than an unsandboxed shell extractor. The archive is downloaded to a
		// private controller directory, extracted with os.Root confinement, then
		// uploaded member-by-member; agent finalization atomically replaces link
		// entries instead of following them.
		stageDir, err := os.MkdirTemp("", "fleet-remote-extract-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stageDir)
		localArchive := filepath.Join(stageDir, "fleet-source"+archiveNameExtension(style.Base(archivePath)))
		if _, err := a.DownloadFile(server, archivePath, localArchive, FileTransferOptions{}, nil); err != nil {
			return fmt.Errorf("download archive for extraction: %w", err)
		}
		extracted := filepath.Join(stageDir, "members")
		if err := validateArchiveNamespaceForLocal(localArchive, extracted, style); err != nil {
			if described := describeNotArchive(server+":"+archivePath, err); described != err {
				return described
			}
			return fmt.Errorf("archive namespace is not representable: %w", err)
		}
		if err := os.Mkdir(extracted, 0o700); err != nil {
			return err
		}
		if err := a.extractLocal(localArchive, extracted); err != nil {
			return err
		}
		if err := filepath.WalkDir(extracted, func(local string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !entry.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(extracted, local)
			if err != nil || rel == "." {
				return err
			}
			key, err := cleanRelativeKey(filepath.ToSlash(rel))
			if err != nil {
				return err
			}
			return a.RemoteMkdir(server, style.Join(destDir, key))
		}); err != nil {
			return fmt.Errorf("create extracted directories: %w", err)
		}
		// The staging folder's own permissions say nothing about the archive.
		if _, err := a.uploadDir(server, extracted, destDir, FileTransferOptions{}, nil, false); err != nil {
			return fmt.Errorf("upload extracted members: %w", err)
		}
	}
	a.auditArchive("file.extract", server, archivePath)
	return nil
}

// ExtractLocalArchive is ExtractArchive for an opened controller-local archive
// and the opened folder it is extracted into. archivePath names the archive in
// messages and the audit entry, and its extension selects the format.
func (a *App) ExtractLocalArchive(archive *os.File, archivePath string, dest *os.Root) error {
	if err := extractOpenedArchive(archive, archivePath, dest); err != nil {
		return err
	}
	a.auditArchive("file.extract", "", archivePath)
	return nil
}

func extractOpenedArchive(archive *os.File, archivePath string, dest *os.Root) error {
	if strings.HasSuffix(strings.ToLower(archivePath), ".tar.xz") {
		staged, cleanup, err := stageArchive(archivePath, archive)
		if err != nil {
			return err
		}
		defer cleanup()
		entries, err := archiveNamespaceEntries(staged)
		if err != nil {
			return describeNotArchive(archivePath, err)
		}
		if err := validateTreeForLocalRoot(entries, dest); err != nil {
			return fmt.Errorf("archive members cannot be represented on the local destination: %w", err)
		}
		return extractStagedTarXZ(staged, defaultExtractCaps, func(members string, entries map[string]fileMeta) error {
			if err := validateTreeForLocalRoot(entries, dest); err != nil {
				return fmt.Errorf("archive members cannot be represented on the local destination: %w", err)
			}
			from, err := os.OpenRoot(members)
			if err != nil {
				return err
			}
			defer from.Close()
			return CopyLocalTreeIn(from, dest, nil, nil)
		})
	}
	entries, err := openedArchiveEntries(archive, archivePath)
	if err != nil {
		return describeNotArchive(archivePath, err)
	}
	if err := validateTreeForLocalRoot(entries, dest); err != nil {
		return fmt.Errorf("archive members cannot be represented on the local destination: %w", err)
	}
	if strings.HasSuffix(strings.ToLower(archivePath), ".zip") {
		return extractZipInto(archive, dest)
	}
	return extractTarInto(archive, archivePath, dest)
}

// ExistingArchiveMembers lists the members of a controller-local archive that
// extracting it into its own directory (as ExtractArchive does) would
// replace: each file member whose path already exists there. Directory
// members are left out, since extraction merges into an existing directory.
// The names are archive-relative with "/" separators, sorted.
func ExistingArchiveMembers(archivePath string) ([]string, error) {
	entries, err := archiveNamespaceEntries(archivePath)
	if err != nil {
		return nil, describeNotArchive(archivePath, err)
	}
	destDir := filepath.Dir(archivePath)
	var existing []string
	for key, meta := range entries {
		if meta.kind == fileKindDirectory {
			continue
		}
		// codeql[go/path-injection] archive-relative key already checked by addArchiveNamespaceEntry, joined under the operator-chosen archive's directory
		if _, err := os.Lstat(filepath.Join(destDir, filepath.FromSlash(key))); err == nil {
			existing = append(existing, key)
		}
	}
	sort.Strings(existing)
	return existing, nil
}

// validateArchiveNamespace reads an archive's member manifest without writing
// any member and verifies that every path is represented injectively by each
// destination style. For relayed extraction this includes both the controller's
// staging filesystem and the managed target, so a Windows controller fails
// clearly rather than losing case-distinct POSIX members while staging them.
func validateArchiveNamespace(archivePath string, styles ...TargetPathStyle) error {
	entries, err := archiveNamespaceEntries(archivePath)
	if err != nil {
		return err
	}
	for _, style := range styles {
		if err := validateTreeForStyle(entries, style); err != nil {
			return fmt.Errorf("archive members cannot be represented on %s paths: %w", style, err)
		}
	}
	return nil
}

// notArchiveError reports a file that could not be read as the archive format
// its name implies (a text file named .zip, a truncated download, ...).
type notArchiveError struct {
	format string // "" when the name carries no archive extension
	err    error
}

func (e *notArchiveError) Error() string {
	if e.format == "" {
		return "not a recognised archive: " + e.err.Error()
	}
	return "not a valid " + e.format + " archive: " + e.err.Error()
}

func (e *notArchiveError) Unwrap() error { return e.err }

func notArchive(archivePath string, err error) error {
	return &notArchiveError{format: archiveFormatName(archivePath), err: err}
}

// IsExtractableArchive reports whether ExtractArchive handles files with this
// name. A single compressed file (notes.gz) is not an archive.
func IsExtractableArchive(name string) bool { return archiveFormatName(name) != "" }

// archiveFormatName is the format an archive's extension names, or "" when it
// has none of the extensions fleet extracts.
func archiveFormatName(name string) string {
	low := strings.ToLower(name)
	for _, ext := range []string{".zip", ".tar.gz", ".tgz", ".tar.bz2", ".tar.xz", ".tar"} {
		if strings.HasSuffix(low, ext) {
			return FormatFromName(low)
		}
	}
	return ""
}

// describeNotArchive turns a notArchiveError into an operator-facing message
// naming the path the operator gave (not a staging copy); other errors pass
// through unchanged.
func describeNotArchive(displayPath string, err error) error {
	var na *notArchiveError
	if !errors.As(err, &na) {
		return err
	}
	if na.format == "" {
		return fmt.Errorf("%s is not an archive fleet can extract (use .zip, .tar, .tar.gz/.tgz, .tar.bz2 or .tar.xz): %v", displayPath, na.err)
	}
	return fmt.Errorf("%s is not a valid %s archive: %v", displayPath, na.format, na.err)
}

func validateArchiveNamespaceForLocal(archivePath, destination string, targetStyles ...TargetPathStyle) error {
	entries, err := archiveNamespaceEntries(archivePath)
	if err != nil {
		return err
	}
	if err := validateTreeForLocalDestination(entries, destination); err != nil {
		return fmt.Errorf("archive members cannot be represented on the local destination: %w", err)
	}
	for _, style := range targetStyles {
		if err := validateTreeForStyle(entries, style); err != nil {
			return fmt.Errorf("archive members cannot be represented on %s paths: %w", style, err)
		}
	}
	return nil
}

// archiveNamespaceEntries reads the member list of an archive, holding it to
// the same limits as the extraction, so a list too long to extract is refused
// here rather than collected in memory.
func archiveNamespaceEntries(archivePath string) (map[string]fileMeta, error) {
	low := strings.ToLower(archivePath)
	if strings.HasSuffix(low, ".tar.xz") {
		entries, err := tarXZEntries(archivePath, defaultExtractCaps)
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return nil, notArchive(archivePath, err) // tar could not list it
			}
			return nil, err
		}
		return entries, nil
	}
	// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
	f, err := os.Open(archivePath) // #nosec G304 -- operator-chosen archive path
	if err != nil {
		if strings.HasSuffix(low, ".zip") {
			return nil, notArchive(archivePath, err)
		}
		return nil, fmt.Errorf("open archive manifest: %w", err)
	}
	defer f.Close()
	return openedArchiveEntries(f, archivePath)
}

// zipReader reads the zip archive in f.
func zipReader(f *os.File) (*zip.Reader, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return zip.NewReader(f, info.Size())
}

// openedArchiveEntries is archiveNamespaceEntries for an opened archive of any
// format but tar.xz. It reads f from its start and leaves its offset alone.
func openedArchiveEntries(f *os.File, archivePath string) (map[string]fileMeta, error) {
	entries := make(map[string]fileMeta)
	lim := newExtractLimiter()
	if strings.HasSuffix(strings.ToLower(archivePath), ".zip") {
		zr, err := zipReader(f)
		if err != nil {
			return nil, notArchive(archivePath, err)
		}
		for _, member := range zr.File {
			info := member.FileInfo()
			kind := fileKindRegular
			if info.IsDir() {
				kind = fileKindDirectory
			} else if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("refusing archive member %q: symlinks and special files are unsupported", member.Name)
			}
			if err := addArchiveNamespaceEntry(entries, member.Name, kind, lim); err != nil {
				return nil, err
			}
			if err := lim.declared(member.UncompressedSize64); err != nil {
				return nil, err
			}
		}
		return entries, nil
	}

	src, closeSrc, err := tarStream(f, archivePath)
	if err != nil {
		return nil, notArchive(archivePath, err)
	}
	defer closeSrc()
	tr := tar.NewReader(src)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, notArchive(archivePath, err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue // archive-wide pax metadata (git archive), not a file
		}
		var kind fileKind
		switch hdr.Typeflag {
		case tar.TypeDir:
			kind = fileKindDirectory
		case tar.TypeReg, 0:
			kind = fileKindRegular
		default:
			return nil, fmt.Errorf("refusing archive member %q: symlinks, hardlinks, and special files are unsupported", hdr.Name)
		}
		if err := addArchiveNamespaceEntry(entries, hdr.Name, kind, lim); err != nil {
			return nil, err
		}
		// Before the next header is read: that decompresses this content.
		if err := lim.declared(uint64(max(hdr.Size, 0))); err != nil { // #nosec G115 -- not negative
			return nil, err
		}
	}
	return entries, nil
}

// tarStream returns the tar stream of an opened tar, tar.gz or tar.bz2, read
// from its start, and what to call when done with it.
func tarStream(f *os.File, archivePath string) (io.Reader, func(), error) {
	src := io.NewSectionReader(f, 0, math.MaxInt64)
	low := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(low, ".tar.gz"), strings.HasSuffix(low, ".tgz"):
		gz, err := gzip.NewReader(src)
		if err != nil {
			return nil, nil, err
		}
		return gz, func() { _ = gz.Close() }, nil
	case strings.HasSuffix(low, ".tar.bz2"):
		return bzip2.NewReader(src), func() {}, nil
	}
	return src, func() {}, nil
}

// tarXZEntries is archiveNamespaceEntries for a tar.xz, whose members are
// listed by the system tar.
func tarXZEntries(archivePath string, caps extractCaps) (map[string]fileMeta, error) {
	names, err := listTarXZMembers(archivePath, caps)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]fileMeta, len(names))
	lim := newExtractLimiterFor(caps)
	for _, name := range names {
		kind := fileKindRegular
		if strings.HasSuffix(strings.ReplaceAll(name, "\\", "/"), "/") {
			kind = fileKindDirectory
		}
		if err := addArchiveNamespaceEntry(entries, name, kind, lim); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// addArchiveNamespaceEntry checks one member name, counts it against lim and
// adds it to entries.
func addArchiveNamespaceEntry(entries map[string]fileMeta, name string, kind fileKind, lim *extractLimiter) error {
	if err := lim.name(name); err != nil {
		return err
	}
	if !archiveMemberSafe(name) {
		return fmt.Errorf("refusing archive member %q: member escapes the destination", name)
	}
	key := path.Clean(strings.ReplaceAll(name, "\\", "/"))
	if key == "." { // conventional archive root marker
		return nil
	}
	key, err := cleanRelativeKey(key)
	if err != nil {
		return fmt.Errorf("refusing archive member %q: %w", name, err)
	}
	if previous, exists := entries[key]; exists {
		if previous.kind == fileKindDirectory && kind == fileKindDirectory {
			return nil
		}
		return fmt.Errorf("refusing duplicate or conflicting archive member %q", key)
	}
	if kind == fileKindDirectory {
		err = lim.dir(key)
	} else {
		err = lim.memberAt(key)
	}
	if err != nil {
		return err
	}
	entries[key] = fileMeta{kind: kind}
	return nil
}

// extractLocal extracts archivePath into destDir on the controller. zip, tar,
// tar.gz and tar.bz2 are extracted by this process through an os.Root on
// destDir, so no member can be written outside it. tar.xz has no stdlib
// decompressor and goes through the system tar (see extractTarXZBounded).
func (a *App) extractLocal(archivePath, destDir string) error {
	low := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(low, ".zip"):
		return extractZipNative(archivePath, destDir)
	case strings.HasSuffix(low, ".tar.xz"):
		return extractTarXZBounded(archivePath, destDir, defaultExtractCaps)
	default:
		// tar, tar.gz/.tgz, tar.bz2 — all handled by streaming readers.
		return extractTarNative(archivePath, destDir)
	}
}

// extractCaps bounds one archive extraction: regular-file members (and, apart
// from them, as many directories), bytes in any one member, and bytes in all
// members together.
type extractCaps struct {
	members    int
	fileBytes  int64
	totalBytes int64
}

var defaultExtractCaps = extractCaps{
	members:    maxExtractedMembers,
	fileBytes:  maxExtractedFileBytes,
	totalBytes: maxExtractedTotalBytes,
}

// maxArchiveListingBytes bounds a tar member listing read into memory.
const maxArchiveListingBytes = int64(256) << 20

// extractTarXZBounded extracts a tar.xz with the system tar (the stdlib has no
// xz reader) under the same budgets as the native extractors. It works on a
// private copy of the archive, so every pass reads the same bytes:
//   - the member listing is read with a line and byte cap, every name is
//     checked, links and special files are refused, and the files and
//     directories are counted against caps.members;
//   - the members' content is decompressed to nowhere (tar -xO) and counted,
//     and tar is stopped as soon as it passes caps.totalBytes, so nothing is
//     written for an archive bomb;
//   - only then is it extracted into a fresh private directory. The names tar
//     really wrote are checked again, because a listing only shows them, each
//     file is checked against caps.fileBytes, and the tree is merged into destDir
//     through the same root-scoped atomic copy as the other formats. External
//     tar never sees the operator's destination tree or its symlinks.
func extractTarXZBounded(archivePath, destDir string, caps extractCaps) error {
	staged, cleanup, err := stageLocalArchiveCopy(archivePath)
	if err != nil {
		return err
	}
	defer cleanup()
	return extractStagedTarXZ(staged, caps, func(members string, entries map[string]fileMeta) error {
		if err := validateTreeForLocalDestination(entries, destDir); err != nil {
			return fmt.Errorf("archive members cannot be represented on the local destination: %w", err)
		}
		return CopyLocalTreeAtomic(members, destDir)
	})
}

// extractStagedTarXZ is extractTarXZBounded for the private copy of the
// archive. merge puts the checked members, extracted into the private folder
// it is given, in place.
func extractStagedTarXZ(staged string, caps extractCaps, merge func(members string, entries map[string]fileMeta) error) error {
	if _, err := tarXZEntries(staged, caps); err != nil {
		return err
	}
	if err := tarContentWithin(staged, caps.totalBytes); err != nil {
		return err
	}
	members, err := os.MkdirTemp("", "fleet-xz-members-*")
	if err != nil {
		return err
	}
	defer func() {
		_ = makeDirsWritable(members) // or what is in a read-only one stays behind
		_ = os.RemoveAll(members)
	}()
	if err := os.Chmod(members, 0o700); err != nil { // #nosec G302 -- directory is private but requires the owner execute bit for traversal
		return err
	}
	// --no-same-permissions: apply the umask to member modes even when run as
	// root (GNU tar keeps archive modes for root by default), since the merge
	// below re-applies the staged modes.
	if err := runTarTool("--no-same-permissions", "-xf", staged, "-C", members); err != nil {
		return err
	}
	// tar gives directories the archive's modes. The merge copies them, and
	// could not write into one that is read-only.
	if err := makeDirsWritable(members); err != nil {
		return err
	}
	entries, err := checkExtractedTree(members, caps)
	if err != nil {
		return err
	}
	if err := carryMarkToTree(staged, members); err != nil {
		return err
	}
	return merge(members, entries)
}

// carryMarkToTree marks all that is in dir when archive is marked
// (fsx.MarkForeign): tar knows nothing of it.
func carryMarkToTree(archive, dir string) error {
	from, err := os.Open(archive) // #nosec G304 -- the private copy of the archive
	if err != nil {
		return err
	}
	defer from.Close()
	if !fsx.IsForeign(from) {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(p string, _ fs.DirEntry, err error) error {
		if err != nil || p == "." {
			return err
		}
		to, err := root.Open(filepath.FromSlash(p))
		if err != nil {
			return err
		}
		fsx.MarkForeign(to)
		return to.Close()
	})
}

// makeDirsWritable gives the owner full access to every directory of a staged
// extraction. WalkDir calls back for a directory before it reads it.
func makeDirsWritable(dir string) error {
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- directory is private but requires the owner execute bit for traversal
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o700 == 0o700 {
			return nil
		}
		return root.Chmod(p, info.Mode().Perm()|0o700)
	})
}

// checkExtractedTree holds a staged extraction to caps before it is merged,
// and refuses anything that is not a regular file or directory with a name an
// archive member may have. It returns what the tree holds.
func checkExtractedTree(dir string, caps extractCaps) (map[string]fileMeta, error) {
	entries := make(map[string]fileMeta)
	lim := newExtractLimiterFor(caps)
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		name := filepath.ToSlash(rel)
		if d.IsDir() {
			return addArchiveNamespaceEntry(entries, name, fileKindDirectory, lim)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("refusing to extract archive: it contains a non-regular member %q", d.Name())
		}
		if err := addArchiveNamespaceEntry(entries, name, fileKindRegular, lim); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > lim.remainingBytes() || info.Size() > caps.fileBytes {
			return errOverBudget()
		}
		lim.addBytes(info.Size())
		return nil
	})
	return entries, err
}

// tarContentWithin decompresses every member of a local archive to nowhere
// with the system tar and fails, stopping tar, once the content passes limit
// bytes.
func tarContentWithin(archivePath string, limit int64) error {
	cmd := exec.Command("tar", "-xOf", archivePath) // #nosec G204 -- constant tool, archive path is an argument, no shell
	cmd.Env = envWithoutTarOptions()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &cappedBuffer{max: 4096}
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("read archive members: %w", err)
	}
	n, copyErr := io.Copy(io.Discard, io.LimitReader(stdout, limit+1))
	if n > limit || copyErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if copyErr != nil {
			return fmt.Errorf("read archive members: %w", copyErr)
		}
		return fmt.Errorf("refusing to extract archive: %w", errExtractBudgetExceeded)
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("read archive members: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// boundedToolLines runs a constant tool (no shell) and returns its non-blank
// stdout lines. It stops the tool and fails with errExtractBudgetExceeded
// once the output passes maxLines lines or maxBytes bytes, so a listing is
// never read into memory unbounded.
func boundedToolLines(maxLines int, maxBytes int64, tool string, args ...string) ([]string, error) {
	cmd := exec.Command(tool, args...) // #nosec G204 -- tool is a constant chosen by the caller; no shell, args not interpreted
	cmd.Env = envWithoutTarOptions()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &cappedBuffer{max: 4096}
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stop := func(err error) ([]string, error) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	r := bufio.NewReader(io.LimitReader(stdout, maxBytes+1))
	var lines []string
	var read int64
	for {
		line, err := r.ReadString('\n')
		read += int64(len(line))
		if read > maxBytes {
			return stop(fmt.Errorf("refusing to extract archive: member listing too long: %w", errExtractBudgetExceeded))
		}
		if t := strings.TrimRight(strings.TrimSuffix(line, "\n"), "\r"); strings.TrimSpace(t) != "" {
			lines = append(lines, t)
			if len(lines) > maxLines {
				return stop(fmt.Errorf("refusing to extract archive: member listing too long: %w", errExtractBudgetExceeded))
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return stop(err)
		}
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return lines, nil
}

// cappedBuffer keeps the first max bytes written to it and drops the rest.
type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string { return b.buf.String() }

// archiveMemberSafe reports whether an archive member name is safe to extract:
// it must not be absolute and must not escape the destination via a ".."
// component. Mirrors the rejection rules SafeLocalJoin enforces, but operates on
// the raw member name so it can vet a listing before any bytes are written.
func archiveMemberSafe(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	// Reject newlines / control characters: a member name carrying them could
	// inject a spoofed line into the verbose `tar -tvf` / `unzip -Z` listing that
	// the type-check parser reads. Legitimate filenames never contain them.
	for _, r := range name {
		if r == '\n' || r == '\r' || r < 0x20 {
			return false
		}
	}
	// Normalise separators: tar uses "/" but a crafted name may embed "\".
	slashed := strings.ReplaceAll(name, "\\", "/")
	// Reject POSIX, rooted-backslash, drive-letter, and UNC absolute paths
	// lexically; filepath.IsAbs alone only understands the controller OS.
	if path.IsAbs(slashed) || strings.HasPrefix(slashed, "/") || TargetPathWindows.IsAbs(name) {
		return false
	}
	if filepath.IsAbs(name) {
		return false
	}
	clean := path.Clean(slashed)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	for _, part := range strings.Split(slashed, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// archiveMemberRel converts a validated archive member to an os.Root-relative
// platform path. Validation is repeated here so callers cannot accidentally use
// it without first rejecting traversal and absolute names.
func archiveMemberRel(name string) (string, error) {
	if !archiveMemberSafe(name) {
		return "", fmt.Errorf("member escapes the destination")
	}
	slashed := path.Clean(strings.ReplaceAll(name, "\\", "/"))
	rel := filepath.FromSlash(slashed)
	if !safeRel(rel) {
		return "", fmt.Errorf("member escapes the destination")
	}
	return rel, nil
}

// extractZipNative extracts a zip archive through an os.Root on destDir. Each
// name is checked by archiveMemberRel first, so a "../" or absolute member is
// refused rather than written.
func extractZipNative(archivePath, destDir string) error {
	// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
	f, err := os.Open(archivePath) // #nosec G304 -- operator-chosen archive path
	if err != nil {
		return fmt.Errorf("open zip: %w", err)
	}
	defer f.Close()
	root, err := openVerifiedLocalDir(destDir, 0o750)
	if err != nil {
		return err
	}
	defer root.Close()
	return extractZipInto(f, root)
}

func extractZipInto(archive *os.File, root *os.Root) error {
	zr, err := zipReader(archive)
	if err != nil {
		return fmt.Errorf("open zip: %w", err)
	}
	lim := newExtractLimiter()
	lim.foreign = fsx.IsForeign(archive)
	for _, f := range zr.File {
		rel, err := archiveMemberRel(f.Name)
		if err != nil {
			return fmt.Errorf("refusing zip member %q: %w", f.Name, err)
		}
		info := f.FileInfo()
		if info.IsDir() {
			if err := lim.dir(filepath.ToSlash(rel)); err != nil {
				return err
			}
			if err := mkdirAllIn(root, rel, 0o750, lim.foreign); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := lim.memberAt(filepath.ToSlash(rel)); err != nil {
			return err
		}
		if dir := filepath.Dir(rel); dir != "." {
			if err := mkdirAllIn(root, dir, 0o750, lim.foreign); err != nil {
				return err
			}
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		if err := writeArchiveFileRoot(root, rel, rc, zipMemberPerm(f), lim); err != nil {
			_ = rc.Close()
			return err
		}
		_ = rc.Close()
	}
	return nil
}

// zipMemberPerm is the permission a zip member is extracted with. A zip made
// on Windows (FAT, NTFS or VFAT creator) records no Unix mode, and
// archive/zip reports 0666 for its files (0444 when marked read-only); such
// members get 0644 (0444), as Info-ZIP's unzip gives them, rather than a
// group- and world-writable request.
func zipMemberPerm(f *zip.File) os.FileMode {
	perm := f.FileInfo().Mode().Perm()
	switch f.CreatorVersion >> 8 {
	case zipCreatorFAT, zipCreatorNTFS, zipCreatorVFAT:
		perm &^= 0o022
	}
	return perm
}

// Zip "version made by" host systems (APPNOTE 4.4.2) that carry DOS
// attributes instead of a Unix mode.
const (
	zipCreatorFAT  = 0
	zipCreatorNTFS = 11
	zipCreatorVFAT = 14
)

// extractTarNative extracts a tar / tar.gz / tar.bz2 archive through an os.Root
// on destDir, with every name checked by archiveMemberRel first.
func extractTarNative(archivePath, destDir string) error {
	// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
	f, err := os.Open(archivePath) // #nosec G304 -- operator-chosen archive path
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()
	root, err := openVerifiedLocalDir(destDir, 0o750)
	if err != nil {
		return err
	}
	defer root.Close()
	return extractTarInto(f, archivePath, root)
}

func extractTarInto(archive *os.File, archivePath string, root *os.Root) error {
	src, closeSrc, err := tarStream(archive, archivePath)
	if err != nil {
		return fmt.Errorf("open gzip: %w", err)
	}
	defer closeSrc()
	tr := tar.NewReader(src)
	lim := newExtractLimiter()
	lim.foreign = fsx.IsForeign(archive)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			// Archive-wide pax metadata, not a file. GNU tar gives it an
			// absolute name, so it is skipped before the name is checked.
			continue
		}
		rel, err := archiveMemberRel(hdr.Name)
		if err != nil {
			return fmt.Errorf("refusing tar member %q: %w", hdr.Name, err)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := lim.dir(filepath.ToSlash(rel)); err != nil {
				return err
			}
			if err := mkdirAllIn(root, rel, 0o750, lim.foreign); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := lim.memberAt(filepath.ToSlash(rel)); err != nil {
				return err
			}
			if dir := filepath.Dir(rel); dir != "." {
				if err := mkdirAllIn(root, dir, 0o750, lim.foreign); err != nil {
					return err
				}
			}
			if err := writeArchiveFileRoot(root, rel, tr, os.FileMode(hdr.Mode&0o7777).Perm(), lim); err != nil { // #nosec G115 -- masked to 0o7777
				return err
			}
		default:
			continue
		}
	}
	return nil
}

// writeArchiveFile copies one archive member's bytes to target with the given
// perm. The copy is bounded by maxExtractedFileBytes (per member) and, via lim,
// by the whole-archive byte budget so a decompression bomb (one giant member or
// many large members) cannot exhaust the controller's disk.
func writeArchiveFile(target string, r io.Reader, perm os.FileMode, lim *extractLimiter) error {
	root, err := openVerifiedLocalDir(filepath.Dir(target), 0o750)
	if err != nil {
		return err
	}
	defer root.Close()
	return writeArchiveFileRoot(root, filepath.Base(target), r, perm, lim)
}

// writeArchiveFileRoot writes one member below root. perm is only the
// requested mode: the file is created with it and the process umask applies,
// as it does for tar and unzip run by an ordinary user, so an archive cannot
// hand out modes (0666, 0777) the operator's umask would not allow. It is
// never re-applied with chmod, which would bypass the umask.
func writeArchiveFileRoot(root *os.Root, rel string, r io.Reader, perm os.FileMode, lim *extractLimiter) error {
	perm &= os.ModePerm
	if perm == 0 {
		perm = 0o600
	}
	id, err := randomLocalTransferID()
	if err != nil {
		return err
	}
	out, err := openAtomicLocalFileInRoot(root, rel, id, perm, false)
	if err != nil {
		return err
	}
	defer out.Abort()
	limit := maxExtractedFileBytes
	if rem := lim.remainingBytes(); rem < limit {
		limit = rem
	}
	n, err := io.Copy(out.File(), io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("refusing to extract archive: %w", errExtractBudgetExceeded)
	}
	lim.addBytes(n)
	if lim.foreign {
		fsx.MarkForeign(out.File())
	}
	return out.Commit()
}

// maxExtractedFileBytes caps a single extracted member's size to bound a
// decompression bomb. 16 GiB is generous for real archives while still finite.
const maxExtractedFileBytes = int64(16) * 1024 * 1024 * 1024

// Aggregate extraction caps spanning the WHOLE archive: a per-member size cap
// alone does not stop a many-member or many-large-member archive from filling
// the controller's disk, so the total extracted bytes and the member count are
// bounded too. Directories have a count of their own with the same limit,
// since each takes disk space and an inode as well. 64 GiB / 100k members is
// generous for any legitimate archive.
const (
	maxExtractedTotalBytes = int64(64) * 1024 * 1024 * 1024
	maxExtractedMembers    = 100_000
)

var errExtractBudgetExceeded = fmt.Errorf("archive exceeds the %d GiB total / %d member extraction limit (possible archive bomb)",
	maxExtractedTotalBytes/(1024*1024*1024), maxExtractedMembers)

func errOverBudget() error {
	return fmt.Errorf("refusing to extract archive: %w", errExtractBudgetExceeded)
}

// extractLimiter tracks the running total of regular-file members, directories
// and bytes for one archive and refuses it once any aggregate cap is hit. It is
// used single-threaded (one extractor loop), so it needs no locking.
type extractLimiter struct {
	caps      extractCaps
	members   int
	bytes     int64
	nameBytes int64
	dirs      map[string]struct{}
	// foreign has everything that is written marked, as the archive is
	// (fsx.MarkForeign).
	foreign bool
}

func newExtractLimiter() *extractLimiter { return newExtractLimiterFor(defaultExtractCaps) }

func newExtractLimiterFor(caps extractCaps) *extractLimiter {
	return &extractLimiter{caps: caps, dirs: make(map[string]struct{})}
}

// maxMemberNameBytes bounds one member name, as PATH_MAX does on Linux. Every
// parent of a name is looked at, so a very long one costs far more than its
// own size.
const maxMemberNameBytes = 4096

// name checks the length of a member name and counts its bytes, which are kept
// in memory.
func (l *extractLimiter) name(name string) error {
	if len(name) > maxMemberNameBytes {
		return fmt.Errorf("refusing to extract archive: a member name is %d bytes long (at most %d)", len(name), maxMemberNameBytes)
	}
	l.nameBytes += int64(len(name))
	if l.nameBytes > maxArchiveListingBytes {
		return errOverBudget()
	}
	return nil
}

// dir counts a directory, given as a clean slash-separated relative path, and
// every parent it implies. Each distinct directory counts once.
func (l *extractLimiter) dir(rel string) error {
	for rel != "." && rel != "" {
		if _, seen := l.dirs[rel]; seen {
			return nil // and so were its parents
		}
		if len(l.dirs) >= l.caps.members {
			return errOverBudget()
		}
		l.dirs[rel] = struct{}{}
		i := strings.LastIndexByte(rel, '/')
		if i < 0 {
			return nil
		}
		rel = rel[:i]
	}
	return nil
}

// memberAt counts the regular file rel and the directories leading to it.
func (l *extractLimiter) memberAt(rel string) error {
	if err := l.member(); err != nil {
		return err
	}
	return l.dir(path.Dir(rel))
}

// declared counts the size an archive claims for a member, before anything is
// read. The bytes really written are counted separately.
func (l *extractLimiter) declared(size uint64) error {
	if size > uint64(max(min(l.caps.fileBytes, l.remainingBytes()), 0)) { // #nosec G115 -- not negative
		return errOverBudget()
	}
	l.addBytes(int64(size)) // #nosec G115 -- at most fileBytes, checked above
	return nil
}

// member records one more regular-file member and errors if the whole-archive
// member count is exceeded. Call it before creating each member's file.
func (l *extractLimiter) member() error {
	l.members++
	if l.members > l.caps.members {
		return errOverBudget()
	}
	return nil
}

// remainingBytes is the whole-archive byte budget not yet consumed (never
// negative).
func (l *extractLimiter) remainingBytes() int64 {
	rem := l.caps.totalBytes - l.bytes
	if rem < 0 {
		return 0
	}
	return rem
}

// addBytes credits n bytes against the whole-archive budget.
func (l *extractLimiter) addBytes(n int64) { l.bytes += n }

// stageLocalArchiveCopy copies archivePath into a fresh 0700 temp dir on the
// controller (preserving the base name so extension-based format detection still
// works) and returns the copy's path plus a cleanup func. Validating + extracting
// the COPY closes the validate/extract TOCTOU on the local filesystem: both tar
// invocations read this private, unpredictably-named 0600 file, so a local
// attacker cannot swap the archive between the member-check and the extraction.
func stageLocalArchiveCopy(archivePath string) (staged string, cleanup func(), err error) {
	// codeql[go/path-injection] operator-chosen controller path (a CLI/TUI argument, or a web UI path already vetted by cleanLocal and the protected-path guard), not attacker input
	src, err := os.Open(archivePath) // #nosec G304 -- operator-chosen archive path
	if err != nil {
		return "", func() {}, fmt.Errorf("stage archive copy: %w", err)
	}
	defer src.Close()
	return stageArchive(archivePath, src)
}

// stageArchive is stageLocalArchiveCopy for an opened archive.
func stageArchive(archivePath string, src *os.File) (staged string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "fleet-extract-*")
	if err != nil {
		return "", func() {}, fmt.Errorf("stage archive copy: %w", err)
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- directory needs the owner execute bit
		cleanup()
		return "", func() {}, fmt.Errorf("stage archive copy: %w", err)
	}
	staged = filepath.Join(dir, filepath.Base(archivePath))
	// codeql[go/path-injection] generated Base() name inside a freshly created private 0700 staging directory
	dst, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600) // #nosec G304 -- path is generated inside an owner-only archive staging directory
	if err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("stage archive copy: %w", err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		cleanup()
		return "", func() {}, fmt.Errorf("stage archive copy: %w", err)
	}
	fsx.CarryMark(src, dst)
	if err := dst.Close(); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("stage archive copy: %w", err)
	}
	return staged, cleanup, nil
}

// archiveListingHasUnsafeType reports whether a verbose `tar -tvf` / `unzip -Z`
// listing contains a member that is not a regular file or directory — i.e. a
// symlink, hardlink, or device/fifo/socket — any of which lets an extractor
// follow a planted link and write OUTSIDE the destination. It keys off the
// leading ls-style type character of each member line; header/summary lines
// (which never begin with one of these type chars) are ignored.
func archiveListingHasUnsafeType(verbose string) (bool, string) {
	for _, raw := range strings.Split(verbose, "\n") {
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		switch line[0] {
		case 'l', 'h', 'c', 'b', 'p', 's':
			return true, line
		}
	}
	return false, ""
}

// listTarXZMembers lists a local tar.xz's members via the constant-tool tar
// (no shell), reading at most a capped listing, and refuses the archive if any
// member escapes by name OR is a non-regular (symlink/hardlink/special)
// member. It returns the member names, with tar's display escapes undone.
func listTarXZMembers(archivePath string, caps extractCaps) ([]string, error) {
	// Directories are listed too, so allow for one per file.
	maxLines := 2*caps.members + 1024
	names, err := boundedToolLines(maxLines, maxArchiveListingBytes, "tar", "-tf", archivePath)
	if err != nil {
		return nil, fmt.Errorf("list archive members: %w", err)
	}
	for i, shown := range names {
		if names[i], err = unescapeTarName(shown); err != nil {
			return nil, err
		}
		// The tar of Windows lists names in the system's own character set.
		if runtime.GOOS == "windows" && !utf8.ValidString(names[i]) {
			return nil, fmt.Errorf("cannot extract this .tar.xz on Windows: its tar cannot show the name %q so that it can be checked; use .zip or .tar.gz, or extract the archive on a server", names[i])
		}
	}
	if err := rejectUnsafeMembers(names); err != nil {
		return nil, err
	}
	types, err := boundedToolLines(maxLines, maxArchiveListingBytes, "tar", "-tvf", archivePath)
	if err != nil {
		return nil, fmt.Errorf("list archive members (verbose): %w", err)
	}
	if unsafe, line := archiveListingHasUnsafeType(strings.Join(types, "\n")); unsafe {
		return nil, fmt.Errorf("refusing to extract archive: it contains a non-regular member (symlink/hardlink/special): %q", strings.TrimSpace(line))
	}
	return names, nil
}

// unescapeTarName undoes the escapes GNU tar and bsdtar list a name with: a
// backslash is shown as "\\", control characters as "\n" or "\033", and in a C
// locale the bytes of a non-ASCII character as "\303\251". Checks on the
// listing would otherwise look at different names than tar extracts.
func unescapeTarName(shown string) (string, error) {
	if !strings.Contains(shown, "\\") {
		return shown, nil
	}
	var b strings.Builder
	for i := 0; i < len(shown); i++ {
		if shown[i] != '\\' {
			b.WriteByte(shown[i])
			continue
		}
		i++
		if i >= len(shown) {
			return "", fmt.Errorf("refusing to extract archive: cannot read member name %q", shown)
		}
		if at := strings.IndexByte(`abfnrtv\`, shown[i]); at >= 0 {
			b.WriteByte("\a\b\f\n\r\t\v\\"[at])
			continue
		}
		if i+3 > len(shown) {
			return "", fmt.Errorf("refusing to extract archive: cannot read member name %q", shown)
		}
		code, err := strconv.ParseUint(shown[i:i+3], 8, 8)
		if err != nil {
			return "", fmt.Errorf("refusing to extract archive: cannot read member name %q", shown)
		}
		b.WriteByte(byte(code))
		i += 2
	}
	return b.String(), nil
}

// envWithoutTarOptions is this process's environment without TAR_OPTIONS,
// which GNU tar adds to its command line: it could change how names are listed
// or where members are written.
func envWithoutTarOptions() []string {
	env := os.Environ()
	return slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(strings.ToUpper(kv), "TAR_OPTIONS=") })
}

// runTarTool runs the system tar to extract, ignoring TAR_OPTIONS.
func runTarTool(args ...string) error {
	return runLocalToolEnv("", envWithoutTarOptions(), "tar", args)
}

// rejectUnsafeMembers returns an error naming the first member that would escape
// the destination directory, or nil if every member is safe.
func rejectUnsafeMembers(members []string) error {
	for _, m := range members {
		if m == "" {
			continue
		}
		if !archiveMemberSafe(m) {
			return fmt.Errorf("refusing to extract archive: member %q escapes the destination directory", m)
		}
	}
	return nil
}

// runLocalTool runs a FIXED tool (a constant tar/zip/unzip) with its arguments
// passed directly to exec — there is no shell, so neither command nor option
// injection is possible. Runs in dir when non-empty.
//
// COPYFILE_DISABLE stops the tar of macOS from adding a "._name" member for
// each file with extended attributes, which every other system extracts as a
// stray file. Other tools ignore it.
func runLocalTool(dir, tool string, args []string) error {
	return runLocalToolEnv(dir, append(os.Environ(), "COPYFILE_DISABLE=1"), tool, args)
}

// runLocalToolEnv is runLocalTool with a given environment (nil: this
// process's own).
func runLocalToolEnv(dir string, env []string, tool string, args []string) error {
	cmd := exec.Command(tool, args...) // #nosec G204 -- tool is a constant selected by format; no shell, args not interpreted
	cmd.Env = env
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// runRemoteShell runs a /bin/sh command on a server's agent (paths shell-quoted).
func (a *App) runRemoteShell(server, command string) error {
	res, err := a.ExecCommand(server, command)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

func (a *App) auditArchive(action, server, target string) {
	where := server
	if where == "" {
		where = "local"
	}
	_ = a.AuditLog.Append(logs.AuditEntry{
		Action:   action,
		Target:   where,
		Operator: a.operator(),
		Details:  target,
	})
}

// SuggestArchiveName proposes a default archive base name for a selection. It
// never proposes one of the selected names (a single backup.zip with format zip
// gives backup-1.zip), nor any name in taken, which callers that know the
// directory's entries can pass. Names compare case-insensitively, so the
// suggestion is also free on case-insensitive filesystems.
func SuggestArchiveName(names []string, format string, taken ...string) string {
	base := "archive"
	if len(names) == 1 {
		base = strings.TrimSuffix(path.Base(names[0]), filepath.Ext(names[0]))
		if base == "" {
			base = "archive"
		}
	}
	used := make(map[string]bool, len(names)+len(taken))
	for _, n := range append(append([]string(nil), names...), taken...) {
		used[strings.ToLower(path.Base(n))] = true
	}
	name := base + "." + format
	for i := 1; used[strings.ToLower(name)]; i++ {
		name = base + "-" + strconv.Itoa(i) + "." + format
	}
	return name
}
