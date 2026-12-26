// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fwShell runs the commands fleet generates through a real /bin/sh against
// fake iptables, ip6tables and nft that keep their state in files. PATH holds
// only the fakes and symlinks to a few plain tools, so no real firewall tool
// can ever run.
type fwShell struct {
	t     *testing.T
	bin   string
	state string
}

// fakeIptables emulates what fleet uses of iptables/ip6tables on a state file
// of `-P`/`-A` lines: -S/--list-rules, -P, -C, -I, -D, with -w accepted.
// <state>.lockfail holds how many more calls fail as if the xtables lock were
// held.
const fakeIptables = `#!/bin/sh
st="$FAKE_STATE/${0##*/}"
[ -f "$st" ] || printf '%s\n' '-P INPUT ACCEPT' > "$st"
printf '%s\n' "$*" >> "$st.log"
if [ -f "$st.lockfail" ]; then
	n=$(cat "$st.lockfail")
	if [ "$n" -gt 0 ]; then
		printf '%s\n' $((n-1)) > "$st.lockfail"
		echo 'Another app is currently holding the xtables lock.' >&2
		exit 4
	fi
fi
[ "$1" = -w ] && shift
op=$1; shift
case "$op" in
-S|--list-rules) cat "$st" ;;
-P) grep -v "^-P $1 " "$st" > "$st.tmp"; { printf '%s\n' "-P $1 $2"; cat "$st.tmp"; } > "$st" ;;
-C) chain=$1; shift; grep -qxF -- "-A $chain $*" "$st" ;;
-I) chain=$1; shift; [ "$1" = 1 ] && shift
	{ grep '^-P ' "$st"; printf '%s\n' "-A $chain $*"; grep '^-A ' "$st"; } > "$st.tmp"; mv "$st.tmp" "$st" ;;
-D) chain=$1; shift
	awk -v r="-A $chain $*" '!done && $0 == r { done = 1; next } { print } END { exit !done }' "$st" > "$st.tmp"; rc=$?
	mv "$st.tmp" "$st"; exit $rc ;;
*) echo "fake iptables: unsupported $op" >&2; exit 2 ;;
esac
`

// fakeNft serves `nft list` from <state>/nft.chain (an `nft -a` listing; the
// handles are dropped without -a) and logs every call to <state>/nft.log.
const fakeNft = `#!/bin/sh
st="$FAKE_STATE/nft"
printf '%s\n' "$*" >> "$st.log"
case "$*" in
"list ruleset"|"list chain inet fleet input") sed 's/ # handle [0-9]*$//' "$st.chain" 2>/dev/null ;;
"-a list chain inet fleet input") cat "$st.chain" 2>/dev/null ;;
esac
exit 0
`

func newFwShell(t *testing.T) *fwShell {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a Unix /bin/sh")
	}
	h := &fwShell{t: t, bin: t.TempDir(), state: t.TempDir()}
	for _, tool := range []string{"awk", "cat", "grep", "mv", "sed", "sh"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not found: %v", tool, err)
		}
		if err := os.Symlink(path, filepath.Join(h.bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{
		"iptables":  fakeIptables,
		"ip6tables": fakeIptables,
		"nft":       fakeNft,
		// Records the argv it would run (/bin/sh -c <undo>): its last argument.
		"systemd-run": "#!/bin/sh\nfor a; do last=$a; done\nprintf '%s' \"$last\" > \"$FAKE_STATE/systemd-run.cmd\"\n",
		// Records `sh -c <sleep; undo> <id>` one argument per file.
		"setsid": "#!/bin/sh\nn=0\nfor a; do n=$((n+1)); printf '%s' \"$a\" > \"$FAKE_STATE/setsid.arg$n\"; done\nprintf '%s' \"$n\" > \"$FAKE_STATE/setsid.argc\"\n",
		// Lists <state>/ss as the connections to the agent port, if any.
		"ss":     "#!/bin/sh\ncat \"$FAKE_STATE/ss\" 2>/dev/null\n",
		"sleep":  "#!/bin/sh\nexit 0\n",
		"logger": "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$FAKE_STATE/logger.log\"\n",
	} {
		if err := os.WriteFile(filepath.Join(h.bin, name), []byte(script), 0o700); err != nil { // #nosec G306 -- test fake must be executable
			t.Fatal(err)
		}
	}
	return h
}

// exec is a FirewallExec.
func (h *fwShell) exec(command string) (string, int, error) {
	c := exec.Command("/bin/sh", "-c", command) // #nosec G204 -- the command under test, run against fakes
	c.Env = []string{"PATH=" + h.bin, "FAKE_STATE=" + h.state}
	out, err := c.CombinedOutput()
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		return string(out), exitErr.ExitCode(), nil
	case err != nil:
		h.t.Fatalf("run %q: %v", command, err)
	}
	return string(out), 0, nil
}

