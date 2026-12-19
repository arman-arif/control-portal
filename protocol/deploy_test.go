package protocol

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func TestNormalizeRepoURL(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:acme/shop.git":      "git@github.com:acme/shop.git",
		"git@github.com:acme/shop":          "git@github.com:acme/shop.git",
		"acme/shop":                         "git@github.com:acme/shop.git",
		" acme/my_shop.v2 ":                 "git@github.com:acme/my_shop.v2.git",
		"https://github.com/acme/shop":      "https://github.com/acme/shop.git",
		"https://github.com/acme/shop.git/": "https://github.com/acme/shop.git",
		"git@gitlab.com:acme/shop.git":      "git@gitlab.com:acme/shop.git",
		"git@gitlab.com:acme/team/web/shop": "git@gitlab.com:acme/team/web/shop.git",
		"https://gitlab.com/acme/shop":      "https://gitlab.com/acme/shop.git",
		"git@bitbucket.org:acme/shop":       "git@bitbucket.org:acme/shop.git",
		"https://bitbucket.org/acme/shop/":  "https://bitbucket.org/acme/shop.git",
		"git@git.example.com:ops/infra/app": "git@git.example.com:ops/infra/app.git",
	} {
		got, err := NormalizeRepoURL(in)
		if err != nil || got != want {
			t.Errorf("NormalizeRepoURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "shop", "acme/shop/extra", "git@github.com:acme/team/shop.git", "git@bitbucket.org:acme/team/shop.git",
		"git@gitlab.com:shop", "git@localhost:acme/shop", "git@10.0.0.1:acme/shop", "git@git.example.com", "git@-oProxyCommand=x:acme/shop",
		"git@git.example.com:a/b/c/d/e/f/g/h/i", "https://user:pw@gitlab.com/acme/shop", "https://gitlab.com:8443/acme/shop", "git@git.example.com:22/acme/../shop",
		"http://github.com/acme/shop", "ssh://git@github.com/acme/shop", "file:///etc/passwd", "/srv/repo",
		"acme/../shop", "acme/-shop", "acme/sh op", "acme/shop;reboot", "git@github.com:acme/shop.git --upload-pack=x",
	} {
		if got, err := NormalizeRepoURL(in); err == nil {
			t.Errorf("NormalizeRepoURL(%q) = %q, want an error", in, got)
		}
	}
	if !RepoUsesSSH("git@github.com:a/b.git") || RepoUsesSSH("https://github.com/a/b.git") {
		t.Fatal("RepoUsesSSH")
	}
	if RepoHost("git@git.example.com:a/b/c.git") != "git.example.com" || RepoHost("https://gitlab.com/a/b.git") != "gitlab.com" {
		t.Fatal("RepoHost")
	}
	if !PinnedHost("gitlab.com") || !PinnedHost("bitbucket.org") || PinnedHost("git.example.com") {
		t.Fatal("PinnedHost")
	}
}

func TestValidateBranch(t *testing.T) {
	for _, b := range []string{"main", "release/2.x", "feature-x", "v1.2"} {
		if err := ValidateBranch(b); err != nil {
			t.Errorf("%q: %v", b, err)
		}
	}
	for _, b := range []string{"", "-f", "/main", "main/", "a..b", "a//b", "x.lock", ".hidden", "a/.b", "has space", "a;b", "a~1", "a^", "a:b"} {
		if ValidateBranch(b) == nil {
			t.Errorf("%q: no error", b)
		}
	}
}

// testHostKey makes a line shaped like a real host key.
func testHostKey(host, typ string, fill byte) string {
	return host + " " + typ + " " + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 51))
}

