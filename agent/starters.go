package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/arman-arif/control-portal/protocol"
)

// Starters: one-click installs of Node.js and Python apps and a static page.
// Projects come from each framework's own generator where it has one, and
// from the small templates here where it doesn't. Everything runs as the site
// user; the last step starts the app under Supervisor.

// A generator that wants a new folder makes the project in makeTmp's folder;
// moveIntoSite then moves it into the site folder and goes there.
const moveIntoSite = `cp -a "$tmp/." "$KEEL_SITE_DIR/"
rm -rf "$tmp"
cd "$KEEL_SITE_DIR"
`

const makeTmp = `tmp="$HOME/.keel/install"
rm -rf "$tmp"
mkdir -p "$HOME/.keel"
`

var starterScripts = map[string]string{
	protocol.InstallNext: makeTmp + `npx --yes create-next-app@latest "$tmp" --yes --use-npm --disable-git
` + moveIntoSite + `npm run build
`,
	// Nest's generator can't install the packages itself: npm 10 crashes
	// working out the project's peer dependencies. The project's own .npmrc
	// turns that step off, for this install and the owner's later ones.
	protocol.InstallNest: makeTmp + `cd "$HOME/.keel"
npx --yes @nestjs/cli@latest new install --package-manager npm --skip-git --skip-install
` + moveIntoSite + `echo "legacy-peer-deps=true" >> .npmrc
# Listen only where Nginx reaches it, not on every address of the server.
sed -i "s/app.listen(process.env.PORT ?? 3000)/app.listen(process.env.PORT ?? 3000, process.env.HOST ?? '127.0.0.1')/" src/main.ts
npm install
npm run build
`,
	protocol.InstallNuxt: makeTmp + `npx --yes nuxi@latest init "$tmp" --template minimal --packageManager npm --no-gitInit
` + moveIntoSite + `npm run build
`,
	protocol.InstallDjango: `cd "$KEEL_SITE_DIR"
pip install --no-input django gunicorn
django-admin startproject config .
pip freeze > requirements.txt
`,
	protocol.InstallFlask: `cd "$KEEL_SITE_DIR"
pip install --no-input -r requirements.txt
`,
	protocol.InstallFastAPI: `cd "$KEEL_SITE_DIR"
pip install --no-input -r requirements.txt
`,
}

// starterFiles are written into the site folder before the script runs.
func starterFiles(p protocol.SiteInstall) map[string]string {
	d := p.Site.Domain
	switch p.App {
	case protocol.InstallFlask:
		return map[string]string{
			"requirements.txt": "flask\ngunicorn\n",
			"app.py": `from flask import Flask

app = Flask(__name__)


@app.get("/")
def home():
    return "<h1>` + d + ` is ready</h1><p>A Flask app made by Keel. Edit app.py to replace this page.</p>"
`,
		}
	case protocol.InstallFastAPI:
		return map[string]string{
			"requirements.txt": "fastapi\nuvicorn[standard]\n",
			"main.py": `from fastapi import FastAPI

app = FastAPI()


@app.get("/")
def home():
    return {"message": "` + d + ` is ready", "docs": "/docs"}
`,
		}
	case protocol.InstallStatic:
		return map[string]string{
			"index.html": `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>` + d + `</title>
  <link rel="stylesheet" href="/style.css">
</head>
<body>
  <main>
    <h1>` + d + ` is ready</h1>
    <p>A static site made by Keel. Edit index.html to replace this page.</p>
  </main>
</body>
</html>
`,
			"404.html": `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Page not found</title>
  <link rel="stylesheet" href="/style.css">
</head>
<body>
  <main>
    <h1>Page not found</h1>
    <p><a href="/">Back to the start</a></p>
  </main>
</body>
</html>
`,
			"style.css": `body {
  margin: 0;
  font-family: system-ui, sans-serif;
  line-height: 1.5;
  color: #1e293b;
  background: #f8fafc;
}

main {
  max-width: 40rem;
  margin: 15vh auto;
  padding: 0 1.5rem;
}
`,
		}
	}
	return nil
}

