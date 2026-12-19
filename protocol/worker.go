package protocol

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Workers are long-running commands of a site (queue workers, schedulers),
// kept running by Supervisor as the site's user. Keel keeps one Supervisor
// file per site user, /etc/supervisor/conf.d/keel-<user>.conf, and rewrites
// it whole on each change.
const (
	ActionWorkerSync    = "worker.sync"    // direct; params: WorkerSync
	ActionWorkerRestart = "worker.restart" // direct; params: WorkerRef
	ActionWorkerStatus  = "worker.status"  // direct; result: []WorkerProcess
	ActionWorkerLog     = "worker.log"     // direct; params: WorkerRef; result: WorkerLog
)

const (
	MaxWorkers         = 20 // per site
	MaxWorkerProcesses = 16
	MaxWorkerStopWait  = 3600
	MaxWorkerLog       = 64 << 10 // bytes of a log's end sent to the panel
)

// IsWorkerAction reports whether action is one of the worker actions. They
// are answered directly rather than queued.
func IsWorkerAction(action string) bool {
	switch action {
	case ActionWorkerSync, ActionWorkerRestart, ActionWorkerStatus, ActionWorkerLog:
		return true
	}
	return false
}

// Worker is one program: Processes copies of Command, run by /bin/sh in
// Directory (inside the site's folder; empty is the folder itself).
type Worker struct {
	ID        int64  `json:"id"`
	Command   string `json:"command"`
	Directory string `json:"directory,omitempty"`
	Processes int    `json:"processes"`
	// StopWait is how many seconds a process gets to finish its work after
	// being asked to stop, before it is killed.
	StopWait int `json:"stop_wait"`
	// App marks the site's web process: the one that answers on the site's
	// port, which it gets as PORT. Only an app site has one, a single process.
	App bool `json:"app,omitempty"`
}

var workerDir = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// ValidateWorkerDir accepts a folder inside the site's folder, or "".
func ValidateWorkerDir(dir string) error {
	if dir == "" {
		return nil
	}
	if len(dir) > 200 || !workerDir.MatchString(dir) {
		return errors.New("the folder is a path inside the site's folder, such as current or apps/api")
	}
	for _, part := range strings.Split(dir, "/") {
		if part == "." || part == ".." {
			return errors.New("the folder can't contain . or .. parts")
		}
	}
	return nil
}

func (w Worker) Validate() error {
	if w.ID <= 0 {
		return errors.New("a worker needs an id")
	}
	if err := ValidateCronCommand(w.Command); err != nil {
		return err
	}
	if err := ValidateWorkerDir(w.Directory); err != nil {
		return err
	}
	if w.Processes < 1 || w.Processes > MaxWorkerProcesses {
		return fmt.Errorf("a worker runs 1 to %d processes", MaxWorkerProcesses)
	}
	if w.StopWait < 1 || w.StopWait > MaxWorkerStopWait {
		return fmt.Errorf("the stop wait is 1 to %d seconds", MaxWorkerStopWait)
	}
	return nil
}

// Dir is the folder a worker of site starts in.
func (w Worker) Dir(site Site) string {
	if w.Directory == "" {
		return site.Dir()
	}
	return site.Dir() + "/" + w.Directory
}

// WorkerSync replaces the workers of one site; none removes its file.
type WorkerSync struct {
	Site    Site     `json:"site"`
	Workers []Worker `json:"workers"`
}

func (s WorkerSync) Validate() error {
	if err := s.Site.Validate(); err != nil {
		return err
	}
	if len(s.Workers) > MaxWorkers {
		return fmt.Errorf("at most %d workers per site", MaxWorkers)
	}
	seen := map[int64]bool{}
	apps := 0
	for _, w := range s.Workers {
		if err := w.Validate(); err != nil {
			return err
		}
		if w.App {
			if apps++; !s.Site.IsApp() || apps > 1 || w.Processes != 1 {
				return errors.New("only an app site has an app process, and only one")
			}
		}
		if seen[w.ID] {
			return errors.New("a worker is listed twice")
		}
		seen[w.ID] = true
	}
	return nil
}

// WorkerRef names one worker of a site, and for logs one of its processes.
type WorkerRef struct {
	Site    Site  `json:"site"`
	ID      int64 `json:"id"`
	Process int   `json:"process,omitempty"`
}

func (r WorkerRef) Validate() error {
	if err := r.Site.Validate(); err != nil {
		return err
	}
	if r.ID <= 0 || r.Process < 0 || r.Process >= MaxWorkerProcesses {
		return errors.New("unknown worker")
	}
	return nil
}

// WorkerProgram is the Supervisor program name of a worker. System users
// have no dashes, so the name parses back.
func WorkerProgram(systemUser string, id int64) string {
	return "keel-" + systemUser + "-" + strconv.FormatInt(id, 10)
}

// WorkerProcessName is the name of one process of a worker.
func WorkerProcessName(systemUser string, id int64, process int) string {
	return fmt.Sprintf("%s_%02d", WorkerProgram(systemUser, id), process)
}

var workerProcessName = regexp.MustCompile(`^keel-([a-z0-9_]+)-([0-9]{1,18})_([0-9]{2})$`)

// WorkerProcess is the state of one process of a worker, from Supervisor.
type WorkerProcess struct {
	SystemUser string `json:"system_user"`
	ID         int64  `json:"id"`
	Process    int    `json:"process"`
	State      string `json:"state"` // RUNNING, STARTING, BACKOFF, STOPPED, EXITED, FATAL, ...
	Info       string `json:"info"`  // such as "pid 123, uptime 0:01:02"
}

var workerState = regexp.MustCompile(`^[A-Z]{1,16}$`)

// ParseWorkerStatus reads one line of `supervisorctl status`, such as
// "keel-k_a-3:keel-k_a-3_00   RUNNING   pid 12, uptime 0:00:05". Lines of
// programs that aren't Keel's are skipped.
func ParseWorkerStatus(line string) (WorkerProcess, bool) {
	f := strings.Fields(line)
	if len(f) < 2 {
		return WorkerProcess{}, false
	}
	name := f[0]
	if _, after, ok := strings.Cut(name, ":"); ok {
		name = after
	}
	m := workerProcessName.FindStringSubmatch(name)
	if m == nil || !workerState.MatchString(f[1]) {
		return WorkerProcess{}, false
	}
	id, _ := strconv.ParseInt(m[2], 10, 64)
	n, _ := strconv.Atoi(m[3])
	info := strings.Join(f[2:], " ")
	if len(info) > 200 {
		info = info[:200]
	}
	return WorkerProcess{SystemUser: m[1], ID: id, Process: n, State: f[1], Info: strings.ToValidUTF8(info, "?")}, true
}

// WorkerLog is the end of a worker process's output.
type WorkerLog struct {
	Text string `json:"text"`
	// Truncated means the log is longer than what was sent.
	Truncated bool `json:"truncated"`
}
