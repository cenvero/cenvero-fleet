// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package store

import "testing"

func TestPlaintextPossible(t *testing.T) {
	env := map[string]string{}
	getenv := func(key string) string { return env[key] }
	for dsn, want := range map[string]bool{
		"postgres://u:p@db.example:5432/fleet":                             true,
		"postgresql://u:p@db.example/fleet?sslmode=prefer":                 true,
		"postgres://u:p@db.example/fleet?sslmode=disable":                  true,
		"postgres://u:p@db.example/fleet?sslmode=require":                  false,
		"postgres://u:p@db.example/fleet?sslmode=verify-full":              false,
		"postgres://u:p@127.0.0.1:5432/fleet":                              false,
		"postgres://u:p@[::1]:5432/fleet":                                  false,
		"postgres://u:p@localhost/fleet?sslmode=disable":                   false,
		"postgres://u:p@localhost,db.example/fleet":                        true,
		"postgres:///fleet?host=/var/run/postgresql":                       false,
		"host=db.example user=u password=p dbname=fleet":                   true,
		"host=db.example user=u password='a sslmode=require' dbname=fleet": true,
		"host = db.example user=u password=p sslmode = 'verify-full'":      false,
		`host=db.example password=a\ sslmode=require`:                      true,
		"host=/run/postgresql dbname=fleet":                                false,
		"dbname=fleet":                                                     false,
	} {
		if got := postgresPlaintextPossible(dsn, getenv); got != want {
			t.Errorf("postgres %q = %v, want %v", dsn, got, want)
		}
	}
	env["PGSSLMODE"], env["PGHOST"] = "verify-full", "db.example"
	if postgresPlaintextPossible("postgres://u:p@db.example/fleet", getenv) {
		t.Error("PGSSLMODE is not honoured")
	}
	delete(env, "PGSSLMODE")
	if !postgresPlaintextPossible("dbname=fleet", getenv) {
		t.Error("PGHOST is not honoured")
	}

	for dsn, want := range map[string]bool{
		"u:p@tcp(db.example:3306)/fleet":                          true,
		"u:p@tcp(db.example:3306)/fleet?parseTime=true&tls=false": true,
		"u:p@tcp(db.example:3306)/fleet?tls=preferred":            true,
		"u:p/a?tls=true@tcp(db.example:3306)/fleet":               true,
		"u:p@tcp(db.example:3306)/fleet?tls=true&parseTime=true":  false,
		"u:p@tcp(db.example:3306)/fleet?tls=skip-verify":          false,
		"u:p@tcp(127.0.0.1:3306)/fleet":                           false,
		"u:p@tcp([::1]:3306)/fleet":                               false,
		"u:p@tcp(localhost)/fleet":                                false,
		"u:p@unix(/run/mysqld/mysqld.sock)/fleet":                 false,
		"u:p@/fleet": false,
		"not a dsn":  false,
	} {
		for _, cfg := range []DatabaseConfig{
			{Backend: BackendMySQL, MySQL: SQLBackendConfig{DSN: dsn}},
			{Backend: BackendMariaDB, MariaDB: SQLBackendConfig{DSN: dsn}},
		} {
			if got := cfg.PlaintextPossible(); got != want {
				t.Errorf("%s %q = %v, want %v", cfg.Backend, dsn, got, want)
			}
		}
	}
	if DefaultDatabaseConfig("dir").PlaintextPossible() {
		t.Error("SQLite has no network connection")
	}
}
