package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// Where WordPress comes from: the latest release and its checksum, both from
// wordpress.org over HTTPS. Variables so tests can serve their own.
var (
	wordPressURL    = "https://wordpress.org/latest.tar.gz"
	wordPressSumURL = "https://wordpress.org/latest.tar.gz.sha1"
)

const (
	maxInstallDownload = 200 << 20
	installTmpDir      = "/var/lib/keel/tmp"
)

// runAsUserFrom is runAsUser with stdin from a reader, for unpacking an
// archive root downloaded without letting the site user's tools run as root.
var runAsUserFrom = func(ctx context.Context, out io.Writer, s protocol.Site, dir string, stdin io.Reader, name string, args ...string) error {
	cmd, err := siteUserCommand(ctx, s, name, args...)
	if err != nil {
		return err
	}
	cmd.Dir, cmd.Env, cmd.Stdin = dir, userEnv(s), stdin
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 10 * time.Second
	return cmd.Run()
}

func runSiteInstall(ctx context.Context, send sendFunc, id string, raw json.RawMessage) protocol.JobResult {
	var p protocol.SiteInstall
	if err := json.Unmarshal(raw, &p); err != nil {
		return protocol.JobResult{Error: "malformed params"}
	}
	if err := p.Validate(true); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	switch p.App {
	case protocol.InstallWordPress:
		return runSteps(ctx, send, id, wordPressSteps(p))
	}
	return protocol.JobResult{Error: "unsupported app " + p.App}
}

// checkFreshSite refuses to install over anything but the placeholder page
// Keel put in a new site.
func checkFreshSite(s protocol.Site) error {
	if _, err := lookupUser(s.SystemUser); err != nil {
		return fmt.Errorf("user %s does not exist; is the site set up?", s.SystemUser)
	}
	entries, err := os.ReadDir(rooted(s.Root()))
	if err != nil {
		return fmt.Errorf("the site folder %s is missing; is the site set up?", s.Root())
	}
	for _, e := range entries {
		if e.Name() != "index.php" && e.Name() != "index.html" {
			return fmt.Errorf("%s already has files in it (%s); an app is only installed into a new, empty site", s.Root(), e.Name())
		}
		b, err := os.ReadFile(rooted(s.Root() + "/" + e.Name()))
		if err != nil || !bytes.Contains(b, []byte("laceholder from Keel")) {
			return fmt.Errorf("%s already has a %s of its own; an app is only installed into a new, empty site", s.Root(), e.Name())
		}
	}
	return nil
}

// download fetches url into a root-only temporary file and returns its path
// and SHA-1.
func download(ctx context.Context, url string) (path, sum string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", errors.New(resp.Status)
	}
	if err := os.MkdirAll(rooted(installTmpDir), 0o700); err != nil {
		return "", "", err
	}
	f, err := os.CreateTemp(rooted(installTmpDir), "install-*")
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	h := sha1.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxInstallDownload+1))
	if err == nil && n > maxInstallDownload {
		err = errors.New("the download is larger than expected")
	}
	if err != nil {
		os.Remove(f.Name())
		return "", "", err
	}
	return f.Name(), hex.EncodeToString(h.Sum(nil)), nil
}

func fetchText(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New(resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	return strings.TrimSpace(string(b)), err
}

func wordPressSteps(p protocol.SiteInstall) []step {
	s := p.Site
	var archive string
	return []step{
		{title: "check that " + s.Root() + " is a new site", fn: func(context.Context, io.Writer) error { return checkFreshSite(s) }},
		{title: "download WordPress from wordpress.org", fn: func(ctx context.Context, out io.Writer) error {
			want, err := fetchText(ctx, wordPressSumURL)
			if err != nil {
				return fmt.Errorf("downloading the checksum: %w", err)
			}
			path, got, err := download(ctx, wordPressURL)
			if err != nil {
				return fmt.Errorf("downloading WordPress: %w", err)
			}
			if got != strings.ToLower(want) {
				os.Remove(path)
				return fmt.Errorf("the download's checksum %s is not the published %s; nothing was installed", got, want)
			}
			archive = path
			fmt.Fprintf(out, "checksum %s matches\n", got)
			return nil
		}},
		{title: "unpack it into " + s.Root(), fn: func(ctx context.Context, out io.Writer) error {
			defer os.Remove(archive)
			f, err := os.Open(archive)
			if err != nil {
				return err
			}
			defer f.Close()
			// As the site user, so nothing in the archive can write
			// outside what that user can reach.
			if err := runAsUserFrom(ctx, out, s, s.Root(), f, "tar", "-xzf", "-", "--strip-components=1", "--no-same-owner", "--no-same-permissions"); err != nil {
				return fmt.Errorf("unpacking WordPress: %w", err)
			}
			return nil
		}},
		{title: "write wp-config.php", fn: func(ctx context.Context, out io.Writer) error {
			// The file holds the database password, so it goes through
			// stdin and never into the job log.
			if _, errOut, err := runAsUserWithInput(ctx, s, s.Root(), wpConfig(p), "sh", "-c", wpConfigWriteScript); err != nil {
				return fmt.Errorf("writing wp-config.php: %v %s", err, strings.TrimSpace(errOut))
			}
			fmt.Fprintf(out, "WordPress uses the database %s as %s\n", p.Database, p.DBUser)
			return nil
		}},
	}
}

const wpConfigWriteScript = `set -e
tmp=$(mktemp wp-config.keel-XXXXXX)
trap 'rm -f "$tmp"' EXIT
cat >"$tmp"
chmod 640 "$tmp"
mv -f "$tmp" wp-config.php
trap - EXIT`

// wpSaltChars leaves out quotes and backslashes, so a salt needs no escaping
// inside a single-quoted PHP string.
const wpSaltChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!#%()*+,-./:;=?@[]^_{|}~"

func wpSalt() string {
	b := make([]byte, 64)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(wpSaltChars))))
		if err != nil {
			panic(err)
		}
		b[i] = wpSaltChars[n.Int64()]
	}
	return string(b)
}

// wpConfig is the site's wp-config.php. The database values were validated
// as letters, digits and underscores, so they need no escaping.
func wpConfig(p protocol.SiteInstall) string {
	var b strings.Builder
	b.WriteString("<?php\n// Written by Keel when it installed WordPress. The file is yours to change.\n\n")
	for _, kv := range [][2]string{{"DB_NAME", p.Database}, {"DB_USER", p.DBUser}, {"DB_PASSWORD", p.DBPassword},
		{"DB_HOST", "localhost"}, {"DB_CHARSET", "utf8mb4"}, {"DB_COLLATE", ""}} {
		fmt.Fprintf(&b, "define( '%s', '%s' );\n", kv[0], kv[1])
	}
	b.WriteString("\n")
	for _, k := range []string{"AUTH_KEY", "SECURE_AUTH_KEY", "LOGGED_IN_KEY", "NONCE_KEY", "AUTH_SALT", "SECURE_AUTH_SALT", "LOGGED_IN_SALT", "NONCE_SALT"} {
		fmt.Fprintf(&b, "define( '%s', '%s' );\n", k, wpSalt())
	}
	b.WriteString(`
$table_prefix = 'wp_';

define( 'WP_DEBUG', false );

if ( ! defined( 'ABSPATH' ) ) {
	define( 'ABSPATH', __DIR__ . '/' );
}

require_once ABSPATH . 'wp-settings.php';
`)
	return b.String()
}
