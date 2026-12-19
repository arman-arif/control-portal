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
	"io/fs"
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

// stateDir is Keel's own folder. Other users must be able to pass through
// it: Nginx reads ACME challenges in it and Supervisor, as a site's user,
// runs worker scripts in it. What is private in it sets its own mode.
const stateDir = "/var/lib/keel"

// ensureStateDir makes stateDir, and opens it again if something left it
// private.
func ensureStateDir() error {
	if err := os.MkdirAll(rooted(stateDir), 0o755); err != nil {
		return err
	}
	return os.Chmod(rooted(stateDir), 0o755)
}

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
	case protocol.InstallLaravel, protocol.InstallSymfony, protocol.InstallCodeIgniter:
		return runSteps(ctx, send, id, composerSteps(p))
	default:
		return runSteps(ctx, send, id, starterSteps(p))
	}
}

// checkFreshSite refuses to install over anything but the placeholder page
// Keel put in a new site.
func checkFreshSite(s protocol.Site) error {
	if _, err := lookupUser(s.SystemUser); err != nil {
		return fmt.Errorf("user %s does not exist; is the site set up?", s.SystemUser)
	}
	// With a web directory, the site folder holds only the way down to it.
	if s.WebDir != "" {
		top, _, _ := strings.Cut(s.WebDir, "/")
		above, err := os.ReadDir(rooted(s.Dir()))
		if err != nil {
			return fmt.Errorf("the site folder %s is missing; is the site set up?", s.Dir())
		}
		for _, e := range above {
			if e.Name() != top {
				return fmt.Errorf("%s already has files in it (%s); an app is only installed into a new, empty site", s.Dir(), e.Name())
			}
		}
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
	if err := ensureStateDir(); err != nil {
		return "", "", err
	}
	// Downloads are root's alone until they are checked and unpacked.
	if err := os.Mkdir(rooted(installTmpDir), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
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
			if err := writeAsUser(ctx, s, s.Root(), "wp-config.php", wpConfig(p)); err != nil {
				return err
			}
			fmt.Fprintf(out, "WordPress uses the database %s as %s\n", p.Database, p.DBUser)
			return nil
		}},
	}
}

// writeAsUserScript writes stdin to the file named by its argument, through a
// temporary file, as whoever runs it.
const writeAsUserScript = `set -e
tmp=$(mktemp "$1.keel-XXXXXX")
trap 'rm -f "$tmp"' EXIT
cat >"$tmp"
chmod 640 "$tmp"
mv -f "$tmp" "$1"
trap - EXIT`

// writeAsUser writes a file in dir as the site user. The content goes
// through stdin, so it never shows in a process list or the job log.
func writeAsUser(ctx context.Context, s protocol.Site, dir, name, content string) error {
	if _, errOut, err := runAsUserWithInput(ctx, s, dir, content, "sh", "-c", writeAsUserScript, "sh", name); err != nil {
		return fmt.Errorf("writing %s: %v %s", name, err, strings.TrimSpace(errOut))
	}
	return nil
}

func readAsUser(ctx context.Context, s protocol.Site, dir, name string) (string, error) {
	out, errOut, err := runAsUserWithInput(ctx, s, dir, "", "head", "-c", "262144", name)
	if err != nil {
		return "", fmt.Errorf("reading %s: %v %s", name, err, strings.TrimSpace(errOut))
	}
	return out, nil
}

// composerCreateScript makes the project beside the site folder, since
// Composer wants an empty target, then moves it in over Keel's placeholder.
const composerCreateScript = `tmp="$HOME/.keel/install"
rm -rf "$tmp"
mkdir -p "$HOME/.keel"
php /usr/bin/composer create-project --no-interaction --no-progress --prefer-dist "$KEEL_PACKAGE" "$tmp"
rm -f "$KEEL_SITE_DIR/public/index.php"
rmdir "$KEEL_SITE_DIR/public"
cp -a "$tmp/." "$KEEL_SITE_DIR/"
rm -rf "$tmp"
`

