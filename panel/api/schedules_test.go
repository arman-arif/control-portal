package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

func TestBackupSchedules(t *testing.T) {
	srv, a := newTestAPI(t)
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
	var site siteResponse
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", sid), map[string]any{"domain": "example.com", "php_version": "8.3"}, &site)
	envID, _ := agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{OK: true})
	schedule := fmt.Sprintf("/api/sites/%d/backup-schedule", site.Site.ID)
	siteBackups := fmt.Sprintf("/api/sites/%d/backups", site.Site.ID)

	var v scheduleView
	if c.do("GET", schedule, nil, &v); v.Schedule != nil {
		t.Fatalf("new site has a schedule: %+v", v)
	}
	for _, bad := range []map[string]any{
		{"frequency": "hourly", "hour": 3, "keep": 7}, {"frequency": "daily", "hour": 24, "keep": 7},
		{"frequency": "daily", "hour": 3, "keep": 0}, {"frequency": "daily", "hour": 3, "keep": 7, "destination_id": 99},
	} {
		if code := c.do("PUT", schedule, bad, nil); code != 400 {
			t.Errorf("%v = %d", bad, code)
		}
	}
	hour := (time.Now().UTC().Hour() + 1) % 24
	if code := c.do("PUT", schedule, map[string]any{"frequency": "daily", "hour": hour, "keep": 2}, &v); code != 200 || v.Schedule == nil || v.NextRun == nil {
		t.Fatalf("set = %d %+v", code, v)
	}
	if v.NextRun.Hour() != hour || !v.NextRun.After(time.Now()) || v.NextRun.After(time.Now().Add(time.Hour)) {
		t.Fatalf("next run %s for hour %d", v.NextRun, hour)
	}
	// Times below count from half an hour after the first slot, not from
	// the clock, so a run a minute later never crosses into the next slot.
	base := v.NextRun.Add(30 * time.Minute)

	// Run the scheduler as if days had passed. A made-by-hand backup first:
	// retention never touches it.
	eventually(t, func() bool { return c.do("POST", siteBackups, nil, nil) == 202 })
	manifest, _ := json.Marshal(protocol.BackupManifest{Format: protocol.BackupFormat, Kind: "site", Site: "example.com", Databases: []string{},
		Files: []protocol.BackupFile{{Name: "files.tar.gz", Size: 10, SHA256: "aa"}}})
	finish := func() protocol.Job {
		t.Helper()
		envID, job := agent.readJob(t)
		res := protocol.JobResult{OK: true}
		if job.Action == protocol.ActionBackupCreate {
			res.Result = manifest
		}
		agent.send(t, protocol.TypeJobResult, envID, res)
		return job
	}
	finish()
	var view siteBackupsView
	eventually(t, func() bool {
		c.do("GET", siteBackups, nil, &view)
		return len(view.Backups) == 1 && view.Backups[0].Status == store.BackupReady
	})
	ctx := context.Background()
	day := 24 * time.Hour
	for i := 1; i <= 3; i++ {
		now := base.Add(time.Duration(i-1) * day)
		a.runSchedules(ctx, now)
		a.runSchedules(ctx, now.Add(time.Minute)) // the same slot doesn't run twice
		job := finish()
		var p protocol.Backup
		json.Unmarshal(job.Params, &p)
		if job.Action != protocol.ActionBackupCreate || p.Site == nil || p.Storage != nil {
			t.Fatalf("day %d: %+v", i, job)
		}
		eventually(t, func() bool {
			c.do("GET", siteBackups, nil, &view)
			return view.Backups[0].Status == store.BackupReady && view.Backups[0].Scheduled
		})
	}
	// Keep 2: the third scheduled backup deleted the first one.
	job := finish()
	if job.Action != protocol.ActionBackupDelete {
		t.Fatalf("expected the oldest scheduled backup to be deleted, got %+v", job)
	}
	eventually(t, func() bool {
		c.do("GET", siteBackups, nil, &view)
		return len(view.Backups) == 3
	})
	scheduled, manual := 0, 0
	for _, b := range view.Backups {
		if b.Scheduled {
			scheduled++
		} else {
			manual++
		}
	}
	if scheduled != 2 || manual != 1 {
		t.Fatalf("kept %d scheduled and %d manual", scheduled, manual)
	}
	c.do("GET", schedule, nil, &v)
	if v.LastResult != "backed up" || v.LastRunAt == nil {
		t.Fatalf("schedule after runs: %+v", v.Schedule)
	}

	// An offline server is skipped, with the reason.
	agent.conn.CloseNow()
	eventually(t, func() bool { return !a.hub.Online(sid) })
	a.runSchedules(ctx, base.Add(3*day))
	c.do("GET", schedule, nil, &v)
	if v.LastResult != "skipped: the server was offline" {
		t.Fatalf("offline: %q", v.LastResult)
	}

	// Off removes the schedule.
	var off scheduleView
	if code := c.do("PUT", schedule, map[string]any{"frequency": "off"}, &off); code != 200 || off.Schedule != nil {
		t.Fatalf("off = %d %+v", code, off)
	}
	var after scheduleView
	if c.do("GET", schedule, nil, &after); after.Schedule != nil {
		t.Fatalf("schedule after off: %+v", after.Schedule)
	}
}
