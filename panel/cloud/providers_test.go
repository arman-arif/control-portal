package cloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// recorder serves canned answers by "METHOD path" and keeps what was sent.
type recorder struct {
	t       *testing.T
	token   string
	answers map[string]string
	status  map[string]int
	bodies  map[string]map[string]any
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Header.Get("Authorization") != "Bearer "+r.token {
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"message":"the token you have provided is invalid"}}`)
		return
	}
	key := req.Method + " " + req.URL.Path
	if req.Method == "POST" {
		var body map[string]any
		b, _ := io.ReadAll(req.Body)
		json.Unmarshal(b, &body)
		r.bodies[key] = body
	}
	answer, ok := r.answers[key]
	if !ok {
		w.WriteHeader(404)
		io.WriteString(w, `{"error":{"message":"not found"}}`)
		return
	}
	if s := r.status[key]; s != 0 {
		w.WriteHeader(s)
	}
	io.WriteString(w, answer)
}

func newRecorder(t *testing.T) (*recorder, *httptest.Server, Credentials) {
	r := &recorder{t: t, token: strings.Repeat("k", 40), answers: map[string]string{}, status: map[string]int{}, bodies: map[string]map[string]any{}}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return r, srv, Credentials{"token": r.token}
}

const userData = "#!/bin/bash\ncurl -fsSL https://panel.example.com/install.sh | bash -s -- tok\n"

func TestHetzner(t *testing.T) {
	r, srv, creds := newRecorder(t)
	p, ok := (&Client{HTTP: http.DefaultClient, HetznerAPI: srv.URL}).Provider("hetzner")
	if !ok {
		t.Fatal("no hetzner provider")
	}
	ctx := context.Background()
	r.answers["GET /v1/locations"] = `{"locations":[{"name":"nbg1","city":"Nuremberg","country":"DE"},{"name":"ash","city":"Ashburn, VA","country":"US"}]}`
	r.answers["GET /v1/server_types"] = `{"server_types":[
		{"name":"cx32","cores":4,"memory":8.0,"disk":80,"deprecated":false,"prices":[{"location":"nbg1","price_monthly":{"net":"6.8000000000","gross":"8.09"}}]},
		{"name":"cx22","cores":2,"memory":4.0,"disk":40,"deprecated":false,"prices":[{"location":"nbg1","price_monthly":{"net":"3.7900000000","gross":"4.51"}},{"location":"ash","price_monthly":{"net":"4.5900000000","gross":"4.59"}}]},
		{"name":"cx11","cores":1,"memory":2.0,"disk":20,"deprecated":true,"prices":[{"location":"nbg1","price_monthly":{"net":"3.2900","gross":"3.92"}}]},
		{"name":"cpx11","cores":2,"memory":2.0,"disk":40,"deprecated":false,"deprecation":{"announced":"2026-01-01T00:00:00+00:00"},"prices":[{"location":"nbg1","price_monthly":{"net":"4.3500","gross":"5.18"}}]}]}`
	if err := p.Check(ctx, creds); err != nil {
		t.Fatal(err)
	}
	if err := p.Check(ctx, Credentials{"token": "wrong"}); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("wrong token: %v", err)
	}
	opts, err := p.Options(ctx, creds)
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Regions) != 2 || opts.Regions[0].ID != "ash" || len(opts.Sizes) != 2 || len(opts.Images) != 2 || opts.Images[0].ID != "ubuntu-22.04" {
		t.Fatalf("options %+v", opts)
	}
	if s := opts.Sizes[0]; s.ID != "cx22" || s.VCPUs != 2 || s.MemoryMB != 4096 || s.DiskGB != 40 || s.PriceMonthly != 3.79 || s.Currency != "EUR" || strings.Join(s.Regions, ",") != "nbg1,ash" {
		t.Fatalf("size %+v", s)
	}

	r.answers["POST /v1/servers"] = `{"server":{"id":4711,"status":"initializing","public_net":{"ipv4":{"ip":"203.0.113.7"}}},"root_password":null}`
	r.status["POST /v1/servers"] = 201
	inst, err := p.Create(ctx, creds, CreateRequest{Name: "web-1", Region: "nbg1", Size: "cx22", Image: "ubuntu-24.04", UserData: userData})
	if err != nil || inst != (Instance{ID: "4711", Status: StatusProvisioning, IP: "203.0.113.7"}) {
		t.Fatalf("create %+v, %v", inst, err)
	}
	body := r.bodies["POST /v1/servers"]
	if body["name"] != "web-1" || body["server_type"] != "cx22" || body["location"] != "nbg1" || body["image"] != "ubuntu-24.04" || body["user_data"] != userData || body["start_after_create"] != true {
		t.Fatalf("create body %+v", body)
	}
	if _, err := p.Create(ctx, creds, CreateRequest{Name: "web-1", Region: "nbg1", Size: "cx22", Image: "windows"}); err == nil {
		t.Fatal("created from an image Keel doesn't manage")
	}

	r.answers["GET /v1/servers/4711"] = `{"server":{"id":4711,"status":"running","public_net":{"ipv4":{"ip":"203.0.113.7"}}}}`
	if inst, err := p.Get(ctx, creds, "4711"); err != nil || inst.Status != StatusRunning || inst.IP != "203.0.113.7" {
		t.Fatalf("get %+v, %v", inst, err)
	}
	if inst, err := p.Get(ctx, creds, "4712"); err != nil || inst.Status != StatusGone {
		t.Fatalf("get of a missing server %+v, %v", inst, err)
	}
	r.answers["DELETE /v1/servers/4711"] = `{"action":{"id":1,"status":"running"}}`
	if err := p.Destroy(ctx, creds, "4711"); err != nil {
		t.Fatal(err)
	}
	if err := p.Destroy(ctx, creds, "4712"); err != nil {
		t.Fatalf("destroying a server that is gone: %v", err)
	}
	// An id can't steer the request to another part of the API.
	for _, id := range []string{"", "0", "-1", "4711/actions/poweroff", "../locations", "abc"} {
		if err := p.Destroy(ctx, creds, id); err == nil || !strings.Contains(err.Error(), "not a Hetzner server id") {
			t.Errorf("destroy %q: %v", id, err)
		}
	}
}

func TestVultr(t *testing.T) {
	r, srv, creds := newRecorder(t)
	p, ok := (&Client{HTTP: http.DefaultClient, VultrAPI: srv.URL}).Provider("vultr")
	if !ok {
		t.Fatal("no vultr provider")
	}
	ctx := context.Background()
	// Shapes as the real API answers them.
	r.answers["GET /v2/account"] = `{"account":{"name":"Example","email":"ops@example.com"}}`
	r.answers["GET /v2/regions"] = `{"regions":[{"id":"sgp","city":"Singapore","country":"SG","continent":"Asia","options":["ddos_protection"]},{"id":"ams","city":"Amsterdam","country":"NL","continent":"Europe","options":[]}]}`
	r.answers["GET /v2/plans"] = `{"plans":[
		{"id":"vc2-1c-0.5gb-v6","vcpu_count":1,"ram":512,"disk":10,"monthly_cost":2.5,"type":"vc2","locations":["ams"]},
		{"id":"vc2-2c-4gb","vcpu_count":2,"ram":4096,"disk":80,"monthly_cost":20,"type":"vc2","locations":["ams","sgp"]},
		{"id":"vc2-1c-1gb","vcpu_count":1,"ram":1024,"disk":25,"monthly_cost":5,"type":"vc2","locations":["sgp"]},
		{"id":"vc2-old","vcpu_count":1,"ram":2048,"disk":55,"monthly_cost":10,"type":"vc2","locations":[]}]}`
	r.answers["GET /v2/os"] = `{"os":[{"id":1743,"name":"Ubuntu 22.04 LTS x64","arch":"x64","family":"ubuntu"},{"id":2136,"name":"Debian 12 x64 (bookworm)","arch":"x64","family":"debian"},
		{"id":2284,"name":"Ubuntu 24.04 LTS x64","arch":"x64","family":"ubuntu"},{"id":2760,"name":"Ubuntu 26.04 LTS x64","arch":"x64","family":"ubuntu"}]}`
	if err := p.Check(ctx, creds); err != nil {
		t.Fatal(err)
	}
	opts, err := p.Options(ctx, creds)
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Regions) != 2 || opts.Regions[0] != (Region{ID: "ams", Name: "Amsterdam, NL"}) || len(opts.Sizes) != 2 || opts.Sizes[0].ID != "vc2-1c-1gb" || opts.Sizes[0].PriceMonthly != 5 ||
		len(opts.Images) != 2 || opts.Images[0] != (Image{ID: "1743", Name: "Ubuntu 22.04 LTS"}) || opts.Images[1].ID != "2284" {
		t.Fatalf("options %+v", opts)
	}

	id := "cb676a46-66fd-4dfb-b839-443f2e6c0b60"
	r.answers["POST /v2/instances"] = `{"instance":{"id":"` + id + `","status":"pending","power_status":"running","server_status":"none","main_ip":"0.0.0.0"}}`
	r.status["POST /v2/instances"] = 202
	inst, err := p.Create(ctx, creds, CreateRequest{Name: "web-1", Region: "sgp", Size: "vc2-1c-1gb", Image: "2284", UserData: userData})
	if err != nil || inst != (Instance{ID: id, Status: StatusProvisioning}) {
		t.Fatalf("create %+v, %v", inst, err)
	}
	body := r.bodies["POST /v2/instances"]
	sent, _ := base64.StdEncoding.DecodeString(body["user_data"].(string))
	if body["region"] != "sgp" || body["plan"] != "vc2-1c-1gb" || body["os_id"] != float64(2284) || body["hostname"] != "web-1" || string(sent) != userData {
		t.Fatalf("create body %+v", body)
	}
	if _, err := p.Create(ctx, creds, CreateRequest{Name: "web-1", Region: "sgp", Size: "vc2-1c-1gb", Image: "ubuntu"}); err == nil {
		t.Fatal("created from something that is not a system id")
	}
	r.answers["GET /v2/instances/"+id] = `{"instance":{"id":"` + id + `","status":"active","power_status":"running","main_ip":"198.51.100.9"}}`
	if inst, err := p.Get(ctx, creds, id); err != nil || inst.Status != StatusRunning || inst.IP != "198.51.100.9" {
		t.Fatalf("get %+v, %v", inst, err)
	}
	r.answers["GET /v2/instances/"+id] = `{"instance":{"id":"` + id + `","status":"active","power_status":"stopped","main_ip":"198.51.100.9"}}`
	if inst, _ := p.Get(ctx, creds, id); inst.Status != StatusOff {
		t.Fatalf("stopped instance %+v", inst)
	}
	gone := "00000000-0000-0000-0000-000000000000"
	if inst, err := p.Get(ctx, creds, gone); err != nil || inst.Status != StatusGone {
		t.Fatalf("get of a missing instance %+v, %v", inst, err)
	}
	r.answers["DELETE /v2/instances/"+id] = ``
	r.status["DELETE /v2/instances/"+id] = 204
	if err := p.Destroy(ctx, creds, id); err != nil {
		t.Fatal(err)
	}
	if err := p.Destroy(ctx, creds, gone); err != nil {
		t.Fatalf("destroying an instance that is gone: %v", err)
	}
	for _, bad := range []string{"", "4711", id + "/halt", "../account"} {
		if err := p.Destroy(ctx, creds, bad); err == nil || !strings.Contains(err.Error(), "not a Vultr instance id") {
			t.Errorf("destroy %q: %v", bad, err)
		}
	}
}

func TestProviders(t *testing.T) {
	c := New()
	for _, name := range c.Names() {
		p, ok := c.Provider(name)
		if !ok || p.Title() == "" || len(p.Fields()) == 0 {
			t.Errorf("%s: %v", name, ok)
		}
		if err := p.Check(context.Background(), Credentials{}); err == nil {
			t.Errorf("%s accepted empty credentials", name)
		}
	}
	if _, ok := c.Provider("nimbus"); ok {
		t.Fatal("an unknown provider")
	}
}
