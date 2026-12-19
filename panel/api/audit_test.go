package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
)

type auditList struct {
	Entries []store.AuditEntry `json:"entries"`
	Actors  []store.AuditEntry `json:"actors"`
	More    bool               `json:"more"`
}

func TestAuditLog(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server serverView `json:"server"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	id := created.Server.ID
	c.do("GET", "/api/servers", nil, nil)                                             // reads aren't recorded
	c.do("GET", fmt.Sprintf("/api/sites/%d/env", 999), nil, nil)                      // but this one is
	c.do("GET", fmt.Sprintf("/api/servers/%d/files?site_id=7&path=/x", id), nil, nil) // a plain listing isn't
	c.do("POST", fmt.Sprintf("/api/servers/%d/install-command", id), nil, nil)

	// A request the CSRF guard refuses never reaches a handler.
	req, _ := http.NewRequest("DELETE", srv.URL+fmt.Sprintf("/api/servers/%d", id), nil)
	if resp, err := c.http.Do(req); err != nil || resp.StatusCode != 403 {
		t.Fatalf("no header: %v %v", resp, err)
	}

	// Logins: a wrong password for a known email is recorded, an unknown
	// email isn't (there is no account to show it to).
	other := newClient(t, srv.URL)
	other.do("POST", "/api/auth/login", credentials{"owner@example.com", "not-the-password"}, nil)
	other.do("POST", "/api/auth/login", credentials{"nobody@example.com", "whatever-it-is"}, nil)
	other.do("POST", "/api/auth/login", credentials{"owner@example.com", "password123"}, nil)
	other.do("POST", "/api/auth/logout", nil, nil)

	var list auditList
	if code := c.do("GET", "/api/audit", nil, &list); code != 200 {
		t.Fatalf("audit = %d", code)
	}
	var got []string
	for i := len(list.Entries) - 1; i >= 0; i-- {
		e := list.Entries[i]
		got = append(got, fmt.Sprintf("%s %d %v", e.Action, e.Status, e.Target))
		if e.ActorEmail != "owner@example.com" || e.IP == "" || e.UserAgent == "" {
			t.Errorf("entry %+v", e)
		}
	}
	want := []string{
		"auth.signup 201 map[]",
		"POST /api/servers 201 map[]",
		"GET /api/sites/{id}/env 404 map[id:999]",
		fmt.Sprintf("POST /api/servers/{id}/install-command 200 map[id:%d]", id),
		"auth.login_failed 401 map[]",
		"auth.login 200 map[]",
		"auth.logout 204 map[]",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(list.Actors) != 1 || list.Actors[0].ActorEmail != "owner@example.com" {
		t.Fatalf("actors %+v", list.Actors)
	}
	// Paging back from an entry.
	var page auditList
	c.do("GET", fmt.Sprintf("/api/audit?before=%d", list.Entries[1].ID), nil, &page)
	if len(page.Entries) != len(list.Entries)-2 || page.Entries[0].ID != list.Entries[2].ID {
		t.Fatalf("page %+v", page.Entries)
	}
	// Only logged in people read it.
	if code := newClient(t, srv.URL).do("GET", "/api/audit", nil, nil); code != 401 {
		t.Fatalf("anonymous = %d", code)
	}
}
