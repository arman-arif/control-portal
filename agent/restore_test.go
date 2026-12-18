package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// fakeRestore makes a real backup of the fake site and the database "shop",
// and replaces the user switch and mysql so a restore runs as the test user.
// It returns the backup's location, what was sent to mysql, and the folder
// where each loaded dump is written under its database's name.
func fakeRestore(t *testing.T) (root string, site protocol.Site, loc string, sql *strings.Builder, loaded string) {
	t.Helper()
	root, site = fakeBackupSystem(t)
	loc = protocol.BackupLocation(3, protocol.BackupKindSite, site.Domain, time.Now(), "00c0ffee")
	var logs logCapture
	if _, res := makeBackup(context.Background(), logs.send, "j1", protocol.Backup{Location: loc, Site: &site, Databases: []string{"shop"}}); !res.OK {
		t.Fatalf("backup: %+v %s", res, logs.text.String())
	}
	_, site, sql, loaded, _ = fakeRestoreFrom(t, root, site)
	return root, site, loc, sql, loaded
}

// fakeRestoreFrom replaces the user switch and mysql for a restore in a fake
// system made by fakeBackupSystem.
func fakeRestoreFrom(t *testing.T, root string, site protocol.Site) (string, protocol.Site, *strings.Builder, string, error) {
	t.Helper()
	oldScript, oldLoad, oldDirs, oldMySQL := siteScriptCommand, databaseLoadCommand, ensureRestoredSiteDirs, runMySQL
	t.Cleanup(func() {
		siteScriptCommand, databaseLoadCommand, ensureRestoredSiteDirs, runMySQL = oldScript, oldLoad, oldDirs, oldMySQL
	})
	siteScriptCommand = func(ctx context.Context, s protocol.Site, script string, args ...string) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, "sh", append([]string{"-c", script, "sh"}, args...)...), nil
	}
	ensureRestoredSiteDirs = func(io.Writer, protocol.Site) error { return nil }
	sql := &strings.Builder{}
	runMySQL = func(_ context.Context, _ io.Writer, s string) (string, error) {
		sql.WriteString(s)
		return "", nil
	}
	loaded := t.TempDir()
	databaseLoadCommand = func(ctx context.Context, name string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", `cat > "$1"`, "sh", loaded+"/"+name)
	}
	return root, site, sql, loaded, nil
}

func runRestore(t *testing.T, r protocol.BackupRestore) (protocol.JobResult, string) {
	t.Helper()
	var logs logCapture
	res := runSteps(context.Background(), logs.send, "j1", restoreSteps(r))
	return res, logs.text.String()
}

func TestRestoreSiteFiles(t *testing.T) {
	root, site, loc, sql, _ := fakeRestore(t)
	dir := root + site.Dir()
	// After the backup: a file changes, one is added, .env changes.
	write(t, dir+"/public/index.php", "<?php echo 'broken';\n")
	write(t, dir+"/public/new.txt", "newer than the backup\n")
	write(t, dir+"/.env", "APP_KEY=rotated\n")

	res, log := runRestore(t, protocol.BackupRestore{Location: loc, Site: &site})
	if !res.OK {
		t.Fatalf("%+v\n%s", res, log)
	}
	if b, _ := os.ReadFile(dir + "/public/index.php"); string(b) != "<?php echo 'hi';\n" {
		t.Fatalf("index.php = %q", b)
	}
	if _, err := os.Stat(dir + "/public/new.txt"); !os.IsNotExist(err) {
		t.Fatal("a file newer than the backup is still there")
	}
	if b, _ := os.ReadFile(dir + "/.env"); string(b) != "APP_KEY=secret\n" {
		t.Fatalf(".env = %q, want the backup's", b)
	}
	for _, gone := range []string{dir + ".keel-restore", dir + ".keel-old"} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s left behind", gone)
		}
	}
	if sql.Len() != 0 {
		t.Fatalf("a files-only restore touched databases: %q", sql)
	}

	// Keeping the current .env.
	write(t, dir+"/.env", "APP_KEY=current\n")
	if res, log := runRestore(t, protocol.BackupRestore{Location: loc, Site: &site, KeepEnv: true}); !res.OK {
		t.Fatalf("%+v\n%s", res, log)
	}
	if b, _ := os.ReadFile(dir + "/.env"); string(b) != "APP_KEY=current\n" {
		t.Fatalf("kept .env = %q", b)
	}
	// Keeping a .env that doesn't exist means having none.
	os.Remove(dir + "/.env")
	if res, log := runRestore(t, protocol.BackupRestore{Location: loc, Site: &site, KeepEnv: true}); !res.OK {
		t.Fatalf("%+v\n%s", res, log)
	}
	if _, err := os.Stat(dir + "/.env"); !os.IsNotExist(err) {
		t.Fatal("restored the backup's .env although the current (absent) one was to be kept")
	}
}

