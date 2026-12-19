package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/protocol"
)

// fakeSupervisor records supervisorctl calls and answers from replies.
type fakeSupervisor struct {
	calls   []string
	replies map[string]string
}

func useFakeSupervisor(t *testing.T) (*fakeSupervisor, string) {
	t.Helper()
	root := t.TempDir()
	f := &fakeSupervisor{replies: map[string]string{}}
	oldRoot, oldCtl, oldHave, oldLookup := sysRoot, supervisorctl, haveSupervisor, lookupUser
	t.Cleanup(func() { sysRoot, supervisorctl, haveSupervisor, lookupUser = oldRoot, oldCtl, oldHave, oldLookup })
	sysRoot = root
	haveSupervisor = func() bool { return true }
	lookupUser = func(name string) (*user.User, error) { return &user.User{Username: name}, nil }
	supervisorctl = func(_ context.Context, args ...string) (string, error) {
		call := strings.Join(args, " ")
		f.calls = append(f.calls, call)
		out := f.replies[call]
		if strings.Contains(out, "ERROR") {
			return out, errors.New("exit status 2")
		}
		return out, nil
	}
	return f, root
}

func workerJob(t *testing.T, action string, p any) protocol.Job {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.Job{Action: action, Params: raw}
}

func TestWorkerSync(t *testing.T) {
	f, root := useFakeSupervisor(t)
	ctx := context.Background()
	site := protocol.Site{Domain: "example.com", SystemUser: "k_example_com", WebDir: "public", PHPVersion: "8.3"}
	conf := filepath.Join(root, "etc/supervisor/conf.d/keel-k_example_com.conf")
	script := func(id string) string {
		return filepath.Join(root, "var/lib/keel/workers/keel-k_example_com-"+id+".sh")
	}
	queue := protocol.Worker{ID: 4, Command: `php artisan queue:work --sleep=3 ; echo "100%" 'done'`, Processes: 2, StopWait: 60}
	other := protocol.Worker{ID: 5, Command: "node worker.js", Directory: "apps/jobs", Processes: 1, StopWait: 10}

	res := runWorkerJob(ctx, workerJob(t, protocol.ActionWorkerSync, protocol.WorkerSync{Site: site, Workers: []protocol.Worker{queue, other}}))
	if !res.OK {
		t.Fatalf("sync: %+v", res)
	}
	if got := strings.Join(f.calls, ","); got != "reread,update" {
		t.Fatalf("calls %s", got)
	}
	got, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[program:keel-k_example_com-4]\ncommand=/var/lib/keel/workers/keel-k_example_com-4.sh\nuser=k_example_com\nnumprocs=2\n",
		"process_name=%(program_name)s_%(process_num)02d\n",
		"stopasgroup=true\nkillasgroup=true\nstopwaitsecs=60\n",
		"stdout_logfile=/var/log/keel/workers/%(program_name)s_%(process_num)02d.log\n",
		"[program:keel-k_example_com-5]\n",
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	// What a person typed is only ever in the script.
	if strings.Contains(string(got), "artisan") || strings.Contains(string(got), "100%") {
		t.Errorf("the command leaked into the Supervisor file:\n%s", got)
	}
	sh, err := os.ReadFile(script("4"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"#!/bin/sh\n", "export HOME='/home/k_example_com'\n", "export PATH='/usr/local/lib/keel/php8.3:",
		"cd '/home/k_example_com/example.com' || exit 1\n" + queue.Command + "\n",
	} {
		if !strings.Contains(string(sh), want) {
			t.Errorf("missing %q in\n%s", want, sh)
		}
	}
	if st, _ := os.Stat(script("4")); st.Mode().Perm() != 0o755 {
		t.Errorf("script mode %v", st.Mode())
	}
	if sh5, _ := os.ReadFile(script("5")); !strings.Contains(string(sh5), "cd '/home/k_example_com/example.com/apps/jobs' || exit 1\n") {
		t.Errorf("script 5:\n%s", sh5)
	}

	// A changed command changes the revision, so Supervisor restarts it.
	queue.Command = "php artisan queue:work"
	runWorkerJob(ctx, workerJob(t, protocol.ActionWorkerSync, protocol.WorkerSync{Site: site, Workers: []protocol.Worker{queue, other}}))
	changed, _ := os.ReadFile(conf)
	rev := func(conf []byte, program string) string {
		_, after, _ := strings.Cut(string(conf), "[program:"+program+"]")
		_, after, _ = strings.Cut(after, "KEEL_REV=")
		return after[:18]
	}
	if rev(got, "keel-k_example_com-4") == rev(changed, "keel-k_example_com-4") || rev(got, "keel-k_example_com-5") != rev(changed, "keel-k_example_com-5") {
		t.Errorf("revisions: %s -> %s, %s -> %s", rev(got, "keel-k_example_com-4"), rev(changed, "keel-k_example_com-4"),
			rev(got, "keel-k_example_com-5"), rev(changed, "keel-k_example_com-5"))
	}

	// A file Supervisor refuses is put back.
	f.replies["reread"] = "ERROR: CANT_REREAD: something"
	res = runWorkerJob(ctx, workerJob(t, protocol.ActionWorkerSync, protocol.WorkerSync{Site: site, Workers: []protocol.Worker{other}}))
	if res.OK || !strings.Contains(res.Error, "CANT_REREAD") {
		t.Fatalf("refused sync: %+v", res)
	}
	if after, _ := os.ReadFile(conf); string(after) != string(changed) {
		t.Errorf("the file was not put back")
	}
	delete(f.replies, "reread")

	// Removing a worker removes its script; removing all removes the file.
	runWorkerJob(ctx, workerJob(t, protocol.ActionWorkerSync, protocol.WorkerSync{Site: site, Workers: []protocol.Worker{other}}))
	if _, err := os.Stat(script("4")); !os.IsNotExist(err) {
		t.Errorf("script 4 still there: %v", err)
	}
	if _, err := os.Stat(script("5")); err != nil {
		t.Errorf("script 5: %v", err)
	}
	runWorkerJob(ctx, workerJob(t, protocol.ActionWorkerSync, protocol.WorkerSync{Site: site}))
	if _, err := os.Stat(conf); !os.IsNotExist(err) {
		t.Errorf("conf still there: %v", err)
	}

	// Bad params never reach the disk.
	for name, bad := range map[string]protocol.Worker{
		"newline": {ID: 1, Command: "a\nb", Processes: 1, StopWait: 10}, "dir": {ID: 1, Command: "a", Directory: "../x", Processes: 1, StopWait: 10},
		"procs": {ID: 1, Command: "a", Processes: 99, StopWait: 10}, "abs dir": {ID: 1, Command: "a", Directory: "/etc", Processes: 1, StopWait: 10},
	} {
		if res := runWorkerJob(ctx, workerJob(t, protocol.ActionWorkerSync, protocol.WorkerSync{Site: site, Workers: []protocol.Worker{bad}})); res.OK {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestWorkerStatusRestartLog(t *testing.T) {
	f, root := useFakeSupervisor(t)
	ctx := context.Background()
	site := protocol.Site{Domain: "example.com", SystemUser: "k_example_com", WebDir: "public", PHPVersion: "8.3"}
	f.replies["status"] = `keel-k_example_com-4:keel-k_example_com-4_00   RUNNING   pid 811, uptime 0:01:02
keel-k_example_com-4:keel-k_example_com-4_01   FATAL     Exited too quickly (process log may have details)
someone-elses                                  RUNNING   pid 9, uptime 1 day
`
	res := runWorkerJob(ctx, protocol.Job{Action: protocol.ActionWorkerStatus})
	var procs []protocol.WorkerProcess
	if err := json.Unmarshal(res.Result, &procs); !res.OK || err != nil || len(procs) != 2 {
		t.Fatalf("status %+v %v", res, err)
	}
	if p := procs[1]; p.SystemUser != "k_example_com" || p.ID != 4 || p.Process != 1 || p.State != "FATAL" || !strings.HasPrefix(p.Info, "Exited too quickly") {
		t.Errorf("process %+v", p)
	}

	res = runWorkerJob(ctx, workerJob(t, protocol.ActionWorkerRestart, protocol.WorkerRef{Site: site, ID: 4}))
	if !res.OK || f.calls[len(f.calls)-1] != "restart keel-k_example_com-4:*" {
		t.Fatalf("restart %+v %v", res, f.calls)
	}

	logRef := workerJob(t, protocol.ActionWorkerLog, protocol.WorkerRef{Site: site, ID: 4, Process: 1})
	var log protocol.WorkerLog
	res = runWorkerJob(ctx, logRef)
	if json.Unmarshal(res.Result, &log); !res.OK || log.Text != "" {
		t.Fatalf("missing log %+v", res)
	}
	path := filepath.Join(root, "var/log/keel/workers/keel-k_example_com-4_01.log")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte(strings.Repeat("an old line\n", 8000)+"the last line\n"), 0o644)
	res = runWorkerJob(ctx, logRef)
	json.Unmarshal(res.Result, &log)
	if !log.Truncated || len(log.Text) > protocol.MaxWorkerLog || !strings.HasPrefix(log.Text, "an old line\n") || !strings.HasSuffix(log.Text, "the last line\n") {
		t.Errorf("log: truncated %v, %d bytes, starts %.20q", log.Truncated, len(log.Text), log.Text)
	}

	haveSupervisor = func() bool { return false }
	if res := runWorkerJob(ctx, protocol.Job{Action: protocol.ActionWorkerStatus}); res.OK || !strings.Contains(res.Error, "Stack tab") {
		t.Errorf("without Supervisor: %+v", res)
	}
}

func TestAppProcess(t *testing.T) {
	site := protocol.Site{Domain: "app.example.com", SystemUser: "k_app", Type: protocol.SiteNode, Port: 20007}
	app := string(workerScript(site, protocol.Worker{ID: 7, Command: "npm start", Processes: 1, StopWait: 10, App: true}))
	for _, want := range []string{"export PORT='20007'", "export HOST='127.0.0.1'", "export NODE_ENV='production'", "export KEEL_PORT='20007'", "\nnpm start\n"} {
		if !strings.Contains(app, want) {
			t.Errorf("app script misses %q:\n%s", want, app)
		}
	}
	// Another worker of the same site must not take the app's port.
	plain := string(workerScript(site, protocol.Worker{ID: 8, Command: "node queue.js", Processes: 1, StopWait: 10}))
	if strings.Contains(plain, "export PORT=") || strings.Contains(plain, "NODE_ENV") {
		t.Errorf("worker script:\n%s", plain)
	}
	site.Type = protocol.SitePython
	if py := string(workerScript(site, protocol.Worker{ID: 7, Command: "gunicorn app:app", Processes: 1, StopWait: 10, App: true})); strings.Contains(py, "NODE_ENV") || !strings.Contains(py, "export PORT='20007'") {
		t.Errorf("python app script:\n%s", py)
	}

	// After a deploy the app is restarted; one Supervisor doesn't have is skipped.
	f, _ := useFakeSupervisor(t)
	var out strings.Builder
	f.replies["restart keel-k_app-7:*"] = "keel-k_app-7:keel-k_app-7_00: stopped\nkeel-k_app-7:keel-k_app-7_00: started\n"
	if err := restartAfterDeploy(context.Background(), &out, site, 7); err != nil || !strings.Contains(out.String(), "started") {
		t.Fatalf("restart: %v, %q", err, out.String())
	}
	f.replies["restart keel-k_app-7:*"] = "keel-k_app-7: ERROR (no such group)\n"
	if err := restartAfterDeploy(context.Background(), &out, site, 7); err != nil {
		t.Fatalf("an app that is gone: %v", err)
	}
	f.replies["restart keel-k_app-7:*"] = "keel-k_app-7:keel-k_app-7_00: ERROR (spawn error)\n"
	if err := restartAfterDeploy(context.Background(), &out, site, 7); err == nil || !strings.Contains(err.Error(), "did not restart") {
		t.Fatalf("spawn error: %v", err)
	}
	haveSupervisor = func() bool { return false }
	calls := len(f.calls)
	if err := restartAfterDeploy(context.Background(), &out, site, 7); err != nil || len(f.calls) != calls {
		t.Fatalf("without Supervisor: %v, calls %q", err, f.calls)
	}
}
