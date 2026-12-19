package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

func TestInstallWordPress(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	sites := fmt.Sprintf("/api/servers/%d/sites", created.Server.ID)
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	setInventory := func(inv protocol.Inventory, ready func(*protocol.Inventory) bool) {
		agent.send(t, protocol.TypeInventory, "", inv)
		eventually(t, func() bool {
			var snap struct{ Inventory *protocol.Inventory }
			c.do("GET", fmt.Sprintf("/api/servers/%d/stats", created.Server.ID), nil, &snap)
			return snap.Inventory != nil && ready(snap.Inventory)
		})
	}
	setInventory(protocol.Inventory{Nginx: "1.24.0", PHP: []string{"8.3"}}, func(*protocol.Inventory) bool { return true })

	wp := map[string]any{"domain": "blog.example.com", "php_version": "8.3", "install": "wordpress", "web_dir": "public"}
	if code := c.do("POST", sites, wp, nil); code != 409 {
		t.Fatalf("WordPress without a database server = %d", code)
	}
	setInventory(protocol.Inventory{Nginx: "1.24.0", PHP: []string{"8.3"}, MariaDB: "10.11.6"}, func(inv *protocol.Inventory) bool { return inv.MariaDB != "" })
	for name, bad := range map[string]map[string]any{
		"unknown app": {"domain": "blog.example.com", "php_version": "8.3", "install": "drupal"},
		"static site": {"domain": "blog.example.com", "type": "static", "install": "wordpress"},
	} {
		if code := c.do("POST", sites, bad, nil); code != 400 {
			t.Fatalf("%s = %d", name, code)
		}
	}
	var none []siteView
	if c.do("GET", sites, nil, &none); len(none) != 0 {
		t.Fatalf("refused installs left sites: %+v", none)
	}

	var made struct {
		Site       siteView  `json:"site"`
		InstallJob store.Job `json:"install_job"`
		Database   string    `json:"database"`
	}
	if code := c.do("POST", sites, wp, &made); code != 202 {
		t.Fatalf("create = %d", code)
	}
	if made.Site.WebDir != "" || made.Database != "wp_blog_example_com" || made.InstallJob.Action != protocol.ActionSiteInstall {
		t.Fatalf("made %+v", made)
	}
	// What is kept as history has no password in it.
	if strings.Contains(string(made.InstallJob.Params), "db_password") {
		t.Fatalf("stored params: %s", made.InstallJob.Params)
	}

	// The agent gets the site, the database, its user, then the install.
	next := func(action string, reply protocol.JobResult) json.RawMessage {
		t.Helper()
		id, job := agent.readJob(t)
		if job.Action != action {
			t.Fatalf("agent got %s, want %s", job.Action, action)
		}
		agent.send(t, protocol.TypeJobResult, id, reply)
		return job.Params
	}
	ok := protocol.JobResult{OK: true}
	next(protocol.ActionSiteCreate, ok)
	next(protocol.ActionDBCreate, ok)
	var dbUser protocol.DBUserParams
	json.Unmarshal(next(protocol.ActionDBUserCreate, ok), &dbUser)
	// The site is not ready until the app is in it.
	var v siteView
	if c.do("GET", fmt.Sprintf("/api/sites/%d", made.Site.ID), nil, &v); v.Status != store.SiteCreating {
		t.Fatalf("status before the install = %s", v.Status)
	}
	var install protocol.SiteInstall
	json.Unmarshal(next(protocol.ActionSiteInstall, ok), &install)
	if install.App != protocol.InstallWordPress || install.Database != "wp_blog_example_com" || install.DBUser != "wp_blog_example_com" ||
		install.DBPassword == "" || install.DBPassword != dbUser.Password || install.Site.Domain != "blog.example.com" {
		t.Fatalf("install params %+v (user %+v)", install, dbUser)
	}
	if err := install.Validate(true); err != nil {
		t.Fatalf("the agent would refuse it: %v", err)
	}
	eventually(t, func() bool {
		c.do("GET", fmt.Sprintf("/api/sites/%d", made.Site.ID), nil, &v)
		return v.Status == store.SiteActive
	})

	// A second WordPress on the same domain base gets its own names.
	var second struct {
		Site     siteView `json:"site"`
		Database string   `json:"database"`
	}
	c.do("POST", sites, map[string]any{"domain": "blog-example.com", "php_version": "8.3", "install": "wordpress"}, &second)
	if second.Database != "wp_blog_example_com_2" {
		t.Fatalf("second database = %q", second.Database)
	}

	// If its database user can't be set up, the install is not sent at all.
	next(protocol.ActionSiteCreate, ok)
	next(protocol.ActionDBCreate, ok)
	next(protocol.ActionDBUserCreate, protocol.JobResult{Error: "ERROR 1396: Operation CREATE USER failed"})
	eventually(t, func() bool {
		c.do("GET", fmt.Sprintf("/api/sites/%d", second.Site.ID), nil, &v)
		return v.Status == store.SiteFailed && strings.Contains(v.Error, "wasn't set up")
	})
}

