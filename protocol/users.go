package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Server user actions. All are answered directly. The panel decides which
// users may be touched (site users always; root, other users, new users and
// sudo only with root tools on); the agent refuses system accounts.
const (
	ActionUsersList    = "users.list"     // result: UsersList
	ActionSSHKeyAdd    = "ssh.key.add"    // params: SSHKeyAdd
	ActionSSHKeyRemove = "ssh.key.remove" // params: SSHKeyRemove
	ActionUserCreate   = "user.create"    // params: UserCreate
	ActionUserDelete   = "user.delete"    // params: UserName
	ActionUserSudo     = "user.sudo"      // params: UserSudo
)

// IsUserAction reports whether action lists or changes server users or
// their SSH keys.
func IsUserAction(action string) bool {
	switch action {
	case ActionUsersList, ActionSSHKeyAdd, ActionSSHKeyRemove, ActionUserCreate, ActionUserDelete, ActionUserSudo:
		return true
	}
	return false
}

type UsersList struct {
	Users []ServerUser `json:"users"`
}

// ServerUser is root or a user with a uid of 1000 or more.
type ServerUser struct {
	Name  string   `json:"name"`
	UID   int      `json:"uid"`
	Home  string   `json:"home"`
	Shell string   `json:"shell"`
	Sudo  bool     `json:"sudo"`
	Keys  []SSHKey `json:"keys"`
	// KeysError says why the keys couldn't be read, such as a .ssh folder
	// that is a symlink.
	KeysError string `json:"keys_error,omitempty"`
}

type SSHKey struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"` // SHA256:..., as ssh-keygen -l prints it
	Comment     string `json:"comment"`
}

type SSHKeyAdd struct {
	User string `json:"user"`
	Key  string `json:"key"` // one authorized_keys line: type, key, optional comment
	// LoginShell gives a user without one /bin/bash, so the key can log in:
	// site users are made with nologin.
	LoginShell bool `json:"login_shell,omitempty"`
}

type SSHKeyRemove struct {
	User        string `json:"user"`
	Fingerprint string `json:"fingerprint"`
	// NoLoginShell takes the login shell away again once the user has no
	// keys left, as for a site user.
	NoLoginShell bool `json:"no_login_shell,omitempty"`
}

type UserCreate struct {
	Name string `json:"name"`
	Sudo bool   `json:"sudo"`
}

type UserName struct {
	Name string `json:"name"`
}

type UserSudo struct {
	Name string `json:"name"`
	Sudo bool   `json:"sudo"`
}

var (
	existingUserName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	newUserName      = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

// reservedUsers can't be made by Keel: they are system accounts on Ubuntu,
// or names that would confuse.
var reservedUsers = map[string]bool{
	"root": true, "daemon": true, "bin": true, "sys": true, "sync": true, "games": true, "man": true, "lp": true,
	"mail": true, "news": true, "uucp": true, "proxy": true, "www-data": true, "backup": true, "list": true, "irc": true,
	"gnats": true, "nobody": true, "systemd-network": true, "systemd-resolve": true, "messagebus": true, "syslog": true,
	"sshd": true, "mysql": true, "redis": true, "postgres": true, "ubuntu": true, "admin": true, "sudo": true, "keel": true,
	"_apt": true, "uuidd": true, "tcpdump": true, "landscape": true, "pollinate": true, "lxd": true, "polkitd": true,
}

// ValidateUserName checks the name of a user that exists on the server.
func ValidateUserName(name string) error {
	if !existingUserName.MatchString(name) {
		return fmt.Errorf("%q is not a valid user name", name)
	}
	return nil
}

// ValidateNewUserName checks the name of a user Keel is to create. Names
// starting with k_ belong to sites.
func ValidateNewUserName(name string) error {
	switch {
	case !newUserName.MatchString(name):
		return errors.New("a user name is 1 to 32 lower-case letters, digits, _ or -, starting with a letter")
	case reservedUsers[name]:
		return fmt.Errorf("%q is a system name; choose another", name)
	case strings.HasPrefix(name, "k_"):
		return errors.New("names starting with k_ belong to sites")
	}
	return nil
}

var sshKeyTypes = map[string]bool{
	"ssh-ed25519": true, "ssh-rsa": true, "ecdsa-sha2-nistp256": true, "ecdsa-sha2-nistp384": true, "ecdsa-sha2-nistp521": true,
	"sk-ssh-ed25519@openssh.com": true, "sk-ecdsa-sha2-nistp256@openssh.com": true,
}

const MaxSSHKey = 16 << 10

// ParseSSHKey reads one public key line ("ssh-ed25519 AAAA... comment") and
// returns it in a clean form with its fingerprint. Options before the type
// (such as command="...") are not accepted.
func ParseSSHKey(line string) (clean string, key SSHKey, err error) {
	line = strings.TrimSpace(line)
	if line == "" || len(line) > MaxSSHKey || !utf8.ValidString(line) {
		return "", key, errors.New("paste one public key, such as the contents of ~/.ssh/id_ed25519.pub")
	}
	for _, r := range line {
		if r < 0x20 && r != '\t' || r == 0x7f {
			return "", key, errors.New("the key must be a single line")
		}
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return "", key, errors.New("a public key has a type and a key, such as ssh-ed25519 AAAA...")
	}
	typ := fields[0]
	if !sshKeyTypes[typ] {
		if strings.Contains(typ, "PRIVATE") || strings.HasPrefix(line, "-----") {
			return "", key, errors.New("that is a private key; paste the public key (the .pub file) instead")
		}
		return "", key, fmt.Errorf("unsupported key type %q (use ssh-ed25519, ecdsa or ssh-rsa)", typ)
	}
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return "", key, errors.New("the key is not valid base64")
	}
	// The blob starts with its own type as an SSH string.
	if len(blob) < 4 {
		return "", key, errors.New("the key is too short")
	}
	n := binary.BigEndian.Uint32(blob)
	if uint64(n)+4 > uint64(len(blob)) || !bytes.Equal(blob[4:4+n], []byte(typ)) {
		return "", key, errors.New("the key doesn't match its type")
	}
	comment := strings.Join(fields[2:], " ")
	if len(comment) > 200 {
		return "", key, errors.New("the key's comment is longer than 200 characters")
	}
	sum := sha256.Sum256(blob)
	key = SSHKey{Type: typ, Fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), Comment: comment}
	clean = typ + " " + fields[1]
	if comment != "" {
		clean += " " + comment
	}
	return clean, key, nil
}

// ParseAuthorizedKey reads a line of an authorized_keys file, which may
// start with options. It returns false for blank lines, comments and lines
// it can't read.
func ParseAuthorizedKey(line string) (SSHKey, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return SSHKey{}, false
	}
	// Skip options until a known key type; options with quoted spaces
	// are rare enough not to matter for listing.
	fields := strings.Fields(line)
	for i, f := range fields {
		if sshKeyTypes[f] {
			_, key, err := ParseSSHKey(strings.Join(fields[i:], " "))
			return key, err == nil
		}
	}
	return SSHKey{}, false
}

var fingerprintPattern = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

func ValidateFingerprint(fp string) error {
	if !fingerprintPattern.MatchString(fp) {
		return errors.New("not a SHA256 key fingerprint")
	}
	return nil
}

func (p SSHKeyAdd) Validate() error {
	if err := ValidateUserName(p.User); err != nil {
		return err
	}
	_, _, err := ParseSSHKey(p.Key)
	return err
}

func (p SSHKeyRemove) Validate() error {
	if err := ValidateUserName(p.User); err != nil {
		return err
	}
	return ValidateFingerprint(p.Fingerprint)
}
