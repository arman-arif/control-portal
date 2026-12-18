package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arman-arif/control-portal/panel/mail"
	"github.com/arman-arif/control-portal/protocol"
)

type mailbox struct {
	mu   sync.Mutex
	got  []mail.Message
	fail bool
}

func (b *mailbox) send(_ context.Context, _ mail.Server, m mail.Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail {
		return errors.New("connection refused")
	}
	b.got = append(b.got, m)
	return nil
}

// take returns the subjects sent since the last call.
func (b *mailbox) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, m := range b.got {
		out = append(out, m.Subject)
	}
	b.got = nil
	return out
}

func TestAlerts(t *testing.T) {
	box := &mailbox{}
	srv, a := newTestAPI(t, func(cfg *Config) { cfg.SendMail = box.send })
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "web-1"}, &created)
	sid := created.Server.ID
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	agent.send(t, protocol.TypeHello, "", protocol.Hello{Hostname: "web-1", CPUs: 2, AgentVersion: "test"})
	eventually(t, func() bool {
		var sv struct{ CPUs int }
		c.do("GET", fmt.Sprintf("/api/servers/%d", sid), nil, &sv)
		return sv.CPUs == 2
	})
	ctx := context.Background()
	now := time.Now()
	stats := func(diskPct, load15 float64) {
		a.hub.RecordStats(sid, protocol.Stats{Time: now.Unix(), DiskTotal: 1000, DiskUsed: uint64(diskPct * 10), Load15: load15})
	}
	tick := func(at time.Time) []string {
		t.Helper()
		a.runAlerts(ctx, at)
		return box.take()
	}
	expect := func(got []string, want ...string) {
		t.Helper()
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("sent %q, want %q", got, want)
		}
	}

	// No email set up: nothing is sent, and nothing is remembered.
	stats(95, 0.1)
	expect(tick(now))

	c.do("PUT", "/api/smtp", map[string]any{"host": "localhost", "port": 25, "tls_mode": "none", "from": "keel@example.com"}, nil)
	expect(tick(now), "Keel: web-1's disk is 95% full")
	expect(tick(now.Add(time.Minute))) // once per problem
	stats(88, 0.1)
	expect(tick(now)) // between the marks: still open, no email
	stats(80, 0.1)
	expect(tick(now), "Keel: web-1's disk is below 85% again")
	expect(tick(now))

	// Load: over 2 × CPUs, then back under 1.5 × CPUs.
	stats(50, 4.5)
	expect(tick(now), "Keel: web-1 is overloaded")
	stats(50, 3.5)
	expect(tick(now))
	stats(50, 1)
	expect(tick(now), "Keel: web-1's load is back to normal")

	// Certificates: one renewing fine, one failing. A failed send is retried.
	a.hub.RecordInventory(sid, protocol.Inventory{Certificates: []protocol.Certificate{
		{Domain: "ok.example.com", NotAfter: now.Add(60 * 24 * time.Hour)},
		{Domain: "stuck.example.com", NotAfter: now.Add(10*24*time.Hour + time.Hour)},
	}})
	box.fail = true
	expect(tick(now))
	box.fail = false
	expect(tick(now), "Keel: The certificate of stuck.example.com expires in 10 days")
	// A restarted panel remembers it: no second email.
	a2 := New(a.cfg, a.store, a.hub)
	a2.started = now.Add(-time.Hour)
	a2.runAlerts(ctx, now)
	expect(box.take())
	// Renewed, seen by the restarted panel.
	a.hub.RecordInventory(sid, protocol.Inventory{Certificates: []protocol.Certificate{
		{Domain: "ok.example.com", NotAfter: now.Add(60 * 24 * time.Hour)},
		{Domain: "stuck.example.com", NotAfter: now.Add(90 * 24 * time.Hour)},
	}})
	a2.runAlerts(ctx, now)
	expect(box.take(), "Keel: The certificate of stuck.example.com was renewed")

	// Offline: after five minutes, counted from the panel's start too.
	agent.conn.CloseNow()
	eventually(t, func() bool { return !a.hub.Online(sid) })
	stats(95, 9) // nothing but offline is judged while offline
	a.started = time.Now()
	expect(tick(time.Now().Add(4 * time.Minute)))
	expect(tick(time.Now().Add(6*time.Minute)), "Keel: web-1 is offline")
	expect(tick(time.Now().Add(7 * time.Minute)))
	agent = connectAgent(t, srv.URL, secret)
	eventually(t, func() bool { return a.hub.Online(sid) })
	stats(50, 0.1)
	expect(tick(time.Now()), "Keel: web-1 is back online")

	// Turned off: no email, and an open alert is closed quietly.
	stats(95, 0.1)
	expect(tick(now), "Keel: web-1's disk is 95% full")
	c.do("PUT", "/api/smtp", map[string]any{"host": "localhost", "port": 25, "tls_mode": "none", "from": "keel@example.com",
		"alerts": map[string]bool{"offline": true, "disk": false, "load": true, "cert": true}}, nil)
	expect(tick(now))
	if open, _ := a.store.OpenAlerts(ctx, sid); len(open) != 0 {
		t.Fatalf("open after turning disk alerts off: %+v", open)
	}

	// The emails go to the alert address when there is one, with a link.
	c.do("PUT", "/api/smtp", map[string]any{"host": "localhost", "port": 25, "tls_mode": "none", "from": "keel@example.com", "alert_email": "ops@example.com"}, nil)
	a.runAlerts(ctx, now)
	box.mu.Lock()
	if len(box.got) != 1 || box.got[0].To != "ops@example.com" || !strings.Contains(box.got[0].Body, fmt.Sprintf("/servers/%d", sid)) {
		t.Fatalf("sent %+v", box.got)
	}
	box.mu.Unlock()
	box.take()

	// A removed server sends nothing more.
	if code := c.do("DELETE", fmt.Sprintf("/api/servers/%d", sid), nil, nil); code != 204 {
		t.Fatalf("delete server = %d", code)
	}
	stats(10, 0.1)
	expect(tick(now))
}
