package mail

import (
	"bufio"
	"context"
	"io"
	"mime/quotedprintable"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeSMTP accepts one message without TLS or AUTH and returns what it got.
func fakeSMTP(t *testing.T) (port int, got chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tp := textproto.NewConn(conn)
		tp.PrintfLine("220 fake ESMTP")
		var data strings.Builder
		for {
			line, err := tp.ReadLine()
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.Fields(line + " x")[0])
			switch cmd {
			case "EHLO", "HELO":
				tp.PrintfLine("250-fake\r\n250 8BITMIME")
			case "MAIL", "RCPT":
				data.WriteString(line + "\n")
				tp.PrintfLine("250 ok")
			case "DATA":
				tp.PrintfLine("354 go on")
				body, _ := io.ReadAll(tp.DotReader())
				data.Write(body)
				tp.PrintfLine("250 queued")
			case "QUIT":
				tp.PrintfLine("221 bye")
				got <- data.String()
				return
			default:
				tp.PrintfLine("502 no")
			}
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, got
}

func TestSend(t *testing.T) {
	port, got := fakeSMTP(t)
	s := Server{Host: "127.0.0.1", Port: port, TLSMode: None, From: "Keel <keel@example.com>"}
	err := Send(context.Background(), s, Message{To: "owner@example.com", Subject: "Server web-1 is offline — Keel", Body: "Line one\nCafé ümlaut\n"})
	if err != nil {
		t.Fatal(err)
	}
	var msg string
	select {
	case msg = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no message")
	}
	for _, want := range []string{"MAIL FROM:<keel@example.com>", "RCPT TO:<owner@example.com>", "From: \"Keel\" <keel@example.com>",
		"To: <owner@example.com>", "Subject: =?utf-8?q?", "Content-Type: text/plain; charset=utf-8", "Message-ID: <", "@example.com>"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message misses %q:\n%s", want, msg)
		}
	}
	body := msg[strings.Index(msg, "\r\n\r\n")+4:]
	text, _ := io.ReadAll(quotedprintable.NewReader(bufio.NewReader(strings.NewReader(body))))
	if !strings.Contains(string(text), "Café ümlaut") {
		t.Fatalf("body = %q", text)
	}
}

func TestValidate(t *testing.T) {
	good := Server{Host: "smtp.example.com", Port: 587, TLSMode: StartTLS, Username: "u", Password: "p", From: "keel@example.com"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Server){
		"password without TLS": func(s *Server) { s.TLSMode = None },
		"bad port":             func(s *Server) { s.Port = 0 },
		"url host":             func(s *Server) { s.Host = "smtp://x" },
		"bad mode":             func(s *Server) { s.TLSMode = "ssl" },
		"bad from":             func(s *Server) { s.From = "keel" },
		"newline in password":  func(s *Server) { s.Password = "a\r\nRCPT TO:<x@y>" },
	} {
		s := good
		change(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A header can't be smuggled in through the subject.
	port, _ := fakeSMTP(t)
	s := Server{Host: "127.0.0.1", Port: port, TLSMode: None, From: "keel@example.com"}
	if err := Send(context.Background(), s, Message{To: "a@example.com", Subject: "x\r\nBcc: z@example.com"}); err == nil {
		t.Fatal("sent a subject with a line break")
	}
	// A server that isn't there fails within the context.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if err := Send(ctx, Server{Host: "127.0.0.1", Port: dead, TLSMode: None, From: "keel@example.com"}, Message{To: "a@example.com", Subject: "x"}); err == nil ||
		!strings.Contains(err.Error(), "connecting to 127.0.0.1:"+strconv.Itoa(dead)) {
		t.Fatalf("dead server: %v", err)
	}
}