func TestRestoreDatabase(t *testing.T) {
	_, _, loc, sql, loaded := fakeRestore(t)
	res, log := runRestore(t, protocol.BackupRestore{Location: loc, Databases: []protocol.BackupDBTarget{{Name: "shop", Into: "shop_copy"}}})
	if !res.OK {
		t.Fatalf("%+v\n%s", res, log)
	}
	if !strings.Contains(sql.String(), "DROP DATABASE IF EXISTS `shop_copy`") || !strings.Contains(sql.String(), "CREATE DATABASE `shop_copy`") {
		t.Fatalf("sql = %q", sql)
	}
	if b, _ := os.ReadFile(loaded + "/shop_copy"); string(b) != "CREATE TABLE t (id int);\n-- shop\n" {
		t.Fatalf("loaded %q", b)
	}
}

func TestRestoreRefusesDamagedBackups(t *testing.T) {
	root, site, loc, sql, _ := fakeRestore(t)
	dir := root + site.Dir()
	backup := root + backupRoot + "/" + loc
	write(t, dir+"/public/index.php", "<?php echo 'current';\n")

	// A damaged dump is found before any database is dropped.
	dump, _ := os.ReadFile(backup + "/db-shop.sql.gz")
	os.WriteFile(backup+"/db-shop.sql.gz", append(dump, 0), 0o600)
	res, _ := runRestore(t, protocol.BackupRestore{Location: loc, Site: &site, Databases: []protocol.BackupDBTarget{{Name: "shop", Into: "shop"}}})
	if res.OK || !strings.Contains(res.Error, "damaged") || sql.Len() != 0 {
		t.Fatalf("damaged dump: %+v, sql %q", res, sql)
	}
	if b, _ := os.ReadFile(dir + "/public/index.php"); string(b) != "<?php echo 'current';\n" {
		t.Fatal("the site changed although the restore failed")
	}
	os.WriteFile(backup+"/db-shop.sql.gz", dump, 0o600)

	// A damaged archive is found while unpacking, before the swap.
	archive, _ := os.ReadFile(backup + "/files.tar.gz")
	bad := append([]byte{}, archive...)
	bad[len(bad)/2] ^= 0xff
	os.WriteFile(backup+"/files.tar.gz", bad, 0o600)
	res, _ = runRestore(t, protocol.BackupRestore{Location: loc, Site: &site})
	if res.OK {
		t.Fatal("restored a damaged archive")
	}
	if b, _ := os.ReadFile(dir + "/public/index.php"); string(b) != "<?php echo 'current';\n" {
		t.Fatal("the site changed although the archive was damaged")
	}
	if _, err := os.Stat(dir + ".keel-restore"); !os.IsNotExist(err) {
		t.Fatal("a half-unpacked folder was left behind")
	}
	os.WriteFile(backup+"/files.tar.gz", archive, 0o600)

	// No manifest: an incomplete backup is never restored.
	os.Rename(backup+"/manifest.json", backup+"/manifest.bak")
	if res, _ = runRestore(t, protocol.BackupRestore{Location: loc, Site: &site}); res.OK || !strings.Contains(res.Error, "no manifest") {
		t.Fatalf("no manifest: %+v", res)
	}
	os.Rename(backup+"/manifest.bak", backup+"/manifest.json")

	// Asking for a database the backup doesn't hold.
	if res, _ = runRestore(t, protocol.BackupRestore{Location: loc, Databases: []protocol.BackupDBTarget{{Name: "blog", Into: "blog"}}}); res.OK || !strings.Contains(res.Error, "no dump of blog") {
		t.Fatalf("missing dump: %+v", res)
	}
}

