package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/panel/store"
	"golang.org/x/crypto/bcrypt"
	"rsc.io/qr"
)

// Two-factor login. A password login of a user with two-factor gets a
// pending session: it can only send a code, for pendingTTL and at most
// pendingAttempts tries, and becomes a real session (with a new token)
// when a code is right.

const (
	pendingTTL      = 10 * time.Minute
	pendingAttempts = 5
	totpPeriod      = 30
	recoveryCount   = 10
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// totpCode is the RFC 6238 code (HMAC-SHA1, 6 digits) for a time step.
func totpCode(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1_000_000)
}

// totpMatch finds the step a code belongs to, allowing one step of clock
// drift either way; 0 if none.
func totpMatch(secret []byte, code string, now time.Time) int64 {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != 6 {
		return 0
	}
	step := now.Unix() / totpPeriod
	for _, s := range []int64{step, step - 1, step + 1} {
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, s)), []byte(code)) == 1 {
			return s
		}
	}
	return 0
}

func totpURI(issuer, email string, secret []byte) string {
	v := url.Values{"secret": {b32.EncodeToString(secret)}, "issuer": {issuer}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}
	return "otpauth://totp/" + url.PathEscape(issuer+":"+email) + "?" + v.Encode()
}

// qrSVG draws text as a QR code.
func qrSVG(text string) (string, error) {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return "", err
	}
	const quiet = 4
	size := code.Size + 2*quiet
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, size, size, size, size)
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String(), nil
}

// newRecoveryCodes makes codes like "k3x9q-7m2pa" and their hashes.
func newRecoveryCodes() ([]string, [][]byte) {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789" // no look-alikes
	codes := make([]string, recoveryCount)
	hashes := make([][]byte, recoveryCount)
	for i := range codes {
		raw := make([]byte, 10)
		rand.Read(raw)
		var c strings.Builder
		for j, x := range raw {
			if j == 5 {
				c.WriteByte('-')
			}
			c.WriteByte(alphabet[int(x)%len(alphabet)])
		}
		codes[i] = c.String()
		hashes[i] = recoveryHash(codes[i])
	}
	return codes, hashes
}

func recoveryHash(code string) []byte {
	c := strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	h := sha256.Sum256([]byte(c))
	return h[:]
}

// twoFactorMethods lists what a user can finish a login with.
func twoFactorMethods(t store.TwoFactor) []string {
	var m []string
	if t.Passkeys > 0 {
		m = append(m, "passkey")
	}
	if t.TOTPSecret != nil {
		m = append(m, "totp")
	}
	if t.Email {
		m = append(m, "email")
	}
	if t.Enabled() {
		m = append(m, "recovery")
	}
	return m
}

func (a *API) issuer() string {
	if u, err := url.Parse(a.cfg.PublicURL); err == nil && u.Host != "" {
		return "Keel (" + u.Host + ")"
	}
	return "Keel"
}

// startPending gives the browser a pending session.
func (a *API) startPending(w http.ResponseWriter, r *http.Request, userID int64) error {
	tok := newToken()
	expires := time.Now().Add(pendingTTL)
	if err := a.store.CreatePendingSession(r.Context(), userID, hashToken(tok), expires); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: tok, Path: "/", Expires: expires,
		HttpOnly: true, Secure: a.secureCookies(), SameSite: http.SameSiteLaxMode,
	})
	return nil
}

// pendingMethods returns the methods of the browser's pending login, if any.
func (a *API) pendingMethods(r *http.Request) []string {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	u, err := a.store.PendingSessionUser(r.Context(), hashToken(c.Value))
	if err != nil {
		return nil
	}
	t, err := a.store.TwoFactor(r.Context(), u.ID)
	if err != nil {
		return nil
	}
	return twoFactorMethods(t)
}