// fire runs an undo the way the timer would.
func (h *fwShell) fire(undo string) (string, int) {
	h.t.Helper()
	out, code, _ := h.exec(undo)
	return out, code
}

func (h *fwShell) write(name, content string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.state, name), []byte(content), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fwShell) read(name string) string {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.state, name))
	if err != nil && !os.IsNotExist(err) {
		h.t.Fatal(err)
	}
	return string(b)
}

const fwShellInitial = "-P INPUT ACCEPT\n-A INPUT -p tcp -m tcp --dport 2222 -j ACCEPT\n"

func newIptablesShellHost(t *testing.T) (*fwShell, *FirewallEngine) {
	h := newFwShell(t)
	h.write("iptables", fwShellInitial)
	h.write("ip6tables", fwShellInitial)
	return h, &FirewallEngine{AgentPort: 2222, Server: "web", Exec: h.exec}
}

func enableIptables(t *testing.T, eng *FirewallEngine, label string) EnableSafeResult {
	t.Helper()
	res, err := eng.EnableSafe(FirewallBackendIptables, false, 60)
	if err != nil {
		t.Fatalf("%s: EnableSafe: %v", label, err)
	}
	if !res.UndoScheduled {
		t.Fatalf("%s: the self-revert was not armed: %+v", label, res)
	}
	return res
}

// A host must never be left dropping without its established/related accept.
func requireNotDroppingBlind(t *testing.T, label, state string) {
	t.Helper()
	if strings.Contains(state, "-P INPUT DROP") && !strings.Contains(state, "--ctstate ESTABLISHED,RELATED") {
		t.Errorf("%s: INPUT drops with no established/related accept left:\n%s", label, state)
	}
}

// FND-0408: the first enable is kept (its timer cancelled). A second enable on
// that host must arm an undo that leaves the first run's accepts and policy in
// place, and must not stack duplicate accepts.
func TestEnableSafeIptablesRerunUndoKeepsTheKeptRunsAccepts(t *testing.T) {
	h, eng := newIptablesShellHost(t)
	enableIptables(t, eng, "run 1") // kept: its timer is cancelled, so its undo never runs
	kept4, kept6 := h.read("iptables"), h.read("ip6tables")
	if !strings.Contains(kept4, "-P INPUT DROP") || !strings.Contains(kept4, "--ctstate ESTABLISHED,RELATED") || !strings.Contains(kept4, "-i lo") {
		t.Fatalf("run 1 did not enable the firewall:\n%s", kept4)
	}

	run2 := enableIptables(t, eng, "run 2")
	if got := h.read("iptables"); got != kept4 {
		t.Errorf("run 2 changed an already enabled host (duplicate accepts?):\nbefore:\n%s\nafter:\n%s", kept4, got)
	}
	if out, code := h.fire(run2.UndoCmd); code != 0 {
		t.Fatalf("run 2's undo failed (exit %d): %s", code, out)
	}
	if got := h.read("iptables"); got != kept4 {
		t.Errorf("run 2's undo must leave the kept firewall as it was:\nwant:\n%s\ngot:\n%s", kept4, got)
	}
	if got := h.read("ip6tables"); got != kept6 {
		t.Errorf("run 2's undo must leave the kept IPv6 firewall as it was:\nwant:\n%s\ngot:\n%s", kept6, got)
	}
	requireNotDroppingBlind(t, "after run 2's undo", h.read("iptables"))
}

