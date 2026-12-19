package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// Files and commands behind server users; variables so tests can use
// temporary files and fakes.
var (
	passwdFile = "/etc/passwd"
	groupFile  = "/etc/group"
	shadowFile = "/etc/shadow"
	sudoersDir = "/etc/sudoers.d"
	// runRoot runs a command as root and returns its combined output.
	runRoot = func(ctx context.Context, name string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = []string{rootPath, "LANG=C"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return string(out), fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(string(out)))
		}
		return string(out), nil
	}
	// writeKeysAs replaces a user's authorized_keys, acting as that user so
	// a symlinked .ssh can't reach anyone else's files.
	writeKeysAs = func(ctx context.Context, u passwdEntry, content string) error {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", writeKeysScript)
		cmd.Dir = u.Home
		cmd.Env = []string{"HOME=" + u.Home, "USER=" + u.Name, rootPath, "LANG=C"}
		cmd.Stdin = strings.NewReader(content)
		if u.UID != os.Getuid() {
			cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(u.UID), Gid: uint32(u.GID)}}
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("writing %s/.ssh/authorized_keys: %v: %s", u.Home, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
)

const writeKeysScript = `set -e
umask 077
mkdir -p .ssh
chmod 700 .ssh
tmp=$(mktemp .ssh/authorized_keys.keel-XXXXXX)
trap 'rm -f "$tmp"' EXIT
cat >"$tmp"
chmod 600 "$tmp"
mv -f "$tmp" .ssh/authorized_keys
trap - EXIT`

// usersMu keeps key and user changes one at a time, so two changes to one
// authorized_keys file can't lose each other.
var usersMu sync.Mutex

type passwdEntry struct {
	Name     string
	UID, GID int
	Home     string
	Shell    string
}

func readPasswd() ([]passwdEntry, error) {
	f, err := os.Open(passwdFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []passwdEntry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Split(sc.Text(), ":")
		if len(p) != 7 {
			continue
		}
		uid, err1 := strconv.Atoi(p[2])
		gid, err2 := strconv.Atoi(p[3])
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, passwdEntry{Name: p[0], UID: uid, GID: gid, Home: p[5], Shell: p[6]})
	}
	return out, sc.Err()
}

// listedUser reports whether Keel shows and manages a user: root and
// people's accounts (uid 1000 up), not system accounts or nobody.
func listedUser(u passwdEntry) bool {
	return u.UID == 0 && u.Name == "root" || u.UID >= 1000 && u.UID < 65534
}

func findUser(name string) (passwdEntry, error) {
	users, err := readPasswd()
	if err != nil {
		return passwdEntry{}, err
	}
	for _, u := range users {
		if u.Name == name {
			if !listedUser(u) {
				return u, fmt.Errorf("%s is a system account; Keel only manages root and users with uid 1000 or more", name)
			}
			return u, nil
		}
	}
	return passwdEntry{}, fmt.Errorf("there is no user %s on this server", name)
}

// sudoGroups lists the users in the sudo and admin groups.
func sudoGroups() map[string]bool {
	members := map[string]bool{}
	b, err := os.ReadFile(groupFile)
	if err != nil {
		return members
	}
	for _, line := range strings.Split(string(b), "\n") {
		p := strings.Split(line, ":")
		if len(p) == 4 && (p[0] == "sudo" || p[0] == "admin") {
			for _, m := range strings.Split(p[3], ",") {
				if m != "" {
					members[m] = true
				}
			}
		}
	}
	return members
}

func sudoersPath(name string) string { return filepath.Join(sudoersDir, "keel-"+name) }

// readAuthorizedKeys reads a user's authorized_keys without following
// symlinks at .ssh or the file, so a user can't make root read another
// file. A missing file is no keys.
func readAuthorizedKeys(u passwdEntry) ([]string, error) {
	home, err := syscall.Open(u.Home, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, nil
		}
		return nil, fmt.Errorf("opening %s: %w", u.Home, err)
	}
	defer syscall.Close(home)
	ssh, err := syscall.Openat(home, ".ssh", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ENOENT) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("%s/.ssh is not a folder (a symlink?): %w", u.Home, err)
	}
	defer syscall.Close(ssh)
	fd, err := syscall.Openat(ssh, "authorized_keys", syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ENOENT) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("%s/.ssh/authorized_keys can't be read (a symlink?): %w", u.Home, err)
	}
	f := os.NewFile(uintptr(fd), "authorized_keys")
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || st == nil || int(st.Uid) != u.UID && st.Uid != 0 {
		return nil, fmt.Errorf("%s/.ssh/authorized_keys is not a regular file owned by %s", u.Home, u.Name)
	}
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n"), nil
}

