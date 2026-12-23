// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"bytes"
	"net"
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/store"
)

// FND-0300: recover refuses a backend it does not know instead of passing.
func TestRecoverRefusesAnUnknownBackend(t *testing.T) {
	configDir := initConfigDir(t)
	var out bytes.Buffer
	err := Recover(RecoverOptions{FromDir: configDir, TargetConfigDir: configDir, DBBackend: "postgress"}, &out)
	if err == nil || !strings.Contains(err.Error(), `unknown database backend "postgress"`) || strings.Contains(out.String(), "passed") {
		t.Fatalf("Recover() error = %v\n%s", err, out.String())
	}
}

// FND-0300: recover connects to a database server, and its report never shows
// the password.
func TestRecoverChecksTheDatabaseConnection(t *testing.T) {
	configDir := initConfigDir(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := listener.Addr().String()
	_ = listener.Close() // nothing listens there now
	for backend, dsn := range map[string]string{
		"postgres": "postgres://fleet:s3cret@" + closed + "/fleet?sslmode=disable&connect_timeout=2",
		"mysql":    "fleet:s3cret@tcp(" + closed + ")/fleet?timeout=2s",
		"mariadb":  "fleet:s3cret@tcp(" + closed + ")/fleet?timeout=2s",
	} {
		var out bytes.Buffer
		err := Recover(RecoverOptions{FromDir: configDir, TargetConfigDir: configDir, DBBackend: backend, DBDSN: dsn}, &out)
		if err == nil || !strings.Contains(err.Error(), "could not be reached") {
			t.Fatalf("%s: Recover() error = %v, want the failed connection\n%s", backend, err, out.String())
		}
		if strings.Contains(err.Error(), "s3cret") || strings.Contains(out.String(), "s3cret") {
			t.Fatalf("%s: the password is shown: %v\n%s", backend, err, out.String())
		}
	}
	if cfg, err := LoadConfig(ConfigPath(configDir)); err != nil || cfg.Database.Backend != store.BackendSQLite {
		t.Fatalf("recover changed config.toml: %q, %v", cfg.Database.Backend, err)
	}
}

// FND-0298: passwords given as URL parameters are redacted too.
func TestRedactDSNParameters(t *testing.T) {
	for _, dsn := range []string{
		"postgres://db.example/fleet?user=fleet&password=s3cret",
		"postgres://fleet@db.example/fleet?sslpassword=s3cret&sslmode=require",
		"host=db user=fleet sslpassword=s3cret",
		"postgres://fleet:s3cret@db.example:bad port/fleet?password=s3cret",
	} {
		got := redactDSN(dsn)
		if strings.Contains(got, "s3cret") || !strings.Contains(got, redactedSecret) {
			t.Errorf("redactDSN(%q) = %q", dsn, got)
		}
		if redactDSN(got) != got {
			t.Errorf("redactDSN is not stable on %q", got)
		}
	}
	for _, dsn := range []string{"postgres://fleet@db.example/fleet?b=2&a=1", "postgres://db.example/fleet"} {
		if got := redactDSN(dsn); got != dsn {
			t.Errorf("redactDSN(%q) = %q, want it unchanged", dsn, got)
		}
	}
}