const composerPath = "/usr/bin/composer"

// composerSteps installs a PHP framework with composer create-project, as
// the site user, then sets it up for this site.
func composerSteps(p protocol.SiteInstall) []step {
	s := p.Site
	pkg := protocol.ComposerPackages[p.App]
	steps := []step{
		{title: "check that " + s.Dir() + " is a new site", fn: func(context.Context, io.Writer) error {
			if err := checkFreshSite(s); err != nil {
				return err
			}
			if _, err := os.Stat(rooted(composerPath)); err != nil {
				return errors.New("Composer is not installed; install it from the server's Stack tab")
			}
			return nil
		}},
		{title: "composer create-project " + pkg, fn: func(ctx context.Context, out io.Writer) error {
			if err := ensurePHPShim(s.PHPVersion); err != nil {
				return err
			}
			if _, err := runAsUser(ctx, out, s, s.HomeDir(), userEnv(s, "KEEL_PACKAGE="+pkg), "bash", "-e", "-c", composerCreateScript); err != nil {
				return fmt.Errorf("composer create-project failed: %w", err)
			}
			return nil
		}},
	}
	url := "http://" + s.Domain
	switch p.App {
	case protocol.InstallLaravel:
		steps = append(steps,
			step{title: "point .env at the database " + p.Database, fn: func(ctx context.Context, out io.Writer) error {
				env, err := readAsUser(ctx, s, s.Dir(), ".env")
				if err != nil {
					return err
				}
				return writeAsUser(ctx, s, s.Dir(), ".env", setEnvVars(env, [][2]string{
					{"APP_ENV", "production"}, {"APP_DEBUG", "false"}, {"APP_URL", url},
					{"DB_CONNECTION", "mysql"}, {"DB_HOST", "localhost"}, {"DB_PORT", "3306"},
					{"DB_DATABASE", p.Database}, {"DB_USERNAME", p.DBUser}, {"DB_PASSWORD", p.DBPassword},
				}))
			}},
			step{title: "php artisan migrate", fn: func(ctx context.Context, out io.Writer) error {
				// The site's own PHP by its full path: a bare "php" would be looked up on the agent's PATH.
				if _, err := runAsUser(ctx, out, s, s.Dir(), userEnv(s), "/usr/bin/php"+s.PHPVersion, "artisan", "migrate", "--force", "--no-interaction"); err != nil {
					return fmt.Errorf("the project is in place, but making its database tables failed: %w", err)
				}
				return nil
			}},
		)
	case protocol.InstallSymfony:
		steps = append(steps, step{title: "run Symfony in the prod environment", fn: func(ctx context.Context, out io.Writer) error {
			return writeAsUser(ctx, s, s.Dir(), ".env.local", "# Written by Keel. Settings here override .env on this server.\nAPP_ENV=prod\n")
		}})
	case protocol.InstallCodeIgniter:
		steps = append(steps, step{title: "write .env for production", fn: func(ctx context.Context, out io.Writer) error {
			env, err := readAsUser(ctx, s, s.Dir(), "env")
			if err != nil {
				return err
			}
			return writeAsUser(ctx, s, s.Dir(), ".env", strings.TrimRight(env, "\n")+"\n\n# Set by Keel.\nCI_ENVIRONMENT = production\napp.baseURL = '"+url+"/'\n")
		}})
	}
	return steps
}

// setEnvVars sets KEY=value lines in a .env file's content: the first line
// that sets the key, even commented out, is replaced; a key the file doesn't
// mention is added at the end.
func setEnvVars(content string, vars [][2]string) string {
	lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	for _, kv := range vars {
		line, found := kv[0]+"="+kv[1], false
		for i, l := range lines {
			name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "#"))
			if strings.HasPrefix(name, kv[0]+"=") {
				lines[i], found = line, true
				break
			}
		}
		if !found {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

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
