package api

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arman-arif/control-portal/panel/mail"
)

func TestTOTPCode(t *testing.T) {
	// RFC 6238 appendix B (SHA-1), last six digits.
	secret := []byte("12345678901234567890")
	for unix, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 2000000000: "279037"} {
		if got := totpCode(secret, unix/totpPeriod); got != want {
			t.Errorf("%d: %s, want %s", unix, got, want)
		}
	}
	now := time.Unix(1234567890, 0)
	step := now.Unix() / totpPeriod
	for code, want := range map[string]int64{
		"005924":                 step,
		" 005 924 ":              step,
		totpCode(secret, step-1): step - 1,
		totpCode(secret, step+1): step + 1,
		totpCode(secret, step+2): 0,
		"12345":                  0,
		"":                       0,
	} {
		if got := totpMatch(secret, code, now); got != want {
			t.Errorf("match %q = %d, want %d", code, got, want)
		}
	}
	if uri := totpURI("Keel (panel.example.com)", "a@b.c", secret); uri != "otpauth://totp/Keel%20%28panel.example.com%29:a@b.c?algorithm=SHA1&digits=6&issuer=Keel+%28panel.example.com%29&period=30&secret="+b32.EncodeToString(secret) {
		t.Errorf("uri %s", uri)
	}
	svg, err := qrSVG("otpauth://totp/x?secret=ABC")
	if err != nil || !strings.HasPrefix(svg, "<svg") || !strings.Contains(svg, "h1v1h-1z") {
		t.Errorf("svg %v %.80s", err, svg)
	}
	codes, hashes := newRecoveryCodes()
	if len(codes) != 10 || len(codes[0]) != 11 || codes[0][5] != '-' || string(recoveryHash(strings.ToUpper(" "+strings.ReplaceAll(codes[0], "-", "")+" "))) != string(hashes[0]) {
		t.Errorf("recovery codes %v", codes)
	}
}

