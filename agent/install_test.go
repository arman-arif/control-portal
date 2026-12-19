package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/protocol"
)

// wordPressArchive is a tiny archive laid out like the real one.
func wordPressArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range map[string]string{
		"wordpress/index.php":            "<?php // WordPress front controller\n",
		"wordpress/wp-settings.php":      "<?php\n",
		"wordpress/wp-admin/install.php": "<?php\n",
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		io.WriteString(tw, body)
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestInstallWordPress(t *testing.T) {
	f := newFakeSystem(t)
	archive := wordPressArchive(t)
	sum := sha1.Sum(archive)
	published := hex.EncodeToString(sum[:])
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha1") {
			io.WriteString(w, published+"\n")
			return
		}
		w.Write(archive)
	}))
	defer web.Close()
	oldURL, oldSum, oldFrom, oldInput := wordPressURL, wordPressSumURL, runAsUserFrom, runAsUserWithInput
	t.Cleanup(func() {
		wordPressURL, wordPressSumURL, runAsUserFrom, runAsUserWithInput = oldURL, oldSum, oldFrom, oldInput
	})
	wordPressURL, wordPressSumURL = web.URL+"/latest.tar.gz", web.URL+"/latest.tar.gz.sha1"
	// The real commands, in the fake root and without changing user.
	runAsUserFrom = func(ctx context.Context, out io.Writer, s protocol.Site, dir string, stdin io.Reader, name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = f.root+dir, stdin, out, out
		return cmd.Run()
	}
	runAsUserWithInput = func(ctx context.Context, s protocol.Site, dir string, stdin string, name string, args ...string) (string, string, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir, cmd.Stdin = f.root+dir, strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return "", string(out), err
	}

	site := testSite()
	site.WebDir = ""
	secret := strings.Repeat("k9Zq", 6)
	p := protocol.SiteInstall{Site: site, App: protocol.InstallWordPress, Database: "wp_example_com", DBUser: "wp_example_com", DBPassword: secret}
	raw, _ := json.Marshal(p)
	install := func() (protocol.JobResult, string) {
		var logs logCapture
		res := runSiteInstall(context.Background(), logs.send, "j1", raw)
		return res, logs.text.String()
	}

	// Not before the site exists.
	if res, _ := install(); res.OK || !strings.Contains(res.Error, "is the site set up") {
		t.Fatalf("before the site: %+v", res)
	}
	if res := f.run(siteApplySteps(site, stackWithPHP)); !res.OK {
		t.Fatalf("site: %+v", res)
	}
	root := "/home/k_example_com/example.com"

	// A wrong checksum installs nothing.
	published = strings.Repeat("0", 40)
	if res, _ := install(); res.OK || !strings.Contains(res.Error, "checksum") {
		t.Fatalf("bad checksum: %+v", res)
	}
	if f.exists(root+"/wp-settings.php") || f.exists(root+"/wp-config.php") {
		t.Fatal("files were unpacked despite the checksum")
	}
	if left, _ := os.ReadDir(f.root + installTmpDir); len(left) != 0 {
		t.Fatalf("download left behind: %v", left)
	}
	published = hex.EncodeToString(sum[:])

	res, log := install()
	if !res.OK {
		t.Fatalf("install: %+v\n%s", res, log)
	}
	if index := f.read(root + "/index.php"); !strings.Contains(index, "WordPress front controller") {
		t.Fatalf("index.php = %q", index)
	}
	if !f.exists(root + "/wp-admin/install.php") {
		t.Fatal("wp-admin is missing")
	}
	config := f.read(root + "/wp-config.php")
	for _, want := range []string{"define( 'DB_NAME', 'wp_example_com' );", "define( 'DB_USER', 'wp_example_com' );", "define( 'DB_PASSWORD', '" + secret + "' );",
		"define( 'DB_HOST', 'localhost' );", "$table_prefix = 'wp_';", "require_once ABSPATH . 'wp-settings.php';"} {
		if !strings.Contains(config, want) {
			t.Errorf("wp-config.php misses %q", want)
		}
	}
	if info, err := os.Stat(f.root + root + "/wp-config.php"); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("wp-config.php mode: %v, %v", info, err)
	}
	// Eight different salts, none of them able to end a PHP string.
	salts := map[string]bool{}
	for _, line := range strings.Split(config, "\n") {
		if strings.Contains(line, "_KEY'") || strings.Contains(line, "_SALT'") {
			v := strings.TrimSuffix(line[strings.Index(line, ", '")+3:], "' );")
			if len(v) != 64 || strings.ContainsAny(v, `'\`) {
				t.Errorf("salt %q", v)
			}
			salts[v] = true
		}
	}
	if len(salts) != 8 {
		t.Fatalf("%d distinct salts", len(salts))
	}
	if strings.Contains(log, secret) {
		t.Fatal("the job log holds the database password")
	}
	if left, _ := os.ReadDir(f.root + installTmpDir); len(left) != 0 {
		t.Fatalf("download left behind: %v", left)
	}

	// The download folder is root's alone, but the folder above it stays
	// open: Nginx and site users pass through it for ACME challenges and
	// worker scripts.
	if info, err := os.Stat(f.root + stateDir); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("%s mode: %v, %v", stateDir, info, err)
	}
	if info, err := os.Stat(f.root + installTmpDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("%s mode: %v, %v", installTmpDir, info, err)
	}
	// A server where an older agent left it private is repaired.
	os.Chmod(f.root+stateDir, 0o700)
	if err := ensureStateDir(); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(f.root + stateDir); info.Mode().Perm() != 0o755 {
		t.Fatalf("%s was not opened again: %v", stateDir, info.Mode())
	}

	// Never over a site that has files of its own.
	if res, _ := install(); res.OK || !strings.Contains(res.Error, "new, empty site") {
		t.Fatalf("second install: %+v", res)
	}
}

func TestInstallRejectsBadParams(t *testing.T) {
	site := testSite()
	for name, p := range map[string]protocol.SiteInstall{
		"unknown app": {Site: site, App: "drupal"},
		"no password": {Site: site, App: protocol.InstallWordPress, Database: "wp_a", DBUser: "wp_a"},
		"bad name":    {Site: site, App: protocol.InstallWordPress, Database: "wp'a", DBUser: "wp_a", DBPassword: strings.Repeat("k9Zq", 6)},
		"static site": {Site: protocol.Site{Domain: "example.com", SystemUser: "k_example_com", Type: protocol.SiteStatic}, App: protocol.InstallWordPress,
			Database: "wp_a", DBUser: "wp_a", DBPassword: strings.Repeat("k9Zq", 6)},
	} {
		raw, _ := json.Marshal(p)
		var logs logCapture
		if res := runSiteInstall(context.Background(), logs.send, "j1", raw); res.OK {
			t.Errorf("%s: installed", name)
		}
	}
}

func TestInstallFrameworks(t *testing.T) {
	secret := strings.Repeat("k9Zq", 6)
	for _, app := range []string{protocol.InstallLaravel, protocol.InstallSymfony, protocol.InstallCodeIgniter} {
		t.Run(app, func(t *testing.T) {
			f := newFakeSystem(t)
			oldUser, oldInput := runAsUser, runAsUserWithInput
			t.Cleanup(func() { runAsUser, runAsUserWithInput = oldUser, oldInput })
			site := testSite()
			root := f.root + site.Dir()
			var ran []string
			// Composer is played by a few files of the kind each project has.
			runAsUser = func(ctx context.Context, out io.Writer, s protocol.Site, dir string, env []string, name string, args ...string) (string, error) {
				ran = append(ran, strings.Join(append([]string{name}, args...), " "))
				if name != "bash" {
					return "", nil
				}
				if args[len(args)-1] != composerCreateScript || !slices.Contains(env, "KEEL_PACKAGE="+protocol.ComposerPackages[app]) {
					t.Errorf("composer ran as %q with %q", args, env)
				}
				os.Remove(root + "/public/index.php")
				files := map[string]string{"public/index.php": "<?php // front controller\n", "composer.json": "{}\n"}
				switch app {
				case protocol.InstallLaravel:
					files[".env"] = "APP_NAME=Laravel\nAPP_ENV=local\nAPP_DEBUG=true\nAPP_URL=http://localhost\n\nDB_CONNECTION=sqlite\n# DB_HOST=127.0.0.1\n# DB_PORT=3306\n# DB_DATABASE=laravel\n# DB_USERNAME=root\n# DB_PASSWORD=\n\nSESSION_DRIVER=database\n"
				case protocol.InstallCodeIgniter:
					files["env"] = "# CI_ENVIRONMENT = production\n# app.baseURL = ''\n"
				}
				for name, body := range files {
					if err := os.WriteFile(root+"/"+name, []byte(body), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				return "", nil
			}
			runAsUserWithInput = func(ctx context.Context, s protocol.Site, dir string, stdin string, name string, args ...string) (string, string, error) {
				cmd := exec.CommandContext(ctx, name, args...)
				cmd.Dir, cmd.Stdin = f.root+dir, strings.NewReader(stdin)
				var out, errOut bytes.Buffer
				cmd.Stdout, cmd.Stderr = &out, &errOut
				err := cmd.Run()
				return out.String(), errOut.String(), err
			}
			p := protocol.SiteInstall{Site: site, App: app}
			if protocol.InstallNeedsDatabase(app) {
				p.Database, p.DBUser, p.DBPassword = "app_example_com", "app_example_com", secret
			}
			raw, _ := json.Marshal(p)
			install := func() (protocol.JobResult, string) {
				var logs logCapture
				res := runSiteInstall(context.Background(), logs.send, "j1", raw)
				return res, logs.text.String()
			}
			if res := f.run(siteApplySteps(site, stackWithPHP)); !res.OK {
				t.Fatalf("site: %+v", res)
			}
			if res, _ := install(); res.OK || !strings.Contains(res.Error, "Composer is not installed") {
				t.Fatalf("without Composer: %+v", res)
			}
			os.MkdirAll(f.root+"/usr/bin", 0o755)
			os.WriteFile(f.root+composerPath, nil, 0o755)

			res, log := install()
			if !res.OK {
				t.Fatalf("install: %+v\n%s", res, log)
			}
			if index := f.read(site.Dir() + "/public/index.php"); !strings.Contains(index, "front controller") {
				t.Fatalf("index.php = %q", index)
			}
			if dest, err := os.Readlink(f.root + "/usr/local/lib/keel/php8.3/php"); err != nil || dest != "/usr/bin/php8.3" {
				t.Fatalf("php shim: %q, %v", dest, err)
			}
			switch app {
			case protocol.InstallLaravel:
				env := f.read(site.Dir() + "/.env")
				for _, want := range []string{"APP_ENV=production\n", "APP_DEBUG=false\n", "APP_URL=http://example.com\n", "DB_CONNECTION=mysql\n", "DB_HOST=localhost\n",
					"DB_DATABASE=app_example_com\n", "DB_USERNAME=app_example_com\n", "DB_PASSWORD=" + secret + "\n", "APP_NAME=Laravel\n", "SESSION_DRIVER=database\n"} {
					if !strings.Contains(env, want) {
						t.Errorf(".env misses %q:\n%s", want, env)
					}
				}
				if strings.Contains(env, "sqlite") || strings.Contains(env, "# DB_") || strings.Count(env, "DB_DATABASE=") != 1 {
					t.Errorf(".env:\n%s", env)
				}
				if !slices.Contains(ran, "/usr/bin/php8.3 artisan migrate --force --no-interaction") {
					t.Errorf("ran %q", ran)
				}
				if strings.Contains(log, secret) {
					t.Error("the job log holds the database password")
				}
			case protocol.InstallSymfony:
				if local := f.read(site.Dir() + "/.env.local"); !strings.Contains(local, "APP_ENV=prod\n") {
					t.Errorf(".env.local = %q", local)
				}
			case protocol.InstallCodeIgniter:
				if env := f.read(site.Dir() + "/.env"); !strings.Contains(env, "\nCI_ENVIRONMENT = production\n") || !strings.Contains(env, "app.baseURL = 'http://example.com/'\n") {
					t.Errorf(".env = %q", env)
				}
			}
			// Not a second time: the site has a project now.
			if res, _ := install(); res.OK || !strings.Contains(res.Error, "new, empty site") {
				t.Fatalf("second install: %+v", res)
			}
		})
	}
}

func TestSetEnvVars(t *testing.T) {
	got := setEnvVars("A=1\n# B=old\n  #C=x\nBB=keep\n", [][2]string{{"B", "2"}, {"C", "3"}, {"D", "4"}})
	if want := "A=1\nB=2\nC=3\nBB=keep\nD=4\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := setEnvVars("", [][2]string{{"A", "1"}}); got != "\nA=1\n" && got != "A=1\n" {
		t.Fatalf("empty file: %q", got)
	}
}
