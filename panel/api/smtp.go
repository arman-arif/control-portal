package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	netmail "net/mail"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/panel/mail"
	"github.com/arman-arif/control-portal/panel/store"
)

type smtpInput struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	TLSMode    string `json:"tls_mode"`
	Username   string `json:"username"`
	Password   string `json:"password"` // empty: keep the saved one
	From       string `json:"from"`
	AlertEmail string `json:"alert_email"`
	To         string `json:"to"` // test only
	// Alerts are the alerts to send; all of them when left out.
	Alerts *store.Alerts `json:"alerts"`
}

func (in smtpInput) server(password string) mail.Server {
	return mail.Server{
		Host: strings.TrimSpace(in.Host), Port: in.Port, TLSMode: in.TLSMode,
		Username: strings.TrimSpace(in.Username), Password: password, From: strings.TrimSpace(in.From),
	}
}

// savedSMTPPassword is the saved password, or "" when there is none.
func (a *API) savedSMTPPassword(ctx context.Context, userID int64) (string, error) {
	sealed, err := a.store.SMTPPassword(ctx, userID)
	if isNotFound(err) || sealed == nil {
		return "", nil
	} else if err != nil {
		return "", err
	}
	pw, err := a.cfg.Secrets.Open(sealed)
	return string(pw), err
}

// effectivePassword is the typed password, or the saved one when the field
// was left empty, for an account that logs in at all.
func (a *API) effectivePassword(ctx context.Context, userID int64, in smtpInput) (string, error) {
	if in.Password != "" || strings.TrimSpace(in.Username) == "" {
		return in.Password, nil
	}
	return a.savedSMTPPassword(ctx, userID)
}

func (a *API) handleGetSMTP(w http.ResponseWriter, r *http.Request) {
	m, err := a.store.GetSMTP(r.Context(), accountID(r))
	if isNotFound(err) {
		writeJSON(w, http.StatusOK, nil)
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (a *API) handleSaveSMTP(w http.ResponseWriter, r *http.Request) {
	var in smtpInput
	if !readJSON(w, r, &in) {
		return
	}
	ctx, userID := r.Context(), accountID(r)
	password, err := a.effectivePassword(ctx, userID, in)
	if err != nil {
		internalError(w, err)
		return
	}
	s := in.server(password)
	if err := s.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	alert := strings.TrimSpace(in.AlertEmail)
	if alert != "" {
		if _, err := netmail.ParseAddress(alert); err != nil {
			writeError(w, http.StatusBadRequest, "alerts must go to an email address")
			return
		}
	}
	var sealed []byte
	if s.Password != "" {
		sealed = a.cfg.Secrets.Seal([]byte(s.Password))
	}
	alerts := store.Alerts{Offline: true, Disk: true, Load: true, Cert: true}
	if in.Alerts != nil {
		alerts = *in.Alerts
	}
	m := store.SMTP{Host: s.Host, Port: s.Port, TLSMode: s.TLSMode, Username: s.Username, From: s.From, AlertEmail: alert, Alerts: alerts}
	if err := a.store.SaveSMTP(ctx, userID, m, false, sealed); err != nil {
		internalError(w, err)
		return
	}
	saved, err := a.store.GetSMTP(ctx, userID)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (a *API) handleDeleteSMTP(w http.ResponseWriter, r *http.Request) {
	if err := a.store.DeleteSMTP(r.Context(), accountID(r)); err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTestSMTP sends a test email with the given settings, saved or not.
func (a *API) handleTestSMTP(w http.ResponseWriter, r *http.Request) {
	var in smtpInput
	if !readJSON(w, r, &in) {
		return
	}
	ctx, user, account := r.Context(), userFrom(r), accountID(r)
	password, err := a.effectivePassword(ctx, account, in)
	if err != nil {
		internalError(w, err)
		return
	}
	to := strings.TrimSpace(in.To)
	if to == "" {
		to = strings.TrimSpace(in.AlertEmail)
	}
	if to == "" {
		to = user.Email
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = a.cfg.SendMail(sctx, in.server(password), mail.Message{
		To:      to,
		Subject: "Keel test email",
		Body: fmt.Sprintf("This is a test email from your Keel panel at %s.\n\nIf you can read it, Keel can send you alerts.\n",
			a.cfg.PublicURL),
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"sent_to": to})
}

// errNoMail means an account hasn't set up email.
var errNoMail = errors.New("email isn't set up")

// sendAccountMail sends a message to an account's alert address with its
// saved settings.
func (a *API) sendAccountMail(ctx context.Context, userID int64, fallbackTo, subject, body string) error {
	m, err := a.store.GetSMTP(ctx, userID)
	if isNotFound(err) {
		return errNoMail
	} else if err != nil {
		return err
	}
	password, err := a.savedSMTPPassword(ctx, userID)
	if err != nil {
		return err
	}
	to := m.AlertEmail
	if to == "" {
		to = fallbackTo
	}
	return a.mailWith(ctx, m, password, to, subject, body)
}

// mailTo sends a message to one address with an account's saved settings.
func (a *API) mailTo(ctx context.Context, accountID int64, to, subject, body string) error {
	m, err := a.store.GetSMTP(ctx, accountID)
	if isNotFound(err) {
		return errNoMail
	} else if err != nil {
		return err
	}
	password, err := a.savedSMTPPassword(ctx, accountID)
	if err != nil {
		return err
	}
	return a.mailWith(ctx, m, password, to, subject, body)
}

func (a *API) mailWith(ctx context.Context, m store.SMTP, password, to, subject, body string) error {
	s := mail.Server{Host: m.Host, Port: m.Port, TLSMode: m.TLSMode, Username: m.Username, Password: password, From: m.From}
	return a.cfg.SendMail(ctx, s, mail.Message{To: to, Subject: subject, Body: body})
}