func keysOf(lines []string) []protocol.SSHKey {
	keys := []protocol.SSHKey{}
	for _, l := range lines {
		if k, ok := protocol.ParseAuthorizedKey(l); ok {
			keys = append(keys, k)
		}
	}
	return keys
}

func listUsers() (protocol.UsersList, error) {
	all, err := readPasswd()
	if err != nil {
		return protocol.UsersList{}, err
	}
	sudo := sudoGroups()
	list := protocol.UsersList{Users: []protocol.ServerUser{}}
	for _, u := range all {
		if !listedUser(u) {
			continue
		}
		su := protocol.ServerUser{Name: u.Name, UID: u.UID, Home: u.Home, Shell: u.Shell, Keys: []protocol.SSHKey{}}
		_, keelSudo := os.Stat(sudoersPath(u.Name))
		su.Sudo = u.UID == 0 || sudo[u.Name] || keelSudo == nil
		if lines, err := readAuthorizedKeys(u); err != nil {
			su.KeysError = err.Error()
		} else {
			su.Keys = keysOf(lines)
		}
		list.Users = append(list.Users, su)
	}
	return list, nil
}

func loginShell(shell string) bool {
	return shell != "" && !strings.HasSuffix(shell, "/nologin") && !strings.HasSuffix(shell, "/false")
}

// unlockForKeys gives an account with a locked, unset password ("!") the
// "no password" mark ("*") instead: sshd refuses keys for locked accounts,
// and neither lets anyone log in with a password.
func unlockForKeys(ctx context.Context, name string) error {
	b, err := os.ReadFile(shadowFile)
	if err != nil {
		return nil // no shadow file to read: leave it to sshd
	}
	for _, line := range strings.Split(string(b), "\n") {
		p := strings.Split(line, ":")
		if len(p) > 1 && p[0] == name && (p[1] == "!" || p[1] == "!!" || p[1] == "!*") {
			_, err := runRoot(ctx, "usermod", "--password", "*", name)
			return err
		}
	}
	return nil
}

func runUsersJob(ctx context.Context, job protocol.Job) protocol.JobResult {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	usersMu.Lock()
	defer usersMu.Unlock()
	var err error
	output := ""
	switch job.Action {
	case protocol.ActionUsersList:
	case protocol.ActionSSHKeyAdd:
		var p protocol.SSHKeyAdd
		if err = decodeValid(job.Params, &p, func() error { return p.Validate() }); err == nil {
			output, err = addSSHKey(ctx, p)
		}
	case protocol.ActionSSHKeyRemove:
		var p protocol.SSHKeyRemove
		if err = decodeValid(job.Params, &p, func() error { return p.Validate() }); err == nil {
			output, err = removeSSHKey(ctx, p)
		}
	case protocol.ActionUserCreate:
		var p protocol.UserCreate
		if err = json.Unmarshal(job.Params, &p); err == nil {
			output, err = createUser(ctx, p)
		}
	case protocol.ActionUserDelete:
		var p protocol.UserName
		if err = json.Unmarshal(job.Params, &p); err == nil {
			output, err = deleteUser(ctx, p.Name)
		}
	case protocol.ActionUserSudo:
		var p protocol.UserSudo
		if err = json.Unmarshal(job.Params, &p); err == nil {
			output, err = setSudo(ctx, p.Name, p.Sudo)
		}
	default:
		err = errors.New("unsupported action " + job.Action)
	}
	if err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	list, err := listUsers()
	if err != nil {
		return protocol.JobResult{Error: "listing users: " + err.Error()}
	}
	result, _ := json.Marshal(list)
	return protocol.JobResult{OK: true, Output: output, Result: result}
}

// decodeValid unmarshals params into v and runs its validation.
func decodeValid(raw json.RawMessage, v any, validate func() error) error {
	if err := json.Unmarshal(raw, v); err != nil {
		return errors.New("malformed params")
	}
	return validate()
}

func addSSHKey(ctx context.Context, p protocol.SSHKeyAdd) (string, error) {
	u, err := findUser(p.User)
	if err != nil {
		return "", err
	}
	clean, key, err := protocol.ParseSSHKey(p.Key)
	if err != nil {
		return "", err
	}
	lines, err := readAuthorizedKeys(u)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(keysOf(lines), func(k protocol.SSHKey) bool { return k.Fingerprint == key.Fingerprint }) {
		return "", fmt.Errorf("%s already has this key (%s)", u.Name, key.Fingerprint)
	}
	lines = append(slices.DeleteFunc(lines, func(l string) bool { return strings.TrimSpace(l) == "" }), clean)
	if err := writeKeysAs(ctx, u, strings.Join(lines, "\n")+"\n"); err != nil {
		return "", err
	}
	out := fmt.Sprintf("added %s to %s", key.Fingerprint, u.Name)
	if p.LoginShell && !loginShell(u.Shell) {
		if _, err := runRoot(ctx, "usermod", "--shell", "/bin/bash", u.Name); err != nil {
			return out, err
		}
		out += "; login shell /bin/bash"
	}
	if err := unlockForKeys(ctx, u.Name); err != nil {
		return out, err
	}
	return out, nil
}

