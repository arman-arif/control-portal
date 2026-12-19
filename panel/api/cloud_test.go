package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/arman-arif/control-portal/panel/cloud"
)

// fakeDigitalOcean keeps droplets in memory.
type fakeDigitalOcean struct {
	mu           sync.Mutex
	token        string
	next         int64
	droplets     map[int64]map[string]any
	created      []map[string]any
	failNext     string // message for the next create
	keepOnDelete bool
}

func (f *fakeDigitalOcean) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(status int, v any) { w.WriteHeader(status); json.NewEncoder(w).Encode(v) }
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		reply(401, map[string]string{"id": "Unauthorized", "message": "Unable to authenticate you"})
		return
	}
	var id int64
	fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/v2/droplets/"), "%d", &id)
	switch {
	case r.URL.Path == "/v2/account":
		reply(200, map[string]any{"account": map[string]string{"status": "active"}})
	case r.URL.Path == "/v2/regions":
		reply(200, map[string]any{"regions": []map[string]any{
			{"slug": "sgp1", "name": "Singapore 1", "available": true},
			{"slug": "ams3", "name": "Amsterdam 3", "available": true},
			{"slug": "nyc2", "name": "New York 2", "available": false}}})
	case r.URL.Path == "/v2/sizes":
		reply(200, map[string]any{"sizes": []map[string]any{
			{"slug": "s-2vcpu-4gb", "memory": 4096, "vcpus": 2, "disk": 80, "price_monthly": 24.0, "available": true, "regions": []string{"sgp1", "ams3"}},
			{"slug": "s-1vcpu-1gb", "memory": 1024, "vcpus": 1, "disk": 25, "price_monthly": 6.0, "available": true, "regions": []string{"sgp1"}},
			{"slug": "old", "memory": 512, "vcpus": 1, "disk": 20, "price_monthly": 5.0, "available": false, "regions": []string{"sgp1"}}}})
	case r.URL.Path == "/v2/droplets" && r.Method == "POST":
		if f.failNext != "" {
			msg := f.failNext
			f.failNext = ""
			reply(422, map[string]string{"id": "unprocessable_entity", "message": msg})
			return
		}
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		f.created = append(f.created, body)
		f.next++
		f.droplets[f.next] = map[string]any{"id": f.next, "status": "new", "networks": map[string]any{"v4": []any{}}}
		reply(202, map[string]any{"droplet": f.droplets[f.next]})
	case id > 0 && r.Method == "GET":
		d, ok := f.droplets[id]
		if !ok {
			reply(404, map[string]string{"id": "not_found", "message": "The resource you requested could not be found."})
			return
		}
		reply(200, map[string]any{"droplet": d})
	case id > 0 && r.Method == "DELETE":
		if f.keepOnDelete {
			reply(500, map[string]string{"message": "Server Error"})
			return
		}
		if _, ok := f.droplets[id]; !ok {
			reply(404, map[string]string{"message": "not found"})
			return
		}
		delete(f.droplets, id)
		w.WriteHeader(204)
	default:
		reply(404, map[string]string{"message": "no such path " + r.URL.Path})
	}
}

