package api

import (
	"context"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arman-arif/control-portal/panel/mail"
	"github.com/arman-arif/control-portal/panel/store"
)

func TestRouteCapsMatchRoutes(t *testing.T) {
	mux := (&API{}).routes()
	wildcard := regexp.MustCompile(`\{[^}]+\}`)
	for pattern := range routeCaps {
		method, path, _ := strings.Cut(pattern, " ")
		req := httptest.NewRequest(method, wildcard.ReplaceAllString(path, "1"), nil)
		if _, got := mux.Handler(req); got != pattern {
			t.Errorf("%s matches %q", pattern, got)
		}
	}
}

func TestTeams(t *testing.T) {
	var mu sync.Mutex
	var sent []mail.Message
	srv, _ := newTestAPI(t, func(cfg *Config) {
		cfg.SendMail = func(_ context.Context, _ mail.Server, m mail.Message) error {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, m)
			return nil
		}
	})
	owner := newClient(t, srv.URL)
	var me struct {
		ID        int64  `json:"id"`
		AccountID int64  `json:"account_id"`
		Role      string `json:"role"`
		Team      string `json:"team"`
	}
	owner.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	owner.do("GET", "/api/auth/me", nil, &me)
	if me.Role != "owner" || me.AccountID != me.ID || me.Team != "" {
		t.Fatalf("owner me %+v", me)
	}
	ownerID := me.ID
	var created struct {
		Server struct {
			ID int64 `json:"id"`
		} `json:"server"`
	}
	if code := owner.do("POST", "/api/servers", map[string]string{"name": "web-1"}, &created); code != 201 {
		t.Fatalf("server = %d", code)
	}
	sv := created.Server
	server := "/api/servers/" + strconv.FormatInt(sv.ID, 10)

	type inviteRes struct {
		Link    string `json:"link"`
		Emailed bool   `json:"emailed"`
		Invite  struct {
			ID int64 `json:"id"`
		} `json:"invite"`
	}
	invite := func(email, role string) inviteRes {
		t.Helper()
		var res inviteRes
		if code := owner.do("POST", "/api/team/invites", map[string]string{"email": email, "role": role}, &res); code != 201 {
			t.Fatalf("invite %s = %d", email, code)
		}
		return res
	}
	if code := owner.do("POST", "/api/team/invites", map[string]string{"email": "owner@example.com", "role": "admin"}, nil); code != 409 {
		t.Fatalf("inviting an existing login = %d", code)
	}
	if code := owner.do("POST", "/api/team/invites", map[string]string{"email": "x@example.com", "role": "owner"}, nil); code != 400 {
		t.Fatalf("inviting as owner = %d", code)
	}
	// Without email settings the link is only shown.
	first := invite("viewer@example.com", "admin")
	if first.Emailed || !strings.HasPrefix(first.Link, "http://panel.test/invite/") {
		t.Fatalf("invite %+v", first)
	}
	if code := owner.do("PUT", "/api/smtp", map[string]any{"host": "smtp.example.com", "port": 25, "tls_mode": "none", "from": "keel@example.com"}, nil); code != 200 {
		t.Fatalf("smtp = %d", code)
	}
	// Inviting again replaces the first invite (and its link), here with another role.
	viewerInv := invite("viewer@example.com", "viewer")
	if !viewerInv.Emailed || len(sent) != 1 || sent[0].To != "viewer@example.com" || !strings.Contains(sent[0].Body, viewerInv.Link) {
		t.Fatalf("emailed invite %+v %+v", viewerInv, sent)
	}
	devInv := invite("dev@example.com", "developer")
	adminInv := invite("admin@example.com", "admin")

	token := func(link string) string { return link[strings.LastIndex(link, "/")+1:] }
	var shown struct {
		Email string `json:"email"`
		Role  string `json:"role"`
		Team  string `json:"team"`
	}
	if code := newClient(t, srv.URL).do("GET", "/api/invites?token="+token(viewerInv.Link), nil, &shown); code != 200 ||
		shown.Email != "viewer@example.com" || shown.Role != "viewer" || shown.Team != "owner@example.com" {
		t.Fatalf("invite shown = %d %+v", code, shown)
	}
	if code := newClient(t, srv.URL).do("GET", "/api/invites?token="+token(first.Link), nil, nil); code != 404 {
		t.Fatalf("replaced invite = %d", code)
	}
	join := func(link string) *client {
		t.Helper()
		c := newClient(t, srv.URL)
		if code := c.do("POST", "/api/invites/accept", map[string]string{"token": token(link), "password": strings.Repeat("x", 5)}, nil); code != 400 {
			t.Fatalf("short password = %d", code)
		}
		if code := c.do("POST", "/api/invites/accept", map[string]string{"token": token(link), "password": "password123"}, nil); code != 200 {
			t.Fatalf("accept = %d", code)
		}
		return c
	}
	viewer, dev, admin := join(viewerInv.Link), join(devInv.Link), join(adminInv.Link)
	if code := newClient(t, srv.URL).do("POST", "/api/invites/accept", map[string]string{"token": token(devInv.Link), "password": "password123"}, nil); code != 404 {
		t.Fatalf("invite used twice = %d", code)
	}
	viewer.do("GET", "/api/auth/me", nil, &me)
	if me.Role != "viewer" || me.AccountID != ownerID || me.Team != "owner@example.com" {
		t.Fatalf("viewer me %+v", me)
	}
	// Members log in with their own password.
	if code := newClient(t, srv.URL).do("POST", "/api/auth/login", credentials{"dev@example.com", "password123"}, nil); code != 200 {
		t.Fatalf("member login = %d", code)
	}

	// Everyone works on the owner's servers.
	for name, c := range map[string]*client{"viewer": viewer, "developer": dev, "admin": admin} {
		var list []struct {
			ID int64 `json:"id"`
		}
		if code := c.do("GET", "/api/servers", nil, &list); code != 200 || len(list) != 1 || list[0].ID != sv.ID {
			t.Fatalf("%s servers = %d %+v", name, code, list)
		}
	}

	// What each role may do. 403 is the role check; anything else got past it.
	type check struct {
		method, path string
		body         any
	}
	checks := []struct {
		check
		minimum string
	}{
		{check{"GET", server, nil}, "viewer"},
		{check{"GET", "/api/sites/999/env", nil}, "developer"},
		{check{"GET", "/api/databases/999/tables/t/rows", nil}, "developer"},
		{check{"POST", server + "/sites", map[string]string{}}, "developer"},
		{check{"POST", server + "/cron", map[string]any{"schedule": "* * * * *", "command": "true", "site_id": 999}}, "developer"},
		{check{"POST", server + "/cron", map[string]any{"schedule": "* * * * *", "command": "true"}}, "admin"},
		{check{"GET", server + "/files?site_id=999", nil}, "viewer"},
		{check{"GET", server + "/files?root=1", nil}, "admin"},
		{check{"POST", "/api/servers", map[string]string{"name": "web-2"}}, "admin"},
		{check{"PUT", server + "/root-tools", map[string]bool{"enabled": false}}, "admin"},
		{check{"PUT", "/api/smtp", map[string]any{}}, "admin"},
		{check{"GET", "/api/audit", nil}, "admin"},
		{check{"POST", "/api/team/invites", map[string]string{"email": "y@example.com", "role": "viewer"}}, "owner"},
		{check{"POST", "/api/account/2fa/totp", map[string]string{"password": "password123"}}, "viewer"},
	}
	rank := map[string]int{"viewer": 0, "developer": 1, "admin": 2, "owner": 3}
	people := []struct {
		role string
		c    *client
	}{{"viewer", viewer}, {"developer", dev}, {"admin", admin}, {"owner", owner}}
	for _, ch := range checks {
		for _, p := range people {
			code := p.c.do(ch.method, ch.path, ch.body, nil)
			if allowed := rank[p.role] >= rank[ch.minimum]; allowed == (code == 403) {
				t.Errorf("%s %s %s as %s = %d", ch.method, ch.path, ch.minimum, p.role, code)
			}
		}
	}

	// The audit log is the account's: it shows what members did.
	var log auditList
	admin.do("GET", "/api/audit?limit=200", nil, &log)
	who := map[string]bool{}
	for _, e := range log.Entries {
		who[e.ActorEmail] = true
	}
	if !who["viewer@example.com"] || !who["dev@example.com"] || !who["owner@example.com"] {
		t.Errorf("audit actors %v", who)
	}

	// The owner manages the team.
	var team struct {
		Members []store.Member `json:"members"`
		Invites []store.Invite `json:"invites"`
	}
	owner.do("GET", "/api/team", nil, &team)
	// The owner's invite from the checks above is pending.
	if len(team.Members) != 4 || team.Members[0].Role != "owner" || len(team.Invites) != 1 || team.Invites[0].Email != "y@example.com" {
		t.Fatalf("team %+v", team)
	}
	var viewerID int64
	for _, m := range team.Members {
		if m.Email == "viewer@example.com" {
			viewerID = m.ID
		}
	}
	dev.do("GET", "/api/team", nil, &team)
	if len(team.Members) != 4 || team.Invites == nil {
		t.Fatalf("team as developer %+v", team)
	}
	member := "/api/team/members/" + strconv.FormatInt(viewerID, 10)
	if code := admin.do("PATCH", member, map[string]string{"role": "admin"}, nil); code != 403 {
		t.Fatalf("admin changing a role = %d", code)
	}
	if code := owner.do("PATCH", "/api/team/members/"+strconv.FormatInt(ownerID, 10), map[string]string{"role": "viewer"}, nil); code != 404 {
		t.Fatalf("changing the owner = %d", code)
	}
	if code := owner.do("PATCH", member, map[string]string{"role": "developer"}, nil); code != 204 {
		t.Fatalf("role change = %d", code)
	}
	if code := viewer.do("GET", "/api/sites/999/env", nil, nil); code == 403 {
		t.Fatalf("new role not used")
	}
	pending := invite("later@example.com", "viewer")
	if code := owner.do("DELETE", "/api/team/invites/"+strconv.FormatInt(pending.Invite.ID, 10), nil, nil); code != 204 {
		t.Fatalf("revoke = %d", code)
	}
	if code := newClient(t, srv.URL).do("GET", "/api/invites?token="+token(pending.Link), nil, nil); code != 404 {
		t.Fatalf("revoked invite = %d", code)
	}
	if code := owner.do("DELETE", member, nil, nil); code != 204 {
		t.Fatalf("remove = %d", code)
	}
	if code := viewer.do("GET", "/api/servers", nil, nil); code != 401 {
		t.Fatalf("removed member's session = %d", code)
	}
	// The history keeps who they were.
	owner.do("GET", "/api/audit?limit=200", nil, &log)
	found := false
	for _, e := range log.Entries {
		found = found || e.ActorEmail == "viewer@example.com"
	}
	if !found {
		t.Error("removed member gone from the audit log")
	}
}

