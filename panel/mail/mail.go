// Package mail sends the panel's emails through the SMTP server set on the
// Settings page.
package mail

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// TLS modes.
const (
	StartTLS = "starttls" // plain connection upgraded with STARTTLS (usually port 587)
	TLS      = "tls"      // TLS from the start (usually port 465)
	None     = "none"     // no encryption: only without a password
)

// Server is how to reach an SMTP server.
type Server struct {
	Host     string
	Port     int
	TLSMode  string
	Username string
	Password string
	From     string // the sender address
}

var hostPattern = func(h string) bool {
	if h == "" || len(h) > 253 || strings.ContainsAny(h, " /:@\r\n") {
		return false
	}
	return true
}

// Validate checks the settings before they are used or saved.
func (s Server) Validate() error {
	if !hostPattern(s.Host) {
		return errors.New("the SMTP host must be a host name, such as smtp.example.com")
	}
	if s.Port < 1 || s.Port > 65535 {
		return errors.New("the SMTP port must be from 1 to 65535")
	}
	switch s.TLSMode {
	case StartTLS, TLS:
	case None:
		if s.Username != "" || s.Password != "" {
			return errors.New("a password is only sent over an encrypted connection: choose STARTTLS or TLS")
		}
	default:
		return errors.New("choose STARTTLS, TLS or no encryption")
	}
	if strings.ContainsAny(s.Username+s.Password, "\r\n") {
		return errors.New("the user name and password can't have line breaks")
	}
	if _, err := mail.ParseAddress(s.From); err != nil {
		return errors.New("the sender must be an email address, such as keel@example.com")
	}
	return nil
}

// Message is a plain-text email.
type Message struct {
	To      string
	Subject string
	Body    string
}

// Send delivers a message, giving up when ctx ends.
func Send(ctx context.Context, s Server, m Message) error {
	if err := s.Validate(); err != nil {
		return err
	}
	from, _ := mail.ParseAddress(s.From)
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return fmt.Errorf("%q is not an email address", m.To)
	}
	if strings.ContainsAny(m.Subject, "\r\n") {
		return errors.New("the subject can't have line breaks")
	}
	addr := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if s.TLSMode == TLS {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", addr, err)
	}
	// The whole exchange must end in time, whatever the server does.
	deadline := time.Now().Add(time.Minute)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("talking to %s: %w", addr, err)
	}
	defer c.Close()
	if s.TLSMode == StartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("%s doesn't offer STARTTLS", addr)
		}
		if err := c.StartTLS(&tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("STARTTLS with %s: %w", addr, err)
		}
	}
	if s.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
			return fmt.Errorf("logging in to %s: %w", addr, err)
		}
	}
	if err := c.Mail(from.Address); err != nil {
		return fmt.Errorf("sender refused: %w", err)
	}
	if err := c.Rcpt(to.Address); err != nil {
		return fmt.Errorf("recipient refused: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(compose(from, to, m)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("the server didn't accept the message: %w", err)
	}
	return c.Quit()
}

// compose builds the message: UTF-8 text, quoted-printable, with the headers
// mail providers expect.
func compose(from, to *mail.Address, m Message) []byte {
	id := make([]byte, 12)
	rand.Read(id)
	domain := from.Address[strings.LastIndex(from.Address, "@")+1:]
	var b strings.Builder
	header := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	header("From", from.String())
	header("To", to.String())
	header("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	header("Date", time.Now().Format(time.RFC1123Z))
	header("Message-ID", "<"+hex.EncodeToString(id)+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	header("Auto-Submitted", "auto-generated")
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	qp.Write([]byte(strings.ReplaceAll(m.Body, "\n", "\r\n")))
	qp.Close()
	return []byte(b.String())
}
