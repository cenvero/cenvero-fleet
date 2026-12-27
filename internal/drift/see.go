// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package drift

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/pkg/proto"
)

// Whoever may change a folder on the way to a watched file decides which file its
// name means. What was found there would be shown, recorded, and written back one
// day, as if it were the watched one. So the way there is only taken as far as
// nobody but root and the agent can have changed it. The agent does that by
// itself (proto.FileLookPayload). An older one is given a script that refuses a
// way it cannot be certain of.

// Seen is a file as a server has it.
type Seen struct {
	// Content and Sum are what it has in it. Content is all of it only when Exact
	// says so.
	Content, Sum string
	// Mode ("0644"), Owner and Group are who may do what with it, "" when the
	// server does not say.
	Mode, Owner, Group string
	// Link is where the entry leads, as it says, when it is a link; the rest is
	// about the file it leads to then. When that was not looked at, there is no
	// rest, and notFollowed says why.
	Link        string
	notFollowed *ReadError
}

// ReadError is the server's answer that it cannot read a file, as opposed to a
// server that could not be asked.
type ReadError struct {
	msg string
	// unsafe: somebody could have led the name to another file, so nothing was
	// read. old: an agent of this release may be able to tell.
	unsafe, old bool
}

func (e *ReadError) Error() string { return e.msg }

// See looks at a file of a server.
func See(ctx context.Context, app *core.App, server, path string) (Seen, error) {
	look, err := app.LookAtRemoteFile(ctx, server, path)
	if errors.Is(err, core.ErrLookUnsupported) {
		why := "the agent there is too old to read a file safely then; update it with `fleet agent update " + server + "`"
		if code, _, _ := core.AgentRefusal(err); code == proto.LookOutside {
			why = "the agent there is kept from reading it by itself (--file-root)"
		}
		return seeWithScript(ctx, app, server, path, why)
	}
	if code, message, refused := core.AgentRefusal(err); refused && code != "canceled" {
		return Seen{}, &ReadError{msg: message, unsafe: code == proto.LookUnsafePath}
	} else if err != nil {
		return Seen{}, err
	}
	if look.NotFollowed != "" {
		return Seen{Link: look.Link, notFollowed: &ReadError{msg: look.NotFollowed, unsafe: look.NotFollowedCode == proto.LookUnsafePath}}, nil
	}
	seen := Seen{Content: asText(look.Content), Sum: look.SHA256, Mode: fmt.Sprintf("%04o", look.Mode), Owner: look.Owner, Group: look.Group, Link: look.Link}
	if look.Cut {
		seen.Content += "\n" + CutText
	}
	return seen, nil
}

// asText is content as the output of a command arrives, which is what baselines
// have: each byte that is not UTF-8 is a U+FFFD.
func asText(content []byte) string {
	text := string(content)
	if utf8.ValidString(text) {
		return text
	}
	return string([]rune(text))
}

// ---- with an agent up to v2.7 ----

// theWay resolves $p into $at, which has no link in it. Every folder it passes has
// to be one in which nobody but root and the agent's user can change anything,
// or, like /tmp, one in which the entry it takes is theirs. Then nothing can
// change between looking and reading either. The first line it prints says where
// the entry leads if it is a link, the second one whose it is and its mode, if
// the server can say so.
const theWay = `me=$(id -u)
no() { printf '%s\n' "$1" >&2; exit ` + unsafeExit + `; }
gone() { printf 'there is no %s\n' "$1" >&2; exit 1; }
ours() { [ -n "$(find "$1" -prune \( -user 0 -o -user "$me" \) -print 2>/dev/null)" ]; }
safe() { [ -n "$(find "$1/." -prune \( -user 0 -o -user "$me" \) \( ! -perm -020 ! -perm -002 -o -perm -1000 \) -print 2>/dev/null)" ]; }
at=; rest=$p; hops=0; link=; own=1
while [ -n "$rest" ]; do
  c=${rest%%/*}
  case $rest in */*) rest=${rest#*/} ;; *) rest= ;; esac
  case $c in ''|.) continue ;; ..) at=${at%/*}; continue ;; esac
  if [ ! -d "${at:-/}" ]; then gone "$at/$c"; fi
  safe "$at" || no "${at:-/} is a folder that another user can change"
  if [ ! -e "$at/$c" ] && [ ! -L "$at/$c" ]; then gone "$at/$c"; fi
  if [ -k "${at:-/}" ] || [ -L "$at/$c" ]; then ours "$at/$c" || no "$at/$c belongs to another user"; fi
  if [ -L "$at/$c" ]; then
    hops=$((hops + 1)); if [ $hops -gt 40 ]; then gone "file behind so many links"; fi
    t=$(readlink "$at/$c") || gone "$at/$c"
    if [ -n "$own" ]; then case $rest in *[!/]*) ;; *) link=$t; own= ;; esac; fi
    case $t in /*) at= ;; esac
    rest=$t/$rest
  else
    at=$at/$c
    case $rest in *[!/]*) ;; *) own= ;; esac
  fi
done
if [ ! -f "$at" ]; then printf '%s is not a file\n' "$at" >&2; exit 1; fi
printf 'fleet:link=%s\n' "$link"
printf 'fleet:is=%s\n' "$(stat -c '%a %U %u %G %g' -- "$at" 2>/dev/null || stat -f '%Mp%Lp %Su %u %Sg %g' "$at" 2>/dev/null)"
`