// djangoURLs gives a new project a page at /, which Django only has in debug
// mode.
const djangoURLs = `from django.contrib import admin
from django.http import HttpResponse
from django.urls import path


def home(request):
    return HttpResponse("<h1>%s is ready</h1><p>A Django project made by Keel. Edit config/urls.py to replace this page.</p>" % request.get_host())


urlpatterns = [
    path("", home),
    path("admin/", admin.site.urls),
]
`

// djangoSettings turns the generated settings into ones for a public server.
// The host names were validated as domain names, so they need no escaping.
func djangoSettings(settings string, s protocol.Site) (string, error) {
	hosts := `"` + strings.Join(s.Names(), `", "`) + `"`
	for _, r := range [][2]string{
		{"DEBUG = True", "DEBUG = False"},
		{"ALLOWED_HOSTS = []", "ALLOWED_HOSTS = [" + hosts + "]"},
	} {
		if !strings.Contains(settings, r[0]) {
			return "", fmt.Errorf("the generated settings.py has no %q line to change", r[0])
		}
		settings = strings.Replace(settings, r[0], r[1], 1)
	}
	return strings.TrimRight(settings, "\n") + `

# Set by Keel: Nginx serves collected static files from the site's web directory.
STATIC_ROOT = BASE_DIR / "public" / "static"
`, nil
}

func starterSteps(p protocol.SiteInstall) []step {
	s := p.Site
	steps := []step{{title: "check that " + s.Dir() + " is a new site", fn: func(context.Context, io.Writer) error {
		if err := checkFreshSite(s); err != nil {
			return err
		}
		if p.Start != nil && !haveSupervisor() {
			return errors.New("Supervisor is not installed; install it from the server's Stack tab")
		}
		return nil
	}}}
	if files := starterFiles(p); len(files) > 0 {
		steps = append(steps, step{title: "write the starter files", fn: func(ctx context.Context, out io.Writer) error {
			for name, content := range files {
				if err := writeAsUser(ctx, s, s.Root(), name, content); err != nil {
					return err
				}
				fmt.Fprintf(out, "wrote %s\n", name)
			}
			return nil
		}})
	}
	if script := starterScripts[p.App]; script != "" {
		steps = append(steps, step{title: "make the " + p.App + " project", fn: func(ctx context.Context, out io.Writer) error {
			env := userEnv(s, "NEXT_TELEMETRY_DISABLED=1", "NUXT_TELEMETRY_DISABLED=1", "CI=1")
			if _, err := runAsUser(ctx, out, s, s.HomeDir(), env, "bash", "-e", "-c", script); err != nil {
				return fmt.Errorf("making the project failed: %w", err)
			}
			return nil
		}})
	}
	if p.App == protocol.InstallDjango {
		steps = append(steps,
			step{title: "set the project up for this site", fn: func(ctx context.Context, out io.Writer) error {
				settings, err := readAsUser(ctx, s, s.Dir(), "config/settings.py")
				if err != nil {
					return err
				}
				if settings, err = djangoSettings(settings, s); err != nil {
					return err
				}
				if err := writeAsUser(ctx, s, s.Dir(), "config/settings.py", settings); err != nil {
					return err
				}
				return writeAsUser(ctx, s, s.Dir(), "config/urls.py", djangoURLs)
			}},
			step{title: "python manage.py migrate and collectstatic", fn: func(ctx context.Context, out io.Writer) error {
				for _, args := range [][]string{{"manage.py", "migrate", "--noinput"}, {"manage.py", "collectstatic", "--noinput"}} {
					// By its full path: the agent's own PATH doesn't have the site's environment.
					if _, err := runAsUser(ctx, out, s, s.Dir(), userEnv(s), s.VenvDir()+"/bin/python", args...); err != nil {
						return fmt.Errorf("python %s failed: %w", strings.Join(args, " "), err)
					}
				}
				return nil
			}},
		)
	}
	if p.Start != nil {
		steps = append(steps, step{title: "start the app", fn: func(ctx context.Context, out io.Writer) error {
			res := workerSync(ctx, protocol.WorkerSync{Site: s, Workers: []protocol.Worker{*p.Start}})
			if !res.OK {
				return errors.New(res.Error)
			}
			fmt.Fprintf(out, "%s\nrunning: %s\n", strings.TrimSpace(res.Output), p.Start.Command)
			return nil
		}})
	}
	return steps
}