// If loading the backup's dump fails after the database was dropped, the copy
// taken just before is loaded back.
func TestRestoreDatabasePutsBackOnFailure(t *testing.T) {
	root, _, loc, sql, loaded := fakeRestore(t)
	failOnce := t.TempDir() + "/fail"
	write(t, failOnce, "")
	databaseLoadCommand = func(ctx context.Context, name string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", `if [ -e "$2" ]; then rm "$2"; echo "ERROR 1064 (42000) at line 3: syntax error" >&2; exit 1; fi; cat > "$1"`,
			"sh", loaded+"/"+name, failOnce)
	}
	res, log := runRestore(t, protocol.BackupRestore{Location: loc, Databases: []protocol.BackupDBTarget{{Name: "shop", Into: "shop"}}})
	if res.OK || !strings.Contains(res.Error, "ERROR 1064 (42000) at line 3: syntax error") || !strings.Contains(res.Error, "shop was put back as it was") {
		t.Fatalf("res = %+v\n%s", res, log)
	}
	// The second load was the copy taken before the restore.
	if b, _ := os.ReadFile(loaded + "/shop"); string(b) != "CREATE TABLE t (id int);\n-- shop\n" {
		t.Fatalf("put back %q", b)
	}
	if strings.Count(sql.String(), "DROP DATABASE IF EXISTS `shop`") != 2 {
		t.Fatalf("sql = %q", sql)
	}
	// The copy is removed once it has been loaded back.
	if entries, _ := os.ReadDir(root + backupRoot + "/.before-restore"); len(entries) != 0 {
		t.Fatalf("copies left: %v", entries)
	}

	// No room for the copy: nothing is dropped.
	sql.Reset()
	freeSpace = func(string) (int64, error) { return 1 << 20, nil }
	res, _ = runRestore(t, protocol.BackupRestore{Location: loc, Databases: []protocol.BackupDBTarget{{Name: "shop", Into: "shop"}}})
	if res.OK || !strings.Contains(res.Error, "not enough free disk space") || sql.Len() != 0 {
		t.Fatalf("no room: %+v, sql %q", res, sql)
	}
}

// Folders an earlier, interrupted restore left behind don't block the next.
func TestRestoreClearsLeftovers(t *testing.T) {
	root, site, loc, _, _ := fakeRestore(t)
	dir := root + site.Dir()
	write(t, dir+".keel-restore/half/unpacked.txt", "x")
	write(t, dir+".keel-old/old.txt", "x")
	if res, log := runRestore(t, protocol.BackupRestore{Location: loc, Site: &site}); !res.OK {
		t.Fatalf("%+v\n%s", res, log)
	}
	for _, gone := range []string{dir + ".keel-restore", dir + ".keel-old"} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s left behind", gone)
		}
	}
	if b, _ := os.ReadFile(dir + "/public/index.php"); string(b) != "<?php echo 'hi';\n" {
		t.Fatalf("index.php = %q", b)
	}
}

// A staging copy: the live site's backup goes into another site, its .env
// pointed at the staging databases and user, and nothing else in it changed.
func TestRestoreIntoStaging(t *testing.T) {
	root, live := fakeBackupSystem(t)
	write(t, root+live.Dir()+"/.env", "APP_NAME=Shop\nDB_HOST=127.0.0.1\nDB_DATABASE=\"shop\"\nDB_USERNAME=shop\nDB_PASSWORD=livepassword\nCACHE=redis\n")
	loc := protocol.BackupLocation(3, protocol.BackupKindSite, live.Domain, time.Now(), "00c0ffee")
	var logs logCapture
	if _, res := makeBackup(context.Background(), logs.send, "j1", protocol.Backup{Location: loc, Site: &live, Databases: []string{"shop"}}); !res.OK {
		t.Fatalf("backup: %+v", res)
	}
	_, _, sql, loaded, _ := fakeRestoreFrom(t, root, live)
	staging := protocol.Site{Domain: "staging.example.com", SystemUser: "k_staging_example_com", WebDir: "public", PHPVersion: "8.3"}
	os.MkdirAll(root+staging.HomeDir(), 0o750)
	r := protocol.BackupRestore{Location: loc, Site: &staging, Databases: []protocol.BackupDBTarget{{Name: "shop", Into: "shop_stg"}},
		Env: &protocol.EnvDBRewrite{Renames: map[string]string{"shop": "shop_stg"}, User: "stg7", Password: "Stagingpassword123"}}
	res, log := runRestore(t, r)
	if !res.OK {
		t.Fatalf("%+v\n%s", res, log)
	}
	env, _ := os.ReadFile(root + staging.Dir() + "/.env")
	want := "APP_NAME=Shop\nDB_HOST=127.0.0.1\nDB_DATABASE=shop_stg\nDB_USERNAME=stg7\nDB_PASSWORD=Stagingpassword123\nCACHE=redis\n"
	if string(env) != want {
		t.Fatalf(".env = %q\nwant  %q", env, want)
	}
	if b, _ := os.ReadFile(root + staging.Dir() + "/public/index.php"); string(b) != "<?php echo 'hi';\n" {
		t.Fatalf("staging files: %q", b)
	}
	// Live is untouched: its files, its .env, its database.
	if b, _ := os.ReadFile(root + live.Dir() + "/.env"); !strings.Contains(string(b), "DB_PASSWORD=livepassword") {
		t.Fatalf("live .env changed: %q", b)
	}
	if strings.Contains(sql.String(), "`shop`") {
		t.Fatalf("live database touched: %q", sql)
	}
	if _, err := os.Stat(loaded + "/shop_stg"); err != nil {
		t.Fatal("the dump wasn't loaded into shop_stg")
	}
	// The password never reached the log.
	if strings.Contains(log, "Stagingpassword123") {
		t.Fatal("password in the log")
	}
}
