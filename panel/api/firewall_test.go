package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

func TestFirewall(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	url := fmt.Sprintf("/api/servers/%d/firewall", created.Server.ID)
	if code := c.do("GET", url, nil, nil); code != 409 {
		t.Fatalf("unlinked = %d", code)
	}
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)

	state := protocol.FirewallStatus{Installed: true, Active: true, Incoming: "deny", Outgoing: "allow", SSHPorts: []int{22},
		Rules: []protocol.FirewallRule{protocol.ParseUFWRule("allow 22/tcp")}}
	answer := func(want string, reply protocol.JobResult) chan protocol.Job {
		got := make(chan protocol.Job, 1)
		go func() {
			id, job := agent.readJob(t)
			if job.Action != want {
				t.Errorf("agent got %s, want %s", job.Action, want)
			}
			got <- job
			agent.send(t, protocol.TypeJobResult, id, reply)
		}()
		return got
	}
	result, _ := json.Marshal(state)
	ok := protocol.JobResult{OK: true, Result: result}

	answer(protocol.ActionFirewallStatus, ok)
	var st protocol.FirewallStatus
	if code := c.do("GET", url, nil, &st); code != 200 || !st.Active || len(st.Rules) != 1 || st.Rules[0].Port != "22" {
		t.Fatalf("status = %d %+v", code, st)
	}

	// A change goes to the agent as validated and is recorded.
	got := answer(protocol.ActionFirewallChange, ok)
	change := map[string]any{"op": "add", "rule": map[string]any{"action": "allow", "direction": "in", "port": "443", "proto": "tcp", "from": "10.1.2.3/8", "comment": "web"}}
	if code := c.do("POST", url, change, &st); code != 200 {
		t.Fatalf("add = %d", code)
	}
	var sent protocol.FirewallChange
	json.Unmarshal((<-got).Params, &sent)
	if sent.Op != "add" || sent.Rule.From != "10.0.0.0/8" || sent.Rule.Port != "443" {
		t.Fatalf("sent %+v %+v", sent, sent.Rule)
	}

	// Bad changes never reach the agent.
	for _, bad := range []map[string]any{
		{"op": "reset"},
		{"op": "add", "rule": map[string]any{"action": "allow", "direction": "in", "port": "22;reboot", "proto": "tcp"}},
		{"op": "default", "policy": "drop"},
	} {
		if code := c.do("POST", url, bad, nil); code != 400 {
			t.Errorf("%v = %d", bad, code)
		}
	}

	// The agent's refusal (such as the SSH guard) reaches the user and the
	// history.
	answer(protocol.ActionFirewallChange, protocol.JobResult{Error: "this would close SSH (port 22): keep a rule that allows it"})
	var e struct{ Error string }
	if code := c.do("POST", url, map[string]any{"op": "delete", "raw": "allow 22/tcp"}, &e); code != 422 || !strings.Contains(e.Error, "close SSH") {
		t.Fatalf("guarded delete = %d %q", code, e.Error)
	}
	var history []store.Job
	c.do("GET", fmt.Sprintf("/api/servers/%d/jobs", created.Server.ID), nil, &history)
	if len(history) < 2 || history[0].Status != store.JobFailed || history[1].Status != store.JobSucceeded || history[1].Action != protocol.ActionFirewallChange {
		t.Fatalf("history %+v", history)
	}

	// Installing UFW is a queued job.
	var job store.Job
	if code := c.do("POST", url+"/install", nil, &job); code != 202 || job.Action != protocol.ActionFirewallInstall {
		t.Fatalf("install = %d %+v", code, job)
	}
	id, sentJob := agent.readJob(t)
	if sentJob.Action != protocol.ActionFirewallInstall {
		t.Fatalf("agent got %s", sentJob.Action)
	}
	agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: true})
}