func removeSSHKey(ctx context.Context, p protocol.SSHKeyRemove) (string, error) {
	u, err := findUser(p.User)
	if err != nil {
		return "", err
	}
	lines, err := readAuthorizedKeys(u)
	if err != nil {
		return "", err
	}
	kept := slices.DeleteFunc(slices.Clone(lines), func(l string) bool {
		k, ok := protocol.ParseAuthorizedKey(l)
		return ok && k.Fingerprint == p.Fingerprint
	})
	if len(kept) == len(lines) {
		return "", fmt.Errorf("%s has no key %s; reload the list", u.Name, p.Fingerprint)
	}
	content := strings.Join(kept, "\n")
	if strings.TrimSpace(content) != "" {
		content += "\n"
	}
	if err := writeKeysAs(ctx, u, content); err != nil {
		return "", err
	}
	out := fmt.Sprintf("removed %s from %s", p.Fingerprint, u.Name)
	if p.NoLoginShell && len(keysOf(kept)) == 0 && loginShell(u.Shell) {
		if _, err := runRoot(ctx, "usermod", "--shell", "/usr/sbin/nologin", u.Name); err != nil {
			return out, err
		}
		out += "; no keys left, login shell removed"
	}
	return out, nil
}

func createUser(ctx context.Context, p protocol.UserCreate) (string, error) {
	if err := protocol.ValidateNewUserName(p.Name); err != nil {
		return "", err
	}
	if _, err := findUser(p.Name); err == nil || !strings.HasPrefix(err.Error(), "there is no user") {
		return "", fmt.Errorf("a user %s already exists", p.Name)
	}
	// "*" is no password at all, so the user logs in with keys only.
	if _, err := runRoot(ctx, "useradd", "--create-home", "--shell", "/bin/bash", "--user-group", "--password", "*", p.Name); err != nil {
		return "", err
	}
	out := "created " + p.Name
	if p.Sudo {
		if err := writeSudoers(ctx, p.Name); err != nil {
			return out, err
		}
		out += " with sudo"
	}
	return out, nil
}

func deleteUser(ctx context.Context, name string) (string, error) {
	u, err := findUser(name)
	if err != nil {
		return "", err
	}
	if u.UID == 0 || strings.HasPrefix(name, "k_") {
		return "", fmt.Errorf("%s can't be deleted here", name)
	}
	// userdel refuses a user with processes, and systemd keeps a user
	// manager running for a while after each logout. The user is going, so
	// its sessions and processes go first.
	runRoot(ctx, "loginctl", "terminate-user", name)
	runRoot(ctx, "pkill", "--signal", "KILL", "--uid", name)
	var err2 error
	for range 10 {
		if _, err2 = runRoot(ctx, "userdel", "--remove", name); err2 == nil || !strings.Contains(err2.Error(), "currently used by process") {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if err2 != nil {
		return "", err2
	}
	if err := os.Remove(sudoersPath(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return "deleted " + name + " and " + u.Home, nil
}

func setSudo(ctx context.Context, name string, on bool) (string, error) {
	u, err := findUser(name)
	if err != nil {
		return "", err
	}
	if u.UID == 0 || strings.HasPrefix(name, "k_") {
		return "", fmt.Errorf("sudo of %s can't be changed here", name)
	}
	if !on {
		if err := os.Remove(sudoersPath(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return "removed sudo from " + name, nil
	}
	if err := writeSudoers(ctx, name); err != nil {
		return "", err
	}
	return "gave " + name + " sudo", nil
}

// writeSudoers gives a user passwordless sudo through a file of its own,
// checked by visudo before it is put in place. sudo skips file names with
// a dot, so the temporary file is never read.
func writeSudoers(ctx context.Context, name string) error {
	path := sudoersPath(name)
	tmp := path + ".keel-tmp"
	content := fmt.Sprintf("# Managed by Keel: sudo without a password for %s.\n%s ALL=(ALL:ALL) NOPASSWD: ALL\n", name, name)
	if err := os.WriteFile(tmp, []byte(content), 0o440); err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := os.Chmod(tmp, 0o440); err != nil {
		return err
	}
	if _, err := runRoot(ctx, "visudo", "-cf", tmp); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