// FND-0408: two overlapping runs (a retry after the first apply returned an
// error), both timers firing in order. The host must end as it began, not
// dropping with the accepts gone.
func TestEnableSafeIptablesOverlappingRunsBothRevert(t *testing.T) {
	h, eng := newIptablesShellHost(t)
	run1 := enableIptables(t, eng, "run 1")
	run2 := enableIptables(t, eng, "run 2")
	for i, undo := range []string{run1.UndoCmd, run2.UndoCmd} {
		if out, code := h.fire(undo); code != 0 {
			t.Fatalf("undo %d failed (exit %d): %s", i+1, code, out)
		}
		requireNotDroppingBlind(t, "after an undo", h.read("iptables"))
		requireNotDroppingBlind(t, "after an undo (IPv6)", h.read("ip6tables"))
	}
	if got := h.read("iptables"); got != fwShellInitial {
		t.Errorf("both timers fired, so the host must be as it began:\nwant:\n%s\ngot:\n%s", fwShellInitial, got)
	}
	if got := h.read("ip6tables"); got != fwShellInitial {
		t.Errorf("both timers fired, so IPv6 must be as it began:\nwant:\n%s\ngot:\n%s", fwShellInitial, got)
	}
}

// A single enable whose timer fires returns the host to where it began.
func TestEnableSafeIptablesUndoRestoresACleanHost(t *testing.T) {
	h, eng := newIptablesShellHost(t)
	run := enableIptables(t, eng, "run")
	if out, code := h.fire(run.UndoCmd); code != 0 {
		t.Fatalf("undo failed (exit %d): %s", code, out)
	}
	for _, name := range []string{"iptables", "ip6tables"} {
		if got := h.read(name); got != fwShellInitial {
			t.Errorf("%s after the undo:\nwant:\n%s\ngot:\n%s", name, fwShellInitial, got)
		}
	}
}

