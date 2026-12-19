package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// Workers run under Supervisor. For each site user Keel owns:
//
//	/etc/supervisor/conf.d/keel-<user>.conf   one [program] per worker
//	/var/lib/keel/workers/keel-<user>-<id>.sh the worker's command
//	/var/log/keel/workers/keel-<user>-<id>_NN.log
//
// The command goes in a script, not in the Supervisor file, so nothing a
// person types is parsed by Supervisor: the file holds only names and
// numbers Keel checked.
const (
	supervisorConfDir = "/etc/supervisor/conf.d"
	workerScriptDir   = "/var/lib/keel/workers"
	workerLogDir      = "/var/log/keel/workers"
)

// supervisorctl runs supervisorctl and returns its output. A variable so
// tests can stand in for Supervisor.
var supervisorctl = func(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "supervisorctl", args...).CombinedOutput()
	return string(out), err
}

// haveSupervisor reports whether Supervisor is installed.
var haveSupervisor = func() bool {
	_, err := exec.LookPath("supervisorctl")
	return err == nil
}

func workerConfPath(user string) string {
	return rooted(supervisorConfDir + "/keel-" + user + ".conf")
}

func workerScriptPath(user string, id int64) string {
	return rooted(workerScriptDir + "/" + protocol.WorkerProgram(user, id) + ".sh")
}

func workerLogPath(user string, id int64, process int) string {
	return rooted(workerLogDir + "/" + protocol.WorkerProcessName(user, id, process) + ".log")
}

// workerScript is what Supervisor runs: the site user's environment, the
// folder, then the command as typed in a shell.
func workerScript(s protocol.Site, w protocol.Worker) []byte {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n# Managed by Keel: changes made here are overwritten.\n")
	for _, kv := range append([]string{
		"HOME=" + s.HomeDir(), "USER=" + s.SystemUser, "LOGNAME=" + s.SystemUser,
		"PATH=" + sitePath(s), "LANG=C.UTF-8",
	}, append(siteVars(s), appVars(s, w)...)...) {
		k, v, _ := strings.Cut(kv, "=")
		fmt.Fprintf(&b, "export %s='%s'\n", k, v)
	}
	fmt.Fprintf(&b, "cd '%s' || exit 1\n%s\n", w.Dir(s), w.Command)
	return []byte(b.String())
}

// appVars tells the site's app process where to listen, in the names most
// frameworks read.
func appVars(s protocol.Site, w protocol.Worker) []string {
	if !w.App {
		return nil
	}
	vars := []string{"PORT=" + strconv.Itoa(s.Port), "HOST=127.0.0.1"}
	if s.Kind() == protocol.SiteNode {
		vars = append(vars, "NODE_ENV=production")
	}
	return vars
}

// workerConf renders the Supervisor file of a site's workers. The revision
// changes with a worker's script, so `supervisorctl update` restarts a
// worker whose command changed.
func workerConf(s protocol.Site, workers []protocol.Worker) []byte {
	var b strings.Builder
	b.WriteString("; Managed by Keel: changes made here are overwritten.\n")
	for _, w := range workers {
		sum := sha256.Sum256(workerScript(s, w))
		name := protocol.WorkerProgram(s.SystemUser, w.ID)
		fmt.Fprintf(&b, `
[program:%s]
command=%s
user=%s
numprocs=%d
process_name=%%(program_name)s_%%(process_num)02d
autostart=true
autorestart=true
startsecs=1
stopasgroup=true
killasgroup=true
stopwaitsecs=%d
redirect_stderr=true
stdout_logfile=%s/%%(program_name)s_%%(process_num)02d.log
stdout_logfile_maxbytes=10MB
stdout_logfile_backups=2
environment=KEEL_REV="%s"
`, name, workerScriptDir+"/"+name+".sh", s.SystemUser, w.Processes, w.StopWait, workerLogDir, hex.EncodeToString(sum[:8]))
	}
	return []byte(b.String())
}

func runWorkerJob(ctx context.Context, job protocol.Job) protocol.JobResult {
	if !haveSupervisor() {
		return protocol.JobResult{Error: "Supervisor is not installed; install it from the server's Stack tab"}
	}
	switch job.Action {
	case protocol.ActionWorkerSync:
		var p protocol.WorkerSync
		if err := json.Unmarshal(job.Params, &p); err != nil {
			return protocol.JobResult{Error: "malformed params"}
		}
		if err := p.Validate(); err != nil {
			return protocol.JobResult{Error: err.Error()}
		}
		return workerSync(ctx, p)
	case protocol.ActionWorkerStatus:
		// supervisorctl exits with 3 when a program isn't running; the
		// lines are still there.
		out, err := supervisorctl(ctx, "status")
		procs := []protocol.WorkerProcess{}
		for _, line := range strings.Split(out, "\n") {
			if p, ok := protocol.ParseWorkerStatus(line); ok {
				procs = append(procs, p)
			}
		}
		if err != nil && len(procs) == 0 && strings.TrimSpace(out) != "" {
			return protocol.JobResult{Error: "supervisorctl status: " + firstLineOf(out)}
		}
		raw, _ := json.Marshal(procs)
		return protocol.JobResult{OK: true, Result: raw}
	}
	var ref protocol.WorkerRef
	if err := json.Unmarshal(job.Params, &ref); err != nil {
		return protocol.JobResult{Error: "malformed params"}
	}
	if err := ref.Validate(); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	switch job.Action {
	case protocol.ActionWorkerRestart:
		name := protocol.WorkerProgram(ref.Site.SystemUser, ref.ID)
		out, err := supervisorctl(ctx, "restart", name+":*")
		if err != nil || strings.Contains(out, "ERROR") {
			return protocol.JobResult{Error: "restarting " + name + ": " + firstLineOf(out)}
		}
		return protocol.JobResult{OK: true, Output: strings.TrimSpace(out)}
	case protocol.ActionWorkerLog:
		log, err := tailFile(workerLogPath(ref.Site.SystemUser, ref.ID, ref.Process), protocol.MaxWorkerLog)
		if err != nil {
			return protocol.JobResult{Error: err.Error()}
		}
		raw, _ := json.Marshal(log)
		return protocol.JobResult{OK: true, Result: raw}
	}
	return protocol.JobResult{Error: "unsupported action " + job.Action}
}

func firstLineOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	if s == "" {
		return "no output"
	}
	return strings.ToValidUTF8(s, "?")
}

// tailFile reads the last max bytes of a log; a log that isn't there yet is
// empty.
func tailFile(path string, max int64) (protocol.WorkerLog, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return protocol.WorkerLog{}, nil
	} else if err != nil {
		return protocol.WorkerLog{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return protocol.WorkerLog{}, err
	}
	var log protocol.WorkerLog
	if st.Size() > max {
		log.Truncated = true
		if _, err := f.Seek(-max, io.SeekEnd); err != nil {
			return log, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, max))
	if err != nil {
		return log, err
	}
	if log.Truncated {
		// Start at a whole line.
		if i := strings.IndexByte(string(data), '\n'); i >= 0 {
			data = data[i+1:]
		}
	}
	log.Text = strings.ToValidUTF8(string(data), "\uFFFD")
	return log, nil
}

// workerSync writes a site's scripts and Supervisor file, then has
// Supervisor take the change: new workers start, removed ones stop, changed
// ones restart. A file Supervisor can't read is put back as it was.
func workerSync(ctx context.Context, p protocol.WorkerSync) protocol.JobResult {
	s := p.Site
	if _, err := lookupUser(s.SystemUser); err != nil {
		return protocol.JobResult{Error: "user " + s.SystemUser + " does not exist; is the site set up?"}
	}
	if err := ensureStateDir(); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	if err := os.MkdirAll(rooted(workerLogDir), 0o750); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	// The scripts put the site's PHP first on PATH.
	if s.PHPVersion != "" && len(p.Workers) > 0 {
		if err := ensurePHPShim(s.PHPVersion); err != nil {
			return protocol.JobResult{Error: err.Error()}
		}
	}
	keep := map[string]bool{}
	for _, w := range p.Workers {
		path := workerScriptPath(s.SystemUser, w.ID)
		keep[path] = true
		if err := writeFileAtomic(path, workerScript(s, w)); err != nil {
			return protocol.JobResult{Error: "writing " + path + ": " + err.Error()}
		}
		// Root owns it; the site user only runs it.
		if err := os.Chmod(path, 0o755); err != nil {
			return protocol.JobResult{Error: err.Error()}
		}
	}
	conf := workerConfPath(s.SystemUser)
	before, readErr := os.ReadFile(conf)
	if len(p.Workers) == 0 {
		if err := os.Remove(conf); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return protocol.JobResult{Error: err.Error()}
		}
	} else if err := writeFileAtomic(conf, workerConf(s, p.Workers)); err != nil {
		return protocol.JobResult{Error: "writing " + conf + ": " + err.Error()}
	}
	if out, err := supervisorctl(ctx, "reread"); err != nil || strings.Contains(out, "ERROR") {
		if readErr == nil {
			writeFileAtomic(conf, before)
		} else {
			os.Remove(conf)
		}
		supervisorctl(ctx, "reread")
		return protocol.JobResult{Error: "Supervisor refused the change: " + firstLineOf(out)}
	}
	out, err := supervisorctl(ctx, "update")
	if err != nil || strings.Contains(out, "ERROR") {
		return protocol.JobResult{Error: "supervisorctl update: " + firstLineOf(out)}
	}
	// Scripts of workers that are gone; their processes have stopped.
	old, _ := filepath.Glob(rooted(workerScriptDir + "/keel-" + s.SystemUser + "-*.sh"))
	for _, path := range old {
		if !keep[path] {
			os.Remove(path)
		}
	}
	return protocol.JobResult{OK: true, Output: fmt.Sprintf("%d workers; %s", len(p.Workers), firstLineOf(out))}
}

// removeWorkers stops a site's workers and removes everything Keel wrote
// for them. It runs before the site's user is deleted.
func removeWorkers(ctx context.Context, out io.Writer, s protocol.Site) error {
	conf := workerConfPath(s.SystemUser)
	_, err := os.Stat(conf)
	had := err == nil
	if err := os.Remove(conf); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if had && haveSupervisor() {
		for _, args := range [][]string{{"reread"}, {"update"}} {
			res, err := supervisorctl(ctx, args...)
			fmt.Fprint(out, res)
			if err != nil {
				return fmt.Errorf("supervisorctl %s: %w", args[0], err)
			}
		}
	}
	for _, pattern := range []string{workerScriptDir + "/keel-" + s.SystemUser + "-*.sh", workerLogDir + "/keel-" + s.SystemUser + "-*.log*"} {
		files, _ := filepath.Glob(rooted(pattern))
		for _, f := range files {
			os.Remove(f)
		}
	}
	return nil
}
