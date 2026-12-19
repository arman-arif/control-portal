package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/protocol"
)

// starterSystem is a fake system where files are really written (as the test's
// own user), commands run as the site user are recorded, and Supervisor
// accepts everything.
func starterSystem(t *testing.T) (f *fakeSystem, ran *[]string, supervisor *[]string) {
	t.Helper()
	f = newFakeSystem(t)
	oldUser, oldInput, oldCtl, oldHave := runAsUser, runAsUserWithInput, supervisorctl, haveSupervisor
	t.Cleanup(func() {
		runAsUser, runAsUserWithInput, supervisorctl, haveSupervisor = oldUser, oldInput, oldCtl, oldHave
	})
	ran, supervisor = &[]string{}, &[]string{}
	runAsUser = func(ctx context.Context, out io.Writer, s protocol.Site, dir string, env []string, name string, args ...string) (string, error) {
		*ran = append(*ran, strings.Join(append([]string{name}, args...), " "))
		return "", os.MkdirAll(f.root+s.VenvDir()+"/bin", 0o755) // enough for the venv step
	}
	runAsUserWithInput = func(ctx context.Context, s protocol.Site, dir string, stdin string, name string, args ...string) (string, string, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir, cmd.Stdin = f.root+dir, strings.NewReader(stdin)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		return out.String(), errOut.String(), err
	}
	haveSupervisor = func() bool { return true }
	supervisorctl = func(_ context.Context, args ...string) (string, error) {
		*supervisor = append(*supervisor, strings.Join(args, " "))
		return "", nil
	}
	return f, ran, supervisor
}

func runInstall(p protocol.SiteInstall) (protocol.JobResult, string) {
	raw, _ := json.Marshal(p)
	var logs logCapture
	res := runSiteInstall(context.Background(), logs.send, "j1", raw)
	return res, logs.text.String()
}

func TestStarterStaticPage(t *testing.T) {
	f, ran, supervisor := starterSystem(t)
	site := protocol.Site{Domain: "docs.example.com", SystemUser: "k_docs_example_com", Type: protocol.SiteStatic}
	if res := f.run(siteApplySteps(site, protocol.Inventory{Nginx: "1.24.0"})); !res.OK {
		t.Fatalf("site: %+v", res)
	}
	res, log := runInstall(protocol.SiteInstall{Site: site, App: protocol.InstallStatic})
	if !res.OK {
		t.Fatalf("install: %+v\n%s", res, log)
	}
	index := f.read(site.Dir() + "/index.html")
	if !strings.Contains(index, "<h1>docs.example.com is ready</h1>") || !strings.Contains(index, `href="/style.css"`) || strings.Contains(index, "placeholder from Keel") {
		t.Fatalf("index.html = %q", index)
	}
	if !f.exists(site.Dir()+"/404.html") || !f.exists(site.Dir()+"/style.css") {
		t.Fatal("404.html or style.css is missing")
	}
	if len(*ran) != 0 || len(*supervisor) != 0 {
		t.Fatalf("a static page ran %q and %q", *ran, *supervisor)
	}
	// The page is the owner's now: no second install over it.
	if res, _ := runInstall(protocol.SiteInstall{Site: site, App: protocol.InstallStatic}); res.OK {
		t.Fatal("installed over a site with its own page")
	}
}

