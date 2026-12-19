package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// PHP comes from packages.sury.org, Ondřej Surý's repository. His Launchpad
// PPA (ppa:ondrej/php), which Keel used before, stopped getting builds in
// November 2026 and changed its Release label, so apt-get update fails on
// every server that still lists it. phpRepoStep replaces the PPA with the
// new repository, set up as packages.sury.org/php/README.txt does.
var (
	suryKeyringURL = "https://packages.sury.org/debsuryorg-archive-keyring.deb"
	suryKeyring    = "/usr/share/keyrings/debsuryorg-archive-keyring.gpg"
	osReleasePath  = "/etc/os-release"
	// installDeb installs a downloaded package. A variable so tests skip dpkg.
	installDeb = func(ctx context.Context, out io.Writer, path string) error {
		cmd := exec.CommandContext(ctx, "dpkg", "-i", path)
		cmd.Env = commandEnv()
		cmd.Stdout, cmd.Stderr = out, out
		return cmd.Run()
	}
)

var codenamePattern = regexp.MustCompile(`^[a-z]+$`)

// phpRepoStep sets up packages.sury.org for PHP. With always false it only
// acts on a server that still lists the old PPA, so recipes that don't
// install PHP can run apt-get update again.
func phpRepoStep(always bool) step {
	title := "use packages.sury.org for PHP"
	if !always {
		title = "check the PHP package repository"
	}
	return step{title: title, fn: func(ctx context.Context, out io.Writer) error {
		return usePHPRepo(ctx, out, always)
	}}
}

func usePHPRepo(ctx context.Context, out io.Writer, always bool) error {
	ppa, err := ppaFiles()
	if err != nil {
		return err
	}
	if !always && len(ppa) == 0 {
		fmt.Fprintln(out, "nothing to change")
		return nil
	}
	if len(ppa) > 0 {
		fmt.Fprintln(out, "ppa:ondrej/php is deprecated and no longer updated; moving PHP to packages.sury.org")
	}
	if _, err := os.Stat(rooted(suryKeyring)); errors.Is(err, fs.ErrNotExist) {
		if err := installSuryKeyring(ctx, out); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	codename, err := osCodename()
	if err != nil {
		return err
	}
	sources := fmt.Sprintf("Types: deb\nURIs: https://packages.sury.org/php/\nSuites: %s\nComponents: main\nSigned-By: %s\n", codename, suryKeyring)
	list := filepath.Join(aptDir, "sources.list.d")
	if err := writeFileAtomic(filepath.Join(list, "php.sources"), []byte(sources)); err != nil {
		return err
	}
	// php.list is the repository's older file name; it would list it twice.
	for _, f := range append(ppa, filepath.Join(list, "php.list")) {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	keys, err := filepath.Glob(filepath.Join(aptDir, "trusted.gpg.d", "ondrej-ubuntu-php.gpg*"))
	if err != nil {
		return err
	}
	for _, f := range keys {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	fmt.Fprintf(out, "wrote %s/php.sources for %s\n", list, codename)
	for _, f := range ppa {
		fmt.Fprintf(out, "removed %s\n", f)
	}
	return nil
}

// ppaFiles lists the apt sources add-apt-repository wrote for ppa:ondrej/php:
// a .list on Ubuntu 22.04, a .sources file on 24.04.
func ppaFiles() ([]string, error) {
	var files []string
	for _, ext := range []string{"list", "sources"} {
		m, err := filepath.Glob(filepath.Join(aptDir, "sources.list.d", "ondrej-ubuntu-php-*."+ext))
		if err != nil {
			return nil, err
		}
		files = append(files, m...)
	}
	return files, nil
}

// installSuryKeyring downloads and installs the package that holds the
// repository's signing key, so later key changes arrive through apt.
func installSuryKeyring(ctx context.Context, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, suryKeyringURL, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("downloading the packages.sury.org keyring: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading the packages.sury.org keyring: %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	// A .deb is an ar archive.
	if !strings.HasPrefix(string(body), "!<arch>\n") {
		return errors.New("the packages.sury.org keyring download is not a Debian package")
	}
	tmp, err := os.CreateTemp("", "debsuryorg-archive-keyring-*.deb")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := installDeb(ctx, out, tmp.Name()); err != nil {
		return fmt.Errorf("installing the packages.sury.org keyring: %w", err)
	}
	return nil
}

// osReleaseValue reads one value from /etc/os-release, or "".
func osReleaseValue(key string) string {
	b, err := os.ReadFile(rooted(osReleasePath))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

// osCodename reads the release codename, such as noble, from /etc/os-release.
func osCodename() (string, error) {
	b, err := os.ReadFile(rooted(osReleasePath))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "VERSION_CODENAME="); ok {
			v = strings.Trim(v, `"'`)
			if codenamePattern.MatchString(v) {
				return v, nil
			}
		}
	}
	return "", errors.New("no release codename in /etc/os-release")
}