func TestCloudServers(t *testing.T) {
	apiToken := strings.Repeat("t0Ken", 8)
	do := &fakeDigitalOcean{token: apiToken, next: 4000, droplets: map[int64]map[string]any{}}
	provider := httptest.NewServer(do)
	defer provider.Close()
	publicURL := "https://panel.example.com"
	srv, _ := newTestAPI(t, func(cfg *Config) {
		cfg.Cloud = &cloud.Client{HTTP: http.DefaultClient, DigitalOceanAPI: provider.URL}
		cfg.PublicURL = publicURL
	})
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)

	var list struct {
		Accounts  []cloudAccountView  `json:"accounts"`
		Providers []cloudProviderView `json:"providers"`
	}
	c.do("GET", "/api/cloud-accounts", nil, &list)
	if len(list.Accounts) != 0 || len(list.Providers) == 0 || list.Providers[0].ID != "digitalocean" || !list.Providers[0].Fields[0].Secret {
		t.Fatalf("list %+v", list)
	}
	creds := func(token string) map[string]any {
		return map[string]any{"provider": "digitalocean", "name": " Main ", "credentials": map[string]string{"token": token, "extra": "ignored"}}
	}
	if code := c.do("POST", "/api/cloud-accounts", map[string]any{"provider": "nimbus", "credentials": map[string]string{"token": apiToken}}, nil); code != 400 {
		t.Fatalf("unknown provider = %d", code)
	}
	if code := c.do("POST", "/api/cloud-accounts", creds(""), nil); code != 400 {
		t.Fatalf("no token = %d", code)
	}
	// A token the provider refuses is not saved.
	var refused struct{ Error string }
	if code := c.do("POST", "/api/cloud-accounts", creds(strings.Repeat("x", 40)), &refused); code != 400 || !strings.Contains(refused.Error, "Unable to authenticate") {
		t.Fatalf("bad token = %d %+v", code, refused)
	}
	var account cloudAccountView
	if code := c.do("POST", "/api/cloud-accounts", creds(apiToken), &account); code != 201 || account.Name != "Main" || account.ProviderTitle != "DigitalOcean" {
		t.Fatalf("create account = %d %+v", code, account)
	}
	// The token never comes back.
	var raw json.RawMessage
	c.do("GET", "/api/cloud-accounts", nil, &raw)
	if strings.Contains(string(raw), apiToken) || strings.Contains(string(raw), "credentials") {
		t.Fatalf("the list holds the token: %s", raw)
	}

	var opts cloud.Options
	if code := c.do("GET", fmt.Sprintf("/api/cloud-accounts/%d/options", account.ID), nil, &opts); code != 200 {
		t.Fatalf("options = %d", code)
	}
	if len(opts.Regions) != 2 || opts.Regions[0].ID != "ams3" || len(opts.Sizes) != 2 || opts.Sizes[0].ID != "s-1vcpu-1gb" || opts.Sizes[0].PriceMonthly != 6 ||
		len(opts.Images) != 2 || opts.Images[1].ID != "ubuntu-24-04-x64" {
		t.Fatalf("options %+v", opts)
	}

	server := func(over map[string]any) map[string]any {
		cl := map[string]any{"account_id": account.ID, "region": "sgp1", "size": "s-1vcpu-1gb", "image": "ubuntu-24-04-x64"}
		for k, v := range over {
			cl[k] = v
		}
		return map[string]any{"name": "Web 1 (Singapore)", "cloud": cl}
	}
	for name, bad := range map[string]map[string]any{
		"another account":          {"account_id": 999},
		"a region not on offer":    {"region": "nyc2"},
		"a size not in the region": {"region": "ams3"},
		"a size not on offer":      {"size": "old"},
		"another system":           {"image": "windows-2022"},
	} {
		if code := c.do("POST", "/api/servers", server(bad), nil); code != 400 {
			t.Fatalf("%s = %d", name, code)
		}
	}
	// A refusal from the provider leaves no server behind in Keel.
	do.failNext = "You have reached the droplet limit for your account."
	if code := c.do("POST", "/api/servers", server(nil), &refused); code != 502 || !strings.Contains(refused.Error, "droplet limit") {
		t.Fatalf("provider refusal = %d %+v", code, refused)
	}
	var servers []serverView
	if c.do("GET", "/api/servers", nil, &servers); len(servers) != 0 || len(do.created) != 0 {
		t.Fatalf("leftovers: %+v, %v", servers, do.created)
	}

	var made struct {
		Server  serverView     `json:"server"`
		Install installInfo    `json:"install"`
		Cloud   cloud.Instance `json:"cloud"`
	}
	if code := c.do("POST", "/api/servers", server(nil), &made); code != 201 {
		t.Fatalf("create = %d", code)
	}
	sv := made.Server
	if sv.CloudProvider != "digitalocean" || sv.CloudID != "4001" || sv.CloudRegion != "sgp1" || sv.CloudSize != "s-1vcpu-1gb" ||
		sv.CloudAccountID == nil || *sv.CloudAccountID != account.ID || sv.Linked || made.Cloud.Status != cloud.StatusProvisioning {
		t.Fatalf("made %+v", made)
	}
	req := do.created[0]
	token := made.Install.Command[strings.LastIndex(made.Install.Command, " ")+1:]
	userData, _ := req["user_data"].(string)
	if req["name"] != "web-1-singapore" || req["region"] != "sgp1" || req["size"] != "s-1vcpu-1gb" || req["image"] != "ubuntu-24-04-x64" ||
		!strings.HasPrefix(userData, "#!/bin/bash\n") || !strings.Contains(userData, "curl -fsSL "+publicURL+"/install.sh | bash -s -- "+token+"\n") {
		t.Fatalf("create request %+v", req)
	}
	// The token in the user data is the one that links the server.
	if _, secret := registerAgent(t, srv.URL, token); secret == "" {
		t.Fatal("the cloud server's token did not register an agent")
	}

	// Its state at the provider, while it boots and after.
	cloudURL := fmt.Sprintf("/api/servers/%d/cloud", sv.ID)
	var inst cloud.Instance
	if code := c.do("GET", cloudURL, nil, &inst); code != 200 || inst.Status != cloud.StatusProvisioning || inst.IP != "" {
		t.Fatalf("status = %d %+v", code, inst)
	}
	do.mu.Lock()
	do.droplets[4001]["status"] = "active"
	do.droplets[4001]["networks"] = map[string]any{"v4": []any{map[string]string{"ip_address": "10.10.0.5", "type": "private"}, map[string]string{"ip_address": "203.0.113.20", "type": "public"}}}
	do.mu.Unlock()
	if c.do("GET", cloudURL, nil, &inst); inst.Status != cloud.StatusRunning || inst.IP != "203.0.113.20" {
		t.Fatalf("status %+v", inst)
	}

	// A server added by hand has nothing to destroy.
	var plain struct {
		Server serverView `json:"server"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Own machine"}, &plain)
	if code := c.do("GET", fmt.Sprintf("/api/servers/%d/cloud", plain.Server.ID), nil, nil); code != 404 {
		t.Fatalf("cloud state of a plain server = %d", code)
	}
	if code := c.do("DELETE", fmt.Sprintf("/api/servers/%d?destroy=true", plain.Server.ID), nil, nil); code != 400 {
		t.Fatalf("destroying a plain server = %d", code)
	}

	// If the provider can't destroy it, Keel keeps the server.
	do.mu.Lock()
	do.keepOnDelete = true
	do.mu.Unlock()
	serverURL := fmt.Sprintf("/api/servers/%d", sv.ID)
	if code := c.do("DELETE", serverURL+"?destroy=true", nil, nil); code != 502 {
		t.Fatalf("failed destroy = %d", code)
	}
	if code := c.do("GET", serverURL, nil, nil); code != 200 {
		t.Fatalf("server after a failed destroy = %d", code)
	}
	do.mu.Lock()
	do.keepOnDelete = false
	do.mu.Unlock()
	// Removing from Keel alone leaves the machine running.
	var second struct {
		Server serverView `json:"server"`
	}
	c.do("POST", "/api/servers", server(nil), &second)
	if code := c.do("DELETE", fmt.Sprintf("/api/servers/%d", second.Server.ID), nil, nil); code != 204 || do.droplets[4002] == nil {
		t.Fatalf("plain delete = %d, droplets %v", code, do.droplets)
	}
	if code := c.do("DELETE", serverURL+"?destroy=true", nil, nil); code != 204 || do.droplets[4001] != nil {
		t.Fatalf("destroy = %d, droplets %v", code, do.droplets)
	}
	if code := c.do("GET", serverURL, nil, nil); code != 404 {
		t.Fatalf("server after destroy = %d", code)
	}

	// Without its account, a server can no longer be destroyed from Keel.
	var third struct {
		Server serverView `json:"server"`
	}
	c.do("POST", "/api/servers", server(nil), &third)
	if code := c.do("DELETE", fmt.Sprintf("/api/cloud-accounts/%d", account.ID), nil, nil); code != 204 {
		t.Fatalf("delete account = %d", code)
	}
	if code := c.do("DELETE", fmt.Sprintf("/api/servers/%d?destroy=true", third.Server.ID), nil, &refused); code != 409 || do.droplets[4003] == nil {
		t.Fatalf("destroy without the account = %d %+v", code, refused)
	}
}

func TestCloudNeedsReachablePanel(t *testing.T) {
	apiToken := strings.Repeat("t0Ken", 8)
	do := &fakeDigitalOcean{token: apiToken, droplets: map[int64]map[string]any{}}
	provider := httptest.NewServer(do)
	defer provider.Close()
	srv, _ := newTestAPI(t, func(cfg *Config) {
		cfg.Cloud = &cloud.Client{HTTP: http.DefaultClient, DigitalOceanAPI: provider.URL}
		cfg.PublicURL = "http://localhost:8080"
	})
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var account cloudAccountView
	c.do("POST", "/api/cloud-accounts", map[string]any{"provider": "digitalocean", "credentials": map[string]string{"token": apiToken}}, &account)
	var refused struct{ Error string }
	body := map[string]any{"name": "Web 1", "cloud": map[string]any{"account_id": account.ID, "region": "sgp1", "size": "s-1vcpu-1gb", "image": "ubuntu-24-04-x64"}}
	if code := c.do("POST", "/api/servers", body, &refused); code != 409 || !strings.Contains(refused.Error, "KEEL_PUBLIC_URL") || len(do.created) != 0 {
		t.Fatalf("local panel = %d %+v, created %v", code, refused, do.created)
	}
	if got := cloud.HostName("  --Ünïcode & Spaces!!  "); got != "n-code-spaces" {
		t.Fatalf("HostName = %q", got)
	}
	if got := cloud.HostName("***"); got != "keel-server" {
		t.Fatalf("HostName of nothing = %q", got)
	}
}
