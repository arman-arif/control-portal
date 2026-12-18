package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/arman-arif/control-portal/panel/mail"
	"github.com/arman-arif/control-portal/panel/store"
)

func TestSMTPSettings(t *testing.T) {
	var sent []struct {
		s mail.Server
		m mail.Message
	}
	srv := newTestServer(t, func(cfg *Config) {
		cfg.SendMail = func(_ context.Context, s mail.Server, m mail.Message) error {
			if s.Host == "down.example.com" {
				return errors.New("connecting to down.example.com:587: connection refused")
			}
			sent = append(sent, struct {
				s mail.Server
				m mail.Message
			}{s, m})
			return nil
		}
	})
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	// Made up at run time: there's no real mail account behind it.
	mailPassword := fmt.Sprintf("test-%d", time.Now().UnixNano())

	var raw json.RawMessage
	if c.do("GET", "/api/smtp", nil, &raw); string(raw) != "null" {
		t.Fatalf("new account has settings: %s", raw)
	}
	settings := map[string]any{"host": "smtp.example.com", "port": 587, "tls_mode": "starttls", "username": "keel", "password": mailPassword,
		"from": "Keel <keel@example.com>", "alert_email": "ops@example.com"}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for key, val := range settings {
			m[key] = val
		}
		m[k] = v
		return m
	}
	for name, bad := range map[string]map[string]any{
		"password without TLS": with("tls_mode", "none"), "bad from": with("from", "keel"), "bad alert": with("alert_email", "ops"), "bad port": with("port", 0),
	} {
		if code := c.do("PUT", "/api/smtp", bad, nil); code != 400 {
			t.Errorf("%s = %d", name, code)
		}
	}
	var saved store.SMTP
	if code := c.do("PUT", "/api/smtp", settings, &saved); code != 200 || !saved.HasPassword || saved.AlertEmail != "ops@example.com" {
		t.Fatalf("save = %d %+v", code, saved)
	}
	c.do("GET", "/api/smtp", nil, &raw)
	if strings.Contains(string(raw), mailPassword) {
		t.Fatal("the password is sent back")
	}

	// An empty password keeps the saved one; the test email uses it.
	if code := c.do("PUT", "/api/smtp", with("password", ""), &saved); code != 200 || !saved.HasPassword {
		t.Fatalf("keep password = %d %+v", code, saved)
	}
	if code := c.do("POST", "/api/smtp/test", with("password", ""), nil); code != 200 {
		t.Fatalf("test = %d", code)
	}
	if len(sent) != 1 || sent[0].s.Password != mailPassword || sent[0].m.To != "ops@example.com" || sent[0].m.Subject != "Keel test email" {
		t.Fatalf("sent %+v", sent)
	}
	// Without an alert address, the test goes to the account's email.
	c.do("POST", "/api/smtp/test", with("alert_email", ""), nil)
	if sent[1].m.To != "owner@example.com" {
		t.Fatalf("sent to %s", sent[1].m.To)
	}
	// A failure says why.
	var e struct{ Error string }
	if code := c.do("POST", "/api/smtp/test", with("host", "down.example.com"), &e); code != 502 || !strings.Contains(e.Error, "connection refused") {
		t.Fatalf("down = %d %+v", code, e)
	}

	// No user name: no password kept, and no encryption allowed.
	if code := c.do("PUT", "/api/smtp", map[string]any{"host": "localhost", "port": 25, "tls_mode": "none", "from": "keel@example.com"}, &saved); code != 200 || saved.HasPassword {
		t.Fatalf("no login = %d %+v", code, saved)
	}
	if code := c.do("DELETE", "/api/smtp", nil, nil); code != 204 {
		t.Fatalf("delete = %d", code)
	}
}
