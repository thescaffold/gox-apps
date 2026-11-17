package provider

import (
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func sendTo(t *testing.T, c SMTPConfig, to string) error {
	t.Helper()
	return SendSMTP(context.Background(), c, EmailMessage{
		To: to, Subject: "Your code: 123456 — Grüße",
		HTML: `<p>Hello Ada,</p><p>Your code is <b>123456</b>.</p><a href="https://app.example.test/verify?x=1">Verify</a>`,
	})
}

func stepOf(t *testing.T, err error) string {
	t.Helper()
	var se *SMTPError
	if !errors.As(err, &se) {
		t.Fatalf("not an SMTPError: %v", err)
	}
	return se.Step
}

func TestSMTPSendsOverSTARTTLSWithPlainAuth(t *testing.T) {
	f := newFakeSMTP(t, nil)
	if err := sendTo(t, f.config(), "ada@example.test"); err != nil {
		t.Fatalf("send: %v", err)
	}
	cmds, msgs := f.got()
	if !f.tlsSeen {
		t.Fatal("the session never started TLS")
	}
	want := []string{"EHLO", "STARTTLS", "EHLO", "AUTH PLAIN", "MAIL FROM:<no-reply@example.test>", "RCPT TO:<ada@example.test>", "DATA", "QUIT"}
	if len(cmds) != len(want) {
		t.Fatalf("commands %q, want %q", cmds, want)
	}
	for i, w := range want {
		if !strings.HasPrefix(cmds[i], w) {
			t.Fatalf("command %d = %q, want %q (all: %q)", i, cmds[i], w, cmds)
		}
	}
	if len(msgs) != 1 {
		t.Fatalf("%d messages", len(msgs))
	}
	m, err := mail.ReadMessage(strings.NewReader(msgs[0]))
	if err != nil {
		t.Fatal(err)
	}
	dec := new(mime.WordDecoder)
	subj, _ := dec.DecodeHeader(m.Header.Get("Subject"))
	from, _ := dec.DecodeHeader(m.Header.Get("From"))
	if subj != "Your code: 123456 — Grüße" || from != `"Origine" <no-reply@example.test>` || m.Header.Get("To") != "<ada@example.test>" {
		t.Fatalf("headers: subject %q from %q to %q", subj, from, m.Header.Get("To"))
	}
	if id := m.Header.Get("Message-ID"); !strings.HasPrefix(id, "<") || !strings.HasSuffix(id, "@example.test>") {
		t.Fatalf("Message-ID %q", id)
	}
	if _, err := mail.ParseDate(m.Header.Get("Date")); err != nil {
		t.Fatalf("Date %q: %v", m.Header.Get("Date"), err)
	}
	mt, params, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if mt != "multipart/alternative" {
		t.Fatalf("Content-Type %q", m.Header.Get("Content-Type"))
	}
	mr := multipart.NewReader(m.Body, params["boundary"])
	var types, bodies []string
	for {
		p, err := mr.NextPart() // decodes quoted-printable
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		types = append(types, strings.SplitN(p.Header.Get("Content-Type"), ";", 2)[0])
		bodies = append(bodies, string(b))
	}
	if len(types) != 2 || types[0] != "text/plain" || types[1] != "text/html" {
		t.Fatalf("parts %q", types)
	}
	if !strings.Contains(bodies[0], "Your code is 123456.") || !strings.Contains(bodies[0], "Verify (https://app.example.test/verify?x=1)") || strings.Contains(bodies[0], "<") {
		t.Fatalf("text part:\n%s", bodies[0])
	}
	if !strings.Contains(bodies[1], "<b>123456</b>") {
		t.Fatalf("html part:\n%s", bodies[1])
	}
}

func TestSMTPLoginAuthAndImplicitTLS(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) { f.implicit = true })
	c := f.config()
	c.Auth = SMTPAuthLogin
	if err := sendTo(t, c, "ada@example.test"); err != nil {
		t.Fatalf("send: %v", err)
	}
	cmds, msgs := f.got()
	if len(msgs) != 1 || cmds[1] != "AUTH LOGIN" {
		t.Fatalf("commands %q, %d messages", cmds, len(msgs))
	}
	for _, c := range cmds {
		if c == "STARTTLS" {
			t.Fatal("STARTTLS inside implicit TLS")
		}
	}
}

