// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appsock

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// Whoever may write to the socket's file may connect, so its access list is
// what protects the endpoint.
func TestTheSocketsFolderAdmitsOnlyTheUser(t *testing.T) {
	t.Parallel()
	place := primaryFolder(shortDir(t))
	if err := prepareFolder(place); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(place.dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	list := sd.String()
	if !strings.HasPrefix(list, "D:P") {
		t.Errorf("the list still inherits from above: %s", list)
	}
	if n := strings.Count(list, "(A;"); n != 3 || strings.Count(list, "(") != 3 {
		t.Errorf("the list has other entries than the three: %s", list)
	}
	for _, who := range []string{";;;SY)", ";;;BA)"} {
		if !strings.Contains(list, who) {
			t.Errorf("%s is missing in %s", who, list)
		}
	}
	// The built-in administrator is written as LA.
	if sid := user.User.Sid.String(); !strings.Contains(list, sid) && !strings.Contains(list, ";;;LA)") {
		t.Errorf("the user %s is missing in %s", sid, list)
	}
}