// handleSecondFactor finishes a pending login.
func (a *API) handleSecondFactor(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Method string `json:"method"`
		Code   string `json:"code"`
		// Credential is the browser's answer for a passkey.
		Credential json.RawMessage `json:"credential"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	key := a.clientIP(r)
	if !a.logins.Allow(key) {
		writeError(w, http.StatusTooManyRequests, "too many failed logins; try again in a few minutes")
		return
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		writeError(w, http.StatusUnauthorized, "the login expired; log in again")
		return
	}
	pendingHash := hashToken(c.Value)
	p, err := a.store.PendingSessionAttempt(r.Context(), pendingHash)
	u, attempts := p.User, p.Attempts
	if isNotFound(err) {
		writeError(w, http.StatusUnauthorized, "the login expired; log in again")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	if attempts > pendingAttempts {
		a.store.DeleteSession(r.Context(), pendingHash)
		setAuditActor(r, u, "auth.2fa_failed")
		writeError(w, http.StatusUnauthorized, "too many wrong codes; log in again")
		return
	}
	t, err := a.store.TwoFactor(r.Context(), u.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	ok := false
	switch in.Method {
	case "totp":
		if secret, err := a.cfg.Secrets.Open(t.TOTPSecret); err == nil && t.Enabled() {
			if step := totpMatch(secret, in.Code, time.Now()); step != 0 {
				if ok, err = a.store.UseTOTPStep(r.Context(), u.ID, step); err != nil {
					internalError(w, err)
					return
				}
			}
		}
	case "email":
		ok = t.Email && p.EmailCodeHash != nil && p.EmailCodeExpires != nil && time.Now().Before(*p.EmailCodeExpires) &&
			subtle.ConstantTimeCompare(p.EmailCodeHash, emailCodeHash(pendingHash, in.Code)) == 1
	case "passkey":
		if t.Passkeys > 0 && p.WebAuthnSession != nil {
			// A challenge is answered once, right or wrong.
			if err := a.store.SetPendingWebAuthnSession(r.Context(), pendingHash, nil); err != nil {
				internalError(w, err)
				return
			}
			if ok, err = a.checkPasskeyLogin(r.Context(), u, p.WebAuthnSession, in.Credential); err != nil {
				internalError(w, err)
				return
			}
		}
	case "recovery":
		if t.Enabled() {
			if ok, err = a.store.UseRecoveryCode(r.Context(), u.ID, recoveryHash(in.Code)); err != nil {
				internalError(w, err)
				return
			}
		}
	default:
		writeError(w, http.StatusBadRequest, "unknown method")
		return
	}
	if !ok {
		a.logins.Fail(key)
		setAuditActor(r, u, "auth.2fa_failed")
		writeError(w, http.StatusUnauthorized, "wrong code")
		return
	}
	a.logins.Reset(key)
	action := "auth.login"
	if in.Method == "recovery" {
		action = "auth.login_recovery"
	}
	setAuditActor(r, u, action)
	if err := a.store.DeleteSession(r.Context(), pendingHash); err != nil {
		internalError(w, err)
		return
	}
	if err := a.startSession(w, r, u.ID); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// checkPassword re-checks the logged in user's password before a security
// change, counted like a login attempt.
func (a *API) checkPassword(w http.ResponseWriter, r *http.Request, password string) bool {
	key := a.clientIP(r)
	if !a.logins.Allow(key) {
		writeError(w, http.StatusTooManyRequests, "too many wrong passwords; try again in a few minutes")
		return false
	}
	hash, err := a.store.PasswordHash(r.Context(), userFrom(r).ID)
	if err != nil {
		internalError(w, err)
		return false
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		a.logins.Fail(key)
		writeError(w, http.StatusForbidden, "wrong password")
		return false
	}
	return true
}

func (a *API) handleGetTwoFactor(w http.ResponseWriter, r *http.Request) {
	t, err := a.store.TwoFactor(r.Context(), userFrom(r).ID)
	if err != nil {
		internalError(w, err)
		return
	}
	_, err = a.store.GetSMTP(r.Context(), userFrom(r).ID)
	if err != nil && !isNotFound(err) {
		internalError(w, err)
		return
	}
	mailReady := err == nil
	keys, err := a.store.Passkeys(r.Context(), userFrom(r).ID)
	if err != nil {
		internalError(w, err)
		return
	}
	unavailable := ""
	if _, err := a.webAuthn(); err != nil {
		unavailable = err.Error()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": t.Enabled(), "totp": t.TOTPSecret != nil, "email": t.Email,
		"recovery_left": t.RecoveryLeft, "mail_ready": mailReady,
		"passkeys": keys, "passkeys_unavailable": unavailable,
	})
}

// handleSetupTOTP makes a new secret, kept aside until a code confirms it.
func (a *API) handleSetupTOTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) || !a.checkPassword(w, r, in.Password) {
		return
	}
	u := userFrom(r)
	secret := make([]byte, 20)
	rand.Read(secret)
	if err := a.store.SetTOTPPending(r.Context(), u.ID, a.cfg.Secrets.Seal(secret)); err != nil {
		internalError(w, err)
		return
	}
	uri := totpURI(a.issuer(), u.Email, secret)
	svg, err := qrSVG(uri)
	if err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"secret": b32.EncodeToString(secret), "uri": uri, "qr_svg": svg})
}

// handleConfirmTOTP turns two-factor on once a code from the new secret is
// right, and returns the recovery codes, shown this once.
func (a *API) handleConfirmTOTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	t, err := a.store.TwoFactor(r.Context(), u.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	secret, err := a.cfg.Secrets.Open(t.TOTPPending)
	if t.TOTPPending == nil || err != nil {
		writeError(w, http.StatusConflict, "start the setup again")
		return
	}
	step := totpMatch(secret, in.Code, time.Now())
	if step == 0 {
		writeError(w, http.StatusUnprocessableEntity, "wrong code; check the time on your phone and try the next code")
		return
	}
	codes, hashes := newRecoveryCodes()
	made, err := a.store.EnableTOTP(r.Context(), u.ID, t.TOTPPending, step, hashes)
	if isNotFound(err) {
		writeError(w, http.StatusConflict, "start the setup again")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	writeRecoveryCodes(w, made, codes)
}

func (a *API) handleDisableTOTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) || !a.checkPassword(w, r, in.Password) {
		return
	}
	if err := a.store.DisableTOTP(r.Context(), userFrom(r).ID); err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleNewRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) || !a.checkPassword(w, r, in.Password) {
		return
	}
	u := userFrom(r)
	t, err := a.store.TwoFactor(r.Context(), u.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	if !t.Enabled() {
		writeError(w, http.StatusConflict, "turn on two-factor login first")
		return
	}
	codes, hashes := newRecoveryCodes()
	if err := a.store.ReplaceRecoveryCodes(r.Context(), u.ID, hashes); err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"recovery_codes": codes})
}

// writeRecoveryCodes answers turning a method on: with the new recovery
// codes, shown this once, when it was the user's first method.
func writeRecoveryCodes(w http.ResponseWriter, made bool, codes []string) {
	if !made {
		codes = nil
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"recovery_codes": codes})
}

// Email codes: 6 digits, good for emailCodeTTL, kept as a hash salted with
// what they are for (a pending session's token hash, or the user's id).

const emailCodeTTL = 10 * time.Minute

func newEmailCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

func emailCodeHash(salt []byte, code string) []byte {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte(strings.ReplaceAll(strings.TrimSpace(code), " ", "")))
	return h.Sum(nil)
}

func setupSalt(userID int64) []byte { return []byte(fmt.Sprintf("email-2fa-setup:%d", userID)) }

func emailCodeBody(code, purpose, ip string) string {
	return fmt.Sprintf(`Your Keel code is %s

Type it in the panel to %s. It works for 10 minutes. The request came from %s.

If this wasn't you, someone knows your Keel password: change it.
`, code, purpose, ip)
}

// handleSendLoginEmail emails a code for the browser's pending login.
func (a *API) handleSendLoginEmail(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		writeError(w, http.StatusUnauthorized, "the login expired; log in again")
		return
	}
	pendingHash := hashToken(c.Value)
	code := newEmailCode()
	u, err := a.store.SetPendingEmailCode(r.Context(), pendingHash, emailCodeHash(pendingHash, code), time.Now().Add(emailCodeTTL))
	switch {
	case errors.Is(err, store.ErrTooSoon):
		writeError(w, http.StatusTooManyRequests, "a code was sent a moment ago; check your inbox, or wait 30 seconds")
		return
	case isNotFound(err):
		writeError(w, http.StatusUnauthorized, "the login expired; log in again")
		return
	case err != nil:
		internalError(w, err)
		return
	}
	setAuditActor(r, u, "auth.2fa_email_sent")
	if err := a.mailTo(r.Context(), u.ID, u.Email, "Your Keel login code", emailCodeBody(code, "finish logging in", a.clientIP(r))); err != nil {
		log.Printf("emailing a login code to user %d: %v", u.ID, err)
		writeError(w, http.StatusBadGateway, "the email couldn't be sent; use another method or a recovery code")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"sent_to": maskEmail(u.Email)})
}

// maskEmail shows enough of an address to recognize it.
func maskEmail(e string) string {
	at := strings.LastIndexByte(e, '@')
	if at < 1 {
		return e
	}
	return e[:1] + strings.Repeat("•", min(at-1, 6)) + e[at:]
}

// handleSetupEmail emails a code that turns email codes on.
func (a *API) handleSetupEmail(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) || !a.checkPassword(w, r, in.Password) {
		return
	}
	u := userFrom(r)
	code := newEmailCode()
	if err := a.store.SetEmailSetupCode(r.Context(), u.ID, emailCodeHash(setupSalt(u.ID), code), time.Now().Add(emailCodeTTL)); err != nil {
		internalError(w, err)
		return
	}
	err := a.mailTo(r.Context(), u.ID, u.Email, "Your Keel code", emailCodeBody(code, "turn on email codes", a.clientIP(r)))
	if errors.Is(err, errNoMail) {
		writeError(w, http.StatusConflict, "set up email in Settings first")
		return
	} else if err != nil {
		writeError(w, http.StatusBadGateway, "sending failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"sent_to": u.Email})
}

func (a *API) handleConfirmEmail(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := userFrom(r)
	codes, hashes := newRecoveryCodes()
	made, err := a.store.EnableEmail2FA(r.Context(), u.ID, emailCodeHash(setupSalt(u.ID), in.Code), hashes)
	if errors.Is(err, store.ErrWrongCode) {
		writeError(w, http.StatusUnprocessableEntity, "wrong or expired code; send a new one if it keeps failing")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	writeRecoveryCodes(w, made, codes)
}

func (a *API) handleDisableEmail(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) || !a.checkPassword(w, r, in.Password) {
		return
	}
	if err := a.store.DisableEmail2FA(r.Context(), userFrom(r).ID); err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