func TestSMTPRequiresSTARTTLSUnlessToldNone(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) { f.starttls = false; f.user = "" })
	c := f.config()
	c.Auth = SMTPAuthNone
	err := sendTo(t, c, "ada@example.test")
	if err == nil || stepOf(t, err) != "tls" || !strings.Contains(err.Error(), "does not offer STARTTLS") {
		t.Fatalf("a server without STARTTLS: %v", err)
	}
	if _, msgs := f.got(); len(msgs) != 0 {
		t.Fatal("the message went out in clear")
	}
	// a local relay, said so explicitly
	c.TLS = SMTPNoTLS
	if err := sendTo(t, c, "ada@example.test"); err != nil {
		t.Fatalf("tls none: %v", err)
	}
}

func TestSMTPRefusesAuthWithoutTLS(t *testing.T) {
	_, err := SMTPConfigFromEnv(env(map[string]string{
		"NOTIFICATION_SMTP_HOST": "relay.example.test", "NOTIFICATION_SMTP_TLS": "none",
		"NOTIFICATION_SMTP_USERNAME": "u", "NOTIFICATION_SMTP_PASSWORD": "p", "NOTIFICATION_SMTP_FROM_EMAIL": "a@example.test",
	}))
	if err == nil || !strings.Contains(err.Error(), "needs TLS") {
		t.Fatalf("auth over none: %v", err)
	}
	// and the auth itself refuses a connection without TLS, whatever the settings say
	if _, _, err := (&plainAuth{"u", "p"}).Start(&smtp.ServerInfo{}); err == nil {
		t.Fatal("PLAIN started without TLS")
	}
	if _, _, err := (&loginAuth{"u", "p"}).Start(&smtp.ServerInfo{}); err == nil {
		t.Fatal("LOGIN started without TLS")
	}
}

func TestSMTPErrorsNameTheStepAndNeverThePassword(t *testing.T) {
	f := newFakeSMTP(t, nil)

	wrong := f.config()
	wrong.Password = "Wr0ng-Pa55word"
	err := sendTo(t, wrong, "ada@example.test")
	if err == nil || stepOf(t, err) != "auth" || !strings.Contains(err.Error(), "535") {
		t.Fatalf("bad password: %v", err)
	}
	if strings.Contains(err.Error(), wrong.Password) || strings.Contains(err.Error(), f.pass) {
		t.Fatalf("the error carries the password: %v", err)
	}

	err = sendTo(t, f.config(), "nobody@example.test")
	if err == nil || stepOf(t, err) != "recipient" || !strings.Contains(err.Error(), "nobody@example.test") || !strings.Contains(err.Error(), "550") {
		t.Fatalf("refused recipient: %v", err)
	}

	noCA := f.config()
	noCA.CAFile = ""
	if err := sendTo(t, noCA, "ada@example.test"); err == nil || stepOf(t, err) != "tls" {
		t.Fatalf("an untrusted certificate: %v", err)
	}

	dns := f.config()
	dns.Host = "no-such-host.invalid"
	if err := sendTo(t, dns, "ada@example.test"); err == nil || stepOf(t, err) != "dns" {
		t.Fatalf("an unknown host: %v", err)
	}

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	refused := f.config()
	refused.Port = closed
	if err := sendTo(t, refused, "ada@example.test"); err == nil || stepOf(t, err) != "connect" {
		t.Fatalf("a closed port: %v", err)
	}

	if err := sendTo(t, f.config(), "not an address"); err == nil || stepOf(t, err) != "recipient" {
		t.Fatalf("a bad address: %v", err)
	}
}

func TestSMTPConnectTimeout(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) { f.silent = true })
	c := f.config()
	c.ConnectTimeout = 300 * time.Millisecond
	start := time.Now()
	err := sendTo(t, c, "ada@example.test")
	if err == nil || stepOf(t, err) != "connect" {
		t.Fatalf("a server that never greets: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v with a 300ms connect timeout", d)
	}
}

func TestCheckSMTPStopsBeforeSending(t *testing.T) {
	f := newFakeSMTP(t, nil)
	got, err := CheckSMTP(context.Background(), f.config())
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !strings.Contains(got, "STARTTLS") || !strings.Contains(got, "signed in as relay@example.test (PLAIN)") || !strings.Contains(got, "TLS 1.") {
		t.Fatalf("summary %q", got)
	}
	cmds, msgs := f.got()
	for _, c := range cmds {
		if strings.HasPrefix(c, "MAIL") || strings.HasPrefix(c, "RCPT") || c == "DATA" {
			t.Fatalf("the check went on to %q", c)
		}
	}
	if len(msgs) != 0 || cmds[len(cmds)-1] != "QUIT" {
		t.Fatalf("commands %q", cmds)
	}
	bad := f.config()
	bad.Password = "nope-nope"
	if _, err := CheckSMTP(context.Background(), bad); err == nil || stepOf(t, err) != "auth" {
		t.Fatalf("check with a bad password: %v", err)
	}
}

