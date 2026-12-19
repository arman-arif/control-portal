package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

const (
	apiTestKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBMPwaVSICZ6JktyYND38mZ3ZvzpGlccMFjtxP4ZYcPo dev@laptop"
	apiTestFP  = "SHA256:QDlOBXxTbGlCAwKsO0FyB6FF+KAEANYinFOd6T0H5Io"
)

func TestServerUsers(t *testing.T) {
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
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", serverID), map[string]any{"domain": "example.com", "php_version": "8.3"}, nil)
	id, _ := agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: true})

	users := protocol.UsersList{Users: []protocol.ServerUser{
		{Name: "root", UID: 0, Sudo: true, Keys: []protocol.SSHKey{}},
		{Name: "k_example_com", UID: 1001, Keys: []protocol.SSHKey{}},
		{Name: "alice", UID: 1000, Keys: []protocol.SSHKey{}},
		{Name: "deploy", UID: 1002, Keys: []protocol.SSHKey{}},
	}}
	listResult, _ := json.Marshal(users)
	ok := protocol.JobResult{OK: true, Result: listResult}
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
	base := fmt.Sprintf("/api/servers/%d/system-users", serverID)
	byName := func(v usersView) map[string]serverUserView {
		out := map[string]serverUserView{}
		for _, u := range v.Users {
			out[u.Name] = u
		}
		return out
	}

	// Only the site's user can be managed without root tools.
	answer(protocol.ActionUsersList, ok)
	var v usersView
	if code := c.do("GET", base, nil, &v); code != 200 {
		t.Fatalf("list = %d", code)
	}
	u := byName(v)
	if !u["k_example_com"].Manageable || u["k_example_com"].Site != "example.com" || u["root"].Manageable || u["alice"].Manageable || u["deploy"].Keel {
		t.Fatalf("list %+v", u)
	}

	// A site user's key goes in with a login shell.
	got := answer(protocol.ActionSSHKeyAdd, ok)
	if code := c.do("POST", base+"/k_example_com/keys", map[string]string{"key": apiTestKey}, nil); code != 200 {
		t.Fatalf("add site key = %d", code)
	}
	var add protocol.SSHKeyAdd
	json.Unmarshal((<-got).Params, &add)
	if add.User != "k_example_com" || !add.LoginShell || add.Key != apiTestKey {
		t.Fatalf("add params %+v", add)
	}
	for path, want := range map[string]int{
		base + "/root/keys":          403,
		base + "/alice/keys":         403,
		base + "/..%2Fetc/keys":      400,
		base + "/k_example_com/keys": 400, // a bad key, below
	} {
		key := apiTestKey
		if want == 400 && strings.HasSuffix(path, "k_example_com/keys") {
			key = "ssh-ed25519 AAAA"
		}
		if code := c.do("POST", path, map[string]string{"key": key}, nil); code != want {
			t.Errorf("POST %s = %d, want %d", path, code, want)
		}
	}
	for _, path := range []string{base, base + "/deploy", base + "/deploy/sudo"} {
		method := map[string]string{base: "POST", base + "/deploy": "DELETE", base + "/deploy/sudo": "PUT"}[path]
		if code := c.do(method, path, map[string]any{"name": "deploy", "sudo": true}, nil); code != 403 {
			t.Errorf("%s %s without root tools = %d", method, path, code)
		}
	}

	// With root tools on, Keel can create users, and only delete those.
	c.do("PUT", fmt.Sprintf("/api/servers/%d/root-tools", serverID), map[string]any{"enabled": true, "confirm": "Web 1"}, nil)
	got = answer(protocol.ActionUserCreate, ok)
	if code := c.do("POST", base, map[string]any{"name": "deploy", "sudo": true}, &v); code != 200 || !byName(v)["deploy"].Keel || !byName(v)["root"].Manageable {
		t.Fatalf("create = %d %+v", code, v)
	}
	var create protocol.UserCreate
	json.Unmarshal((<-got).Params, &create)
	if create.Name != "deploy" || !create.Sudo {
		t.Fatalf("create params %+v", create)
	}
	if code := c.do("POST", base, map[string]any{"name": "deploy"}, nil); code != 409 {
		t.Fatalf("create twice = %d", code)
	}
	if code := c.do("POST", base, map[string]any{"name": "k_mine"}, nil); code != 400 {
		t.Fatalf("create k_ user = %d", code)
	}
	// A create the agent refuses leaves nothing to delete.
	answer(protocol.ActionUserCreate, protocol.JobResult{Error: "a user bob already exists"})
	if code := c.do("POST", base, map[string]any{"name": "bob"}, nil); code != 422 {
		t.Fatalf("refused create = %d", code)
	}
	if code := c.do("DELETE", base+"/bob", nil, nil); code != 403 {
		t.Fatalf("delete of a user Keel didn't make = %d", code)
	}
	if code := c.do("DELETE", base+"/alice", nil, nil); code != 403 {
		t.Fatalf("delete alice = %d", code)
	}
	got = answer(protocol.ActionUserSudo, ok)
	if code := c.do("PUT", base+"/deploy/sudo", map[string]bool{"sudo": false}, nil); code != 200 {
		t.Fatalf("sudo off = %d", code)
	}
	<-got

	// Root's keys need root tools, and no shell changes for anyone but site
	// users.
	got = answer(protocol.ActionSSHKeyRemove, ok)
	if code := c.do("DELETE", base+"/root/keys?fingerprint="+url.QueryEscape(apiTestFP), nil, nil); code != 200 {
		t.Fatalf("remove root key = %d", code)
	}
	var rm protocol.SSHKeyRemove
	json.Unmarshal((<-got).Params, &rm)
	if rm.User != "root" || rm.Fingerprint != apiTestFP || rm.NoLoginShell {
		t.Fatalf("remove params %+v", rm)
	}
	if code := c.do("DELETE", base+"/root/keys?fingerprint=nope", nil, nil); code != 400 {
		t.Fatalf("bad fingerprint = %d", code)
	}

	got = answer(protocol.ActionUserDelete, ok)
	if code := c.do("DELETE", base+"/deploy", nil, nil); code != 200 {
		t.Fatalf("delete deploy = %d", code)
	}
	<-got
	if code := c.do("PUT", base+"/deploy/sudo", map[string]bool{"sudo": true}, nil); code != 403 {
		t.Fatalf("sudo after delete = %d", code)
	}

	// The history names keys by fingerprint.
	var history []store.Job
	c.do("GET", fmt.Sprintf("/api/servers/%d/jobs", serverID), nil, &history)
	found := false
	for _, j := range history {
		if j.Action == protocol.ActionSSHKeyAdd {
			found = true
			if p := string(j.Params); !strings.Contains(p, apiTestFP) || strings.Contains(p, "AAAAC3") {
				t.Errorf("history params %s", p)
			}
		}
	}
	if !found {
		t.Error("key add not in history")
	}
}
