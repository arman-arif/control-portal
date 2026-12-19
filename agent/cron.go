package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// cronDir is where Keel's cron files go; a variable so tests can use a
// temporary folder.
var cronDir = "/etc/cron.d"

const rootPath = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// cronFileContent renders Keel's cron file for one user. Output is thrown
// away (MAILTO is empty); a job that wants a log redirects it itself.
func cronFileContent(site *protocol.Site, entries []protocol.CronEntry) []byte {
	user, dir := protocol.CronUser(site), protocol.CronDir(site)
	var b strings.Builder
	b.WriteString("# Managed by Keel: changes made here are overwritten.\n")
	b.WriteString("SHELL=/bin/sh\n" + rootPath + "\nMAILTO=\"\"\n")
	for _, e := range entries {
		// In a crontab an unescaped % ends the command and starts its
		// standard input; commands here are written as in a shell.
		cmd := strings.ReplaceAll(e.Command, "%", `\%`)
		fmt.Fprintf(&b, "# keel cron job %d\n%s %s cd '%s' && %s\n", e.ID, e.Schedule, user, dir, cmd)
	}
	return []byte(b.String())
}

func cronFilePath(user string) string {
	return filepath.Join(cronDir, protocol.CronFileName(user))
}

// Debian's smaller images come without cron. Keel's files in /etc/cron.d
// would then sit there and never run, so the first cron job installs it.
var (
	haveCron = func() bool {
		_, err := os.Stat("/usr/sbin/cron")
		return err == nil
	}
	installCron = func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second) // inside the panel's wait for a direct job
		defer cancel()
		var out bytes.Buffer
		install := aptInstall("cron")
		if err := runCommand(ctx, &out, install.args[0], install.args[1:]...); err != nil {
			return out.String(), err
		}
		return out.String(), runCommand(ctx, &out, "systemctl", "enable", "--now", "cron")
	}
)

// runCronSync replaces Keel's cron file for one user, or removes it when no
// entries are left.
func runCronSync(job protocol.Job) protocol.JobResult {
	var p protocol.CronSync
	if err := json.Unmarshal(job.Params, &p); err != nil {
		return protocol.JobResult{Error: "malformed params"}
	}
	if err := p.Validate(); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	user := protocol.CronUser(p.Site)
	if p.Site != nil {
		if _, err := lookupUser(user); err != nil {
			return protocol.JobResult{Error: "user " + user + " does not exist; is the site set up?"}
		}
	}
	path := cronFilePath(user)
	if len(p.Entries) == 0 {
		if err := removeCronFile(user); err != nil {
			return protocol.JobResult{Error: "removing " + path + ": " + err.Error()}
		}
		return protocol.JobResult{OK: true, Output: "removed " + path}
	}
	if !haveCron() {
		if out, err := installCron(); err != nil {
			return protocol.JobResult{Error: "cron is not installed on this server, and installing it failed: " + firstLineOf(strings.TrimSpace(out)+"\n"+err.Error())}
		}
	}
	// The temporary file's name has a dot, so cron skips it until the
	// rename; cron also refuses files writable by others than root.
	if err := writeFileAtomic(path, cronFileContent(p.Site, p.Entries)); err != nil {
		return protocol.JobResult{Error: "writing " + path + ": " + err.Error()}
	}
	if err := os.Chmod(path, 0o644); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	return protocol.JobResult{OK: true, Output: fmt.Sprintf("wrote %s with %d jobs", path, len(p.Entries))}
}

func removeCronFile(user string) error {
	if err := os.Remove(cronFilePath(user)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// runCronRun runs a cron command once, as cron would, streaming its output.
func runCronRun(ctx context.Context, send sendFunc, id string, raw json.RawMessage) protocol.JobResult {
	var p protocol.CronRun
	if err := json.Unmarshal(raw, &p); err != nil {
		return protocol.JobResult{Error: "malformed params"}
	}
	if err := p.Validate(); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	user, dir := protocol.CronUser(p.Site), protocol.CronDir(p.Site)
	return runSteps(ctx, send, id, []step{{
		title: fmt.Sprintf("run as %s in %s: %s", user, dir, p.Command),
		fn: func(ctx context.Context, out io.Writer) error {
			if p.Site != nil {
				s := *p.Site
				if _, err := lookupUser(s.SystemUser); err != nil {
					return fmt.Errorf("user %s does not exist; is the site set up?", s.SystemUser)
				}
				_, err := runAsUser(ctx, out, s, dir, userEnv(s), "/bin/sh", "-c", p.Command)
				return err
			}
			return runAsRoot(ctx, out, dir, p.Command)
		},
	}})
}

// runAsRoot runs a shell command as root in a process group of its own, with
// a fixed environment, killing the group when ctx ends.
var runAsRoot = func(ctx context.Context, out io.Writer, dir, command string) error {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=/root", "USER=root", "LOGNAME=root", rootPath, "LANG=C.UTF-8", "SHELL=/bin/sh"}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	cmd.WaitDelay = 10 * time.Second
	return cmd.Run()
}
