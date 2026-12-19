package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

func TestWorkers(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	var site siteResponse
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", created.Server.ID), map[string]any{"domain": "example.com", "php_version": "8.3"}, &site)
	jobID, _ := agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, jobID, protocol.JobResult{OK: true})
	workersURL := fmt.Sprintf("/api/sites/%d/workers", site.Site.ID)

	// answer replies to the agent's next job and hands it over.
	answer := func(reply protocol.JobResult) chan protocol.Job {
		got := make(chan protocol.Job, 1)
		go func() {
			id, job := agent.readJob(t)
			got <- job
			agent.send(t, protocol.TypeJobResult, id, reply)
		}()
		return got
	}
	synced := func(ch chan protocol.Job) protocol.WorkerSync {
		t.Helper()
		job := <-ch
		if job.Action != protocol.ActionWorkerSync {
			t.Fatalf("agent got %s, want worker.sync", job.Action)
		}
		var p protocol.WorkerSync
		json.Unmarshal(job.Params, &p)
		return p
	}
	ok := protocol.JobResult{OK: true}

	for name, bad := range map[string]map[string]any{
		"no name":    {"command": "true"},
		"no command": {"name": "Queue"},
		"two lines":  {"name": "Queue", "command": "a\nb"},
		"processes":  {"name": "Queue", "command": "true", "processes": 99},
		"folder":     {"name": "Queue", "command": "true", "directory": "../other"},
	} {
		if code := c.do("POST", workersURL, bad, nil); code != 400 {
			t.Errorf("%s = %d", name, code)
		}
	}

	got := answer(ok)
	var queue store.Worker
	if code := c.do("POST", workersURL, map[string]any{"name": " Queue ", "command": "php artisan queue:work", "processes": 2, "stop_wait": 60, "directory": "/current/"}, &queue); code != 201 {
		t.Fatalf("create = %d", code)
	}
	p := synced(got)
	if p.Site.SystemUser != "k_example_com" || len(p.Workers) != 1 || p.Workers[0] != (protocol.Worker{ID: queue.ID, Command: "php artisan queue:work", Directory: "current", Processes: 2, StopWait: 60}) {
		t.Fatalf("sync %+v", p)
	}
	if queue.Name != "Queue" || !queue.Enabled || queue.Directory != "current" {
		t.Fatalf("worker %+v", queue)
	}

	// A change the agent refuses isn't kept.
	got = answer(protocol.JobResult{Error: "Supervisor refused the change: ERROR"})
	if code := c.do("POST", workersURL, map[string]any{"name": "Bad", "command": "true"}, nil); code != 422 {
		t.Fatalf("refused create = %d", code)
	}
	synced(got)

	// The list has each worker's processes, matched by site user and id.
	status := mustJSON([]protocol.WorkerProcess{
		{SystemUser: "k_example_com", ID: queue.ID, Process: 0, State: "RUNNING", Info: "pid 1, uptime 0:00:10"},
		{SystemUser: "k_example_com", ID: queue.ID, Process: 1, State: "FATAL", Info: "Exited too quickly"},
		{SystemUser: "k_other", ID: queue.ID, Process: 0, State: "RUNNING"},
	})
	got = answer(protocol.JobResult{OK: true, Result: status})
	var list struct {
		Supervisor bool         `json:"supervisor"`
		Workers    []workerView `json:"workers"`
	}
	if code := c.do("GET", workersURL, nil, &list); code != 200 || len(list.Workers) != 1 || len(list.Workers[0].Status) != 2 || list.Workers[0].Status[1].State != "FATAL" {
		t.Fatalf("list = %d %+v", code, list)
	}
	if job := <-got; job.Action != protocol.ActionWorkerStatus {
		t.Fatalf("agent got %s", job.Action)
	}

	workerURL := fmt.Sprintf("/api/workers/%d", queue.ID)
	got = answer(ok)
	if code := c.do("POST", workerURL+"/restart", nil, nil); code != 204 {
		t.Fatalf("restart = %d", code)
	}
	var ref protocol.WorkerRef
	if job := <-got; job.Action != protocol.ActionWorkerRestart || json.Unmarshal(job.Params, &ref) != nil || ref.ID != queue.ID {
		t.Fatalf("restart job %+v", job)
	}

	got = answer(protocol.JobResult{OK: true, Result: mustJSON(protocol.WorkerLog{Text: "Processing jobs\n", Truncated: true})})
	var logOut protocol.WorkerLog
	if code := c.do("GET", workerURL+"/log?process=1", nil, &logOut); code != 200 || logOut.Text != "Processing jobs\n" || !logOut.Truncated {
		t.Fatalf("log = %d %+v", code, logOut)
	}
	if job := <-got; json.Unmarshal(job.Params, &ref) != nil || ref.Process != 1 {
		t.Fatalf("log job %+v", job)
	}
	if code := c.do("GET", workerURL+"/log?process=2", nil, nil); code != 400 {
		t.Fatalf("log of a missing process = %d", code)
	}

	// Stopping leaves the worker out of the file; starting puts it back.
	update := map[string]any{"name": "Queue", "command": "php artisan queue:work --tries=3", "processes": 1, "enabled": false}
	got = answer(ok)
	if code := c.do("PUT", workerURL, update, &queue); code != 200 || queue.Enabled {
		t.Fatalf("stop = %d %+v", code, queue)
	}
	if p := synced(got); len(p.Workers) != 0 {
		t.Fatalf("sync after stopping %+v", p)
	}
	if code := c.do("POST", workerURL+"/restart", nil, nil); code != 409 {
		t.Fatalf("restart of a stopped worker = %d", code)
	}
	// Editing a stopped worker doesn't touch the server.
	if code := c.do("PUT", workerURL, update, nil); code != 200 {
		t.Fatalf("edit while stopped = %d", code)
	}
	update["enabled"] = true
	got = answer(ok)
	if code := c.do("PUT", workerURL, update, &queue); code != 200 || !queue.Enabled {
		t.Fatalf("start = %d", code)
	}
	if p := synced(got); len(p.Workers) != 1 || p.Workers[0].Command != "php artisan queue:work --tries=3" || p.Workers[0].StopWait != 10 {
		t.Fatalf("sync after starting %+v", p)
	}

	got = answer(ok)
	if code := c.do("DELETE", workerURL, nil, nil); code != 204 {
		t.Fatalf("delete = %d", code)
	}
	if p := synced(got); len(p.Workers) != 0 {
		t.Fatalf("sync after deleting %+v", p)
	}
	if code := c.do("GET", workerURL+"/log", nil, nil); code != 404 {
		t.Fatalf("deleted worker = %d", code)
	}

	// The history has the changes by name, never the command.
	var view struct {
		Jobs []store.Job `json:"jobs"`
	}
	c.do("GET", fmt.Sprintf("/api/sites/%d", site.Site.ID), nil, &view)
	changes := 0
	for _, j := range view.Jobs {
		if strings.HasPrefix(j.Action, "worker.") {
			changes++
			if strings.Contains(string(j.Params), "artisan") {
				t.Errorf("command in history: %s", j.Params)
			}
		}
	}
	if changes != 6 {
		t.Errorf("%d worker changes recorded, want 6", changes)
	}
}

