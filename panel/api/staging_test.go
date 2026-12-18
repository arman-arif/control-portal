package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

func TestStaging(t *testing.T) {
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
		return snap.Inventory != nil
	})
	manifest, _ := json.Marshal(protocol.BackupManifest{Format: protocol.BackupFormat, Kind: "site", Databases: []string{},
		Files: []protocol.BackupFile{{Name: "files.tar.gz", Size: 10, SHA256: "aa"}}})
	reply := func(fail string) protocol.Job {
		t.Helper()
		envID, job := agent.readJob(t)
		res := protocol.JobResult{OK: fail == "", Error: fail}
		if job.Action == protocol.ActionBackupCreate && fail == "" {
			res.Result = manifest
		}
		agent.send(t, protocol.TypeJobResult, envID, res)
		return job
	}
	var live siteResponse
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", sid), map[string]any{"domain": "example.com", "php_version": "8.3"}, &live)
	reply("")
	var shop struct {
		Database store.Database `json:"database"`
	}
	c.do("POST", fmt.Sprintf("/api/servers/%d/databases", sid), map[string]any{"name": "shop"}, &shop)
	reply("")
	eventually(t, func() bool {
		return c.do("PUT", fmt.Sprintf("/api/sites/%d/backup-databases", live.Site.ID), map[string]any{"database_ids": []int64{shop.Database.ID}}, nil) == 204
	})

	// Make the staging copy: everything is queued in order.
	staging := fmt.Sprintf("/api/sites/%d/staging", live.Site.ID)
	var made struct {
		Site siteView `json:"site"`
	}
	eventually(t, func() bool { return c.do("POST", staging, map[string]any{}, &made) == 202 })
	if made.Site.Domain != "staging.example.com" || made.Site.StagingOf == nil || *made.Site.StagingOf != live.Site.ID {
		t.Fatalf("staging site = %+v", made.Site)
	}
	if code := c.do("POST", staging, map[string]any{"domain": "copy2.example.com"}, nil); code != 409 {
		t.Fatalf("second staging copy = %d", code)
	}
	var actions []string
	var restore protocol.BackupRestore
	var userPassword string
	for range 5 {
		job := reply("")
		actions = append(actions, job.Action)
		switch job.Action {
		case protocol.ActionDBUserCreate:
			var u protocol.DBUserParams
			json.Unmarshal(job.Params, &u)
			userPassword = u.Password
			if u.Name != fmt.Sprintf("stg%d", live.Site.ID) || len(u.Databases) != 1 || u.Databases[0] != "shop_stg" {
				t.Fatalf("staging user %+v", u)
			}
		case protocol.ActionBackupRestore:
			json.Unmarshal(job.Params, &restore)
		}
	}
	if strings.Join(actions, " ") != "site.create db.create db.user.create backup.create backup.restore" {
		t.Fatalf("jobs = %v", actions)
	}
	if restore.Site == nil || restore.Site.Domain != "staging.example.com" || restore.KeepEnv ||
		len(restore.Databases) != 1 || restore.Databases[0] != (protocol.BackupDBTarget{Name: "shop", Into: "shop_stg"}) ||
		restore.Env == nil || restore.Env.Renames["shop"] != "shop_stg" || restore.Env.Password != userPassword || restore.Env.Password == "" {
		t.Fatalf("copy restore = %+v env %+v", restore, restore.Env)
	}
	eventually(t, func() bool {
		var s struct{ Status string }
		c.do("GET", fmt.Sprintf("/api/sites/%d", made.Site.ID), nil, &s)
		return s.Status == store.SiteActive
	})
	var history json.RawMessage
	c.do("GET", fmt.Sprintf("/api/servers/%d/jobs", sid), nil, &history)
	if strings.Contains(string(history), userPassword) {
		t.Fatal("the staging password is in the job history")
	}

	// Push: confirmation, and nothing to push.
	push := fmt.Sprintf("/api/sites/%d/push", made.Site.ID)
	if code := c.do("POST", push, map[string]any{"confirm": "staging.example.com", "files": true}, nil); code != 400 {
		t.Fatalf("wrong confirmation = %d", code)
	}
	if code := c.do("POST", push, map[string]any{"confirm": "example.com"}, nil); code != 400 {
		t.Fatalf("nothing chosen = %d", code)
	}
	if code := c.do("POST", fmt.Sprintf("/api/sites/%d/push", live.Site.ID), map[string]any{"confirm": "example.com", "files": true}, nil); code != 400 {
		t.Fatalf("push from a live site = %d", code)
	}
	// If live's backup fails, the push is never sent.
	eventually(t, func() bool {
		return c.do("POST", push, map[string]any{"confirm": "example.com", "files": true, "databases": []string{"shop_stg"}}, nil) == 202
	})
	if job := reply("mysqldump: exit status 2"); job.Action != protocol.ActionBackupCreate {
		t.Fatalf("first push job %+v", job)
	}
	reply("") // the staging backup
	var jobs []store.Job
	eventually(t, func() bool {
		c.do("GET", fmt.Sprintf("/api/servers/%d/jobs", sid), nil, &jobs)
		return jobs[0].Action == protocol.ActionBackupRestore && jobs[0].Status == store.JobFailed
	})
	if !strings.Contains(jobs[0].Error, "didn't succeed") {
		t.Fatalf("push after a failed backup: %+v", jobs[0])
	}
	var liveNow struct{ Status string }
	c.do("GET", fmt.Sprintf("/api/sites/%d", live.Site.ID), nil, &liveNow)
	if liveNow.Status != store.SiteActive {
		t.Fatalf("a push that never ran left live %s", liveNow.Status)
	}

	// A push that goes through.
	eventually(t, func() bool {
		return c.do("POST", push, map[string]any{"confirm": "example.com", "files": true, "databases": []string{"shop_stg"}}, nil) == 202
	})
	reply("")
	reply("")
	job := reply("")
	var p protocol.BackupRestore
	json.Unmarshal(job.Params, &p)
	if job.Action != protocol.ActionBackupRestore || p.Site == nil || p.Site.Domain != "example.com" || !p.KeepEnv || p.Env != nil ||
		len(p.Databases) != 1 || p.Databases[0] != (protocol.BackupDBTarget{Name: "shop_stg", Into: "shop"}) || len(p.RequiresBackups) != 2 {
		t.Fatalf("push = %+v", p)
	}
}
