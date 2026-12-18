package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeAptRoot points the repository code at a temporary root and returns it.
func fakeAptRoot(t *testing.T, codename string) string {
	t.Helper()
	root := t.TempDir()
	oldRoot, oldApt := sysRoot, aptDir
	t.Cleanup(func() { sysRoot, aptDir = oldRoot, oldApt })
	sysRoot, aptDir = root, root+"/etc/apt"
	for _, d := range []string{"/etc/apt/sources.list.d", "/etc/apt/trusted.gpg.d"} {
		if err := os.MkdirAll(root+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, root+osReleasePath, "NAME=\"Ubuntu\"\nVERSION_CODENAME="+codename+"\nID=ubuntu\n")
	return root
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

const wantSources = "Types: deb\nURIs: https://packages.sury.org/php/\nSuites: %s\nComponents: main\nSigned-By: /usr/share/keyrings/debsuryorg-archive-keyring.gpg\n"

func TestPHPRepoReplacesPPA(t *testing.T) {
	// The keyring is already installed, so nothing is downloaded.
	for _, tc := range []struct{ codename, ppa string }{
		{"jammy", "ondrej-ubuntu-php-jammy.list"}, // Ubuntu 22.04
		{"noble", "ondrej-ubuntu-php-noble.sources"},
	} {
		root := fakeAptRoot(t, tc.codename)
		write(t, root+suryKeyring, "key")
		ppa := root + "/etc/apt/sources.list.d/" + tc.ppa
		write(t, ppa, "deb https://ppa.launchpadcontent.net/ondrej/php/ubuntu/ "+tc.codename+" main\n")
		write(t, root+"/etc/apt/trusted.gpg.d/ondrej-ubuntu-php.gpg", "old key")
		write(t, root+"/etc/apt/trusted.gpg.d/ondrej-ubuntu-php.gpg~", "old key")
		write(t, root+"/etc/apt/sources.list.d/nodesource.list", "keep me")

		var out strings.Builder
		if err := usePHPRepo(context.Background(), &out, false); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(root + "/etc/apt/sources.list.d/php.sources")
		if want := strings.Replace(wantSources, "%s", tc.codename, 1); string(got) != want {
			t.Fatalf("%s: php.sources = %q", tc.codename, got)
		}
		for _, gone := range []string{ppa, root + "/etc/apt/trusted.gpg.d/ondrej-ubuntu-php.gpg", root + "/etc/apt/trusted.gpg.d/ondrej-ubuntu-php.gpg~"} {
			if exists(gone) {
				t.Errorf("%s: %s is still there", tc.codename, gone)
			}
		}
		if !exists(root + "/etc/apt/sources.list.d/nodesource.list") {
			t.Errorf("%s: removed another repository", tc.codename)
		}
		if !strings.Contains(out.String(), "deprecated") {
			t.Errorf("%s: log doesn't say why: %q", tc.codename, out.String())
		}
	}
}

func TestPHPRepoWithoutPPA(t *testing.T) {
	root := fakeAptRoot(t, "noble")
	installDebCalled := false
	old := installDeb
	t.Cleanup(func() { installDeb = old })
	installDeb = func(context.Context, io.Writer, string) error { installDebCalled = true; return nil }

	// Only checking: a server without the PPA is left alone.
	if err := usePHPRepo(context.Background(), io.Discard, false); err != nil {
		t.Fatal(err)
	}
	if exists(root+"/etc/apt/sources.list.d/php.sources") || installDebCalled {
		t.Fatal("changed a server that doesn't list the PPA")
	}

	// Installing PHP: the keyring package is downloaded and installed.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.Write([]byte("<html>not a package</html>"))
			return
		}
		w.Write([]byte("!<arch>\ndebian-binary   ..."))
	}))
	defer srv.Close()
	oldURL := suryKeyringURL
	t.Cleanup(func() { suryKeyringURL = oldURL })

	suryKeyringURL = srv.URL + "/bad"
	if err := usePHPRepo(context.Background(), io.Discard, true); err == nil || installDebCalled {
		t.Fatalf("accepted a download that is not a package: %v", err)
	}
	if exists(root + "/etc/apt/sources.list.d/php.sources") {
		t.Fatal("wrote the repository without its key")
	}

	suryKeyringURL = srv.URL + "/keyring.deb"
	write(t, root+"/etc/apt/sources.list.d/php.list", "deb https://packages.sury.org/php/ noble main\n")
	if err := usePHPRepo(context.Background(), io.Discard, true); err != nil || !installDebCalled {
		t.Fatalf("err = %v, keyring installed = %v", err, installDebCalled)
	}
	if got, _ := os.ReadFile(root + "/etc/apt/sources.list.d/php.sources"); string(got) != strings.Replace(wantSources, "%s", "noble", 1) {
		t.Fatalf("php.sources = %q", got)
	}
	if exists(root + "/etc/apt/sources.list.d/php.list") {
		t.Fatal("left the older php.list, which lists the repository twice")
	}
}

func TestOSCodename(t *testing.T) {
	root := fakeAptRoot(t, "noble")
	if c, err := osCodename(); err != nil || c != "noble" {
		t.Fatalf("codename = %q, %v", c, err)
	}
	write(t, root+osReleasePath, "VERSION_CODENAME=\"no ble\"\n")
	if _, err := osCodename(); err == nil {
		t.Fatal("accepted a codename with a space")
	}
}
