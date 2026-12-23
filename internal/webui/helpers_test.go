// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package webui

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/cenvero/fleet/internal/testutil"
)

// TestMain runs the tests with the developer's home, controller and token out
// of reach (testutil.IsolateUserEnvironment), and from a working directory of
// their own: the Local pane starts in the working directory, and listing it
// probes the directory's case sensitivity by creating files there, which
// would otherwise land in the source checkout.
func TestMain(m *testing.M) {
	home, cleanup, err := testutil.IsolateUserEnvironment()
	if err != nil {
		fmt.Fprintln(os.Stderr, "isolate the test environment:", err)
		os.Exit(1)
	}
	// A helper process the tests start (home is empty there) inherits the
	// working directory of the test binary that started it.
	if home != "" {
		cwd := filepath.Join(home, "work")
		err := os.Mkdir(cwd, 0o700)
		if err == nil {
			err = os.Chdir(cwd)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "enter a temporary working directory:", err)
			os.Exit(1)
		}
	}
	code := m.Run()
	if home != "" {
		_ = os.Chdir(os.TempDir()) // Windows cannot remove the working directory
	}
	cleanup()
	os.Exit(code)
}

// tokenGet sends a GET with the token the URL names as ?t= in the
// X-Fleet-Token header instead: the endpoints that take tickets refuse it in
// the URL.
func tokenGet(rawURL string) (*http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	token := q.Get("t")
	q.Del("t")
	u.RawQuery = q.Encode()
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("X-Fleet-Token", token)
	}
	return http.DefaultClient.Do(req)
}

// postAPI sends an authenticated POST with the given Origin (empty = none).
func postAPI(t *testing.T, s *Server, base, endpoint string, params url.Values, origin string) (int, string) {
	t.Helper()
	params.Set("t", s.Token())
	req, err := http.NewRequest(http.MethodPost, base+endpoint+"?"+params.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}
