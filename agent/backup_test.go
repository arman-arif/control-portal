package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// fakeBackupSystem runs backups in a temporary root: tar runs as the test
// user, and mysqldump is replaced by a script that prints fixed SQL, or fails
// for a database named "broken".
func fakeBackupSystem(t *testing.T) (root string, site protocol.Site) {
	t.Helper()
	root = t.TempDir()
	oldRoot := sysRoot
	oldArchive, oldDump, oldSizes, oldFree := siteArchiveCommand, databaseDumpCommand, databaseSizes, freeSpace
	t.Cleanup(func() {
		sysRoot = oldRoot
		siteArchiveCommand, databaseDumpCommand, databaseSizes, freeSpace = oldArchive, oldDump, oldSizes, oldFree
	})
	sysRoot = root
	siteArchiveCommand = func(ctx context.Context, s protocol.Site) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, "tar", "--create", "--gzip", "--file=-", "--directory="+rooted(s.Dir()), "."), nil
	}
	databaseDumpCommand = func(ctx context.Context, name string) *exec.Cmd {
		if name == "broken" {
			return exec.CommandContext(ctx, "sh", "-c", "echo 'mysqldump: Got error: 1049: Unknown database' >&2; exit 2")
		}
		return exec.CommandContext(ctx, "sh", "-c", "echo 'CREATE TABLE t (id int);'; echo \"-- $1\"", "sh", name)
	}
	databaseSizes = func(context.Context, []string) (int64, error) { return 1000, nil }
	freeSpace = func(string) (int64, error) { return 10 << 30, nil }

	site = protocol.Site{Domain: "example.com", SystemUser: "k_example_com", WebDir: "public", PHPVersion: "8.3"}
	write(t, root+site.Dir()+"/public/index.php", "<?php echo 'hi';\n")
	write(t, root+site.Dir()+"/.env", "APP_KEY=secret\n")
	return root, site
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestMakeSiteBackup(t *testing.T) {
	root, site := fakeBackupSystem(t)
	loc := protocol.BackupLocation(3, protocol.BackupKindSite, site.Domain, time.Now(), "00c0ffee")
	var logs logCapture
	m, res := makeBackup(context.Background(), logs.send, "j1", protocol.Backup{Location: loc, Site: &site, Databases: []string{"shop", "blog"}})
	if !res.OK {
		t.Fatalf("%+v\n%s", res, logs.text.String())
	}
	dir := root + backupRoot + "/" + loc
	if info, err := os.Stat(root + backupRoot); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("backup root: %v %v", info, err)
	}
	names := []string{}
	for _, f := range m.Files {
		names = append(names, f.Name)
		if got := sha256File(t, dir+"/"+f.Name); got != f.SHA256 {
			t.Errorf("%s: manifest says %s, file is %s", f.Name, f.SHA256, got)
		}
		if info, _ := os.Stat(dir + "/" + f.Name); info.Size() != f.Size || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: size %d mode %v, manifest %d", f.Name, info.Size(), info.Mode(), f.Size)
		}
	}
	if !slices.Equal(names, []string{"files.tar.gz", "db-shop.sql.gz", "db-blog.sql.gz"}) {
		t.Fatalf("files = %v", names)
	}
	if m.Kind != protocol.BackupKindSite || m.Site != "example.com" || m.Format != protocol.BackupFormat || m.Created.IsZero() {
		t.Fatalf("manifest = %+v", m)
	}

	// The manifest on disk is the one returned to the panel.
	var onDisk protocol.BackupManifest
	b, _ := os.ReadFile(dir + "/manifest.json")
	if err := json.Unmarshal(b, &onDisk); err != nil || onDisk.Size() != m.Size() || len(onDisk.Files) != 3 {
		t.Fatalf("manifest.json = %s (%v)", b, err)
	}

	// The archive holds the site folder, .env included, with relative paths.
	out, err := exec.Command("tar", "--list", "--gzip", "--file="+dir+"/files.tar.gz").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"./public/index.php", "./.env"} {
		if !strings.Contains(string(out), want+"\n") {
			t.Errorf("archive misses %s:\n%s", want, out)
		}
	}
	// A dump is gzipped SQL.
	f, _ := os.Open(dir + "/db-shop.sql.gz")
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	if sql, _ := io.ReadAll(zr); string(sql) != "CREATE TABLE t (id int);\n-- shop\n" {
		t.Fatalf("dump = %q", sql)
	}
}

func TestMakeDatabaseBackup(t *testing.T) {
	root, _ := fakeBackupSystem(t)
	loc := protocol.BackupLocation(3, protocol.BackupKindDatabase, "shop", time.Now(), "00c0ffee")
	var logs logCapture
	m, res := makeBackup(context.Background(), logs.send, "j1", protocol.Backup{Location: loc, Databases: []string{"shop"}})
	if !res.OK || m.Kind != protocol.BackupKindDatabase || m.Site != "" || len(m.Files) != 1 || m.Files[0].Name != "db-shop.sql.gz" {
		t.Fatalf("%+v %+v", res, m)
	}
	if _, err := os.Stat(root + backupRoot + "/" + loc + "/manifest.json"); err != nil {
		t.Fatal(err)
	}
}

