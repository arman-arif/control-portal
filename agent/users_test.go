package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/protocol"
)

const (
	userKey1 = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBMPwaVSICZ6JktyYND38mZ3ZvzpGlccMFjtxP4ZYcPo dev@laptop"
	userFP1  = "SHA256:QDlOBXxTbGlCAwKsO0FyB6FF+KAEANYinFOd6T0H5Io"
	userKey2 = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQDAF5BCYlqENPFkOihzcdruVtnxBs82UChY031Rbp+qTrOI+EJ4d7Xk5LyqfhgapU1tz35eQFXuSDbMo7iknO4mhFcltNVe5V5/1/+iguFerivbdoGN35IL9W0H6o3+6+qT3nzYTm4u0D1hdJSQFMMjTbo6+gr+SX3ljjGiR4O8YNkymeamWFLeCl+1tSB/Dx8X8vzFFF4Y1ct98u2c3EWCGe8XqKCMIDLKqgxfoBRBg7dGYbgKpZNjBplcVYkyA62W7AkiXi3kKi+xjU48WgA2cCdg71RYOhVdUjck82SBZt5uLDvZcTKRzyNq8ZKIvDRYmgxQRU4NVS3fM/Z3WhMr ci"
	userFP2  = "SHA256:dzZtBWtWmp5lmi5zprfiRF+LdkMyMcYpTXcJgQwzqgU"
)

// fakeUsers sets up passwd, group and shadow files whose users all have
// the test's own uid (so the real key-writing script can run), with homes
// in a temporary folder, and records root commands instead of running
// them.
func fakeUsers(t *testing.T) (homes string, ran *[]string) {
	t.Helper()
	dir := t.TempDir()
	homes = filepath.Join(dir, "home")
	uid := os.Getuid()
	var passwd strings.Builder
	for _, u := range []struct{ name, shell string }{{"alice", "/bin/bash"}, {"k_site", "/usr/sbin/nologin"}, {"bob", "/bin/bash"}} {
		home := filepath.Join(homes, u.name)
		os.MkdirAll(home, 0o755)
		fmt.Fprintf(&passwd, "%s:x:%d:%d::%s:%s\n", u.name, uid, uid, home, u.shell)
	}
	// Listed apart from uid: root, and a system account Keel leaves alone.
	passwd.WriteString("daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin\n")
	old := []string{passwdFile, groupFile, shadowFile, sudoersDir}
	oldRun, oldWrite := runRoot, writeKeysAs
	t.Cleanup(func() {
		passwdFile, groupFile, shadowFile, sudoersDir = old[0], old[1], old[2], old[3]
		runRoot, writeKeysAs = oldRun, oldWrite
	})
	passwdFile = filepath.Join(dir, "passwd")
	groupFile = filepath.Join(dir, "group")
	shadowFile = filepath.Join(dir, "shadow")
	sudoersDir = filepath.Join(dir, "sudoers.d")
	os.Mkdir(sudoersDir, 0o755)
	os.WriteFile(passwdFile, []byte(passwd.String()), 0o644)
	os.WriteFile(groupFile, []byte("sudo:x:27:alice\nadm:x:4:bob\n"), 0o644)
	os.WriteFile(shadowFile, []byte("alice:*:19000::::::\nk_site:!:19000::::::\n"), 0o600)
	ran = &[]string{}
	runRoot = func(ctx context.Context, name string, args ...string) (string, error) {
		*ran = append(*ran, name+" "+strings.Join(args, " "))
		return "", nil
	}
	return homes, ran
}

func usersJob(t *testing.T, action string, params any) protocol.JobResult {
	t.Helper()
	raw, _ := json.Marshal(params)
	return runUsersJob(t.Context(), protocol.Job{Action: action, Params: raw})
}

func listed(t *testing.T, res protocol.JobResult) map[string]protocol.ServerUser {
	t.Helper()
	if !res.OK {
		t.Fatal(res.Error)
	}
	var list protocol.UsersList
	json.Unmarshal(res.Result, &list)
	out := map[string]protocol.ServerUser{}
	for _, u := range list.Users {
		out[u.Name] = u
	}
	return out
}