func TestInstallFrameworks(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	sites := fmt.Sprintf("/api/servers/%d/sites", created.Server.ID)
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	setInventory := func(inv protocol.Inventory, ready func(*protocol.Inventory) bool) {
		agent.send(t, protocol.TypeInventory, "", inv)
		eventually(t, func() bool {
			var snap struct{ Inventory *protocol.Inventory }
			c.do("GET", fmt.Sprintf("/api/servers/%d/stats", created.Server.ID), nil, &snap)
			return snap.Inventory != nil && ready(snap.Inventory)
		})
	}
	setInventory(protocol.Inventory{Nginx: "1.24.0", PHP: []string{"8.3"}, MariaDB: "10.11.6"}, func(*protocol.Inventory) bool { return true })
	symfony := map[string]any{"domain": "sf.example.com", "php_version": "8.3", "install": "symfony", "web_dir": "web"}
	if code := c.do("POST", sites, symfony, nil); code != 409 {
		t.Fatalf("Symfony without Composer = %d", code)
	}
	setInventory(protocol.Inventory{Nginx: "1.24.0", PHP: []string{"8.3"}, MariaDB: "10.11.6", Composer: "2.7.1"}, func(inv *protocol.Inventory) bool { return inv.Composer != "" })

	next := func(action string) json.RawMessage {
		t.Helper()
		id, job := agent.readJob(t)
		if job.Action != action {
			t.Fatalf("agent got %s, want %s", job.Action, action)
		}
		agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: true})
		return job.Params
	}
	var made struct {
		Site     siteView `json:"site"`
		Database string   `json:"database"`
	}
	// Symfony: no database, served from public whatever was asked.
	if code := c.do("POST", sites, symfony, &made); code != 202 || made.Site.WebDir != "public" || made.Database != "" {
		t.Fatalf("symfony = %d, %+v", code, made)
	}
	next(protocol.ActionSiteCreate)
	var install protocol.SiteInstall
	json.Unmarshal(next(protocol.ActionSiteInstall), &install)
	if install.App != protocol.InstallSymfony || install.Database != "" || install.DBPassword != "" || install.Validate(true) != nil {
		t.Fatalf("symfony install %+v", install)
	}

	// Laravel: a database of its own.
	if code := c.do("POST", sites, map[string]any{"domain": "shop.example.com", "php_version": "8.3", "install": "laravel"}, &made); code != 202 ||
		made.Site.WebDir != "public" || made.Database != "app_shop_example_com" {
		t.Fatalf("laravel = %d, %+v", code, made)
	}
	next(protocol.ActionSiteCreate)
	next(protocol.ActionDBCreate)
	next(protocol.ActionDBUserCreate)
	json.Unmarshal(next(protocol.ActionSiteInstall), &install)
	if install.App != protocol.InstallLaravel || install.Database != "app_shop_example_com" || install.DBPassword == "" || install.Validate(true) != nil {
		t.Fatalf("laravel install %+v", install)
	}
}

