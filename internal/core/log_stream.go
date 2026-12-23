// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/logs"
	"github.com/cenvero/fleet/pkg/proto"
)

const DefaultLogFollowInterval = time.Second

// maxLogFollowCatchUpPages bounds how many "More" pages are read back to back
// before the follow loop yields to its poll interval again.
const maxLogFollowCatchUpPages = 64

// maxLogFollowOpenRetries is how many consecutive polls may find the log
// missing (log_open_failed) before following gives up. It bridges the moment
// between a rotation's rename and the creation of the new file.
const maxLogFollowOpenRetries = 5

// FollowServiceLogs prints the tail of a tracked service log and then every
// line appended to it until ctx is cancelled.
//
// Agents that support log cursors return one with every read; the loop then
// asks only for the bytes after it, so an idle poll costs the agent a stat
// and a 64-byte read instead of a full tail, and bursts of more than
// tailLines lines per interval are no longer dropped. Older agents return a
// plain tail without a cursor and are followed as before: re-read the tail
// every interval and de-duplicate by line number.
func (a *App) FollowServiceLogs(ctx context.Context, serverName, serviceName, search string, tailLines int, interval time.Duration, emit func(proto.LogLine) error) error {
	if interval <= 0 {
		interval = DefaultLogFollowInterval
	}
	if emit == nil {
		return fmt.Errorf("log follow callback is required")
	}

	if err := a.AuditLog.Append(logs.AuditEntry{
		Action:   "service.logs.follow",
		Target:   serverName + "/" + serviceName,
		Operator: a.operator(),
		Details:  fmt.Sprintf("search=%q interval=%s", search, interval),
	}); err != nil {
		return err
	}

	cache := strings.TrimSpace(search) == ""
	follower := logFollower{emit: emit}
	var cursor *proto.LogCursor
	// Ending the follow (Ctrl-C) also ends a read that hangs, and is no error.
	// A last line without a line end is not kept back then.
	stopped := func() error {
		if cursor == nil {
			return nil
		}
		return follower.showPending()
	}
	pages, openFailures, polled, resetPending := 0, 0, false, false
	for {
		result, code, err := a.readServiceLogPage(ctx, serverName, serviceName, search, tailLines, cursor)
		if err != nil && ctx.Err() != nil {
			return stopped()
		}
		if err != nil {
			if !polled || code != "log_open_failed" || openFailures >= maxLogFollowOpenRetries {
				return err
			}
			// Mid-rotation (renamed away, not yet recreated): try again.
			openFailures++
			select {
			case <-ctx.Done():
				return stopped()
			case <-time.After(interval):
			}
			continue
		}
		polled, openFailures = true, 0
		if result.Cursor == nil {
			// Agent without cursor support (or it could not issue one): the
			// original tail-and-dedupe path, caching the whole tail as before.
			if cache {
				if err := a.aggregatedLogs().AppendFrom(serverName, serviceName, result.Lines, logAppendSource(result)); err != nil {
					return err
				}
			}
			cursor = nil
			if err := follower.applyTail(result); err != nil {
				return err
			}
		} else {
			// A reset whose lines are all held back (an unterminated first
			// line) still has to reach the cache with the lines that follow.
			resetPending = resetPending || result.Reset
			finished, err := follower.applyCursor(result)
			if cache && len(finished) > 0 {
				src := logAppendSource(result)
				src.Reset = resetPending
				if cerr := a.aggregatedLogs().AppendFrom(serverName, serviceName, finished, src); cerr != nil && err == nil {
					err = cerr
				}
				resetPending = false
			}
			if err != nil {
				return err
			}
			cursor = result.Cursor
		}

		if result.More && cursor != nil && pages < maxLogFollowCatchUpPages {
			// The agent paged a burst: fetch the rest without waiting.
			pages++
			if ctx.Err() != nil {
				return stopped()
			}
			continue
		}
		pages = 0
		select {
		case <-ctx.Done():
			return stopped()
		case <-time.After(interval):
		}
	}
}

// logAppendSource passes what the agent reported about the remote file to the
// aggregated log cache, so it can tell a rotated log from a grown one.
func logAppendSource(result proto.LogReadResult) logs.AppendSource {
	src := logs.AppendSource{Reset: result.Reset}
	if result.Cursor != nil {
		src.FileID = result.Cursor.FileID
	}
	return src
}

