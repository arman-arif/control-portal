package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

func TestBackups(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	sid := created.Server.ID
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	agent.send(t, protocol.TypeInventory, "", protocol.Inventory{Nginx: "1.24.0", PHP: []string{"8.3"}, MySQL: "8.0.46"})
	eventually(t, func() bool {
		var snap struct{ Inventory *protocol.Inventory }
		c.do("GET", fmt.Sprintf("/api/servers/%d/stats", sid), nil, &snap)
		return snap.Inventory != nil && snap.Inventory.MySQL != ""
	})
	ok := func() {
		t.Helper()
		envID, _ := agent.readJob(t)
		agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{OK: true})
	}

	var site siteResponse
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", sid), map[string]any{"domain": "example.com", "php_version": "8.3"}, &site)
	ok()
	var shop, blog struct {
		Database store.Database `json:"database"`
	}
	c.do("POST", fmt.Sprintf("/api/servers/%d/databases", sid), map[string]any{"name": "shop"}, &shop)
	ok()
	c.do("POST", fmt.Sprintf("/api/servers/%d/databases", sid), map[string]any{"name": "blog"}, &blog)
	ok()
	siteBackups := fmt.Sprintf("/api/sites/%d/backups", site.Site.ID)
	var view siteBackupsView
	eventually(t, func() bool {
		c.do("GET", siteBackups, nil, &view)
		return len(view.Available) == 2 && view.Available[0].Status == store.DBActive && view.Available[1].Status == store.DBActive
	})
	if len(view.Databases) != 0 || len(view.Backups) != 0 {
		t.Fatalf("new site's backups = %+v", view)
	}

	// Choose the databases that go with the site.
	chooser := fmt.Sprintf("/api/sites/%d/backup-databases", site.Site.ID)
	if code := c.do("PUT", chooser, map[string]any{"database_ids": []int64{shop.Database.ID, 9999}}, nil); code != 400 {
		t.Fatalf("unknown database = %d", code)
	}
	if code := c.do("PUT", chooser, map[string]any{"database_ids": []int64{shop.Database.ID}}, nil); code != 204 {
		t.Fatalf("choose = %d", code)
	}

	// A site backup: its folder and the chosen database.
	var started struct {
		Backup store.Backup `json:"backup"`
		Job    store.Job    `json:"job"`
	}
	eventually(t, func() bool {
		var j struct{ Status string }
		c.do("GET", fmt.Sprintf("/api/sites/%d", site.Site.ID), nil, &j)
		return j.Status == store.SiteActive
	})
	if code := c.do("POST", siteBackups, nil, &started); code != 202 || started.Backup.Status != store.BackupRunning || started.Backup.Kind != protocol.BackupKindSite {
		t.Fatalf("back up = %d %+v", code, started)
	}
	if code := c.do("POST", siteBackups, nil, nil); code != 409 {
		t.Fatalf("second backup while one runs = %d", code)
	}
	envID, job := agent.readJob(t)
	var p protocol.Backup
	json.Unmarshal(job.Params, &p)
	if job.Action != protocol.ActionBackupCreate || p.Validate() != nil || p.Site == nil || p.Site.Domain != "example.com" ||
		!slices.Equal(p.Databases, []string{"shop"}) || p.Location != started.Backup.Location ||
		!strings.HasPrefix(p.Location, fmt.Sprintf("%d/sites/example.com/", sid)) {
		t.Fatalf("job %+v params %+v", job, p)
	}
	manifest := protocol.BackupManifest{Format: protocol.BackupFormat, Kind: protocol.BackupKindSite, Site: "example.com", Databases: []string{"shop"},
		Files: []protocol.BackupFile{{Name: "files.tar.gz", Size: 1000, SHA256: "aa"}, {Name: "db-shop.sql.gz", Size: 234, SHA256: "bb"}}}
	result, _ := json.Marshal(manifest)
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{OK: true, Result: result})
	eventually(t, func() bool {
		c.do("GET", siteBackups, nil, &view)
		return len(view.Backups) == 1 && view.Backups[0].Status == store.BackupReady
	})
	if b := view.Backups[0]; b.Size != 1234 || b.Label != "example.com" || !slices.Equal(b.Databases, []string{"shop"}) || b.JobID == nil {
		t.Fatalf("backup = %+v", b)
	}
	if len(view.Databases) != 1 || view.Databases[0].Name != "shop" {
		t.Fatalf("chosen = %+v", view.Databases)
	}

	// A database on its own. When it fails, neither the database nor the
	// site is marked as failed: only the backup is.
	dbBackups := fmt.Sprintf("/api/databases/%d/backups", blog.Database.ID)
	if code := c.do("POST", dbBackups, nil, &started); code != 202 || started.Backup.Kind != protocol.BackupKindDatabase {
		t.Fatalf("database backup = %d", code)
	}
	envID, job = agent.readJob(t)
	p = protocol.Backup{}
	json.Unmarshal(job.Params, &p)
	if p.Validate() != nil || p.Site != nil || !slices.Equal(p.Databases, []string{"blog"}) {
		t.Fatalf("database backup params %+v", p)
	}
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{Error: "mysqldump: exit status 2"})
	var list struct{ Backups []store.Backup }
	eventually(t, func() bool {
		c.do("GET", dbBackups, nil, &list)
		return len(list.Backups) == 1 && list.Backups[0].Status == store.BackupFailed
	})
	if list.Backups[0].Error != "mysqldump: exit status 2" || list.Backups[0].Size != 0 || list.Backups[0].Manifest != nil {
		t.Fatalf("failed backup = %+v", list.Backups[0])
	}
	var db store.Database
	for _, d := range func() []store.Database { c.do("GET", siteBackups, nil, &view); return view.Available }() {
		if d.ID == blog.Database.ID {
			db = d
		}
	}
	var s struct{ Status string }
	c.do("GET", fmt.Sprintf("/api/sites/%d", site.Site.ID), nil, &s)
	if db.Status != store.DBActive || s.Status != store.SiteActive {
		t.Fatalf("a failed backup changed the database (%s) or site (%s)", db.Status, s.Status)
	}

	// An agent that claims success without a manifest doesn't make a backup.
	c.do("POST", dbBackups, nil, nil)
	envID, _ = agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{OK: true})
	eventually(t, func() bool {
		c.do("GET", dbBackups, nil, &list)
		return len(list.Backups) == 2 && list.Backups[0].Status == store.BackupFailed
	})

	// Deleting sends only the recorded location.
	readyID := view.Backups[0].ID
	if code := c.do("DELETE", fmt.Sprintf("/api/backups/%d", readyID), nil, &started); code != 202 || started.Backup.Status != store.BackupDeleting {
		t.Fatalf("delete = %d %+v", code, started.Backup)
	}
	if code := c.do("DELETE", fmt.Sprintf("/api/backups/%d", readyID), nil, nil); code != 409 {
		t.Fatalf("delete twice = %d", code)
	}
	envID, job = agent.readJob(t)
	if job.Action != protocol.ActionBackupDelete || string(job.Params) != `{"location":"`+view.Backups[0].Location+`"}` {
		t.Fatalf("delete job %+v %s", job, job.Params)
	}
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{OK: true})
	eventually(t, func() bool {
		c.do("GET", siteBackups, nil, &view)
		return len(view.Backups) == 0
	})
	if code := c.do("DELETE", fmt.Sprintf("/api/backups/%d", readyID), nil, nil); code != 404 {
		t.Fatalf("deleted backup = %d", code)
	}

	// A site's backups outlive it: the server lists them, so they can still be
	// seen and deleted.
	c.do("POST", siteBackups, nil, nil)
	envID, _ = agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{OK: true, Result: result})
	eventually(t, func() bool {
		c.do("GET", siteBackups, nil, &view)
		return len(view.Backups) == 1 && view.Backups[0].Status == store.BackupReady
	})
	c.do("DELETE", fmt.Sprintf("/api/sites/%d", site.Site.ID), map[string]any{}, nil)
	ok()
	serverBackups := fmt.Sprintf("/api/servers/%d/backups", sid)
	eventually(t, func() bool {
		c.do("GET", serverBackups, nil, &list)
		return len(list.Backups) == 3 && list.Backups[0].SiteID == nil
	})
	if b := list.Backups[0]; b.Label != "example.com" || b.Kind != protocol.BackupKindSite || b.Status != store.BackupReady {
		t.Fatalf("orphaned backup = %+v", b)
	}
	if code := c.do("GET", "/api/servers/999/backups", nil, nil); code != 404 {
		t.Fatalf("unknown server = %d", code)
	}

	// A failed delete leaves the backup listed, with the reason.
	c.do("GET", dbBackups, nil, &list)
	failedID := list.Backups[1].ID
	c.do("DELETE", fmt.Sprintf("/api/backups/%d", failedID), nil, nil)
	envID, _ = agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{Error: "permission denied"})
	eventually(t, func() bool {
		c.do("GET", dbBackups, nil, &list)
		return len(list.Backups) == 2 && list.Backups[1].Status == store.BackupFailed && list.Backups[1].Error == "permission denied"
	})
}