func TestTwoFactorLogin(t *testing.T) {
	srv, a := newTestAPI(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	// withPassword is the body of the routes that ask for the password again.
	withPassword := func(p string) map[string]string { return map[string]string{"password": p} }
	wrong := strings.Repeat("x", 12)

	var state struct {
		TOTP         bool `json:"totp"`
		RecoveryLeft int  `json:"recovery_left"`
	}
	c.do("GET", "/api/account/2fa", nil, &state)
	if state.TOTP {
		t.Fatal("on by default")
	}
	if code := c.do("POST", "/api/account/2fa/totp", withPassword(wrong), nil); code != 403 {
		t.Fatalf("setup with a wrong password = %d", code)
	}
	var setup struct {
		Secret string `json:"secret"`
		URI    string `json:"uri"`
		QR     string `json:"qr_svg"`
	}
	if code := c.do("POST", "/api/account/2fa/totp", withPassword("password123"), &setup); code != 200 || setup.QR == "" ||
		!strings.Contains(setup.URI, "secret="+setup.Secret) {
		t.Fatalf("setup = %d %+v", code, setup)
	}
	secret, err := b32.DecodeString(setup.Secret)
	if err != nil {
		t.Fatal(err)
	}
	step := time.Now().Unix() / totpPeriod
	// Not on until a code confirms it.
	c.do("GET", "/api/account/2fa", nil, &state)
	if state.TOTP {
		t.Fatal("on before confirming")
	}
	if code := c.do("POST", "/api/account/2fa/totp/confirm", map[string]string{"code": "000000"}, nil); code != 422 {
		t.Fatalf("wrong confirm = %d", code)
	}
	var confirmed struct {
		Codes []string `json:"recovery_codes"`
	}
	if code := c.do("POST", "/api/account/2fa/totp/confirm", map[string]string{"code": totpCode(secret, step)}, &confirmed); code != 200 || len(confirmed.Codes) != 10 {
		t.Fatalf("confirm = %d %+v", code, confirmed)
	}
	c.do("GET", "/api/account/2fa", nil, &state)
	if !state.TOTP || state.RecoveryLeft != 10 {
		t.Fatalf("state %+v", state)
	}

	// The password alone gives a pending login, good for nothing else.
	login := func() *client {
		t.Helper()
		b := newClient(t, srv.URL)
		var res struct {
			TwoFactor []string `json:"two_factor"`
			Email     string   `json:"email"`
		}
		if code := b.do("POST", "/api/auth/login", credentials{"owner@example.com", "password123"}, &res); code != 200 ||
			strings.Join(res.TwoFactor, ",") != "totp,recovery" || res.Email != "" {
			t.Fatalf("login = %d %+v", code, res)
		}
		return b
	}
	b := login()
	if code := b.do("GET", "/api/auth/me", nil, nil); code != 401 {
		t.Fatalf("pending session reached /me: %d", code)
	}
	if code := b.do("GET", "/api/servers", nil, nil); code != 401 {
		t.Fatalf("pending session reached servers: %d", code)
	}
	var status struct {
		Pending []string `json:"pending_2fa"`
	}
	b.do("GET", "/api/auth/status", nil, &status)
	if len(status.Pending) != 2 {
		t.Fatalf("status %+v", status)
	}
	second := func(cl *client, method, code string) int {
		return cl.do("POST", "/api/auth/2fa", map[string]string{"method": method, "code": code}, nil)
	}
	if code := second(b, "totp", "000000"); code != 401 {
		t.Fatalf("wrong code = %d", code)
	}
	// The code that confirmed the setup can't be used again.
	if code := second(b, "totp", totpCode(secret, step)); code != 401 {
		t.Fatalf("replayed code = %d", code)
	}
	if code := second(b, "totp", totpCode(secret, step+1)); code != 200 {
		t.Fatalf("next code = %d", code)
	}
	if code := b.do("GET", "/api/auth/me", nil, nil); code != 200 {
		t.Fatalf("after 2fa /me = %d", code)
	}

	// Recovery codes work once each.
	b = login()
	if code := second(b, "recovery", strings.ToUpper(confirmed.Codes[0])); code != 200 {
		t.Fatalf("recovery = %d", code)
	}
	b = login()
	if code := second(b, "recovery", confirmed.Codes[0]); code != 401 {
		t.Fatalf("used recovery code = %d", code)
	}

	// A pending login ends after a few wrong codes, whatever the IP limit.
	a.logins = newRateLimiter(100, loginWindow)
	b = login()
	for range pendingAttempts {
		second(b, "totp", "000000")
	}
	if code := second(b, "recovery", confirmed.Codes[1]); code != 401 {
		t.Fatalf("after too many tries = %d", code)
	}
	if code := second(b, "recovery", confirmed.Codes[1]); code != 401 {
		t.Fatalf("deleted pending session = %d", code)
	}

	// New recovery codes replace the old; turning off needs the password.
	var fresh struct {
		Codes []string `json:"recovery_codes"`
	}
	c.do("POST", "/api/account/2fa/recovery", withPassword("password123"), &fresh)
	b = login()
	if code := second(b, "recovery", confirmed.Codes[2]); code != 401 {
		t.Fatalf("old recovery code after replacing = %d", code)
	}
	if code := second(b, "recovery", fresh.Codes[0]); code != 200 {
		t.Fatalf("new recovery code = %d", code)
	}
	if code := c.do("POST", "/api/account/2fa/totp/disable", withPassword(wrong), nil); code != 403 {
		t.Fatalf("disable with wrong password = %d", code)
	}
	if code := c.do("POST", "/api/account/2fa/totp/disable", withPassword("password123"), nil); code != 204 {
		t.Fatalf("disable = %d", code)
	}
	var plain struct {
		Email string `json:"email"`
	}
	if code := newClient(t, srv.URL).do("POST", "/api/auth/login", credentials{"owner@example.com", "password123"}, &plain); code != 200 || plain.Email == "" {
		t.Fatalf("login after disabling = %d %+v", code, plain)
	}

	// The audit log tells the steps apart.
	var list auditList
	c.do("GET", "/api/audit?limit=200", nil, &list)
	seen := map[string]bool{}
	for _, e := range list.Entries {
		seen[e.Action] = true
	}
	for _, want := range []string{"auth.password_ok", "auth.2fa_failed", "auth.login", "auth.login_recovery", "POST /api/account/2fa/totp/confirm"} {
		if !seen[want] {
			t.Errorf("%s not in the audit log", want)
		}
	}
}

func TestEmailCodes(t *testing.T) {
	var mu sync.Mutex
	var sent []mail.Message
	codeIn := func(m mail.Message) string { return regexp.MustCompile(`\b\d{6}\b`).FindString(m.Body) }
	lastCode := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(sent) == 0 {
			return ""
		}
		return codeIn(sent[len(sent)-1])
	}
	srv, a := newTestAPI(t, func(cfg *Config) {
		cfg.SendMail = func(_ context.Context, _ mail.Server, m mail.Message) error {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, m)
			return nil
		}
	})
	a.logins = newRateLimiter(100, loginWindow)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	withPassword := func(p string) map[string]string { return map[string]string{"password": p} }
	type state struct {
		Enabled   bool `json:"enabled"`
		TOTP      bool `json:"totp"`
		Email     bool `json:"email"`
		MailReady bool `json:"mail_ready"`
		Left      int  `json:"recovery_left"`
	}
	var st state
	c.do("GET", "/api/account/2fa", nil, &st)
	if st.MailReady || st.Enabled {
		t.Fatalf("new account %+v", st)
	}
	if code := c.do("POST", "/api/account/2fa/email", withPassword("password123"), nil); code != 409 {
		t.Fatalf("email codes without mail settings = %d", code)
	}
	settings := map[string]any{"host": "smtp.example.com", "port": 25, "tls_mode": "none", "from": "keel@example.com"}
	if code := c.do("PUT", "/api/smtp", settings, nil); code != 200 {
		t.Fatalf("smtp = %d", code)
	}

	// Turning email codes on: the code goes to the login address.
	if code := c.do("POST", "/api/account/2fa/email", withPassword("password123"), nil); code != 200 || len(sent) != 1 || sent[0].To != "owner@example.com" {
		t.Fatalf("setup = %d %+v", code, sent)
	}
	setupCode := lastCode()
	if code := c.do("POST", "/api/account/2fa/email/confirm", map[string]string{"code": otherCode(setupCode)}, nil); code != 422 {
		t.Fatalf("wrong setup code = %d", code)
	}
	var on struct {
		Codes []string `json:"recovery_codes"`
	}
	if code := c.do("POST", "/api/account/2fa/email/confirm", map[string]string{"code": setupCode}, &on); code != 200 || len(on.Codes) != 10 {
		t.Fatalf("confirm = %d %+v", code, on)
	}
	if code := c.do("POST", "/api/account/2fa/email/confirm", map[string]string{"code": setupCode}, nil); code != 422 {
		t.Fatalf("setup code used twice = %d", code)
	}
	c.do("GET", "/api/account/2fa", nil, &st)
	if !st.Enabled || !st.Email || st.TOTP || st.Left != 10 || !st.MailReady {
		t.Fatalf("after turning on %+v", st)
	}

	// Logging in with an emailed code.
	second := func(cl *client, method, code string) int {
		return cl.do("POST", "/api/auth/2fa", map[string]string{"method": method, "code": code}, nil)
	}
	b := login2(t, srv.URL, "email,recovery")
	if code := second(b, "email", "123456"); code != 401 {
		t.Fatalf("email code before one was sent = %d", code)
	}
	var sentTo struct {
		SentTo string `json:"sent_to"`
	}
	if code := b.do("POST", "/api/auth/2fa/email", nil, &sentTo); code != 200 || sentTo.SentTo != "o••••@example.com" {
		t.Fatalf("send = %d %+v", code, sentTo)
	}
	if code := b.do("POST", "/api/auth/2fa/email", nil, nil); code != 429 {
		t.Fatalf("second send right away = %d", code)
	}
	loginCode := lastCode()
	// Another login's code doesn't work for this one.
	other := login2(t, srv.URL, "email,recovery")
	other.do("POST", "/api/auth/2fa/email", nil, nil)
	if otherLoginCode := lastCode(); otherLoginCode != loginCode {
		if code := second(b, "email", otherLoginCode); code != 401 {
			t.Fatalf("another login's code = %d", code)
		}
	}
	if code := second(b, "email", loginCode); code != 200 {
		t.Fatalf("email code = %d", code)
	}
	if code := b.do("GET", "/api/auth/me", nil, nil); code != 200 {
		t.Fatalf("/me after email code = %d", code)
	}
	// A code sent without a pending login, or after it ended, does nothing.
	if code := newClient(t, srv.URL).do("POST", "/api/auth/2fa/email", nil, nil); code != 401 {
		t.Fatalf("send without a login = %d", code)
	}

	// Adding an authenticator app keeps the recovery codes.
	var setup struct {
		Secret string `json:"secret"`
	}
	c.do("POST", "/api/account/2fa/totp", withPassword("password123"), &setup)
	secret, _ := b32.DecodeString(setup.Secret)
	var second2 struct {
		Codes []string `json:"recovery_codes"`
	}
	if code := c.do("POST", "/api/account/2fa/totp/confirm", map[string]string{"code": totpCode(secret, time.Now().Unix()/totpPeriod)}, &second2); code != 200 || second2.Codes != nil {
		t.Fatalf("second method = %d %+v", code, second2)
	}
	c.do("GET", "/api/account/2fa", nil, &st)
	if !st.TOTP || !st.Email || st.Left != 10 {
		t.Fatalf("both methods %+v", st)
	}
	login2(t, srv.URL, "totp,email,recovery")

	// Turning one off keeps the codes; turning the last off drops them.
	c.do("POST", "/api/account/2fa/email/disable", withPassword("password123"), nil)
	c.do("GET", "/api/account/2fa", nil, &st)
	if st.Email || !st.TOTP || st.Left != 10 {
		t.Fatalf("email off %+v", st)
	}
	c.do("POST", "/api/account/2fa/totp/disable", withPassword("password123"), nil)
	c.do("GET", "/api/account/2fa", nil, &st)
	if st.Enabled || st.Left != 0 {
		t.Fatalf("all off %+v", st)
	}
	if code := second(other, "recovery", on.Codes[0]); code != 401 {
		t.Fatalf("recovery code after turning off = %d", code)
	}
}

// login2 logs in with the password and checks the methods offered.
func login2(t *testing.T, url, methods string) *client {
	t.Helper()
	b := newClient(t, url)
	var res struct {
		TwoFactor []string `json:"two_factor"`
	}
	if code := b.do("POST", "/api/auth/login", credentials{"owner@example.com", "password123"}, &res); code != 200 ||
		strings.Join(res.TwoFactor, ",") != methods {
		t.Fatalf("login = %d %+v, want %s", code, res, methods)
	}
	return b
}

// otherCode is a 6-digit code that isn't code.
func otherCode(code string) string {
	if code == "000000" {
		return "000001"
	}
	return "000000"
}
