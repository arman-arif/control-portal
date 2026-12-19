package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/protocol"
)

func scanJob(host string) protocol.Job {
	raw, _ := json.Marshal(protocol.HostKeyScan{Host: host})
	return protocol.Job{Action: protocol.ActionHostKeyScan, Params: raw}
}

func TestHostKeyScan(t *testing.T) {
	old := sshKeyscan
	t.Cleanup(func() { sshKeyscan = old })
	line := "git.example.com ssh-ed25519 " + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 51))
	var asked string
	answer, fail := "# git.example.com:22 SSH-2.0-OpenSSH_9.6\n"+line+"\n", error(nil)
	sshKeyscan = func(_ context.Context, host string) (string, error) { asked = host; return answer, fail }

	res := runHostKeyScan(context.Background(), scanJob("git.example.com"))
	var keys []protocol.HostKey
	if !res.OK || json.Unmarshal(res.Result, &keys) != nil || len(keys) != 1 || keys[0].Line != line || asked != "git.example.com" {
		t.Fatalf("scan: %+v, keys %+v", res, keys)
	}
	// A host that answers for another name, or not at all, gives nothing to trust.
	answer = strings.Replace(line, "git.example.com", "other.example.com", 1) + "\n"
	if res := runHostKeyScan(context.Background(), scanJob("git.example.com")); res.OK {
		t.Fatalf("keys of another host: %+v", res)
	}
	answer, fail = "", errors.New("exit status 1")
	if res := runHostKeyScan(context.Background(), scanJob("git.example.com")); res.OK || !strings.Contains(res.Error, "port 22") {
		t.Fatalf("no answer: %+v", res)
	}
	asked = ""
	for _, host := range []string{"", "-oProxyCommand=x", "git.example.com; reboot", "10.0.0.1"} {
		if res := runHostKeyScan(context.Background(), scanJob(host)); res.OK || asked != "" {
			t.Fatalf("%q: %+v, asked %q", host, res, asked)
		}
	}
}

func TestKnownHostsFor(t *testing.T) {
	for host, pinned := range map[string]string{"github.com": githubKnownHosts, "gitlab.com": gitlabKnownHosts, "bitbucket.org": bitbucketKnownHosts} {
		got, err := knownHostsFor(protocol.Deploy{RepoURL: "git@" + host + ":acme/shop.git", KnownHosts: "ignored"})
		if err != nil || got != pinned {
			t.Fatalf("%s: %q, %v", host, got, err)
		}
		// Every pinned line is a real key line for that host and no other.
		keys, err := protocol.ParseHostKeys(host, pinned)
		if err != nil || len(keys) != 3 {
			t.Fatalf("%s pinned keys: %+v, %v", host, keys, err)
		}
	}
	// The fingerprints each host publishes.
	want := map[string]string{
		"gitlab.com ssh-ed25519":    "SHA256:eUXGGm1YGsMAS7vkcx6JOJdOGHPem5gQp4taiCfCLB8",
		"bitbucket.org ssh-ed25519": "SHA256:ybgmFkzwOSotHTHLJgHO0QN8L0xErw6vd0VhFA9m3SM",
	}
	for _, host := range []string{"gitlab.com", "bitbucket.org"} {
		text := gitlabKnownHosts
		if host == "bitbucket.org" {
			text = bitbucketKnownHosts
		}
		keys, _ := protocol.ParseHostKeys(host, text)
		for _, k := range keys {
			if fp, ok := want[host+" "+k.Type]; ok && fp != k.Fingerprint {
				t.Errorf("%s %s fingerprint %s, published %s", host, k.Type, k.Fingerprint, fp)
			}
		}
	}
	confirmed := "git.example.com ssh-ed25519 " + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 51)) + "\n"
	if got, err := knownHostsFor(protocol.Deploy{RepoURL: "git@git.example.com:acme/shop.git", KnownHosts: confirmed}); err != nil || got != confirmed {
		t.Fatalf("confirmed keys: %q, %v", got, err)
	}
	if _, err := knownHostsFor(protocol.Deploy{RepoURL: "git@git.example.com:acme/shop.git"}); err == nil {
		t.Fatal("an unknown host with no confirmed keys was trusted")
	}
	// The real ssh-keygen agrees with the fingerprints, where it is installed.
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	cmd := exec.Command("ssh-keygen", "-lf", "-")
	cmd.Stdin = strings.NewReader(gitlabKnownHosts)
	out, err := cmd.Output()
	if err != nil || !strings.Contains(string(out), want["gitlab.com ssh-ed25519"]) {
		t.Fatalf("ssh-keygen: %s, %v", out, err)
	}
}
