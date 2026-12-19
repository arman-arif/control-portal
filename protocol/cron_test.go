package protocol

import (
	"strings"
	"testing"
)

func TestValidateCronSchedule(t *testing.T) {
	for _, s := range []string{
		"* * * * *", "*/5 * * * *", "0 2 * * *", "30 2 * * mon-fri", "0 0 1 jan *", "0,15,30,45 * * * *",
		"0 9-17/2 * * 1-5", "59 23 31 12 7", "0 0 * * SUN", "@daily", "@reboot", "1-59/2 * * * *",
	} {
		if err := ValidateCronSchedule(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{
		"", "* * * *", "* * * * * *", "*  * * * *", " * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *",
		"* * * 13 *", "* * * * 8", "5/2 * * * *", "*/0 * * * *", "*/x * * * *", "10-5 * * * *", "a * * * *",
		"* * * * mon;", "@sometimes", "* * * * * root", "01 * * * *", "* * * * *\n* * * * *", "-1 * * * *",
	} {
		if err := ValidateCronSchedule(s); err == nil {
			t.Errorf("%q: no error", s)
		}
	}
}

func TestValidateCronCommand(t *testing.T) {
	for _, c := range []string{"php artisan schedule:run", "date +%Y-%m-%d >> log.txt", "a\tb", strings.Repeat("x", MaxCronCommand)} {
		if err := ValidateCronCommand(c); err != nil {
			t.Errorf("%q: %v", c, err)
		}
	}
	for _, c := range []string{"", "   ", "a\nb", "a\rb", "a\x00b", "a\x1bb", strings.Repeat("x", MaxCronCommand+1), "\xff"} {
		if err := ValidateCronCommand(c); err == nil {
			t.Errorf("%q: no error", c)
		}
	}
}

func TestCronSyncValidate(t *testing.T) {
	site := &Site{Domain: "example.com", SystemUser: "k_example_com", WebDir: "public", PHPVersion: "8.3"}
	ok := CronSync{Site: site, Entries: []CronEntry{{ID: 1, Schedule: "@hourly", Command: "true"}}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if CronUser(site) != "k_example_com" || CronUser(nil) != "root" || CronFileName("k_example_com") != "keel-k_example_com" {
		t.Error("names")
	}
	if strings.Contains(CronFileName(CronUser(site)), ".") {
		t.Error("cron ignores file names with dots")
	}
	bad := CronSync{Site: &Site{Domain: "x", SystemUser: "root"}}
	if bad.Validate() == nil {
		t.Error("a site with the root user passed")
	}
	many := CronSync{}
	for i := 0; i <= MaxCronJobs; i++ {
		many.Entries = append(many.Entries, CronEntry{Schedule: "@daily", Command: "true"})
	}
	if many.Validate() == nil {
		t.Error("too many entries passed")
	}
}
