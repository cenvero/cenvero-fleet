// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/cenvero/fleet/pkg/proto"
)

// ErrLookUnsupported reports an agent that cannot look at a file by itself, or
// not at this one: it is too old, or its --file-root keeps it from there.
var ErrLookUnsupported = errors.New("this server's agent cannot look at this file by itself")

// AgentRefusal returns the agent's code and message when err is its answer that
// it did not do what it was asked. ok is false for every other error, which says
// nothing about what is on the server.
func AgentRefusal(err error) (code, message string, ok bool) {
	var refused *remoteError
	if !errors.As(err, &refused) {
		return "", "", false
	}
	return refused.Code, refused.Message, true
}

// LookAtRemoteFile asks a server's agent about one file (proto.FileLookPayload).
func (a *App) LookAtRemoteFile(ctx context.Context, serverName, path string) (proto.FileLookResult, error) {
	server, err := a.serverForPaths(ctx, serverName, path)
	if err != nil {
		return proto.FileLookResult{}, err
	}
	res, err := decodeResult[proto.FileLookResult](a.callRPCContext(ctx, server, proto.Envelope{
		Action:  proto.ActionFileLook,
		Payload: proto.FileLookPayload{Path: path, Binary: serverSupportsBinaryFrames(server)},
	}))
	switch code := remoteErrorCode(err); {
	case code == errCodeUnsupportedAction, code == "unsupported_platform", code == proto.LookOutside:
		return res, fmt.Errorf("%w: %w", ErrLookUnsupported, err)
	case err != nil:
		return res, err
	case res.NotFollowed == "" && !res.Cut && sha256Hex(res.Content) != res.SHA256:
		return res, errors.New("the content of the file did not arrive as the agent has read it")
	}
	return res, nil
}