func TestListUsers(t *testing.T) {
	homes, _ := fakeUsers(t)
	os.MkdirAll(filepath.Join(homes, "alice", ".ssh"), 0o700)
	os.WriteFile(filepath.Join(homes, "alice", ".ssh", "authorized_keys"),
		[]byte("# keys\n"+userKey1+"\n\n"+`no-pty,from="10.0.0.0/8" `+userKey2+"\nnot a key\n"), 0o600)
	// A .ssh that points elsewhere is not followed.
	secret := filepath.Join(t.TempDir(), "elsewhere")
	os.MkdirAll(secret, 0o700)
	os.WriteFile(filepath.Join(secret, "authorized_keys"), []byte(userKey1+"\n"), 0o600)
	os.Symlink(secret, filepath.Join(homes, "k_site", ".ssh"))
	// So is an authorized_keys that is a symlink.
	os.MkdirAll(filepath.Join(homes, "bob", ".ssh"), 0o700)
	os.Symlink(filepath.Join(secret, "authorized_keys"), filepath.Join(homes, "bob", ".ssh", "authorized_keys"))

	users := listed(t, usersJob(t, protocol.ActionUsersList, nil))
	if _, ok := users["daemon"]; ok {
		t.Error("system account listed")
	}
	alice := users["alice"]
	if !alice.Sudo || len(alice.Keys) != 2 || alice.Keys[0].Fingerprint != userFP1 || alice.Keys[1].Fingerprint != userFP2 {
		t.Fatalf("alice %+v", alice)
	}
	if u := users["k_site"]; u.Sudo || len(u.Keys) != 0 || !strings.Contains(u.KeysError, "symlink") {
		t.Fatalf("k_site %+v", u)
	}
	if u := users["bob"]; u.Sudo || len(u.Keys) != 0 || u.KeysError == "" {
		t.Fatalf("bob %+v", u)
	}
}

func TestSSHKeys(t *testing.T) {
	homes, ran := fakeUsers(t)
	keys := filepath.Join(homes, "k_site", ".ssh", "authorized_keys")

	// A site user's first key gives it a shell and a password mark sshd
	// accepts keys for.
	res := usersJob(t, protocol.ActionSSHKeyAdd, protocol.SSHKeyAdd{User: "k_site", Key: "  " + userKey1 + "\n", LoginShell: true})
	if u := listed(t, res)["k_site"]; len(u.Keys) != 1 || u.Keys[0].Fingerprint != userFP1 {
		t.Fatalf("after add %+v", u)
	}
	if !slices.Equal(*ran, []string{"usermod --shell /bin/bash k_site", "usermod --password * k_site"}) {
		t.Fatalf("ran %q", *ran)
	}
	b, _ := os.ReadFile(keys)
	fi, _ := os.Stat(keys)
	di, _ := os.Stat(filepath.Dir(keys))
	if string(b) != userKey1+"\n" || fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("file %q %v %v", b, fi.Mode(), di.Mode())
	}
	if res := usersJob(t, protocol.ActionSSHKeyAdd, protocol.SSHKeyAdd{User: "k_site", Key: userKey1}); res.OK || !strings.Contains(res.Error, "already has") {
		t.Fatalf("duplicate = %+v", res)
	}
	if res := usersJob(t, protocol.ActionSSHKeyAdd, protocol.SSHKeyAdd{User: "k_site", Key: userKey2}); !res.OK {
		t.Fatal(res.Error)
	}
	b, _ = os.ReadFile(keys)
	if string(b) != userKey1+"\n"+userKey2+"\n" {
		t.Fatalf("two keys %q", b)
	}

	// Removing: other lines stay; the last key takes the shell away.
	*ran = nil
	if res := usersJob(t, protocol.ActionSSHKeyRemove, protocol.SSHKeyRemove{User: "k_site", Fingerprint: userFP1, NoLoginShell: true}); !res.OK {
		t.Fatal(res.Error)
	}
	if b, _ = os.ReadFile(keys); string(b) != userKey2+"\n" {
		t.Fatalf("after remove %q", b)
	}
	if len(*ran) != 0 {
		t.Fatalf("shell changed with a key left: %q", *ran)
	}
	// The fake usermod didn't change passwd, so tell it the shell is bash.
	pw, _ := os.ReadFile(passwdFile)
	os.WriteFile(passwdFile, []byte(strings.Replace(string(pw), "/k_site:/usr/sbin/nologin", "/k_site:/bin/bash", 1)), 0o644)
	if res := usersJob(t, protocol.ActionSSHKeyRemove, protocol.SSHKeyRemove{User: "k_site", Fingerprint: userFP2, NoLoginShell: true}); !res.OK {
		t.Fatal(res.Error)
	}
	if b, _ = os.ReadFile(keys); string(b) != "" || !slices.Equal(*ran, []string{"usermod --shell /usr/sbin/nologin k_site"}) {
		t.Fatalf("after last remove %q, ran %q", b, *ran)
	}
	if res := usersJob(t, protocol.ActionSSHKeyRemove, protocol.SSHKeyRemove{User: "k_site", Fingerprint: userFP2}); res.OK {
		t.Fatal("removed a missing key")
	}

	// System accounts and unknown users are refused.
	for _, user := range []string{"daemon", "nobody-here"} {
		if res := usersJob(t, protocol.ActionSSHKeyAdd, protocol.SSHKeyAdd{User: user, Key: userKey1}); res.OK {
			t.Errorf("key added to %s", user)
		}
	}
	if res := usersJob(t, protocol.ActionSSHKeyAdd, protocol.SSHKeyAdd{User: "alice", Key: "ssh-ed25519 AAAA"}); res.OK {
		t.Error("bad key added")
	}
}