// The timer runs the undo after a round of shell quoting, as the argv of
// systemd-run (`/bin/sh -c <undo>`) or of setsid (`sh -c 'sleep N; <undo>'
// <id>`). Run exactly what each received.
func TestEnableSafeIptablesUndoRunsAsTheTimerRunsIt(t *testing.T) {
	h, eng := newIptablesShellHost(t)
	run := enableIptables(t, eng, "systemd-run path")
	argv := h.read("systemd-run.cmd")
	if argv != systemdLiteral(run.UndoCmd) {
		t.Fatalf("systemd-run got a different undo:\nwant %q\ngot  %q", systemdLiteral(run.UndoCmd), argv)
	}
	// systemd makes $ of $$ before it starts the shell.
	if out, code := h.fire(strings.ReplaceAll(argv, "$$", "$")); code != 0 {
		t.Fatalf("the undo systemd-run received failed (exit %d): %s", code, out)
	}
	for _, name := range []string{"iptables", "ip6tables"} {
		if got := h.read(name); got != fwShellInitial {
			t.Errorf("systemd-run path, %s after the undo:\n%s", name, got)
		}
	}

	if err := os.Remove(filepath.Join(h.bin, "systemd-run")); err != nil {
		t.Fatal(err)
	}
	run = enableIptables(t, eng, "setsid path")
	if run.RevertMethod != RevertMethodSetsid {
		t.Fatalf("want the setsid path; got %q", run.RevertMethod)
	}
	var args []string
	for i := 0; i < 250 && len(args) == 0; i++ { // setsid runs in the background
		if n := h.read("setsid.argc"); n == "4" {
			for j := 1; j <= 4; j++ {
				args = append(args, h.read(fmt.Sprintf("setsid.arg%d", j)))
			}
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if len(args) != 4 || args[0] != "sh" || args[1] != "-c" || args[3] != run.RevertID {
		t.Fatalf("setsid argv = %q", args)
	}
	c := exec.Command("/bin/sh", "-c", args[2], args[3]) // #nosec G204 -- the command under test, run against fakes
	c.Env = []string{"PATH=" + h.bin, "FAKE_STATE=" + h.state}
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("the undo setsid received failed: %v: %s", err, out)
	}
	for _, name := range []string{"iptables", "ip6tables"} {
		if got := h.read(name); got != fwShellInitial {
			t.Errorf("setsid path, %s after the undo:\n%s", name, got)
		}
	}
}

// FND-0416: while another process holds the xtables lock the undo retries
// until it can restore the policy; when it never can, it says so (stderr and
// syslog) and exits non-zero instead of ending in `true`.
func TestEnableSafeIptablesUndoRetriesAndReportsLockFailures(t *testing.T) {
	h, eng := newIptablesShellHost(t)
	run := enableIptables(t, eng, "run")

	h.write("iptables.lockfail", "3")
	if out, code := h.fire(run.UndoCmd); code != 0 {
		t.Fatalf("the undo must get through a briefly held lock (exit %d): %s", code, out)
	}
	if got := h.read("iptables"); got != fwShellInitial {
		t.Errorf("after the lock was released the undo must restore the host:\nwant:\n%s\ngot:\n%s", fwShellInitial, got)
	}

	run = enableIptables(t, eng, "run again")
	h.write("iptables.lockfail", "1000")
	out, code := h.fire(run.UndoCmd)
	if code == 0 {
		t.Errorf("an undo that could not restore the policy must exit non-zero; output: %s", out)
	}
	if !strings.Contains(out, "could not set the iptables INPUT policy") || !strings.Contains(h.read("logger.log"), "could not set the iptables INPUT policy") {
		t.Errorf("the failure must be reported on stderr and to syslog; output %q, logger %q", out, h.read("logger.log"))
	}
}

// FND-0414: on a host with ip6tables, enable sets the IPv6 policy too, after
// accepting loopback, established/related and ICMPv6 there.
func TestEnableSafeIptablesAlsoFiltersIPv6(t *testing.T) {
	h, eng := newIptablesShellHost(t)
	res := enableIptables(t, eng, "enable")
	v6 := h.read("ip6tables")
	for _, want := range []string{"-P INPUT DROP", "-A INPUT -i lo ", "--ctstate ESTABLISHED,RELATED", "-A INPUT -p ipv6-icmp "} {
		if !strings.Contains(v6, want) {
			t.Errorf("ip6tables after enable is missing %q:\n%s", want, v6)
		}
	}
	if res.IPv6Unfiltered != "" {
		t.Errorf("IPv6 was filtered, yet the result says %q", res.IPv6Unfiltered)
	}
}

// FND-0414: enabling also drops IPv6, so the agent port must be allowed in
// ip6tables too. The gate refuses until it is, and the command it names
// (`fleet fw allow`) allows it in both families.
func TestEnableSafeIptablesGateNeedsTheAgentPortInIPv6(t *testing.T) {
	h, eng := newIptablesShellHost(t)
	h.write("ip6tables", "-P INPUT ACCEPT\n")
	_, err := eng.EnableSafe(FirewallBackendIptables, false, 60)
	var refusal *AgentLockoutError
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "ip6tables") || !strings.Contains(err.Error(), "fleet fw allow web 2222/tcp") {
		t.Fatalf("want a refusal naming ip6tables and `fleet fw allow web 2222/tcp`; got %v", err)
	}
	if got := h.read("ip6tables"); got != "-P INPUT ACCEPT\n" {
		t.Fatalf("a refused enable changed ip6tables:\n%s", got)
	}
	if _, err := eng.AllowPort(FirewallBackendIptables, PortSpec{Port: 2222, Proto: ProtoTCP}); err != nil {
		t.Fatalf("AllowPort: %v", err)
	}
	if !strings.Contains(h.read("ip6tables"), "-A INPUT -p tcp --dport 2222 -j ACCEPT") {
		t.Fatalf("fw allow must allow the port in ip6tables too:\n%s", h.read("ip6tables"))
	}
	enableIptables(t, eng, "enable after fw allow")
}

// The controller's connection is IPv4 and allowed only from its address. The
// IPv6 drop cannot touch it, so the gate must not demand an IPv6 allow, which
// only an unrestricted one could satisfy; the narrow IPv4 allow stays narrow.
// Over IPv6 the IPv6 allow is required.
func TestEnableSafeIptablesIPv6GateFollowsTheControllersConnection(t *testing.T) {
	const narrow = "-P INPUT ACCEPT\n-A INPUT -s 203.0.113.7/32 -p tcp -m tcp --dport 2222 -j ACCEPT\n"
	h, eng := newIptablesShellHost(t)
	h.write("iptables", narrow)
	h.write("ip6tables", "-P INPUT ACCEPT\n")
	h.write("ss", "ESTAB 0 0 10.0.0.5:2222 203.0.113.7:51234\n")
	res := enableIptables(t, eng, "IPv4 controller")
	if !res.AgentPortConfirmed || res.AgentAllowCmd != "" {
		t.Errorf("the narrow allow covers the controller and must not be widened: %+v", res)
	}
	if v4 := h.read("iptables"); strings.Contains(v4, "-A INPUT -p tcp --dport 2222 -j ACCEPT") {
		t.Errorf("the IPv4 allow was widened:\n%s", v4)
	}
	if v6 := h.read("ip6tables"); !strings.Contains(v6, "-P INPUT DROP") {
		t.Errorf("IPv6 must still be filtered:\n%s", v6)
	}

	h, eng = newIptablesShellHost(t)
	h.write("ip6tables", "-P INPUT ACCEPT\n")
	h.write("ss", "ESTAB 0 0 [2001:db8::5]:2222 [2001:db8::7]:51234\n")
	if _, err := eng.EnableSafe(FirewallBackendIptables, false, 60); err == nil || !strings.Contains(err.Error(), "ip6tables") {
		t.Errorf("over IPv6 the agent port must be allowed in ip6tables; got %v", err)
	}
}

