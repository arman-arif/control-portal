package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// renderInstallScript returns the script a panel with this fingerprint serves.
func renderInstallScript(t *testing.T, fingerprint string) string {
	t.Helper()
	a := &API{cfg: Config{PublicURL: "https://panel.test", TLSFingerprint: fingerprint}}
	rec := httptest.NewRecorder()
	a.handleInstallScript(rec, httptest.NewRequest(http.MethodGet, "/install.sh", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	return rec.Body.String()
}

// runRegisterLine runs the script's register line with a stand-in for the agent
// and returns the arguments the agent would get.
func runRegisterLine(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	fake := filepath.Join(dir, "keel-agent")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nfor a in \"$@\"; do echo \"$a\"; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var vars, register string
	for _, line := range strings.Split(script, "\n") {
		switch {
		case strings.HasPrefix(line, "PANEL_URL=") || strings.HasPrefix(line, "TLS_FINGERPRINT="):
			vars += line + "\n"
		case strings.HasPrefix(line, "/usr/local/bin/keel-agent register"):
			register = strings.Replace(line, "/usr/local/bin/keel-agent", fake, 1)
		}
	}
	if register == "" {
		t.Fatal("no register line in the script")
	}
	out, err := exec.Command("bash", "-c", "set -euo pipefail\n"+vars+"TOKEN=tok\n"+register).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.Join(strings.Fields(string(out)), " ")
}

func TestInstallScriptPassesFingerprint(t *testing.T) {
	fp := "spki-sha256:" + strings.Repeat("ab", 32)
	got := runRegisterLine(t, renderInstallScript(t, fp))
	want := "register --panel https://panel.test --token tok --fingerprint " + fp
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestInstallScriptWithoutFingerprint(t *testing.T) {
	got := runRegisterLine(t, renderInstallScript(t, ""))
	want := "register --panel https://panel.test --token tok"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestInstallScriptParses(t *testing.T) {
	for _, fp := range []string{"", "spki-sha256:" + strings.Repeat("ab", 32)} {
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(renderInstallScript(t, fp))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fingerprint %q: %v: %s", fp, err, out)
		}
	}
}

// Linking a server again must restart an agent that is already running, or it
// keeps the old credentials the panel no longer accepts.
func TestInstallScriptRestartsAgent(t *testing.T) {
	script := renderInstallScript(t, "")
	if !strings.Contains(script, "\nsystemctl restart keel-agent\n") {
		t.Fatal("the install script doesn't restart keel-agent")
	}
	if strings.Contains(script, "--now") {
		t.Fatal("the install script still uses enable --now, which leaves a running agent alone")
	}
}

// The script stops on a system Keel has no package recipes for, before it
// downloads or changes anything.
func TestInstallScriptChecksTheSystem(t *testing.T) {
	script := renderInstallScript(t, "")
	start, end := strings.Index(script, "OS_RELEASE="), strings.Index(script, "case \"$(uname -m)\" in")
	if start < 0 || end < start || strings.Index(script, "curl -fsSL \"$PANEL_URL/downloads") < end {
		t.Fatal("the system check is missing, or comes after the download")
	}
	check := "set -euo pipefail\nfail() { echo \"keel: $*\" >&2; exit 1; }\n" + script[start:end] + "echo accepted\n"
	run := func(osRelease string, env ...string) (string, error) {
		file := filepath.Join(t.TempDir(), "os-release")
		if err := os.WriteFile(file, []byte(osRelease), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-c", check)
		cmd.Env = append(append(os.Environ(), "KEEL_OS_RELEASE="+file), env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, ok := range []string{
		"ID=ubuntu\nVERSION_ID=\"22.04\"\n", "ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n",
		"PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nID=debian\nVERSION_ID=\"12\"\n", "ID=debian\nVERSION_ID=\"13\"\n",
	} {
		if out, err := run(ok); err != nil || strings.TrimSpace(out) != "accepted" {
			t.Errorf("%q: %v: %s", ok, err, out)
		}
	}
	for _, bad := range []string{
		"ID=ubuntu\nVERSION_ID=\"20.04\"\n", "ID=debian\nVERSION_ID=\"11\"\n", "ID=\"rocky\"\nVERSION_ID=\"9.4\"\n",
		"ID=debian\n", "",
	} {
		out, err := run(bad)
		if err == nil || !strings.Contains(out, "Keel manages Ubuntu 22.04 and 24.04 and Debian 12 and 13") {
			t.Errorf("%q was accepted: %s", bad, out)
		}
		// Whoever knows better can go on.
		if out, err := run(bad, "KEEL_ANY_OS=1"); err != nil || !strings.HasSuffix(strings.TrimSpace(out), "accepted") {
			t.Errorf("%q with KEEL_ANY_OS=1: %v: %s", bad, err, out)
		}
	}
}