func TestCreateDeleteUsers(t *testing.T) {
	_, ran := fakeUsers(t)
	res := usersJob(t, protocol.ActionUserCreate, protocol.UserCreate{Name: "deploy", Sudo: true})
	if !res.OK {
		t.Fatal(res.Error)
	}
	sudoers := filepath.Join(sudoersDir, "keel-deploy")
	if !slices.Equal(*ran, []string{"useradd --create-home --shell /bin/bash --user-group --password * deploy", "visudo -cf " + sudoers + ".keel-tmp"}) {
		t.Fatalf("ran %q", *ran)
	}
	b, err := os.ReadFile(sudoers)
	fi, _ := os.Stat(sudoers)
	if err != nil || !strings.Contains(string(b), "deploy ALL=(ALL:ALL) NOPASSWD: ALL\n") || fi.Mode().Perm() != 0o440 {
		t.Fatalf("sudoers %q %v %v", b, err, fi)
	}
	if entries, _ := os.ReadDir(sudoersDir); len(entries) != 1 {
		t.Fatalf("left %d files in sudoers.d", len(entries))
	}
	for _, name := range []string{"alice", "root", "k_new", "Bad"} {
		if res := usersJob(t, protocol.ActionUserCreate, protocol.UserCreate{Name: name}); res.OK {
			t.Errorf("created %s", name)
		}
	}

	// visudo refusing the file leaves nothing behind.
	runRoot = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "visudo" {
			return "", fmt.Errorf("visudo: syntax error")
		}
		return "", nil
	}
	if res := usersJob(t, protocol.ActionUserSudo, protocol.UserSudo{Name: "bob", Sudo: true}); res.OK {
		t.Fatal("sudo given despite visudo")
	}
	if _, err := os.Stat(filepath.Join(sudoersDir, "keel-bob")); !os.IsNotExist(err) {
		t.Fatal("sudoers file left after visudo refused it")
	}
	runRoot = func(ctx context.Context, name string, args ...string) (string, error) { return "", nil }
	if res := usersJob(t, protocol.ActionUserSudo, protocol.UserSudo{Name: "bob", Sudo: true}); !res.OK || !listed(t, res)["bob"].Sudo {
		t.Fatalf("sudo on = %+v", res)
	}
	if res := usersJob(t, protocol.ActionUserSudo, protocol.UserSudo{Name: "bob", Sudo: false}); !res.OK || listed(t, res)["bob"].Sudo {
		t.Fatalf("sudo off = %+v", res)
	}
	if res := usersJob(t, protocol.ActionUserDelete, protocol.UserName{Name: "bob"}); !res.OK {
		t.Fatal(res.Error)
	}
	for _, name := range []string{"k_site", "daemon"} {
		if res := usersJob(t, protocol.ActionUserDelete, protocol.UserName{Name: name}); res.OK {
			t.Errorf("deleted %s", name)
		}
	}
}