func TestInstallStarters(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	sites := fmt.Sprintf("/api/servers/%d/sites", created.Server.ID)
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	setInventory := func(inv protocol.Inventory, ready func(*protocol.Inventory) bool) {
		agent.send(t, protocol.TypeInventory, "", inv)
		eventually(t, func() bool {
			var snap struct{ Inventory *protocol.Inventory }
			c.do("GET", fmt.Sprintf("/api/servers/%d/stats", created.Server.ID), nil, &snap)
			return snap.Inventory != nil && ready(snap.Inventory)
		})
	}
	setInventory(protocol.Inventory{Nginx: "1.24.0", NodeJS: "22.11.0", Python: "3.12"}, func(*protocol.Inventory) bool { return true })
	flask := map[string]any{"domain": "api.example.com", "type": "python", "install": "flask"}
	if code := c.do("POST", sites, flask, nil); code != 409 {
		t.Fatalf("Flask without Supervisor = %d", code)
	}
	setInventory(protocol.Inventory{Nginx: "1.24.0", NodeJS: "22.11.0", Python: "3.12", Supervisor: "4.2.5"}, func(inv *protocol.Inventory) bool { return inv.Supervisor != "" })
	for name, bad := range map[string]map[string]any{
		"Next.js on a PHP site":      {"domain": "a.example.com", "php_version": "8.3", "install": "nextjs"},
		"Flask on a Node.js site":    {"domain": "a.example.com", "type": "node", "install": "flask"},
		"WordPress on a static site": {"domain": "a.example.com", "type": "static", "install": "wordpress"},
	} {
		if code := c.do("POST", sites, bad, nil); code != 400 {
			t.Fatalf("%s = %d", name, code)
		}
	}

	next := func(action string) json.RawMessage {
		t.Helper()
		id, job := agent.readJob(t)
		if job.Action != action {
			t.Fatalf("agent got %s, want %s", job.Action, action)
		}
		agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: true})
		return job.Params
	}
	var made struct {
		Site siteView `json:"site"`
	}
	if code := c.do("POST", sites, flask, &made); code != 202 || made.Site.Type != "python" || made.Site.Port != protocol.AppPortMin {
		t.Fatalf("flask = %d, %+v", code, made.Site)
	}
	next(protocol.ActionSiteCreate)
	var install protocol.SiteInstall
	json.Unmarshal(next(protocol.ActionSiteInstall), &install)
	if err := install.Validate(true); err != nil {
		t.Fatalf("the agent would refuse it: %v", err)
	}
	// The app's process is a worker the panel already has, so the Workers
	// tab shows it and later changes keep it.
	var list struct {
		Workers []store.Worker `json:"workers"`
	}
	answered := make(chan string, 1)
	go func() { // listing workers asks the server for their state
		id, job := agent.readJob(t)
		agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: true, Result: json.RawMessage("[]")})
		answered <- job.Action
	}()
	c.do("GET", fmt.Sprintf("/api/sites/%d/workers", made.Site.ID), nil, &list)
	if action := <-answered; action != protocol.ActionWorkerStatus {
		t.Fatalf("agent got %s, want worker.status", action)
	}
	if len(list.Workers) != 1 || list.Workers[0].Kind != store.WorkerApp || !list.Workers[0].Enabled ||
		install.Start == nil || install.Start.ID != list.Workers[0].ID || !install.Start.App ||
		install.Start.Command != "gunicorn --bind 127.0.0.1:$PORT --workers 2 app:app" || install.Site.Port != protocol.AppPortMin {
		t.Fatalf("workers %+v, install %+v", list.Workers, install)
	}

	// Django keeps its static files in public; a static page has no process.
	if code := c.do("POST", sites, map[string]any{"domain": "dj.example.com", "type": "python", "install": "django"}, &made); code != 202 || made.Site.WebDir != "public" {
		t.Fatalf("django = %d, %+v", code, made.Site)
	}
	next(protocol.ActionSiteCreate)
	next(protocol.ActionSiteInstall)
	if code := c.do("POST", sites, map[string]any{"domain": "docs.example.com", "type": "static", "install": "html", "web_dir": "dist"}, &made); code != 202 || made.Site.WebDir != "" {
		t.Fatalf("static = %d, %+v", code, made.Site)
	}
	next(protocol.ActionSiteCreate)
	var page protocol.SiteInstall
	json.Unmarshal(next(protocol.ActionSiteInstall), &page)
	if page.App != protocol.InstallStatic || page.Start != nil || page.Validate(true) != nil {
		t.Fatalf("static install %+v", page)
	}
}
