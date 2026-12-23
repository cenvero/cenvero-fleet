// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"strings"
	"testing"

	"github.com/cenvero/fleet/internal/store"
	"github.com/cenvero/fleet/internal/update"
)

// A database on another machine whose DSN does not require TLS is pointed out,
// without showing the DSN's password.
func TestCollectNoticesWarnsAboutPlaintextDatabase(t *testing.T) {
	app := newImportTestApp(t)
	cfg := app.Config
	cfg.Updates.Policy = update.PolicyDisabled
	cfg.Runtime.ControlAddress = freeLoopbackAddress(t)
	notice := func(dsn string) (Notice, bool) {
		t.Helper()
		cfg.Database.Backend = store.BackendPostgres
		cfg.Database.Postgres.DSN = dsn
		if err := SaveConfig(ConfigPath(app.ConfigDir), cfg); err != nil {
			t.Fatal(err)
		}
		n, ok := noticeIDs(CollectNotices(app.ConfigDir))["database-tls"]
		return n, ok
	}
	n, ok := notice("postgres://fleet:s3cret@db.example:5432/fleet")
	if !ok || n.Severity != NoticeWarning || !strings.Contains(n.Detail, "sslmode=verify-full") || !strings.Contains(n.Detail, "database.postgres.dsn") {
		t.Fatalf("notice = %+v, %v", n, ok)
	}
	if strings.Contains(n.Title+n.Detail+n.Fix, "s3cret") {
		t.Fatalf("the notice shows the password: %+v", n)
	}
	for _, dsn := range []string{
		"postgres://fleet:s3cret@db.example:5432/fleet?sslmode=require",
		"postgres://fleet:s3cret@127.0.0.1:5432/fleet",
	} {
		if n, ok := notice(dsn); ok {
			t.Errorf("%s: %+v", dsn, n)
		}
	}
}