const unsafeExit = "3"

func seeWithScript(ctx context.Context, app *core.App, server, path, why string) (Seen, error) {
	res, err := execRead(ctx, app, server, why, "p="+core.ShellQuote(path)+"\n"+theWay+`cat -- "$at"`)
	if err != nil {
		return Seen{}, err
	}
	link, rest, _ := strings.Cut(res.Stdout, "\n")
	is, content, _ := strings.Cut(rest, "\n")
	link, ok := strings.CutPrefix(link, "fleet:link=")
	is, ok2 := strings.CutPrefix(is, "fleet:is=")
	if !ok || !ok2 {
		return Seen{}, errors.New("the server did not answer as expected")
	}
	seen := Seen{Link: link, Content: content}
	seen.Mode, seen.Owner, seen.Group = rights(is)
	if Exact(res.Stdout) {
		seen.Sum = core.HashContent(content)
		return seen, nil
	}
	// No tool can take a redirect for an option or escape it.
	res, err = execRead(ctx, app, server, why, "p="+core.ShellQuote(path)+"\n"+theWay+
		`if command -v sha256sum >/dev/null 2>&1; then sha256sum < "$at"; `+
		`elif command -v shasum >/dev/null 2>&1; then shasum -a 256 < "$at"; `+
		`elif command -v openssl >/dev/null 2>&1; then openssl dgst -sha256 -r < "$at"; `+
		`else exit 127; fi`)
	if err != nil {
		return Seen{}, err
	}
	_, answer, _ := strings.Cut(res.Stdout, "\n")
	_, answer, _ = strings.Cut(answer, "\n")
	sum, _, _ := strings.Cut(strings.TrimSpace(answer), " ")
	if raw, err := hex.DecodeString(sum); err != nil || len(raw) != sha256.Size {
		return Seen{}, fmt.Errorf("the server's sha256 tool gave an unexpected answer: %.80q", answer)
	}
	seen.Sum = strings.ToLower(sum)
	return seen, nil
}

// rights reads what stat printed: the mode, and the name and the number of the
// owner and of the group.
func rights(line string) (mode, owner, group string) {
	f := strings.Fields(line)
	if len(f) != 5 {
		return "", "", ""
	}
	bits, err := strconv.ParseUint(f[0], 8, 16)
	if err != nil {
		return "", "", ""
	}
	name := func(name, number string) string {
		if name == "UNKNOWN" {
			return number
		}
		return name
	}
	return fmt.Sprintf("%04o", bits), name(f[1], f[2]), name(f[3], f[4])
}

// execRead runs a command that reads a file. A command that ran and
// failed is a *ReadError; every other error says nothing about the file. why is
// why a script has to do it, which some things are too uncertain for.
func execRead(ctx context.Context, app *core.App, server, why, command string) (proto.ExecResult, error) {
	res, err := app.ExecCommandContext(ctx, server, command)
	switch {
	case err != nil:
		return res, err
	case res.TimedOut:
		return res, errors.New("the server took too long to read it")
	case res.ExitCode == 0:
		return res, nil
	}
	msg := strings.TrimSpace(res.Stderr)
	switch {
	case strconv.Itoa(res.ExitCode) == unsafeExit:
		return res, &ReadError{msg: msg + ", and " + why, unsafe: true, old: true}
	case res.ExitCode == 126 || res.ExitCode == 127:
		// The shell found no tool to read the file with.
		if msg == "" {
			msg = "it needs sha256sum, shasum or openssl to hash a file that is large or not UTF-8 text"
		}
		return res, fmt.Errorf("the server cannot run the command: %s", msg)
	case res.ExitCode < 0 || res.ExitCode > 128:
		return res, fmt.Errorf("the command was stopped (exit code %d)", res.ExitCode)
	case msg == "":
		msg = fmt.Sprintf("exit code %d", res.ExitCode)
	}
	return res, &ReadError{msg: msg}
}
