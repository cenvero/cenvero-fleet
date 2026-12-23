// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"strings"
	"testing"
	"time"
)

func doctorDetailOf(report DoctorReport, name string) string {
	for _, c := range report.Checks {
		if c.Name == name {
			return c.Detail
		}
	}
	return ""
}

// A reboot probe that did not run, or a host that keeps no reboot marker, is
// not a host that needs no reboot.
func TestRunDoctorRebootUnknownIsNotOK(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for name, tc := range map[string]struct {
		result ExecResultLike
		want   DoctorStatus
		detail string
	}{
		"no":            {ExecResultLike{Stdout: "no\n"}, DoctorOK, ""},
		"yes":           {ExecResultLike{Stdout: "yes\n"}, DoctorWarn, "needs a reboot"},
		"no indicator":  {ExecResultLike{Stdout: "unknown\n"}, DoctorWarn, "unknown"},
		"empty":         {ExecResultLike{}, DoctorWarn, "unknown"},
		"shell failure": {ExecResultLike{ExitCode: 127, Stderr: "not found"}, DoctorWarn, "exit code 127"},
		"garbled":       {ExecResultLike{Stdout: "no\n", ExitCode: 2}, DoctorWarn, "unknown"},
	} {
		rules := healthyRules(now)
		rules[5] = doctorFakeRule{match: "reboot-required", result: tc.result}
		report := RunDoctor(DoctorProbe{Server: "s", AgentPort: 2222, Now: now}, doctorFakeExec(rules...))
		st, _ := doctorStatusOf(report, "reboot required")
		if detail := doctorDetailOf(report, "reboot required"); st != tc.want || !strings.Contains(detail, tc.detail) {
			t.Errorf("%s: %v %q, want %v containing %q", name, st, detail, tc.want, tc.detail)
		}
	}
}

// The clock check runs last. The time the checks before it took must not count
// as skew.
func TestRunDoctorClockSkewIgnoresTimeSpentOnOtherChecks(t *testing.T) {
	const slow = 1500 * time.Millisecond
	start := time.Now()
	// The remote clock is 58.5 seconds ahead, inside the 60 second limit. The
	// 1.5 seconds the first check takes would push it over.
	const remoteAhead = 58*time.Second + 500*time.Millisecond
	base := doctorFakeExec(healthyRules(start)...)
	exec := func(command string) (ExecResultLike, error) {
		switch {
		case strings.Contains(command, "fleet-doctor-ok"):
			time.Sleep(slow)
		case strings.Contains(command, "date +%s"):
			return doctorFakeExec(healthyRules(time.Now().Add(remoteAhead))...)(command)
		}
		return base(command)
	}
	report := RunDoctor(DoctorProbe{Server: "s", AgentPort: 2222, Now: start}, exec)
	if st, _ := doctorStatusOf(report, "clock skew"); st != DoctorOK {
		t.Fatalf("clock skew = %v (%s), want ok", st, doctorDetailOf(report, "clock skew"))
	}
}

func TestAnalyzeCommandSafetyPortForms(t *testing.T) {
	for command, wantWarn := range map[string]bool{
		"firewall-cmd --permanent --remove-port=2222/tcp":                                             true,
		"firewall-cmd --remove-port 2222/tcp":                                                         true,
		"firewall-cmd --remove-port=2000-3000/tcp":                                                    true,
		`firewall-cmd --add-rich-rule='rule family="ipv4" port port="2222" protocol="tcp" drop'`:      true,
		`firewall-cmd --remove-rich-rule='rule family="ipv4" port port="2222" protocol="tcp" accept'`: true,
		`firewall-cmd --remove-rich-rule='rule family="ipv4" port port="2222" protocol="tcp" drop'`:   false,
		"firewall-cmd --remove-port=8080/tcp":                                                         false,
		"firewall-cmd --remove-port=22220/tcp":                                                        false,
		"firewall-cmd --remove-port=8080/tcp --add-port=443/tcp && firewall-cmd --add-port=2222/tcp":  false,
		"ufw deny proto tcp to any port 2222":                                                         true,
		"ufw reject proto tcp from any to any port 2222":                                              true,
		"ufw insert 1 deny in on eth0 to any port 2222 proto tcp":                                     true,
		"ufw deny 2222/tcp":                                  true,
		"ufw deny 2000:3000/tcp":                             true,
		"ufw delete allow 2222/tcp":                          true,
		"ufw deny proto tcp to any port 8080":                false,
		"ufw allow 2222/tcp && ufw deny 8080/tcp":            false,
		"nft add rule inet filter input tcp dport 2222 drop": true,
		"nft add rule inet filter input tcp dport 2222 counter reject with tcp reset":                            true,
		"nft add rule inet filter input tcp dport { 22, 2222 } drop":                                             true,
		"nft add rule inet filter input tcp dport 2222 accept":                                                   false,
		"nft add rule inet filter input tcp dport 8080 drop":                                                     false,
		"nft add rule inet filter input tcp dport 2222 accept; nft add rule inet filter input tcp dport 23 drop": false,
		"iptables -A INPUT -p tcp -m multiport --dports 22,2222 -j DROP":                                         true,
		"iptables -A INPUT -p tcp --dport 2200:2300 -j REJECT":                                                   true,
		"iptables -A INPUT -p tcp --dport 2222 -j ACCEPT":                                                        false,
		"iptables -A INPUT -s 10.22.2.2 -p tcp --dport 8080 -j DROP":                                             false,
	} {
		if warnings := AnalyzeCommandSafety(command, 2222); (len(warnings) > 0) != wantWarn {
			t.Errorf("AnalyzeCommandSafety(%q) = %v, want warn=%v", command, warnings, wantWarn)
		}
	}
}