func TestSMTPConfigFromEnvDefaults(t *testing.T) {
	c, err := SMTPConfigFromEnv(env(map[string]string{
		"NOTIFICATION_SMTP_HOST": "smtp.example.test", "NOTIFICATION_SMTP_FROM_EMAIL": "no-reply@example.test",
		"NOTIFICATION_SMTP_USERNAME": "u", "NOTIFICATION_SMTP_PASSWORD": "p\n",
	}))
	if c.Password != "p" {
		t.Fatalf("password %q", c.Password)
	}
	if err != nil || c.Port != 587 || c.TLS != SMTPStartTLS || c.Auth != SMTPAuthPlain || c.ConnectTimeout != 10*time.Second || c.SendTimeout != 30*time.Second {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = SMTPConfigFromEnv(env(map[string]string{
		"NOTIFICATION_SMTP_HOST": "smtp.example.test", "NOTIFICATION_SMTP_PORT": "465", "NOTIFICATION_SMTP_FROM_EMAIL": "no-reply@example.test",
	}))
	if err != nil || c.TLS != SMTPImplicit || c.Auth != SMTPAuthNone {
		t.Fatalf("port 465: %+v %v", c, err)
	}
	for name, e := range map[string]map[string]string{
		"no host":     {"NOTIFICATION_SMTP_FROM_EMAIL": "a@example.test"},
		"no from":     {"NOTIFICATION_SMTP_HOST": "h"},
		"bad tls":     {"NOTIFICATION_SMTP_HOST": "h", "NOTIFICATION_SMTP_FROM_EMAIL": "a@example.test", "NOTIFICATION_SMTP_TLS": "maybe"},
		"bad auth":    {"NOTIFICATION_SMTP_HOST": "h", "NOTIFICATION_SMTP_FROM_EMAIL": "a@example.test", "NOTIFICATION_SMTP_AUTH": "cram-md5"},
		"no password": {"NOTIFICATION_SMTP_HOST": "h", "NOTIFICATION_SMTP_FROM_EMAIL": "a@example.test", "NOTIFICATION_SMTP_USERNAME": "u"},
		"bad port":    {"NOTIFICATION_SMTP_HOST": "h", "NOTIFICATION_SMTP_FROM_EMAIL": "a@example.test", "NOTIFICATION_SMTP_PORT": "x"},
		"bad from":    {"NOTIFICATION_SMTP_HOST": "h", "NOTIFICATION_SMTP_FROM_EMAIL": "a@example.test>\r\nBcc: x@y"},
	} {
		if _, err := SMTPConfigFromEnv(env(e)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func TestBuildMessageKeepsHeadersOnTheirLines(t *testing.T) {
	b, err := buildMessage(mail.Address{Name: "Ori\r\nBcc: x@example.test", Address: "a@example.test"}, mail.Address{Address: "b@example.test"},
		EmailMessage{Subject: "hi\r\nBcc: evil@example.test", Text: "only text"}, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	m, err := mail.ReadMessage(strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Header.Get("Bcc") != "" {
		t.Fatalf("a header was injected:\n%s", b)
	}
	if ct := m.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("text-only message is %q", ct)
	}
}

func TestEmailProviderSMTPRecordsTheProviderAndTheError(t *testing.T) {
	resetCircuits()
	f := newFakeSMTP(t, nil)
	c := f.config()
	for k, v := range map[string]string{
		"NOTIFICATION_SMTP_HOST": c.Host, "NOTIFICATION_SMTP_PORT": strconv.Itoa(c.Port), "NOTIFICATION_SMTP_CA_FILE": c.CAFile,
		"NOTIFICATION_SMTP_USERNAME": c.Username, "NOTIFICATION_SMTP_PASSWORD": c.Password,
		"NOTIFICATION_SMTP_FROM_EMAIL": c.FromEmail, "NOTIFICATION_SMTP_CONNECT_TIMEOUT_SECS": "3",
	} {
		t.Setenv(k, v)
	}
	s := &ProviderService{smtp: &SMTPProvider{}}
	used, err := s.emailProviderErr("smtp", EmailMessage{To: "ada@example.test", Subject: "s", HTML: "<p>x</p>"})
	if err != nil || used != "smtp" {
		t.Fatalf("used %q, %v", used, err)
	}
	used, err = s.emailProviderErr("smtp", EmailMessage{To: "nobody@example.test", Subject: "s", HTML: "<p>x</p>"})
	if err == nil || used != "smtp" || !strings.Contains(err.Error(), "smtp recipient") {
		t.Fatalf("used %q, %v", used, err)
	}
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