// fw status reads active/default-drop from the iptables listing, not from the
// ip6tables section after it.
func TestStatusIptablesIgnoresTheIPv6Section(t *testing.T) {
	host := (&guardHost{}).on("command -v 'ufw'", "no").on("command -v 'firewall-cmd'", "no").on("command -v 'nft'", "no").
		on("command -v 'iptables'", "yes").
		on("iptables -S", "-P INPUT ACCEPT\n-A INPUT -p tcp -m tcp --dport 2222 -j ACCEPT\n#fleet-guard:ip6tables\n-P INPUT DROP\n")
	report, err := (&FirewallEngine{AgentPort: 2222, Exec: host.exec}).Status()
	if err != nil {
		t.Fatal(err)
	}
	if report.DefaultDrop {
		t.Errorf("IPv4 accepts by default; the IPv6 policy must not make it read as default-drop: %+v", report)
	}
}

// A host without ip6tables: IPv4 only, and the result says IPv6 is unfiltered.
func TestEnableSafeIptablesWithoutIp6tables(t *testing.T) {
	h, eng := newIptablesShellHost(t)
	if err := os.Remove(filepath.Join(h.bin, "ip6tables")); err != nil {
		t.Fatal(err)
	}
	res := enableIptables(t, eng, "enable")
	if res.IPv6Unfiltered == "" || strings.Contains(res.EnableCmd, "ip6tables") {
		t.Errorf("without ip6tables enable must leave IPv6 alone and say so; IPv6Unfiltered=%q", res.IPv6Unfiltered)
	}
	if out, code := h.fire(res.UndoCmd); code != 0 || h.read("iptables") != fwShellInitial {
		t.Errorf("undo: exit %d, output %q, iptables:\n%s", code, out, h.read("iptables"))
	}
}

const nftChainHeader = "table inet fleet { # handle 1\n\tchain input { # handle 2\n\t\ttype filter hook input priority filter; policy %s;\n"

func nftListing(policy string, rules ...string) string {
	return strings.Replace(nftChainHeader, "%s", policy, 1) + "\t\t" + strings.Join(rules, "\n\t\t") + "\n\t}\n}\n"
}

