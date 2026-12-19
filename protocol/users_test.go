package protocol

import (
	"strings"
	"testing"
)

// Public keys made with ssh-keygen; the fingerprints are what ssh-keygen -l
// printed for them.
const (
	testKeyEd25519 = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBMPwaVSICZ6JktyYND38mZ3ZvzpGlccMFjtxP4ZYcPo dev@laptop"
	testKeyRSA     = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQDAF5BCYlqENPFkOihzcdruVtnxBs82UChY031Rbp+qTrOI+EJ4d7Xk5LyqfhgapU1tz35eQFXuSDbMo7iknO4mhFcltNVe5V5/1/+iguFerivbdoGN35IL9W0H6o3+6+qT3nzYTm4u0D1hdJSQFMMjTbo6+gr+SX3ljjGiR4O8YNkymeamWFLeCl+1tSB/Dx8X8vzFFF4Y1ct98u2c3EWCGe8XqKCMIDLKqgxfoBRBg7dGYbgKpZNjBplcVYkyA62W7AkiXi3kKi+xjU48WgA2cCdg71RYOhVdUjck82SBZt5uLDvZcTKRzyNq8ZKIvDRYmgxQRU4NVS3fM/Z3WhMr ci"
)

func TestParseSSHKey(t *testing.T) {
	clean, key, err := ParseSSHKey("  " + strings.Replace(testKeyEd25519, " ", "   ", 1) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if clean != testKeyEd25519 || key.Type != "ssh-ed25519" || key.Comment != "dev@laptop" ||
		key.Fingerprint != "SHA256:QDlOBXxTbGlCAwKsO0FyB6FF+KAEANYinFOd6T0H5Io" {
		t.Fatalf("%q %+v", clean, key)
	}
	_, key, err = ParseSSHKey(testKeyRSA)
	if err != nil || key.Fingerprint != "SHA256:dzZtBWtWmp5lmi5zprfiRF+LdkMyMcYpTXcJgQwzqgU" || ValidateFingerprint(key.Fingerprint) != nil {
		t.Fatalf("rsa %+v %v", key, err)
	}
	blob := strings.Fields(testKeyEd25519)[1]
	for _, bad := range []string{
		"", "ssh-ed25519", "ssh-dss " + blob, "ssh-rsa " + blob, // type doesn't match the blob
		"ssh-ed25519 not-base64!", "-----BEGIN OPENSSH PRIVATE KEY-----",
		`command="rm -rf /" ` + testKeyEd25519, testKeyEd25519 + "\nssh-ed25519 " + blob,
		"ssh-ed25519 " + blob + " " + strings.Repeat("c", 201), "ssh-ed25519 AAAA",
	} {
		if _, _, err := ParseSSHKey(bad); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
}

func TestParseAuthorizedKey(t *testing.T) {
	for line, fp := range map[string]string{
		testKeyEd25519:                           "SHA256:QDlOBXxTbGlCAwKsO0FyB6FF+KAEANYinFOd6T0H5Io",
		`from="10.0.0.0/8",no-pty ` + testKeyRSA: "SHA256:dzZtBWtWmp5lmi5zprfiRF+LdkMyMcYpTXcJgQwzqgU",
		"# a comment":                            "", "": "", "garbage line": "",
	} {
		key, ok := ParseAuthorizedKey(line)
		if ok != (fp != "") || key.Fingerprint != fp {
			t.Errorf("%q: %v %+v", line, ok, key)
		}
	}
}

func TestUserNames(t *testing.T) {
	for _, n := range []string{"deploy", "ari", "dev-1", "a_b"} {
		if err := ValidateNewUserName(n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range []string{"", "Root", "root", "www-data", "k_site", "1abc", "-x", "a b", "a;b", strings.Repeat("a", 33), "sshd"} {
		if ValidateNewUserName(n) == nil {
			t.Errorf("%q passed", n)
		}
	}
	for _, n := range []string{"root", "k_example_com", "_apt", "ubuntu"} {
		if err := ValidateUserName(n); err != nil {
			t.Errorf("existing %q: %v", n, err)
		}
	}
	for _, n := range []string{"", "../etc", "a/b", "a b", "Root"} {
		if ValidateUserName(n) == nil {
			t.Errorf("existing %q passed", n)
		}
	}
}
