package local

import (
	"golang.org/x/sys/windows"
	"strings"
	"testing"
)

func TestWindowsNamespace(t *testing.T) {
	for _, bad := range []string{"", `\\server\pipe\remote`, `\\.\pipe\local`, "unsafe/pipe", "../name", strings.Repeat("x", 65), "bad\x00pipe"} {
		if _, _, err := endpoint(bad); err == nil {
			t.Fatal(bad)
		}
	}
	name, acl, err := endpoint("profile-0")
	if err != nil || !strings.HasPrefix(name, `\\.\pipe\TailShare-IPC-v1-`) {
		t.Fatal(name, err)
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || acl != "D:P(A;;GA;;;"+u.User.Sid.String()+")" {
		t.Fatal("unexpected DACL", err)
	}
	other, _, err := endpoint("Profile-0")
	if err != nil || strings.EqualFold(name, other) {
		t.Fatal("profile alias")
	}
}