func TestRestore(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	sid := created.Server.ID
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	agent.send(t, protocol.TypeInventory, "", protocol.Inventory{Nginx: "1.24.0", PHP: []string{"8.3"}, MySQL: "8.0.46"})
	eventually(t, func() bool {
		var snap struct{ Inventory *protocol.Inventory }
		c.do("GET", fmt.Sprintf("/api/servers/%d/stats", sid), nil, &snap)
		return snap.Inventory != nil && snap.Inventory.MySQL != ""
	})
	reply := func(res protocol.JobResult) (string, protocol.Job) {
		t.Helper()
		envID, job := agent.readJob(t)
		agent.send(t, protocol.TypeJobResult, envID, res)
		return envID, job
	}
	var site siteResponse
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", sid), map[string]any{"domain": "example.com", "php_version": "8.3"}, &site)
	reply(protocol.JobResult{OK: true})
	var shop struct {
		Database store.Database `json:"database"`
	}
	c.do("POST", fmt.Sprintf("/api/servers/%d/databases", sid), map[string]any{"name": "shop"}, &shop)
	reply(protocol.JobResult{OK: true})
	eventually(t, func() bool {
		return c.do("PUT", fmt.Sprintf("/api/sites/%d/backup-databases", site.Site.ID), map[string]any{"database_ids": []int64{shop.Database.ID}}, nil) == 204
	})
	var backups siteBackupsView
	siteBackups := fmt.Sprintf("/api/sites/%d/backups", site.Site.ID)
	eventually(t, func() bool { return c.do("POST", siteBackups, nil, nil) == 202 })
	manifest, _ := json.Marshal(protocol.BackupManifest{Format: protocol.BackupFormat, Kind: protocol.BackupKindSite, Site: "example.com", Databases: []string{"shop"},
		Files: []protocol.BackupFile{{Name: "files.tar.gz", Size: 10, SHA256: "aa"}, {Name: "db-shop.sql.gz", Size: 5, SHA256: "bb"}}})
	reply(protocol.JobResult{OK: true, Result: manifest})
	eventually(t, func() bool {
		c.do("GET", siteBackups, nil, &backups)
		return len(backups.Backups) == 1 && backups.Backups[0].Status == store.BackupReady
	})
	b := backups.Backups[0]
	restore := fmt.Sprintf("/api/backups/%d/restore", b.ID)

	if code := c.do("POST", restore, map[string]any{"confirm": "example.org", "files": true}, nil); code != 400 {
		t.Fatalf("wrong confirmation = %d", code)
	}
	if code := c.do("POST", restore, map[string]any{"confirm": "example.com"}, nil); code != 400 {
		t.Fatalf("nothing to restore = %d", code)
	}
	if code := c.do("POST", restore, map[string]any{"confirm": "example.com", "databases": []string{"blog"}}, nil); code != 400 {
		t.Fatalf("database not in the backup = %d", code)
	}

	var started struct {
		Backup store.Backup `json:"backup"`
		Job    store.Job    `json:"job"`
	}
	if code := c.do("POST", restore, map[string]any{"confirm": "example.com", "files": true, "keep_env": true, "databases": []string{"shop"}}, &started); code != 202 ||
		started.Backup.RestoreStatus == nil || *started.Backup.RestoreStatus != store.JobQueued {
		t.Fatalf("restore = %d %+v", code, started.Backup)
	}
	if code := c.do("POST", restore, map[string]any{"confirm": "example.com", "files": true}, nil); code != 409 {
		t.Fatalf("second restore while one runs = %d", code)
	}
	if code := c.do("DELETE", fmt.Sprintf("/api/backups/%d", b.ID), nil, nil); code != 409 {
		t.Fatalf("delete while restoring = %d", code)
	}
	_, job := reply(protocol.JobResult{OK: true})
	var p protocol.BackupRestore
	json.Unmarshal(job.Params, &p)
	if job.Action != protocol.ActionBackupRestore || p.Validate() != nil || p.Location != b.Location || p.Site == nil || p.Site.Domain != "example.com" ||
		!p.KeepEnv || len(p.Databases) != 1 || p.Databases[0] != (protocol.BackupDBTarget{Name: "shop", Into: "shop"}) {
		t.Fatalf("restore job %+v params %+v", job, p)
	}
	eventually(t, func() bool {
		c.do("GET", siteBackups, nil, &backups)
		return backups.Backups[0].RestoredAt != nil && *backups.Backups[0].RestoreStatus == store.JobSucceeded
	})
	// A restore, like a backup, doesn't change the site's status.
	var s struct{ Status string }
	c.do("GET", fmt.Sprintf("/api/sites/%d", site.Site.ID), nil, &s)
	if s.Status != store.SiteActive {
		t.Fatalf("site status after restore = %s", s.Status)
	}

	// A database that has been dropped since can't be restored into.
	c.do("DELETE", fmt.Sprintf("/api/databases/%d", shop.Database.ID), nil, nil)
	reply(protocol.JobResult{OK: true})
	eventually(t, func() bool {
		return c.do("POST", restore, map[string]any{"confirm": "example.com", "databases": []string{"shop"}}, nil) == 409
	})
	// Nor can files of a site that has been deleted...
	c.do("DELETE", fmt.Sprintf("/api/sites/%d", site.Site.ID), nil, nil)
	reply(protocol.JobResult{OK: true})
	eventually(t, func() bool { return c.do("GET", fmt.Sprintf("/api/sites/%d", site.Site.ID), nil, nil) == 404 })
	if code := c.do("POST", restore, map[string]any{"confirm": "example.com", "files": true}, nil); code != 409 {
		t.Fatalf("files of a deleted site = %d", code)
	}
	// ...until it is created again: then they go into the new site.
	var again siteResponse
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", sid), map[string]any{"domain": "example.com", "php_version": "8.3"}, &again)
	reply(protocol.JobResult{OK: true})
	eventually(t, func() bool {
		return c.do("POST", restore, map[string]any{"confirm": "example.com", "files": true}, nil) == 202
	})
	_, job = reply(protocol.JobResult{Error: "loading shop: ERROR 1064; shop was put back as it was"})
	p = protocol.BackupRestore{}
	json.Unmarshal(job.Params, &p)
	if p.Site == nil || p.Site.Domain != "example.com" {
		t.Fatalf("restore into the new site: %+v", p)
	}
	// A failed restore shows on the backup, with its error.
	var list struct{ Backups []store.Backup }
	eventually(t, func() bool {
		c.do("GET", fmt.Sprintf("/api/servers/%d/backups", sid), nil, &list)
		b := list.Backups[0]
		return b.RestoreStatus != nil && *b.RestoreStatus == store.JobFailed
	})
	if e := list.Backups[0].RestoreError; e == nil || !strings.Contains(*e, "put back") {
		t.Fatalf("restore error = %v", e)
	}
}
