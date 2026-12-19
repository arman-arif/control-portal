package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/protocol"
)

func useCronDir(t *testing.T) string {
	t.Helper()
	old := cronDir
	cronDir = t.TempDir()
	t.Cleanup(func() { cronDir = old })
	return cronDir
}

// The tests' machine may have no cron; the agent must not try to install it.
func init() { haveCron = func() bool { return true } }

func TestCronSyncInstallsCron(t *testing.T) {
	oldDir, oldHave, oldInstall := cronDir, haveCron, installCron
	t.Cleanup(func() { cronDir, haveCron, installCron = oldDir, oldHave, oldInstall })
	cronDir = t.TempDir()
	haveCron = func() bool { return false }
	installs, fail := 0, false
	installCron = func() (string, error) {
		installs++
		if fail {
			return "E: Unable to locate package cron", errors.New("exit status 100")
		}
		return "", nil
	}
	one := protocol.CronSync{Entries: []protocol.CronEntry{{ID: 1, Schedule: "@hourly", Command: "true"}}}
	if res := runCronSync(cronJob(t, one)); !res.OK || installs != 1 {
		t.Fatalf("sync: %+v, installs %d", res, installs)
	}
	// Removing the last job needs no cron.
	if res := runCronSync(cronJob(t, protocol.CronSync{})); !res.OK || installs != 1 {
		t.Fatalf("empty sync: %+v, installs %d", res, installs)
	}
	// If it can't be installed, no file is left that would never run.
	fail = true
	res := runCronSync(cronJob(t, one))
	if res.OK || !strings.Contains(res.Error, "Unable to locate package cron") {
		t.Fatalf("failed install: %+v", res)
	}
	if left, _ := os.ReadDir(cronDir); len(left) != 0 {
		t.Fatalf("a cron file was written without cron: %v", left)
	}
}

func cronJob(t *testing.T, p protocol.CronSync) protocol.Job {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.Job{Action: protocol.ActionCronSync, Params: raw}
}

func TestCronFileContent(t *testing.T) {
	site := &protocol.Site{Domain: "example.com", SystemUser: "k_example_com", WebDir: "public", PHPVersion: "8.3"}
	got := string(cronFileContent(site, []protocol.CronEntry{
		{ID: 7, Schedule: "* * * * *", Command: "php artisan schedule:run"},
		{ID: 9, Schedule: "@daily", Command: "date +%F > today"},
	}))
	for _, want := range []string{
		"MAILTO=\"\"\n",
		"SHELL=/bin/sh\n",
		"# keel cron job 7\n* * * * * k_example_com cd '/home/k_example_com/example.com' && php artisan schedule:run\n",
		"@daily k_example_com cd '/home/k_example_com/example.com' && date +\\%F > today\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	root := string(cronFileContent(nil, []protocol.CronEntry{{ID: 1, Schedule: "0 3 * * *", Command: "apt-get clean"}}))
	if !strings.Contains(root, "0 3 * * * root cd '/root' && apt-get clean\n") {
		t.Errorf("root file:\n%s", root)
	}
}

func TestRunCronSync(t *testing.T) {
	dir := useCronDir(t)
	path := filepath.Join(dir, "keel-root")

	res := runCronSync(cronJob(t, protocol.CronSync{Entries: []protocol.CronEntry{{ID: 1, Schedule: "@hourly", Command: "true"}}}))
	if !res.OK {
		t.Fatal(res.Error)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v", fi.Mode())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("left %d files, want only keel-root", len(entries))
	}

	// No entries removes the file; removing it again is fine.
	for range 2 {
		if res := runCronSync(cronJob(t, protocol.CronSync{})); !res.OK {
			t.Fatal(res.Error)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("file still there: %v", err)
	}

	// A bad schedule or command is refused before anything is written.
	for _, e := range []protocol.CronEntry{{Schedule: "* * *", Command: "true"}, {Schedule: "@daily", Command: "a\n* * * * * root evil"}} {
		if res := runCronSync(cronJob(t, protocol.CronSync{Entries: []protocol.CronEntry{e}})); res.OK {
			t.Errorf("%+v accepted", e)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("file written for a refused sync: %v", err)
	}
}

func TestRunCronSyncSiteUser(t *testing.T) {
	dir := useCronDir(t)
	old := lookupUser
	t.Cleanup(func() { lookupUser = old })
	lookupUser = func(name string) (*user.User, error) { return nil, user.UnknownUserError(name) }

	site := &protocol.Site{Domain: "example.com", SystemUser: "k_example_com", WebDir: "public", PHPVersion: "8.3"}
	p := protocol.CronSync{Site: site, Entries: []protocol.CronEntry{{ID: 1, Schedule: "@hourly", Command: "true"}}}
	if res := runCronSync(cronJob(t, p)); res.OK || !strings.Contains(res.Error, "does not exist") {
		t.Fatalf("missing user: %+v", res)
	}
	lookupUser = func(name string) (*user.User, error) {
		return &user.User{Username: name, Uid: "1001", Gid: "1001"}, nil
	}
	if res := runCronSync(cronJob(t, p)); !res.OK {
		t.Fatal(res.Error)
	}
	if _, err := os.Stat(filepath.Join(dir, "keel-k_example_com")); err != nil {
		t.Fatal(err)
	}
}

func TestRunCronRun(t *testing.T) {
	oldRoot, oldUser := runAsRoot, runAsUser
	t.Cleanup(func() { runAsRoot, runAsUser = oldRoot, oldUser })
	var ran []string
	runAsRoot = func(ctx context.Context, out io.Writer, dir, command string) error {
		ran = append(ran, "root:"+dir+":"+command)
		return nil
	}
	runAsUser = func(ctx context.Context, out io.Writer, s protocol.Site, dir string, env []string, name string, args ...string) (string, error) {
		ran = append(ran, s.SystemUser+":"+dir+":"+strings.Join(args, " "))
		return "", nil
	}
	oldLookup := lookupUser
	t.Cleanup(func() { lookupUser = oldLookup })
	lookupUser = func(name string) (*user.User, error) { return &user.User{Username: name}, nil }

	send := func(typ, id string, v any) error { return nil }
	raw, _ := json.Marshal(protocol.CronRun{Command: "uptime"})
	if res := runCronRun(t.Context(), send, "j1", raw); !res.OK {
		t.Fatal(res.Error)
	}
	site := &protocol.Site{Domain: "example.com", SystemUser: "k_example_com", WebDir: "public", PHPVersion: "8.3"}
	raw, _ = json.Marshal(protocol.CronRun{Site: site, Command: "php artisan inspire"})
	if res := runCronRun(t.Context(), send, "j2", raw); !res.OK {
		t.Fatal(res.Error)
	}
	want := []string{"root:/root:uptime", "k_example_com:/home/k_example_com/example.com:-c php artisan inspire"}
	if strings.Join(ran, "|") != strings.Join(want, "|") {
		t.Errorf("ran %q, want %q", ran, want)
	}
	raw, _ = json.Marshal(protocol.CronRun{Command: ""})
	if res := runCronRun(t.Context(), send, "j3", raw); res.OK {
		t.Error("empty command ran")
	}
}