func TestStarterApp(t *testing.T) {
	f, ran, supervisor := starterSystem(t)
	site := protocol.Site{Domain: "api.example.com", SystemUser: "k_api_example_com", Type: protocol.SitePython, Port: 20004}
	if res := f.run(siteApplySteps(site, protocol.Inventory{Nginx: "1.24.0", Python: "3.12"})); !res.OK {
		t.Fatalf("site: %+v", res)
	}
	*ran = nil
	start := &protocol.Worker{ID: 9, Command: protocol.InstallStartCommand(protocol.InstallFlask), Processes: 1, StopWait: 10, App: true}
	p := protocol.SiteInstall{Site: site, App: protocol.InstallFlask, Start: start}

	haveSupervisor = func() bool { return false }
	if res, _ := runInstall(p); res.OK || !strings.Contains(res.Error, "Supervisor is not installed") {
		t.Fatalf("without Supervisor: %+v", res)
	}
	if f.exists(site.Dir() + "/app.py") {
		t.Fatal("files were written before the checks passed")
	}
	haveSupervisor = func() bool { return true }

	res, log := runInstall(p)
	if !res.OK {
		t.Fatalf("install: %+v\n%s", res, log)
	}
	if app := f.read(site.Dir() + "/app.py"); !strings.Contains(app, "app = Flask(__name__)") || !strings.Contains(app, "api.example.com is ready") {
		t.Fatalf("app.py = %q", app)
	}
	if req := f.read(site.Dir() + "/requirements.txt"); req != "flask\ngunicorn\n" {
		t.Fatalf("requirements.txt = %q", req)
	}
	if len(*ran) != 1 || !strings.HasPrefix((*ran)[0], "bash -e -c ") || !strings.Contains((*ran)[0], "pip install --no-input -r requirements.txt") {
		t.Fatalf("ran %q", *ran)
	}
	// The app's process is in Supervisor, with the site's port.
	conf := f.read("/etc/supervisor/conf.d/keel-k_api_example_com.conf")
	if !strings.Contains(conf, "[program:keel-k_api_example_com-9]") {
		t.Fatalf("supervisor file:\n%s", conf)
	}
	script := f.read("/var/lib/keel/workers/keel-k_api_example_com-9.sh")
	if !strings.Contains(script, "export PORT='20004'") || !strings.Contains(script, "\ngunicorn --bind 127.0.0.1:$PORT --workers 2 app:app\n") {
		t.Fatalf("worker script:\n%s", script)
	}
	if len(*supervisor) == 0 {
		t.Fatal("Supervisor was not told about the app")
	}

	// A process is required for an app, and refused for anything else.
	for name, bad := range map[string]protocol.SiteInstall{
		"no process":         {Site: site, App: protocol.InstallFastAPI},
		"plain worker":       {Site: site, App: protocol.InstallFastAPI, Start: &protocol.Worker{ID: 9, Command: "true", Processes: 1, StopWait: 10}},
		"wrong site type":    {Site: site, App: protocol.InstallNext, Start: start},
		"process for a page": {Site: protocol.Site{Domain: "docs.example.com", SystemUser: "k_docs", Type: protocol.SiteStatic}, App: protocol.InstallStatic, Start: start},
	} {
		if res, _ := runInstall(bad); res.OK || strings.Contains(res.Error, "new, empty site") {
			t.Errorf("%s: %+v", name, res)
		}
	}
}

func TestStarterScripts(t *testing.T) {
	for _, app := range protocol.Installs {
		_, composer := protocol.ComposerPackages[app]
		hasScript := starterScripts[app] != ""
		hasFiles := len(starterFiles(protocol.SiteInstall{Site: protocol.Site{Domain: "example.com"}, App: app})) > 0
		if app == protocol.InstallWordPress || composer {
			continue
		}
		if !hasScript && !hasFiles {
			t.Errorf("%s has neither a script nor files", app)
		}
		if (protocol.InstallStartCommand(app) == "") != (app == protocol.InstallStatic) {
			t.Errorf("%s: start command %q", app, protocol.InstallStartCommand(app))
		}
	}
	// Node projects are made beside the site folder, moved in, then built there.
	for _, app := range []string{protocol.InstallNext, protocol.InstallNest, protocol.InstallNuxt} {
		s := starterScripts[app]
		move, build := strings.Index(s, `cp -a "$tmp/." "$KEEL_SITE_DIR/"`), strings.Index(s, "npm run build")
		if move < 0 || build < move || !strings.Contains(s, `rm -rf "$tmp"`) {
			t.Errorf("%s script:\n%s", app, s)
		}
	}
}

func TestDjangoSettings(t *testing.T) {
	generated := "from pathlib import Path\nBASE_DIR = Path(__file__).resolve().parent.parent\nDEBUG = True\n\nALLOWED_HOSTS = []\n\nSTATIC_URL = 'static/'\n"
	site := protocol.Site{Domain: "example.com", Aliases: []string{"www.example.com"}}
	got, err := djangoSettings(generated, site)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"DEBUG = False\n", `ALLOWED_HOSTS = ["example.com", "www.example.com"]` + "\n", `STATIC_ROOT = BASE_DIR / "public" / "static"` + "\n", "STATIC_URL = 'static/'\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("settings miss %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "DEBUG = True") {
		t.Errorf("debug is still on:\n%s", got)
	}
	// A layout Keel doesn't know is refused rather than left in debug mode.
	if _, err := djangoSettings("DEBUG = env('DEBUG')\nALLOWED_HOSTS = []\n", site); err == nil {
		t.Fatal("unknown settings were accepted")
	}
}