func TestHostKeys(t *testing.T) {
	a, b := testHostKey("git.example.com", "ssh-ed25519", 1), testHostKey("git.example.com", "ssh-rsa", 2)
	keys, err := ParseHostKeys("git.example.com", "# git.example.com:22 SSH-2.0-OpenSSH_9.6\n"+a+"\n\n  "+b+"  \n"+a+"\n")
	if err != nil || len(keys) != 2 || keys[0].Type != "ssh-ed25519" || keys[1].Line != b {
		t.Fatalf("keys %+v, %v", keys, err)
	}
	// As ssh-keygen -l prints it: SHA256: and 43 characters, no padding.
	if fp := keys[0].Fingerprint; !strings.HasPrefix(fp, "SHA256:") || len(fp) != 50 || strings.Contains(fp, "=") || fp == keys[1].Fingerprint {
		t.Fatalf("fingerprint %q", fp)
	}
	if KnownHostsText(keys) != a+"\n"+b+"\n" {
		t.Fatalf("known hosts %q", KnownHostsText(keys))
	}
	for name, text := range map[string]string{
		"another host":   testHostKey("evil.example.com", "ssh-ed25519", 1),
		"wildcard":       strings.Replace(a, "git.example.com", "*", 1),
		"marker":         "@cert-authority " + a,
		"unknown type":   testHostKey("git.example.com", "ssh-dss", 1),
		"not base64":     "git.example.com ssh-ed25519 " + strings.Repeat("!", 60),
		"trailing words": a + " extra",
		"too many":       strings.Repeat(a+"x\n", 1),
	} {
		if keys, err := ParseHostKeys("git.example.com", text); err == nil {
			t.Errorf("%s: parsed %+v", name, keys)
		}
	}

	d := Deploy{
		Site:    Site{Domain: "example.com", SystemUser: "k_example_com", PHPVersion: "8.3", WebDir: "public"},
		RepoURL: "git@git.example.com:ops/app.git", Branch: "main", TimeoutMinutes: 60, KnownHosts: a + "\n",
	}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Deploy){
		"no keys for an unknown host": func(d *Deploy) { d.KnownHosts = "" },
		"keys of another host":        func(d *Deploy) { d.KnownHosts = testHostKey("evil.example.com", "ssh-ed25519", 1) + "\n" },
		"keys for a pinned host":      func(d *Deploy) { d.RepoURL = "git@gitlab.com:ops/app.git" },
		"keys for https":              func(d *Deploy) { d.RepoURL = "https://git.example.com/ops/app.git" },
		"not as Keel wrote them":      func(d *Deploy) { d.KnownHosts = "  " + a + "\n\n" },
		"token for GitLab":            func(d *Deploy) { d.RepoURL, d.KnownHosts, d.Token = "https://gitlab.com/ops/app.git", "", "abc_123" },
	} {
		bad := d
		change(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s: no error", name)
		}
	}
	for _, url := range []string{"git@gitlab.com:ops/app.git", "git@bitbucket.org:ops/app.git", "https://git.example.com/ops/app.git"} {
		ok := d
		ok.RepoURL, ok.KnownHosts = url, ""
		if err := ok.Validate(); err != nil {
			t.Errorf("%s: %v", url, err)
		}
	}
}

func TestDeployValidate(t *testing.T) {
	d := Deploy{
		Site:    Site{Domain: "example.com", SystemUser: "k_example_com", PHPVersion: "8.3", WebDir: "public"},
		RepoURL: "git@github.com:acme/shop.git", Branch: "main", Script: DefaultDeployScriptV1, TimeoutMinutes: 60,
	}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	withToken := d
	withToken.RepoURL, withToken.Token = "https://github.com/acme/shop.git", "ghs_16C7e42F292c6912E7710c838347Ae178B4a"
	if err := withToken.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Deploy){
		"raw url":   func(d *Deploy) { d.RepoURL = "acme/shop" },
		"branch":    func(d *Deploy) { d.Branch = "-x" },
		"script":    func(d *Deploy) { d.Script = strings.Repeat("x", MaxDeployScript+1) },
		"timeout 0": func(d *Deploy) { d.TimeoutMinutes = 0 },
		"long":      func(d *Deploy) { d.TimeoutMinutes = MaxDeployTimeout + 1 },
		"site":      func(d *Deploy) { d.Site.SystemUser = "root" },
		"ssh token": func(d *Deploy) { d.Token = "ghs_abc" },
		"bad token": func(d *Deploy) { d.RepoURL, d.Token = "https://github.com/acme/shop.git", "ghs abc\n" },
	} {
		bad := d
		change(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
