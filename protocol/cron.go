package protocol

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Cron actions. Keel keeps one file per system user in /etc/cron.d, named
// after the user (cron ignores file names with dots, so not the domain).
// Users' own crontabs are never touched.
const (
	ActionCronSync = "cron.sync" // direct; params: CronSync
	ActionCronRun  = "cron.run"  // queued; params: CronRun, runs the command once now
)

const (
	MaxCronCommand = 1000
	MaxCronJobs    = 100 // per system user
	CronRootUser   = "root"
)

// CronEntry is one line of a cron file.
type CronEntry struct {
	ID       int64  `json:"id"`
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
}

// CronSync replaces Keel's cron file for one user: a site's user, or root
// when Site is nil. No entries removes the file.
type CronSync struct {
	Site    *Site       `json:"site,omitempty"`
	Entries []CronEntry `json:"entries"`
}

// CronRun runs a cron command once, as a site's user or as root when Site is
// nil.
type CronRun struct {
	Site    *Site  `json:"site,omitempty"`
	Command string `json:"command"`
}

// IsCronSyncAction reports whether action rewrites a cron file. It is
// answered directly rather than queued.
func IsCronSyncAction(action string) bool { return action == ActionCronSync }

// CronUser is the system user a cron job of site runs as.
func CronUser(site *Site) string {
	if site == nil {
		return CronRootUser
	}
	return site.SystemUser
}

// CronFileName is the name of Keel's cron file for a user in /etc/cron.d.
func CronFileName(user string) string { return "keel-" + user }

// CronDir is the folder a cron job of site starts in.
func CronDir(site *Site) string {
	if site == nil {
		return "/root"
	}
	return site.Dir()
}

func (c CronSync) Validate() error {
	if c.Site != nil {
		if err := c.Site.Validate(); err != nil {
			return err
		}
	}
	if len(c.Entries) > MaxCronJobs {
		return fmt.Errorf("at most %d cron jobs per user", MaxCronJobs)
	}
	for _, e := range c.Entries {
		if err := ValidateCronSchedule(e.Schedule); err != nil {
			return err
		}
		if err := ValidateCronCommand(e.Command); err != nil {
			return err
		}
	}
	return nil
}

func (c CronRun) Validate() error {
	if c.Site != nil {
		if err := c.Site.Validate(); err != nil {
			return err
		}
	}
	return ValidateCronCommand(c.Command)
}

// ValidateCronCommand accepts one line of text. It is run by /bin/sh, as
// typed in a shell: the agent escapes cron's special %.
func ValidateCronCommand(cmd string) error {
	switch {
	case strings.TrimSpace(cmd) == "":
		return errors.New("the command is empty")
	case len(cmd) > MaxCronCommand:
		return fmt.Errorf("the command is longer than %d bytes", MaxCronCommand)
	case !utf8.ValidString(cmd):
		return errors.New("the command must be UTF-8 text")
	}
	for _, r := range cmd {
		if r < 0x20 && r != '\t' || r == 0x7f {
			return errors.New("the command must be a single line without control characters")
		}
	}
	return nil
}

var cronMacros = map[string]bool{"@hourly": true, "@daily": true, "@weekly": true, "@monthly": true, "@yearly": true, "@annually": true, "@reboot": true}

type cronField struct {
	name     string
	min, max int
	names    []string // index + min is the value
}

var cronFields = []cronField{
	{name: "minute", min: 0, max: 59},
	{name: "hour", min: 0, max: 23},
	{name: "day of month", min: 1, max: 31},
	{name: "month", min: 1, max: 12, names: []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}},
	{name: "day of week", min: 0, max: 7, names: []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}},
}

// ValidateCronSchedule accepts the five time fields of a crontab line, such
// as "*/5 * * * *" or "30 2 * * mon-fri", or one of cron's @ macros.
func ValidateCronSchedule(s string) error {
	if cronMacros[s] {
		return nil
	}
	fields := strings.Fields(s)
	if len(fields) != 5 || strings.Join(fields, " ") != s {
		return fmt.Errorf("schedule %q needs five fields separated by single spaces (minute hour day month weekday), or a macro such as @daily", s)
	}
	for i, f := range fields {
		if err := cronFields[i].check(f); err != nil {
			return fmt.Errorf("schedule %q: %w", s, err)
		}
	}
	return nil
}

func (f cronField) check(field string) error {
	for _, item := range strings.Split(field, ",") {
		rng, step, hasStep := strings.Cut(item, "/")
		if hasStep {
			n, err := strconv.Atoi(step)
			if err != nil || n < 1 || n > f.max+1 || strconv.Itoa(n) != step {
				return fmt.Errorf("bad step %q in the %s field", step, f.name)
			}
		}
		if rng == "*" {
			continue
		}
		lo, hi, isRange := strings.Cut(rng, "-")
		a, err := f.value(lo)
		if err != nil {
			return err
		}
		if !isRange {
			if hasStep {
				return fmt.Errorf("a step needs * or a range in the %s field", f.name)
			}
			continue
		}
		b, err := f.value(hi)
		if err != nil {
			return err
		}
		if a > b {
			return fmt.Errorf("range %q runs backwards in the %s field", rng, f.name)
		}
	}
	return nil
}

func (f cronField) value(s string) (int, error) {
	for i, name := range f.names {
		if strings.EqualFold(s, name) {
			return f.min + i, nil
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || strconv.Itoa(n) != s || n < f.min || n > f.max {
		return 0, fmt.Errorf("%q is not a valid %s (%d-%d)", s, f.name, f.min, f.max)
	}
	return n, nil
}
