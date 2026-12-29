// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"testing"
	"time"
)

// A server is on the list also in the moment in which another fleet process saves
// its record. (On Windows it was left out at times, and a terminal then said
// "unknown server".)
func TestAServerIsListedWhileItIsSaved(t *testing.T) {
	app := newBootstrapTestApp(t) // it has web-01
	other, err := Open(app.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	stop, failed := make(chan struct{}), make(chan error, 1)
	go func() {
		defer close(failed)
		for {
			select {
			case <-stop:
				return
			default:
			}
			record, err := other.GetServer("web-01")
			if err == nil {
				err = other.SaveServer(record)
			}
			if err != nil {
				failed <- err
				return
			}
		}
	}()
	missing, lists := 0, 0
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); lists++ {
		servers, problems, err := app.ListServerRecords()
		if err != nil || len(problems) > 0 || len(servers) != 1 {
			if missing++; missing <= 3 {
				t.Errorf("list %d: %d servers, %v, %v", lists, len(servers), problems, err)
			}
		}
	}
	close(stop)
	if err := <-failed; err != nil {
		t.Errorf("saving failed: %v", err)
	}
	if missing > 0 {
		t.Errorf("the server was missing in %d of %d lists", missing, lists)
	}
}