// FND-0415: the nft "already present" check matches the whole rule, not text
// inside a narrower one, and not a rule an earlier drop shadows.
func TestNftEnsureRuleMatchesTheWholeRule(t *testing.T) {
	allow, err := allowPortCommand(FirewallBackendNftables, PortSpec{Port: 2222, Proto: ProtoTCP})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		rules  []string
		insert bool
	}{
		{"restricted to a source", []string{"ip saddr 10.0.0.0/8 tcp dport 2222 accept # handle 3"}, true},
		{"restricted to an interface", []string{`iifname "wg0" tcp dport 2222 accept # handle 3`}, true},
		{"another port", []string{"tcp dport 22222 accept # handle 3"}, true},
		{"shadowed by a drop", []string{"ip saddr 0.0.0.0/0 drop # handle 4", "tcp dport 2222 accept # handle 3"}, true},
		{"shadowed by a bare drop", []string{"drop # handle 4", "tcp dport 2222 accept # handle 3"}, true},
		{"shadowed by a bare reject", []string{"reject with icmpx type admin-prohibited # handle 4", "tcp dport 2222 accept # handle 3"}, true},
		{"present", []string{"tcp dport 2222 accept # handle 3"}, false},
		{"present with a comment", []string{`tcp dport 2222 accept comment "web" # handle 3`}, false},
		{"present after other accepts", []string{"tcp dport 443 accept # handle 5", "tcp dport 2222 accept # handle 3"}, false},
	} {
		h := newFwShell(t)
		h.write("nft.chain", nftListing("accept", tc.rules...))
		if out, code, _ := h.exec(allow); code != 0 {
			t.Fatalf("%s: allow failed (exit %d): %s", tc.name, code, out)
		}
		inserted := strings.Contains(h.read("nft.log"), "insert rule inet fleet input tcp dport 2222 accept")
		if inserted != tc.insert {
			t.Errorf("%s: inserted=%t, want %t; nft calls:\n%s", tc.name, inserted, tc.insert, h.read("nft.log"))
		}
	}

	// enable: an established accept restricted to one interface does not
	// keep a reverse agent's replies on other interfaces.
	h := newFwShell(t)
	h.write("nft.chain", nftListing("accept", `iifname "eth0" ct state established,related accept # handle 3`, `iif "lo" accept # handle 4`, "tcp dport 2222 accept # handle 5"))
	res, err := (&FirewallEngine{AgentPort: 2222, Exec: h.exec}).EnableSafe(FirewallBackendNftables, false, 60)
	if err != nil {
		t.Fatalf("EnableSafe: %v", err)
	}
	log := h.read("nft.log")
	if !strings.Contains(log, "insert rule inet fleet input ct state established,related accept comment") {
		t.Errorf("enable must add the unrestricted established accept; nft calls:\n%s", log)
	}
	if strings.Contains(log, "insert rule inet fleet input iif lo accept") {
		t.Errorf("enable must not duplicate the loopback accept already there; nft calls:\n%s", log)
	}
	if !strings.Contains(res.EnableCmd, "policy drop") {
		t.Errorf("enable command: %s", res.EnableCmd)
	}
}

// FND-0408 (nft): a host an earlier enable left enabled (here an older fleet,
// whose rules carry the bare tag). The new run adds nothing, and its undo
// deletes nothing and leaves the drop policy.
func TestEnableSafeNftRerunUndoKeepsTheKeptRunsAccepts(t *testing.T) {
	h := newFwShell(t)
	h.write("nft.chain", nftListing("drop",
		`ct state established,related accept comment "fleet-fw-safe" # handle 4`,
		`iif "lo" accept comment "fleet-fw-safe" # handle 5`,
		"tcp dport 2222 accept # handle 3"))
	res, err := (&FirewallEngine{AgentPort: 2222, Exec: h.exec}).EnableSafe(FirewallBackendNftables, false, 60)
	if err != nil {
		t.Fatalf("EnableSafe: %v", err)
	}
	if log := h.read("nft.log"); strings.Contains(log, "insert rule") {
		t.Errorf("the accepts are there already; enable must not add more:\n%s", log)
	}
	h.write("nft.log", "")
	if out, code := h.fire(res.UndoCmd); code != 0 {
		t.Fatalf("undo failed (exit %d): %s", code, out)
	}
	if log := h.read("nft.log"); strings.Contains(log, "delete rule") || strings.Contains(log, "policy") {
		t.Errorf("the undo must not touch the kept firewall; nft calls:\n%s", log)
	}
}

// The nft undo deletes the rules its own run inserted, by handle, and no
// other fleet-tagged rule.
func TestEnableSafeNftUndoDeletesOnlyThisRunsRules(t *testing.T) {
	h := newFwShell(t)
	h.write("nft.chain", nftListing("accept", "tcp dport 2222 accept # handle 3"))
	res, err := (&FirewallEngine{AgentPort: 2222, Exec: h.exec}).EnableSafe(FirewallBackendNftables, false, 60)
	if err != nil {
		t.Fatalf("EnableSafe: %v", err)
	}
	tag := safeRunTag(res.RevertID)
	// What the chain holds when the timer fires: this run's accepts, an
	// older run's, and the allow.
	h.write("nft.chain", nftListing("drop",
		`ct state established,related accept comment "`+tag+`" # handle 9`,
		`iif "lo" accept comment "`+tag+`" # handle 8`,
		`ct state established,related accept comment "fleet-fw-safe" # handle 4`,
		`iif "lo" accept comment "fleet-fw-safe-1-2-3" # handle 5`,
		"tcp dport 2222 accept # handle 3"))
	h.write("nft.log", "")
	if out, code := h.fire(res.UndoCmd); code != 0 {
		t.Fatalf("undo failed (exit %d): %s", code, out)
	}
	log := h.read("nft.log")
	for _, want := range []string{"chain inet fleet input { policy accept ; }", "delete rule inet fleet input handle 9", "delete rule inet fleet input handle 8"} {
		if !strings.Contains(log, want) {
			t.Errorf("undo must run %q; nft calls:\n%s", want, log)
		}
	}
	for _, handle := range []string{"4", "5", "3"} {
		if strings.Contains(log, "handle "+handle+"\n") {
			t.Errorf("undo deleted handle %s, which this run did not add; nft calls:\n%s", handle, log)
		}
	}
}