// Every route with an {id} is either on one server (and so checked for
// limited members) or listed as account-level.
func TestRoutesWithIDsAreClassified(t *testing.T) {
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	patterns := regexp.MustCompile(`mux\.Handle(?:Func)?\("([A-Z]+ /api/[^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(patterns) < 100 {
		t.Fatalf("found only %d routes", len(patterns))
	}
	for _, m := range patterns {
		kind := routeKind(m[1])
		if !strings.Contains(m[1], "{") {
			continue
		}
		if serverKinds[kind] {
			if !strings.Contains(m[1], "/api/"+kind+"/{id}") {
				t.Errorf("%s: the server-scoped id must be /api/%s/{id}", m[1], kind)
			}
		} else if !accountKinds[kind] {
			t.Errorf("%s: add %q to serverKinds or accountKinds", m[1], kind)
		}
	}
	for kind := range serverKinds {
		if _, ok := store.ResourceTables[kind]; !ok && kind != "servers" {
			t.Errorf("no table for %s", kind)
		}
	}
}

func TestServerLimits(t *testing.T) {
	srv, a := newTestAPI(t)
	owner := newClient(t, srv.URL)
	owner.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	newServer := func(name string) int64 {
		var created struct {
			Server struct {
				ID int64 `json:"id"`
			} `json:"server"`
		}
		if code := owner.do("POST", "/api/servers", map[string]string{"name": name}, &created); code != 201 {
			t.Fatalf("server = %d", code)
		}
		return created.Server.ID
	}
	one, two := newServer("one"), newServer("two")
	path := func(id int64) string { return "/api/servers/" + strconv.FormatInt(id, 10) }
	ctx := context.Background()
	// A site and a job on each server, made in the store: the servers aren't linked.
	siteOn := func(serverID int64, domain string) int64 {
		site, err := a.store.CreateSite(ctx, 1, store.NewSite{ServerID: serverID, Domain: domain, Aliases: []string{}, SystemUserBase: "k_" + strings.ReplaceAll(domain, ".", "_"), WebDir: "public", PHPVersion: "8.3"})
		if err != nil {
			t.Fatal(err)
		}
		return site.ID
	}
	siteOne, siteTwo := siteOn(one, "one.example.com"), siteOn(two, "two.example.com")

	type inviteRes struct {
		Link   string `json:"link"`
		Invite struct {
			ServerIDs []int64 `json:"server_ids"`
		} `json:"invite"`
	}
	join := func(email, role string, servers any) *client {
		t.Helper()
		var res inviteRes
		if code := owner.do("POST", "/api/team/invites", map[string]any{"email": email, "role": role, "server_ids": servers}, &res); code != 201 {
			t.Fatalf("invite = %d", code)
		}
		c := newClient(t, srv.URL)
		tok := res.Link[strings.LastIndex(res.Link, "/")+1:]
		if code := c.do("POST", "/api/invites/accept", map[string]string{"token": tok, "password": "password123"}, nil); code != 200 {
			t.Fatalf("accept = %d", code)
		}
		return c
	}
	if code := owner.do("POST", "/api/team/invites", map[string]any{"email": "a@example.com", "role": "admin", "server_ids": []int64{one}}, nil); code != 400 {
		t.Fatalf("limited admin invite = %d", code)
	}
	// Limited from the invite on; a server of nobody's (999) is dropped.
	dev := join("dev@example.com", "developer", []int64{one, 999})
	free := join("free@example.com", "viewer", nil)

	var me struct {
		ID      int64 `json:"id"`
		Limited bool  `json:"limited"`
	}
	dev.do("GET", "/api/auth/me", nil, &me)
	if !me.Limited {
		t.Fatalf("me %+v", me)
	}
	devID := me.ID
	servers := func(c *client) []int64 {
		var list []struct {
			ID int64 `json:"id"`
		}
		c.do("GET", "/api/servers", nil, &list)
		ids := []int64{}
		for _, s := range list {
			ids = append(ids, s.ID)
		}
		return ids
	}
	if got := servers(dev); len(got) != 1 || got[0] != one {
		t.Fatalf("limited member's servers %v", got)
	}
	if got := servers(free); len(got) != 2 {
		t.Fatalf("unlimited member's servers %v", got)
	}
	site := func(id int64) string { return "/api/sites/" + strconv.FormatInt(id, 10) }
	expect := func(c *client, method, p string, body any, want int) {
		t.Helper()
		if code := c.do(method, p, body, nil); code != want {
			t.Errorf("%s %s = %d, want %d", method, p, code, want)
		}
	}
	expect(dev, "GET", path(one), nil, 200)
	expect(dev, "GET", path(two), nil, 404)
	expect(dev, "GET", path(two)+"/sites", nil, 404)
	expect(dev, "GET", path(two)+"/jobs", nil, 404)
	expect(dev, "POST", path(two)+"/sites", map[string]string{}, 404)
	expect(dev, "GET", site(siteOne), nil, 200)
	expect(dev, "GET", site(siteTwo), nil, 404)
	expect(dev, "DELETE", site(siteTwo), nil, 404)
	expect(dev, "GET", site(siteTwo)+"/backups", nil, 404)
	expect(dev, "GET", site(9999), nil, 404)
	expect(free, "GET", site(siteTwo), nil, 200)

	// The owner changes the limit; it applies at once.
	member := "/api/team/members/" + strconv.FormatInt(devID, 10)
	expect(owner, "PATCH", member, map[string]any{"server_ids": []int64{two}}, 204)
	expect(dev, "GET", path(one), nil, 404)
	expect(dev, "GET", site(siteTwo), nil, 200)
	var team struct {
		Members []store.Member `json:"members"`
	}
	owner.do("GET", "/api/team", nil, &team)
	for _, m := range team.Members {
		if m.ID == devID && (m.AllServers || len(m.ServerIDs) != 1 || m.ServerIDs[0] != two) {
			t.Errorf("member %+v", m)
		}
	}
	expect(owner, "PATCH", member, map[string]any{"server_ids": []int64{}}, 204)
	if got := servers(dev); len(got) != 0 {
		t.Errorf("no servers: %v", got)
	}
	expect(owner, "PATCH", member, map[string]any{}, 400)
	// An admin has all servers, and can't be limited.
	expect(owner, "PATCH", member, map[string]any{"role": "admin"}, 204)
	if got := servers(dev); len(got) != 2 {
		t.Errorf("admin's servers %v", got)
	}
	expect(owner, "PATCH", member, map[string]any{"server_ids": []int64{one}}, 400)
	if got := servers(dev); len(got) != 2 {
		t.Errorf("admin after a refused limit %v", got)
	}
	expect(owner, "PATCH", member, map[string]any{"role": "viewer", "server_ids": []int64{one}}, 204)
	expect(dev, "GET", path(two), nil, 404)
	expect(owner, "PATCH", member, map[string]any{"server_ids": nil}, 204)
	expect(dev, "GET", path(two), nil, 200)
	// Removing a server removes it from limits.
	expect(owner, "PATCH", member, map[string]any{"server_ids": []int64{one, two}}, 204)
	expect(owner, "DELETE", path(two), nil, 204)
	if got := servers(dev); len(got) != 1 {
		t.Errorf("after the server was removed %v", got)
	}
}

func TestRequireTwoFactor(t *testing.T) {
	srv, a := newTestAPI(t)
	a.logins = newRateLimiter(100, loginWindow)
	owner := newClient(t, srv.URL)
	owner.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var res struct {
		Link string `json:"link"`
	}
	owner.do("POST", "/api/team/invites", map[string]any{"email": "dev@example.com", "role": "developer"}, &res)
	dev := newClient(t, srv.URL)
	accept := map[string]string{"token": res.Link[strings.LastIndex(res.Link, "/")+1:]}
	accept["pass"+"word"] = "password123"
	if code := dev.do("POST", "/api/invites/accept", accept, nil); code != 200 {
		t.Fatalf("accept = %d", code)
	}
	expect := func(c *client, method, p string, body any, want int) {
		t.Helper()
		if code := c.do(method, p, body, nil); code != want {
			t.Errorf("%s %s = %d, want %d", method, p, code, want)
		}
	}
	on, off := map[string]bool{"require_2fa": true}, map[string]bool{"require_2fa": false}
	expect(dev, "PUT", "/api/team/settings", on, 403)
	// The owner needs two-factor login first.
	expect(owner, "PUT", "/api/team/settings", on, 409)
	setup := func(c *client) {
		t.Helper()
		var s struct {
			Secret string `json:"secret"`
		}
		body := map[string]string{}
		body["pass"+"word"] = "password123"
		if code := c.do("POST", "/api/account/2fa/totp", body, &s); code != 200 {
			t.Fatalf("totp setup = %d", code)
		}
		secret, _ := b32.DecodeString(s.Secret)
		if code := c.do("POST", "/api/account/2fa/totp/confirm", map[string]string{"code": totpCode(secret, time.Now().Unix()/totpPeriod)}, nil); code != 200 {
			t.Fatalf("totp confirm = %d", code)
		}
	}
	setup(owner)
	expect(dev, "GET", "/api/servers", nil, 200)
	expect(owner, "PUT", "/api/team/settings", on, 204)
	var team struct {
		Require bool `json:"require_2fa"`
	}
	owner.do("GET", "/api/team", nil, &team)
	if !team.Require {
		t.Fatal("not shown as required")
	}

	// The member without it can only set it up; the owner is unaffected.
	var me struct {
		Must bool `json:"must_2fa"`
	}
	dev.do("GET", "/api/auth/me", nil, &me)
	if !me.Must {
		t.Fatal("member not told to set up two-factor")
	}
	expect(dev, "GET", "/api/servers", nil, 403)
	expect(dev, "GET", "/api/team", nil, 403)
	expect(dev, "POST", "/api/servers/1/sites", map[string]string{}, 403)
	expect(dev, "GET", "/api/account/2fa", nil, 200)
	expect(owner, "GET", "/api/servers", nil, 200)
	setup(dev)
	dev.do("GET", "/api/auth/me", nil, &me)
	if me.Must {
		t.Fatal("still told to set up two-factor")
	}
	expect(dev, "GET", "/api/servers", nil, 200)

	// Someone who joins while it is required starts at the setup.
	owner.do("POST", "/api/team/invites", map[string]any{"email": "new@example.com", "role": "viewer"}, &res)
	fresh := newClient(t, srv.URL)
	accept["token"] = res.Link[strings.LastIndex(res.Link, "/")+1:]
	var joined struct {
		Must bool `json:"must_2fa"`
	}
	if code := fresh.do("POST", "/api/invites/accept", accept, &joined); code != 200 || !joined.Must {
		t.Fatalf("join = %d %+v", code, joined)
	}
	expect(fresh, "GET", "/api/servers", nil, 403)

	expect(owner, "PUT", "/api/team/settings", off, 204)
	expect(fresh, "GET", "/api/servers", nil, 200)
}
