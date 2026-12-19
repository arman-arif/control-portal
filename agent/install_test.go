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
