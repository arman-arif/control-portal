package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

func TestCronJobs(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	serverID := created.Server.ID
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	var site siteResponse
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", serverID), map[string]any{"domain": "example.com", "php_version": "8.3"}, &site)
	jobID, _ := agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, jobID, protocol.JobResult{OK: true})
	siteID := site.Site.ID

	cronURL := fmt.Sprintf("/api/servers/%d/cron", serverID)
	rootURL := fmt.Sprintf("/api/servers/%d/root-tools", serverID)

	// answer replies to the next cron.sync and hands over its params.
	answer := func(reply protocol.JobResult) chan protocol.CronSync {
		got := make(chan protocol.CronSync, 1)
		go func() {
			id, job := agent.readJob(t)
			var p protocol.CronSync
			json.Unmarshal(job.Params, &p)
			if job.Action != protocol.ActionCronSync {
				t.Errorf("agent got %s, want cron.sync", job.Action)
			}
			got <- p
			agent.send(t, protocol.TypeJobResult, id, reply)
		}()
		return got
	}
	ok := protocol.JobResult{OK: true}
	list := func() (out struct {
		RootTools bool            `json:"root_tools"`
		Jobs      []store.CronJob `json:"jobs"`
	}) {
		t.Helper()
		if code := c.do("GET", cronURL, nil, &out); code != 200 {
			t.Fatalf("list = %d", code)
		}
		return out
	}

	// A site job is written to the site user's file.
	got := answer(ok)
	var job store.CronJob
	if code := c.do("POST", cronURL, map[string]any{"site_id": siteID, "schedule": "*  * * * *", "command": "php artisan schedule:run", "description": "Laravel"}, &job); code != 201 {
		t.Fatalf("create = %d", code)
	}
	p := <-got
	if p.Site == nil || p.Site.SystemUser != "k_example_com" || len(p.Entries) != 1 || p.Entries[0].Schedule != "* * * * *" || p.Entries[0].ID != job.ID {
		t.Fatalf("sync params %+v", p)
	}
	if job.Domain != "example.com" || !job.Enabled || job.Schedule != "* * * * *" {
		t.Fatalf("job %+v", job)
	}

	// Bad input is refused before the agent hears of it.
	for _, in := range []map[string]any{
		{"site_id": siteID, "schedule": "* * *", "command": "true"},
		{"site_id": siteID, "schedule": "@daily", "command": "a\nb"},
		{"site_id": siteID + 1000, "schedule": "@daily", "command": "true"},
	} {
		if code := c.do("POST", cronURL, in, nil); code != 400 {
			t.Errorf("%v = %d, want 400", in, code)
		}
	}

	// A refused sync leaves no row behind, and the history shows the failure.
	got = answer(protocol.JobResult{Error: "disk full"})
	if code := c.do("POST", cronURL, map[string]any{"site_id": siteID, "schedule": "@daily", "command": "true"}, nil); code != 422 {
		t.Fatalf("refused create = %d", code)
	}
	if p := <-got; len(p.Entries) != 2 {
		t.Fatalf("refused sync had %d entries", len(p.Entries))
	}
	if n := len(list().Jobs); n != 1 {
		t.Fatalf("%d jobs after a refused create", n)
	}
	var history []store.Job
	c.do("GET", fmt.Sprintf("/api/servers/%d/jobs", serverID), nil, &history)
	if len(history) == 0 || history[0].Action != protocol.ActionCronSync || history[0].Status != store.JobFailed || history[0].Error != "disk full" {
		t.Fatalf("history %+v", history[0])
	}

	// An agent that predates cron gets a clear message.
	got = answer(protocol.JobResult{Error: "unsupported action cron.sync"})
	var e struct{ Error string }
	if code := c.do("POST", cronURL, map[string]any{"site_id": siteID, "schedule": "@daily", "command": "true"}, &e); code != 422 || !strings.Contains(e.Error, "update the agent") {
		t.Fatalf("old agent = %d %q", code, e.Error)
	}
	<-got

	// A disabled job needs no sync.
	var disabled store.CronJob
	if code := c.do("POST", cronURL, map[string]any{"site_id": siteID, "schedule": "@weekly", "command": "true", "enabled": false}, &disabled); code != 201 || disabled.Enabled {
		t.Fatalf("disabled create = %d %+v", code, disabled)
	}

	// Root jobs need root tools, which need the server's name typed.
	if code := c.do("POST", cronURL, map[string]any{"schedule": "@daily", "command": "apt-get clean"}, nil); code != 403 {
		t.Fatalf("root job without root tools = %d", code)
	}
	if code := c.do("PUT", rootURL, map[string]any{"enabled": true, "confirm": "web 1"}, nil); code != 400 {
		t.Fatalf("root tools with the wrong name = %d", code)
	}
	var sv serverView
	if code := c.do("PUT", rootURL, map[string]any{"enabled": true, "confirm": "Web 1"}, &sv); code != 200 || !sv.RootTools {
		t.Fatalf("root tools on = %d %+v", code, sv)
	}
	got = answer(ok)
	var rootJob store.CronJob
	if code := c.do("POST", cronURL, map[string]any{"schedule": "0 3 * * *", "command": "apt-get clean"}, &rootJob); code != 201 || rootJob.SiteID != nil {
		t.Fatalf("root job = %d %+v", code, rootJob)
	}
	if p := <-got; p.Site != nil || len(p.Entries) != 1 || p.Entries[0].Command != "apt-get clean" {
		t.Fatalf("root sync %+v", p)
	}

	// Turning root tools off removes root's file; the job stays, paused.
	got = answer(ok)
	if code := c.do("PUT", rootURL, map[string]any{"enabled": false}, &sv); code != 200 || sv.RootTools {
		t.Fatalf("root tools off = %d", code)
	}
	if p := <-got; p.Site != nil || len(p.Entries) != 0 {
		t.Fatalf("root off sync %+v", p)
	}
	if l := list(); l.RootTools || len(l.Jobs) != 3 {
		t.Fatalf("after root off: %+v", l)
	}
	// Editing the paused root job writes nothing, and it can't be run.
	if code := c.do("PUT", fmt.Sprintf("/api/cron/%d", rootJob.ID), map[string]any{"schedule": "0 4 * * *", "command": "apt-get clean"}, nil); code != 200 {
		t.Fatalf("edit paused root job = %d", code)
	}
	if code := c.do("POST", fmt.Sprintf("/api/cron/%d/run", rootJob.ID), nil, nil); code != 403 {
		t.Fatalf("run root job without root tools = %d", code)
	}

	// Disabling the site job empties the site's file (the next message the
	// agent sees, so the root edit above sent nothing).
	got = answer(ok)
	if code := c.do("PUT", fmt.Sprintf("/api/cron/%d", job.ID), map[string]any{"schedule": "* * * * *", "command": "php artisan schedule:run", "enabled": false}, &job); code != 200 || job.Enabled {
		t.Fatalf("disable = %d %+v", code, job)
	}
	if p := <-got; p.Site == nil || len(p.Entries) != 0 {
		t.Fatalf("disable sync %+v", p)
	}

	// Run now queues the command for the agent.
	var queued store.Job
	if code := c.do("POST", fmt.Sprintf("/api/cron/%d/run", job.ID), nil, &queued); code != 202 || queued.Action != protocol.ActionCronRun {
		t.Fatalf("run = %d %+v", code, queued)
	}
	id, runJob := agent.readJob(t)
	var run protocol.CronRun
	json.Unmarshal(runJob.Params, &run)
	if runJob.Action != protocol.ActionCronRun || run.Command != "php artisan schedule:run" || run.Site == nil || run.Site.SystemUser != "k_example_com" {
		t.Fatalf("run job %s %+v", runJob.Action, run)
	}
	agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: false, Error: "exit status 1"})
	eventually(t, func() bool {
		var s siteView
		c.do("GET", fmt.Sprintf("/api/sites/%d", siteID), nil, &s)
		var j jobView
		c.do("GET", fmt.Sprintf("/api/jobs/%d", queued.ID), nil, &j)
		// A failed run doesn't mark the site failed.
		return j.Status == store.JobFailed && s.Status == store.SiteActive
	})

	// Deleting a disabled job writes nothing; the server going away
	// doesn't matter for it.
	if code := c.do("DELETE", fmt.Sprintf("/api/cron/%d", disabled.ID), nil, nil); code != 204 {
		t.Fatalf("delete disabled = %d", code)
	}
	// Changes that need the server fail while it is offline.
	agent.conn.CloseNow()
	eventually(t, func() bool {
		var s serverView
		c.do("GET", fmt.Sprintf("/api/servers/%d", serverID), nil, &s)
		return !s.Online
	})
	if code := c.do("POST", cronURL, map[string]any{"site_id": siteID, "schedule": "@daily", "command": "true"}, nil); code != 409 {
		t.Fatalf("create while offline = %d", code)
	}
	if n := len(list().Jobs); n != 2 {
		t.Fatalf("%d jobs, want 2", n)
	}

	// Without a session nothing is reachable.
	anon := newClient(t, srv.URL)
	if code := anon.do("GET", cronURL, nil, nil); code != 401 {
		t.Fatalf("anonymous list = %d", code)
	}
	if code := anon.do("DELETE", fmt.Sprintf("/api/cron/%d", job.ID), nil, nil); code != 401 {
		t.Fatalf("anonymous delete = %d", code)
	}
}
