// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"unicode/utf8"

	"github.com/cenvero/fleet/pkg/proto"
)

// fileLooker is implemented by file managers that support file.look, as
// fileEditor is.
type fileLooker interface {
	Look(context.Context, proto.FileLookPayload) (proto.FileLookResult, error)
}

// testHookBeforeLookOpen, when set by a test, runs when Look has found out where
// a file is and has not opened its folder yet. Production code never sets it.
var testHookBeforeLookOpen func()

// Look implements file.look. The way to the file is resolved as for an edit that
// sets its owner (resolveStrictly) and then opened without following any link, so
// what is returned is what is there under this name and nothing that somebody
// has led it to.
func (m *fileManager) Look(ctx context.Context, p proto.FileLookPayload) (proto.FileLookResult, error) {
	res, rerr := m.look(ctx, p)
	if rerr != nil {
		return proto.FileLookResult{}, rerr
	}
	return res, nil
}

func (m *fileManager) look(ctx context.Context, p proto.FileLookPayload) (proto.FileLookResult, *RPCError) {
	switch {
	case !editsSetOwner: // nor can it be told here who may change a folder
		return proto.FileLookResult{}, &RPCError{Code: "unsupported_platform", Message: "a file cannot be looked at like this on this system"}
	case p.Path == "":
		return proto.FileLookResult{}, &RPCError{Code: "missing_path", Message: "path is required"}
	case !filepath.IsAbs(p.Path):
		return proto.FileLookResult{}, notAbsoluteError(p.Path)
	case hasDotComponent(p.Path):
		return proto.FileLookResult{}, dotComponentError()
	}
	path := filepath.Clean(p.Path)
	folder, rerr := resolveStrictly(filepath.Dir(path))
	if rerr != nil {
		return proto.FileLookResult{}, unsafePath(rerr)
	}
	at := filepath.Join(folder, filepath.Base(path))
	root, named, rerr := lookFor(at)
	if rerr != nil {
		return proto.FileLookResult{}, rerr
	}
	defer func() { _ = root.Close() }()
	if named.Mode()&os.ModeSymlink == 0 {
		return lookInto(ctx, root, at, named, p.MaxBytes)
	}

	target, err := root.Readlink(filepath.Base(at))
	if err != nil {
		return proto.FileLookResult{}, &RPCError{Code: "read_failed", Message: err.Error()}
	}
	if !utf8.ValidString(target) { // which JSON could not hold
		target = strconv.Quote(target)
	}
	res := proto.FileLookResult{Path: at, Link: target}
	in, err := root.Stat(".")
	if err != nil {
		return proto.FileLookResult{}, &RPCError{Code: "stat_failed", Message: err.Error()}
	}
	if why := unsafeLink(named, in); why != "" {
		res.NotFollowed, res.NotFollowedCode = "it "+why, proto.LookUnsafePath
		return res, nil
	}
	if at, rerr = resolveStrictly(at); rerr != nil {
		rerr = unsafePath(rerr)
		res.NotFollowed, res.NotFollowedCode = rerr.Message, rerr.Code
		return res, nil
	}
	behind, named, rerr := lookFor(at)
	if rerr == nil {
		defer func() { _ = behind.Close() }()
		if named.Mode()&os.ModeSymlink != 0 {
			rerr = &RPCError{Code: "changed", Message: at + " changed while it was looked at"}
		}
	}
	if rerr == nil {
		var file proto.FileLookResult
		if file, rerr = lookInto(ctx, behind, at, named, p.MaxBytes); rerr == nil {
			file.Link = target
			return file, nil
		}
	}
	if rerr.Code == "canceled" {
		return proto.FileLookResult{}, rerr
	}
	res.NotFollowed, res.NotFollowedCode = rerr.Message, rerr.Code
	return res, nil
}

// lookFor opens the folder of at, a path without links, and describes the entry
// of that name in it.
func lookFor(at string) (*os.Root, os.FileInfo, *RPCError) {
	if rerr := checkBlockedTransferPath(at); rerr != nil {
		return nil, nil, &RPCError{Code: proto.LookOutside, Message: rerr.Message}
	}
	if testHookBeforeLookOpen != nil {
		testHookBeforeLookOpen()
	}
	root, missing, rerr := openDirNoFollow(filepath.Dir(at))
	if rerr != nil {
		return nil, nil, unsafePath(rerr)
	}
	err := fs.ErrNotExist
	var named os.FileInfo
	if missing == "" {
		named, err = root.Lstat(filepath.Base(at))
	}
	if err != nil {
		_ = root.Close()
		return nil, nil, lookError(at, err)
	}
	return root, named, nil
}

// lookInto reads the file at, which named describes, in its opened folder.
func lookInto(ctx context.Context, root *os.Root, at string, named os.FileInfo, limit int64) (proto.FileLookResult, *RPCError) {
	if !named.Mode().IsRegular() {
		kind := "something else than a file"
		if named.IsDir() {
			kind = "a folder"
		}
		return proto.FileLookResult{}, &RPCError{Code: "not_regular", Message: fmt.Sprintf("%s is %s", at, kind)}
	}
	f, info, err := openNonBlocking(root, filepath.Base(at), named, false)
	if err != nil {
		return proto.FileLookResult{}, lookError(at, err)
	}
	defer f.Close()
	if limit <= 0 || limit > proto.MaxRawChunkBytes {
		limit = proto.MaxRawChunkBytes
	}
	sum := sha256.New()
	content, err := io.ReadAll(io.TeeReader(io.LimitReader(f, limit), sum))
	var more int64
	if err == nil {
		more, err = io.Copy(sum, untilDone{ctx, f})
	}
	if err != nil {
		return proto.FileLookResult{}, lookError(at, err)
	}
	var is proto.FileEditResult
	describeFile(&is, info)
	return proto.FileLookResult{Path: at, Size: int64(len(content)) + more, SHA256: hex.EncodeToString(sum.Sum(nil)), Content: content, Cut: more > 0,
		Mode: is.Mode, Owner: is.Owner, Group: is.Group}, nil
}

// untilDone is a reader that ends with an error once ctx is done.
type untilDone struct {
	ctx context.Context
	r   io.Reader
}

func (u untilDone) Read(b []byte) (int, error) {
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.r.Read(b)
}

// lookError puts an error of the system into words.
func lookError(at string, err error) *RPCError {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &RPCError{Code: proto.LookNotFound, Message: "there is no " + at}
	case errors.Is(err, fs.ErrPermission):
		return &RPCError{Code: "permission_denied", Message: "the agent may not read " + at}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return canceledError(err)
	}
	return &RPCError{Code: "read_failed", Message: err.Error()}
}

// unsafePath gives the refusal to follow a link its own code.
func unsafePath(rerr *RPCError) *RPCError {
	if rerr.Code != "invalid_path" {
		return rerr
	}
	return &RPCError{Code: proto.LookUnsafePath, Message: rerr.Message}
}