func TestFailedBackupLeavesNothing(t *testing.T) {
	root, site := fakeBackupSystem(t)
	loc := protocol.BackupLocation(3, protocol.BackupKindSite, site.Domain, time.Now(), "00c0ffee")
	var logs logCapture
	_, res := makeBackup(context.Background(), logs.send, "j1", protocol.Backup{Location: loc, Site: &site, Databases: []string{"shop", "broken"}})
	if res.OK || !strings.Contains(res.Error, "mysqldump: Got error: 1049: Unknown database (exit status 2)") || !strings.Contains(logs.text.String(), "Unknown database") {
		t.Fatalf("res = %+v, log %q", res, logs.text.String())
	}
	if _, err := os.Stat(root + backupRoot + "/" + loc); !os.IsNotExist(err) {
		t.Fatalf("partial backup left behind: %v", err)
	}

	// Not enough room: refused before anything is written.
	freeSpace = func(string) (int64, error) { return 100 << 20, nil }
	logs = logCapture{}
	_, res = makeBackup(context.Background(), logs.send, "j1", protocol.Backup{Location: loc, Site: &site})
	if res.OK || !strings.Contains(res.Error, "not enough free disk space") {
		t.Fatalf("res = %+v", res)
	}
	if _, err := os.Stat(root + backupRoot + "/" + loc); !os.IsNotExist(err) {
		t.Fatal("made a folder for a backup that can't fit")
	}
}

func TestDeleteBackup(t *testing.T) {
	root, site := fakeBackupSystem(t)
	now := time.Now()
	a := protocol.BackupLocation(3, protocol.BackupKindSite, site.Domain, now, "0000000a")
	b := protocol.BackupLocation(3, protocol.BackupKindSite, site.Domain, now, "0000000b")
	for _, loc := range []string{a, b} {
		var logs logCapture
		if _, res := makeBackup(context.Background(), logs.send, "j1", protocol.Backup{Location: loc, Site: &site}); !res.OK {
			t.Fatal(res)
		}
	}
	if err := deleteBackup(io.Discard, a); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root + backupRoot + "/" + a); !os.IsNotExist(err) {
		t.Fatal("backup a is still there")
	}
	if _, err := os.Stat(root + backupRoot + "/" + b + "/manifest.json"); err != nil {
		t.Fatal("deleted the other backup too")
	}
	// Deleting the last one also removes the folders it leaves empty, but
	// never the backup root.
	if err := deleteBackup(io.Discard, b); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root + backupRoot + "/3"); !os.IsNotExist(err) {
		t.Fatal("left empty folders")
	}
	if _, err := os.Stat(root + backupRoot); err != nil {
		t.Fatal("removed the backup root")
	}
	// Already gone is fine; a symlink in place of a backup is not followed.
	if err := deleteBackup(io.Discard, a); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	write(t, target+"/keep", "x")
	os.MkdirAll(filepath.Dir(root+backupRoot+"/"+a), 0o700)
	if err := os.Symlink(target, root+backupRoot+"/"+a); err != nil {
		t.Fatal(err)
	}
	if err := deleteBackup(io.Discard, a); err == nil {
		t.Fatal("deleted through a symlink")
	}
	if _, err := os.Stat(target + "/keep"); err != nil {
		t.Fatal("the symlink's target was touched")
	}
}

func TestRunBackupJobChecksParams(t *testing.T) {
	fakeBackupSystem(t)
	var logs logCapture
	for _, raw := range []string{`{"location":"../../etc"}`, `nope`} {
		for _, action := range []string{protocol.ActionBackupCreate, protocol.ActionBackupDelete} {
			res := runBackupJob(context.Background(), logs.send, "j1", protocol.Job{Action: action, Params: json.RawMessage(raw)})
			if res.OK {
				t.Fatalf("%s accepted %s", action, raw)
			}
		}
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1536: "1.5 KiB", 5 << 30: "5.0 GiB"} {
		if got := formatBytes(n); got != want {
			t.Errorf("%d: %q", n, got)
		}
	}
}

// A file the site user can't read fails the backup, and the error says which
// one: a "ready" backup that silently lacks files would be worse.
func TestUnreadableFileFailsBackup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	root, site := fakeBackupSystem(t)
	secret := root + site.Dir() + "/rootonly.txt"
	write(t, secret, "x")
	if err := os.Chmod(secret, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(secret, 0o600) })
	loc := protocol.BackupLocation(3, protocol.BackupKindSite, site.Domain, time.Now(), "00c0ffee")
	var logs logCapture
	_, res := makeBackup(context.Background(), logs.send, "j1", protocol.Backup{Location: loc, Site: &site})
	if res.OK || !strings.Contains(res.Error, "rootonly.txt: Cannot open: Permission denied") || !strings.Contains(res.Error, "exit status 2") {
		t.Fatalf("res = %+v", res)
	}
	if _, err := os.Stat(root + backupRoot + "/" + loc); !os.IsNotExist(err) {
		t.Fatal("partial backup left behind")
	}
}

// Output split in the middle of a line still gives the whole line.
func TestFirstLineAcrossWrites(t *testing.T) {
	l := &firstLine{w: io.Discard, prefix: "tar: "}
	for _, piece := range []string{"tar: ./x: Cannot op", "en: Permission denied\ntar: Exiting with failure status due to previous errors\n"} {
		l.Write([]byte(piece))
	}
	if err := l.wrap(errors.New("exit status 2")); err.Error() != "tar: ./x: Cannot open: Permission denied (exit status 2)" {
		t.Fatal(err)
	}
	unterminated := &firstLine{w: io.Discard, prefix: "mysqldump: "}
	unterminated.Write([]byte("mysqldump: Got error: 1049"))
	if err := unterminated.wrap(errors.New("exit status 2")); err.Error() != "mysqldump: Got error: 1049 (exit status 2)" {
		t.Fatal(err)
	}
	if err := (&firstLine{w: io.Discard, prefix: "ERROR"}).wrap(errors.New("exit status 1")); err.Error() != "exit status 1" {
		t.Fatal(err)
	}
}
