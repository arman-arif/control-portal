package protocol

import (
	"errors"
	"fmt"
	"slices"
)

// ActionSiteInstall puts a fresh copy of an app into a new, still empty site.
// Its params are a SiteInstall. It is queued and logs its steps.
const ActionSiteInstall = "site.install"

// Apps Keel can install.
const (
	InstallWordPress   = "wordpress"
	InstallLaravel     = "laravel"
	InstallSymfony     = "symfony"
	InstallCodeIgniter = "codeigniter"
	InstallNext        = "nextjs"
	InstallNest        = "nestjs"
	InstallNuxt        = "nuxt"
	InstallDjango      = "django"
	InstallFlask       = "flask"
	InstallFastAPI     = "fastapi"
	InstallStatic      = "html"
)

var Installs = []string{InstallWordPress, InstallLaravel, InstallSymfony, InstallCodeIgniter,
	InstallNext, InstallNest, InstallNuxt, InstallDjango, InstallFlask, InstallFastAPI, InstallStatic}

// InstallStartCommand is the start command of an app that runs as a process,
// or "" for one PHP-FPM or Nginx serves. PORT is the site's port.
func InstallStartCommand(app string) string {
	switch app {
	case InstallNext:
		return "npx next start -H 127.0.0.1 -p $PORT"
	case InstallNest:
		return "node dist/main.js"
	case InstallNuxt:
		return "node .output/server/index.mjs"
	case InstallDjango:
		return "gunicorn --bind 127.0.0.1:$PORT --workers 2 config.wsgi"
	case InstallFlask:
		return "gunicorn --bind 127.0.0.1:$PORT --workers 2 app:app"
	case InstallFastAPI:
		return "uvicorn main:app --host 127.0.0.1 --port $PORT"
	}
	return ""
}

// ComposerPackages are what `composer create-project` makes for the PHP
// frameworks.
var ComposerPackages = map[string]string{
	InstallLaravel:     "laravel/laravel",
	InstallSymfony:     "symfony/skeleton",
	InstallCodeIgniter: "codeigniter4/appstarter",
}

// SiteInstall is what the agent needs to install App into Site.
type SiteInstall struct {
	Site Site   `json:"site"`
	App  string `json:"app"`
	// Database and DBUser are what the app is set up to use. They exist on
	// the server before this job runs.
	Database string `json:"database,omitempty"`
	DBUser   string `json:"db_user,omitempty"`
	// Start is the app's web process, for apps that run as one. The panel
	// already has it as a worker; the install's last step starts it.
	Start *Worker `json:"start,omitempty"`
	// DBUserID is the panel's database user, whose password it adds as
	// DBPassword when it sends the job; the password is never kept with it.
	DBUserID   int64  `json:"db_user_id,omitempty"`
	DBPassword string `json:"db_password,omitempty"`
}

// InstallSiteType is the type of site an app needs.
func InstallSiteType(app string) string {
	switch app {
	case InstallWordPress, InstallLaravel, InstallSymfony, InstallCodeIgniter:
		return SitePHP
	case InstallNext, InstallNest, InstallNuxt:
		return SiteNode
	case InstallDjango, InstallFlask, InstallFastAPI:
		return SitePython
	case InstallStatic:
		return SiteStatic
	}
	return ""
}

// InstallWebDir is the web directory an app is installed with: WordPress and
// the static page are served from the site folder itself, the PHP frameworks
// from public, and Django keeps its collected static files in public. The
// other apps serve everything themselves.
func InstallWebDir(app string) string {
	switch app {
	case InstallLaravel, InstallSymfony, InstallCodeIgniter, InstallDjango:
		return "public"
	}
	return ""
}

// InstallNeedsDatabase reports whether an app is installed with a database
// of its own.
func InstallNeedsDatabase(app string) bool { return app == InstallWordPress || app == InstallLaravel }

// Validate checks an install; needPassword is true on the agent, which gets
// the password, and false in the panel, which stores the job without it.
func (p SiteInstall) Validate(needPassword bool) error {
	if err := p.Site.Validate(); err != nil {
		return err
	}
	if !slices.Contains(Installs, p.App) {
		return fmt.Errorf("unknown app %q", p.App)
	}
	if p.Site.Kind() != InstallSiteType(p.App) {
		return fmt.Errorf("%s needs a %s site", p.App, InstallSiteType(p.App))
	}
	if p.Site.WebDir != InstallWebDir(p.App) {
		return fmt.Errorf("%s is served from the web directory %q", p.App, InstallWebDir(p.App))
	}
	if InstallStartCommand(p.App) == "" {
		if p.Start != nil {
			return errors.New("this app has no process to start")
		}
	} else if p.Start == nil || !p.Start.App {
		return errors.New("this app needs its process to start")
	} else if err := (WorkerSync{Site: p.Site, Workers: []Worker{*p.Start}}).Validate(); err != nil {
		return err
	}
	if !InstallNeedsDatabase(p.App) {
		if p.Database != "" || p.DBUser != "" || p.DBPassword != "" {
			return errors.New("this app takes no database")
		}
		return nil
	}
	if err := ValidateDBName(p.Database); err != nil {
		return err
	}
	if err := ValidateDBName(p.DBUser); err != nil {
		return err
	}
	if needPassword {
		return ValidateDBPassword(p.DBPassword)
	}
	if p.DBPassword != "" {
		return errors.New("a stored install must not hold the password")
	}
	return nil
}
