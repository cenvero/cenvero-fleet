// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package entry

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

// The command lines are ones that ansible-core 2.19 to 2.22 were seen to use.
func TestParseSSH(t *testing.T) {
	t.Setenv("TERM", "xterm")
	common := []string{"-C", "-o", "ControlMaster=auto", "-o", "ControlPersist=60s", "-o", "KbdInteractiveAuthentication=no",
		"-o", "PreferredAuthentications=gssapi-with-mic,gssapi-keyex,hostbased,publickey", "-o", "PasswordAuthentication=no"}
	with := func(more ...string) []string { return append(append([]string{}, common...), more...) }
	exec := func(h Hello) Hello { h.Kind, h.Term = KindExec, "xterm"; return h }
	for name, tc := range map[string]struct {
		args []string
		want sshCall
	}{
		"command": {with("-o", "ConnectTimeout=10", "-o", `ControlPath="/x/cp/1"`, "web-01", "/bin/sh -c 'echo ~'"),
			sshCall{hello: exec(Hello{Host: "web-01", Command: "/bin/sh -c 'echo ~'", ConnectSeconds: 10})}},
		"with a terminal and a user": {with("-o", `User="bob"`, "-o", "Port=2200", "-tt", "10.0.0.9", "/bin/sh -c 'id && sleep 0'"),
			sshCall{hello: exec(Hello{Host: "10.0.0.9", Command: "/bin/sh -c 'id && sleep 0'", User: "bob", PTY: true})}},
		"more words are one command": {[]string{"-l", "a", "b@h", "echo", "x  y"},
			sshCall{hello: exec(Hello{Host: "h", Command: "echo x  y", User: "a"})}},
		"options after the host": {[]string{"u@h", "-T", "-n", "true"},
			sshCall{hello: exec(Hello{Host: "h", Command: "true", User: "u"}), noInput: true}},
		"options of the command": {[]string{"h", "ls", "-la", "-tt"}, sshCall{hello: exec(Hello{Host: "h", Command: "ls -la -tt"})}},
		"after --":               {[]string{"-tt", "--", "h", "-x"}, sshCall{hello: exec(Hello{Host: "h", Command: "-x", PTY: true})}},
		"joined values":          {[]string{"-p22", "-oUser=x", "-vvvtt", "h", "true"}, sshCall{hello: exec(Hello{Host: "h", Command: "true", User: "x", PTY: true})}},
		"url and IPv6":           {[]string{"ssh://me@[fe80::1]:22", "true"}, sshCall{hello: exec(Hello{Host: "fe80::1", Command: "true", User: "me"})}},
		"check":                  {with("-O", "check", "web-01"), sshCall{hello: exec(Hello{Host: "web-01"}), control: "check"}},
		"stop":                   {with("-O", "stop", "web-01"), sshCall{hello: exec(Hello{Host: "web-01"}), control: "stop"}},
	} {
		got, err := parseSSH(tc.args)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, %v\nwant %+v", name, got, err, tc.want)
		}
	}
	for _, args := range [][]string{{"-L", "1:h:1", "h"}, {"-o"}, {"-Z", "h"}, {"-N", "h"}} {
		if _, err := parseSSH(args); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

// Without a run there is nothing the program could do, and a probe for
// ControlPersist support must not look like an ssh without it.
func TestSSHWithoutARun(t *testing.T) {
	t.Setenv(SocketEnv, "")
	t.Setenv(TicketEnv, "")
	for _, tc := range []struct {
		args []string
		code int
		says string
	}{
		{[]string{"web-01", "true"}, 255, "fleet ansible run"},
		{[]string{"-o", "ControlPersist"}, 255, "no server"},
		{[]string{"-O", "check", "web-01"}, 255, "no shared connection"},
		{[]string{"-O", "stop", "web-01"}, 0, ""},
		{[]string{"web-01"}, 255, "fleet ssh"},
	} {
		var out, errOut bytes.Buffer
		code := ssh(tc.args, strings.NewReader(""), &out, &errOut)
		if code != tc.code || out.Len() != 0 || !strings.Contains(errOut.String(), tc.says) {
			t.Errorf("%v: exit %d, %q, %q", tc.args, code, out.String(), errOut.String())
		}
		for _, bad := range []string{"Bad configuration option", "Usage:", "Host key verification failed"} {
			if strings.Contains(errOut.String(), bad) {
				t.Errorf("%v: %q means something to Ansible", tc.args, bad)
			}
		}
	}
	if code, ok := Main([]string{"/usr/bin/fleet", "status"}); ok || code != 0 {
		t.Error("the fleet command itself was taken for an entry point")
	}
}