func TestAppProcess(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	sites := fmt.Sprintf("/api/servers/%d/sites", created.Server.ID)
	var app, php siteResponse
	c.do("POST", sites, map[string]any{"domain": "app.example.com", "type": "node"}, &app)
	c.do("POST", sites, map[string]any{"domain": "example.com", "php_version": "8.3"}, &php)
	for range 2 {
		jobID, _ := agent.readJob(t)
		agent.send(t, protocol.TypeJobResult, jobID, protocol.JobResult{OK: true})
	}
	workersURL := fmt.Sprintf("/api/sites/%d/workers", app.Site.ID)
	// synced answers the agent's next job, a worker.sync, and returns it.
	synced := func(do func()) protocol.WorkerSync {
		t.Helper()
		got := make(chan protocol.Job, 1)
		go func() {
			id, job := agent.readJob(t)
			got <- job
			agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: true})
		}()
		do()
		job := <-got
		var p protocol.WorkerSync
		if job.Action != protocol.ActionWorkerSync || json.Unmarshal(job.Params, &p) != nil {
			t.Fatalf("agent got %+v", job)
		}
		return p
	}

	for name, bad := range map[string]map[string]any{
		"unknown kind":  {"kind": "daemon", "name": "x", "command": "true"},
		"two processes": {"kind": "app", "command": "npm start", "processes": 2},
		"no command":    {"kind": "app"},
	} {
		if code := c.do("POST", workersURL, bad, nil); code != 400 {
			t.Errorf("%s = %d", name, code)
		}
	}
	if code := c.do("POST", fmt.Sprintf("/api/sites/%d/workers", php.Site.ID), map[string]any{"kind": "app", "command": "npm start"}, nil); code != 400 {
		t.Fatalf("app process on a PHP site = %d", code)
	}

	// The app process needs no name, and is marked for the agent.
	var proc store.Worker
	p := synced(func() {
		if code := c.do("POST", workersURL, map[string]any{"kind": "app", "command": "npm start"}, &proc); code != 201 {
			t.Fatalf("create = %d", code)
		}
	})
	if proc.Kind != store.WorkerApp || proc.Name != "App" || proc.Processes != 1 ||
		len(p.Workers) != 1 || !p.Workers[0].App || p.Site.Port != protocol.AppPortMin || p.Site.Type != protocol.SiteNode {
		t.Fatalf("app %+v, sync %+v", proc, p)
	}
	if code := c.do("POST", workersURL, map[string]any{"kind": "app", "command": "node server.js"}, nil); code != 409 {
		t.Fatalf("second app process = %d", code)
	}
	// Other workers sit beside it, unmarked.
	var queue store.Worker
	p = synced(func() {
		c.do("POST", workersURL, map[string]any{"name": "Queue", "command": "node queue.js", "processes": 2}, &queue)
	})
	if queue.Kind != store.WorkerPlain || len(p.Workers) != 2 || !p.Workers[0].App || p.Workers[1].App {
		t.Fatalf("worker %+v, sync %+v", queue, p)
	}
	procURL := fmt.Sprintf("/api/workers/%d", proc.ID)
	if code := c.do("PUT", procURL, map[string]any{"command": "npm start", "processes": 2}, nil); code != 400 {
		t.Fatalf("two processes on update = %d", code)
	}
	// An edit can't turn it into a plain worker.
	p = synced(func() {
		if code := c.do("PUT", procURL, map[string]any{"kind": "worker", "name": "Web", "command": "node server.js"}, &proc); code != 200 {
			t.Fatalf("update = %d", code)
		}
	})
	if proc.Kind != store.WorkerApp || proc.Name != "Web" || !p.Workers[0].App || p.Workers[0].Command != "node server.js" {
		t.Fatalf("app %+v, sync %+v", proc, p)
	}

	// A deploy restarts the app, unless it is stopped.
	siteURL := fmt.Sprintf("/api/sites/%d", app.Site.ID)
	var v siteView
	if code := c.do("PUT", siteURL+"/repository", map[string]any{"repo_url": "https://github.com/acme/app", "branch": "main"}, &v); code != 200 {
		t.Fatalf("repository = %d", code)
	}
	if !strings.Contains(v.DeployScript, "npm ci") || !v.DefaultDeployScript {
		t.Fatalf("deploy script = %q", v.DeployScript)
	}
	deploy := func() protocol.Deploy {
		t.Helper()
		if code := c.do("POST", siteURL+"/deploy", nil, nil); code != 202 {
			t.Fatalf("deploy = %d", code)
		}
		id, job := agent.readJob(t)
		var d protocol.Deploy
		if job.Action != protocol.ActionSiteDeploy || json.Unmarshal(job.Params, &d) != nil {
			t.Fatalf("agent got %+v", job)
		}
		agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: true})
		return d
	}
	if d := deploy(); d.RestartWorker != proc.ID {
		t.Fatalf("deploy restarts %d, want %d", d.RestartWorker, proc.ID)
	}
	synced(func() {
		c.do("PUT", procURL, map[string]any{"name": "Web", "command": "node server.js", "enabled": false}, nil)
	})
	if d := deploy(); d.RestartWorker != 0 {
		t.Fatalf("deploy restarts a stopped app: %d", d.RestartWorker)
	}
}