// readServiceLogPage is one log.read for a follow poll: no audit entry, no
// caching (the follow loop caches what it emits), optional cursor. On an
// agent-side failure it also returns the agent's error code.
func (a *App) readServiceLogPage(ctx context.Context, serverName, serviceName, search string, tailLines int, cursor *proto.LogCursor) (proto.LogReadResult, string, error) {
	server, service, err := a.trackedService(serverName, serviceName)
	if err != nil {
		return proto.LogReadResult{}, "", err
	}
	if strings.TrimSpace(service.LogPath) == "" {
		return proto.LogReadResult{}, "", fmt.Errorf("service %q on %q does not have a tracked log path", serviceName, serverName)
	}
	response, err := a.callRPCContext(ctx, server, proto.Envelope{
		Action: "log.read",
		Payload: proto.LogReadPayload{
			Server:    serverName,
			Service:   serviceName,
			Path:      service.LogPath,
			Search:    search,
			TailLines: tailLines,
			Cursor:    cursor,
		},
	})
	if err != nil {
		return proto.LogReadResult{}, "", err
	}
	if response.Error != nil {
		return proto.LogReadResult{}, response.Error.Code, fmt.Errorf("%s: %s", response.Error.Code, response.Error.Message)
	}
	result, err := proto.DecodePayload[proto.LogReadResult](response.Payload)
	return result, "", err
}

// unfinishedLinePolls is how many polls in a row a last line without a line
// end has to stay the same before it is printed as it is.
const unfinishedLinePolls = 10

// logFollower decides which lines of each poll are new.
type logFollower struct {
	emit       func(proto.LogLine) error
	lastNumber int
	// pending is the file's last line while it has no line end yet, unchanged
	// the number of polls it has stayed the same. A line caught in the middle
	// of being written is held back until it is finished, so that it is not
	// printed cut off.
	pending   *proto.LogLine
	unchanged int
	// shown is an unfinished line that was printed after all, because its
	// writer may never end it. Should it grow, it is printed again, in full,
	// once it is finished.
	shown *proto.LogLine
}

// applyTail handles a plain tail (no cursor): print lines numbered after the
// last printed one. When the tail now ends below that number the file was
// truncated or replaced, so numbering restarted.
func (f *logFollower) applyTail(result proto.LogReadResult) error {
	f.pending, f.shown = nil, nil
	if len(result.Lines) > 0 && result.Lines[len(result.Lines)-1].Number < f.lastNumber {
		// Reset the high-water mark too; keeping the old one re-printed the
		// whole new tail on every poll until the new file outgrew it.
		f.lastNumber = 0
	}
	for _, line := range result.Lines {
		if line.Number <= f.lastNumber {
			continue
		}
		if err := f.emit(line); err != nil {
			return err
		}
		f.lastNumber = line.Number
	}
	return nil
}

// applyCursor handles a read that carries a cursor: its lines are exactly
// the ones after the previous cursor (or a fresh tail on the first poll and
// after Reset). It returns the finished lines, which are the ones to keep in
// the aggregated log: an unfinished one comes again, complete, later on.
func (f *logFollower) applyCursor(result proto.LogReadResult) ([]proto.LogLine, error) {
	if result.Reset {
		f.lastNumber = 0
		f.pending, f.shown = nil, nil
	}
	var finished []proto.LogLine
	var unfinished *proto.LogLine
	for _, line := range result.Lines {
		if line.Number <= f.lastNumber {
			continue // already printed
		}
		if line.Number > result.Cursor.Line {
			// The file's unfinished last line: not consumed by the cursor.
			unfinished = &line
			continue
		}
		if f.shown == nil || *f.shown != line {
			if err := f.emit(line); err != nil {
				return finished, err
			}
		}
		f.shown = nil
		finished = append(finished, line)
		f.lastNumber = line.Number
	}
	if unfinished == nil || f.pending == nil || *f.pending != *unfinished {
		f.pending, f.unchanged = unfinished, 0
		return finished, nil
	}
	f.unchanged++
	if f.unchanged < unfinishedLinePolls {
		return finished, nil
	}
	return finished, f.showPending()
}

// showPending prints the unfinished last line, unless it already is.
func (f *logFollower) showPending() error {
	if f.pending == nil || f.shown != nil && *f.shown == *f.pending {
		return nil
	}
	f.shown = f.pending
	return f.emit(*f.pending)
}
