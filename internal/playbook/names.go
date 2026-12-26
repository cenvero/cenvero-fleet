// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package playbook

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The names a playbook can use besides its inputs.
const (
	nameServer  = "server"
	nameAddress = "server_address"
	tagPrefix   = "tag_"
)

var (
	inputPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	// placeholder is {{name}}. What looks different ({{.Names}} of docker,
	// {{ a | b }} of other templates) is none of Fleet's.
	placeholder = regexp.MustCompile(`\{\{\s*(tag_[A-Za-z0-9_.-]+|[A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
)

// The variables that change how programs run, so no input may have their name:
// inputs are environment variables of the commands. Windows and zsh do not
// tell PATH from path.
var (
	refusedAnyCase = []string{
		"path", "pathext", "comspec", "systemroot", "systemdrive", "windir", "psmodulepath", "prompt", "temp", "tmp",
		"userprofile", "username", "userdomain", "appdata", "localappdata", "programfiles", "programdata", "homedrive", "homepath",
		"home", "ifs", "env", "bash_env", "zdotdir", "fpath", "cdpath", "manpath", "module_path",
		"http_proxy", "https_proxy", "ftp_proxy", "all_proxy", "no_proxy",
	}
	refusedNames = []string{
		"SHELL", "USER", "LOGNAME", "PWD", "OLDPWD", "TMPDIR", "LANG", "LANGUAGE", "TERM", "TZ", "TZDIR", "MAIL", "EDITOR", "VISUAL", "PAGER", "BROWSER",
		"SHELLOPTS", "BASHOPTS", "GLOBIGNORE", "FIGNORE", "PS0", "PS1", "PS2", "PS3", "PS4", "PROMPT_COMMAND", "HISTFILE", "INPUTRC", "OPTIND", "OPTARG", "UID", "EUID", "GID", "PPID", "_",
		"HOSTALIASES", "RES_OPTIONS", "LOCPATH", "NLSPATH", "LOCALDOMAIN", "CLASSPATH", "WGETRC", "SSLKEYLOGFILE", "MAKEFLAGS", "TAR_OPTIONS", "GZIP", "LESSOPEN", "LESSCLOSE", "DISPLAY",
	}
	refusedPrefixes = []string{
		"LD_", "DYLD_", "BASH_", "LC_", "GCONV_", "GLIBC_", "MALLOC_", "SUDO_", "SSH_", "FLEET_", "APT_", "DPKG_", "DEB_", "DEBIAN_", "DEBCONF_", "UCF_", "RPM_", "SYSTEMD_", "SYSTEMCTL_",
		"GIT_", "PYTHON", "PERL", "RUBY", "GEM_", "NODE_", "NPM_", "JAVA_", "JDK_", "_JAVA", "CURL_", "OPENSSL_", "SSL_", "KRB5", "XDG_", "DBUS_", "COR_", "COMPLUS_", "DOTNET_",
	}
)

// badInputName says why an input cannot have a name, or "".
func badInputName(name string) string {
	switch {
	case !inputPattern.MatchString(name):
		return fmt.Sprintf("%q cannot be the name of an input; use letters, digits and _, and no digit first", name)
	case name == nameServer, name == nameAddress, strings.HasPrefix(name, tagPrefix):
		return fmt.Sprintf("%q is a name Fleet fills in itself; give the input another one", name)
	case slices.Contains(refusedAnyCase, strings.ToLower(name)), slices.Contains(refusedNames, name),
		slices.ContainsFunc(refusedPrefixes, func(p string) bool { return strings.HasPrefix(name, p) }):
		return fmt.Sprintf("%q changes how programs on the server run, so it cannot be the name of an input", name)
	}
	return ""
}

func (pb Playbook) input(name string) (Input, bool) {
	i := slices.IndexFunc(pb.Inputs, func(in Input) bool { return in.Name == name })
	if i < 0 {
		return Input{}, false
	}
	return pb.Inputs[i], true
}

// checkNames checks the {{names}} in a text. Only the content of a file may
// have secrets, and it may have other things in such brackets.
func (pb Playbook) checkNames(text string, file bool) error {
	for _, m := range placeholder.FindAllStringSubmatch(text, -1) {
		name := m[1]
		if name == nameServer || name == nameAddress || strings.HasPrefix(name, tagPrefix) {
			continue
		}
		in, ok := pb.input(name)
		if !ok {
			return fmt.Errorf("there is no input %q", name)
		}
		if in.Secret != "" && !file {
			return fmt.Errorf("%q is a secret, which can only be used in commands and in the content of files", name)
		}
	}
	if !file && strings.Contains(placeholder.ReplaceAllString(text, ""), "{{") {
		return fmt.Errorf("%q has {{ without the name of an input behind it", text)
	}
	return nil
}

// fill puts values in place of the {{names}} in a text. missing is the first
// one there is no value for.
func fill(text string, values map[string]string) (filled, missing string) {
	filled = placeholder.ReplaceAllStringFunc(text, func(match string) string {
		name := placeholder.FindStringSubmatch(match)[1]
		value, ok := values[name]
		if !ok {
			if missing == "" {
				missing = name
			}
			return match
		}
		return value
	})
	return filled, missing
}

// show makes a text of the file readable before a run: a name is replaced by
// what the input will most likely be.
func (pb Playbook) show(text string) string {
	return placeholder.ReplaceAllStringFunc(text, func(match string) string {
		name := placeholder.FindStringSubmatch(match)[1]
		switch in, ok := pb.input(name); {
		case ok && in.Default != "" && in.Secret == "":
			return in.Default
		case ok:
			return "‹" + in.Label + "›"
		case name == nameServer:
			return "‹server›"
		case name == nameAddress:
			return "‹address of the server›"
		}
		return "‹" + name + "›"
	})
}

// Summary says in one short sentence what a step of the playbook does.
func (pb Playbook) Summary(i int) string { return shortName(pb.Steps[i].summary(pb.show)) }