// FND-0412: an --undo-after shorter than the minimum is refused before
// anything runs on the host.
func TestEnableSafeRefusesATooShortUndoDelay(t *testing.T) {
	for _, secs := range []int{1, 2, MinUndoDelaySecs - 1} {
		host := (&guardHost{}).on("iptables -S", "-P INPUT ACCEPT\n-A INPUT -p tcp -m tcp --dport 2222 -j ACCEPT\n").on("systemd-run", armedSystemd)
		_, err := (&FirewallEngine{AgentPort: 2222, Exec: host.exec}).EnableSafe(FirewallBackendIptables, false, secs)
		if err == nil || !strings.Contains(err.Error(), "at least") {
			t.Errorf("undo-after %d: want a refusal naming the minimum; got %v", secs, err)
		}
		if len(host.calls) != 0 {
			t.Errorf("undo-after %d: nothing may run; calls=%q", secs, host.calls)
		}
	}
	host := (&guardHost{}).on("iptables -S", "-P INPUT ACCEPT\n-A INPUT -p tcp -m tcp --dport 2222 -j ACCEPT\n").on("systemd-run", armedSystemd)
	res, err := (&FirewallEngine{AgentPort: 2222, Exec: host.exec}).EnableSafe(FirewallBackendIptables, false, MinUndoDelaySecs)
	if err != nil || res.UndoDelaySecs != MinUndoDelaySecs {
		t.Errorf("undo-after %d must be accepted; got %v (%+v)", MinUndoDelaySecs, err, res)
	}
}

// FND-0417: when arming was sent but not confirmed (the reply was lost, or
// the output cut), the host may have armed the timer anyway, so the result
// still names it and how to cancel it on either path.
func TestEnableSafeKeepsTheRevertIDWhenArmingIsUnconfirmed(t *testing.T) {
	const dump = "-P INPUT ACCEPT\n-A INPUT -p tcp -m tcp --dport 2222 -j ACCEPT\n"
	for _, tc := range []struct {
		name  string
		arm   guardAnswer
		force bool
	}{
		{"lost reply", guardAnswer{contains: "systemd-run", err: errors.New("connection reset by peer")}, false},
		{"lost reply, forced", guardAnswer{contains: "systemd-run", err: errors.New("connection reset by peer")}, true},
		{"no confirmation", guardAnswer{contains: "systemd-run", out: "fleet-fw-safe-rev"}, false},
	} {
		host := (&guardHost{}).on("iptables -S", dump)
		host.answers = append(host.answers, tc.arm)
		res, err := (&FirewallEngine{AgentPort: 2222, Exec: host.exec}).EnableSafe(FirewallBackendIptables, tc.force, 60)
		if tc.force != (err == nil) {
			t.Errorf("%s: unexpected result %v", tc.name, err)
		}
		if res.UndoScheduled {
			t.Errorf("%s: an unconfirmed timer must not be reported as armed", tc.name)
		}
		id := res.RevertID
		if !strings.HasPrefix(id, "fleet-fw-safe-revert-") {
			t.Fatalf("%s: the revert id must be kept; got %q", tc.name, id)
		}
		for _, want := range []string{"systemctl stop " + id + ".timer", `pkill -f "[f]` + id[1:] + `"`} {
			if !strings.Contains(res.CancelCmd, want) {
				t.Errorf("%s: cancel command %q must include %q", tc.name, res.CancelCmd, want)
			}
		}
	}
}
