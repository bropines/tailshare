// SPDX-License-Identifier: BSD-3-Clause
package tsnet

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func testEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TS_ID_TOKEN", "TS_AUDIENCE", "TS_CONTROL_URL", "TSNET_FORCE_LOGIN"} {
		t.Setenv(key, "")
	}
}

func TestExplicitOnly(t *testing.T) {
	testEnv(t)
	cfg := Config{Dir: t.TempDir()}
	if !cfg.valid() {
		t.Fatal("empty config should use hosted controller")
	}
	for _, bad := range []string{"http://control", "https://name:secret@control", "https://control/", "https://control?key=secret", "https://control#frag", "https://control/path", "https://control:80/path", "https://control%00", "https://control:80?"} {
		if origin(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	cfg.ControlURL = "https://controller.example:443"
	if cfg.valid() {
		t.Fatal("implicit custom controller")
	}
	cfg.AllowCustomControl = true
	if !cfg.valid() {
		t.Fatal("approved custom controller")
	}
	calls := 0
	cfg.LoginURL = func(string) { calls++ }
	if cfg.login("https://controller.example:443.evil/") || cfg.login("http://controller.example:443/login") || !cfg.login("https://controller.example:443/login") || calls != 1 {
		t.Fatal("login origin")
	}
	for _, k := range []string{"TS_AUTHKEY", "TS_CLIENT_SECRET", "TS_CONTROL_URL", "TSNET_FORCE_LOGIN"} {
		t.Setenv(k, "unexpected")
		if cfg.valid() {
			t.Error("allowed environment override", k)
		}
		t.Setenv(k, "")
	}
	cfg.ControlURL = ""
	if cfg.login("https://login.tailscale.com.example/foo") || !cfg.login("https://login.tailscale.com/a/test") {
		t.Fatal("hosted login origin")
	}
	if _, err := Open(context.Background(), Config{Dir: "abc"}); err != ErrConfig {
		t.Fatal(err)
	}
	var node Node
	for _, bad := range []string{"127.0.0.1:42", "[::1]:42", "192.0.2.1:42", "100.65.0.2:0", "myhost:22"} {
		if _, err := node.PeerID(t.Context(), bad); err == nil {
			t.Error("allowed non-tailnet address")
		}
	}
}

func TestKeyAndLock(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	lock, err := prepare(root)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := prepare(root); err == nil {
		l.Close()
		t.Fatal("double open")
	}
	lock.Close()
	key := filepath.Join(root, "auth")
	if err := os.WriteFile(key, []byte("unit-test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	text, st, err := readAuth(key)
	if err != nil || text != "unit-test" {
		t.Fatal("read auth")
	}
	node := Node{key: st, root: root}
	if !node.Secret(st) {
		t.Fatal("key not protected")
	}
	hard := filepath.Join(t.TempDir(), "hard")
	if err := os.Link(key, hard); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readAuth(key); err == nil {
		t.Fatal("hard link accepted")
	}
	if lock, err := prepare(root); err == nil {
		lock.Close()
		t.Fatal("unsafe state")
	}
	if err := os.Remove(hard); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(key, hard); err == nil {
		if _, _, err := readAuth(hard); err == nil {
			t.Fatal("symbolic link accepted")
		}
	}
	for _, raw := range []string{"", "tskey-api-test", "tskey-client-abc", "abc\nnext", string(make([]byte, 4097))} {
		if os.WriteFile(key, []byte(raw), 0600) != nil {
			t.Fatal("write")
		}
		if _, _, err := readAuth(key); err == nil {
			t.Fatal("accepted unsafe key")
		}
	}
}

func TestProfileProtection(t *testing.T) {
	testEnv(t)
	dir := t.TempDir()
	profile := filepath.Join(dir, "private")
	if _, err := Identity(profile); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(profile, "identity.pem")
	auth := filepath.Join(profile, "tsnet.auth")
	if err := os.WriteFile(auth, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(profile, "tsnet")
	if err := PrivateDir(state); err != nil {
		t.Fatal(err)
	}
	n := Node{root: state}
	for _, path := range []string{key, auth} {
		if f, err := n.OpenSource(path, profile); err == nil {
			f.Close()
			t.Fatal("profile file export")
		}
	}
	hard := filepath.Join(dir, "outside")
	if err := os.Link(key, hard); err != nil {
		t.Fatal(err)
	}
	if _, err := Identity(profile); err == nil {
		t.Fatal("hardlinked identity")
	}
	if f, err := n.OpenSource(hard, profile); err == nil {
		f.Close()
		t.Fatal("hardlink alias")
	}
	if _, err := connect(t.Context(), Config{Dir: state}); err != ErrConfig {
		t.Fatal("implicit auth file")
	}
	if _, err := connect(t.Context(), Config{Dir: state, AuthKeyFile: auth}); err != ErrConfig {
		t.Fatal("malformed hosted credential")
	}
}
