package provider

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The SMTP provider sends email through any SMTP server: a company relay, a
// mail service's SMTP endpoint, or a local relay. It is chosen like the other
// providers, by name (NOTIFICATION_EMAIL_DEFAULT_PROVIDER=smtp, or
// NOTIFICATION_DEFAULT_PROVIDER), and configured by its own settings, read
// when a message is sent:
//
//	NOTIFICATION_SMTP_HOST                 the server (required)
//	NOTIFICATION_SMTP_PORT                 587 with starttls, 465 with implicit, 25 with none
//	NOTIFICATION_SMTP_TLS                  starttls (default; required, never opportunistic),
//	                                       implicit (TLS from the first byte, port 465), or
//	                                       none (plain text, only for a local relay)
//	NOTIFICATION_SMTP_CA_FILE              PEM certificates trusted besides the system's
//	NOTIFICATION_SMTP_AUTH                 plain or login (over TLS only), or none; plain
//	                                       when a username is set, none otherwise
//	NOTIFICATION_SMTP_USERNAME / _PASSWORD the sign-in
//	NOTIFICATION_SMTP_FROM_EMAIL / _NAME   the sender (the address is required)
//	NOTIFICATION_SMTP_HELO_NAME            the name given in EHLO (default: this host's name)
//	NOTIFICATION_SMTP_CONNECT_TIMEOUT_SECS connecting, TLS and signing in (default 10)
//	NOTIFICATION_SMTP_SEND_TIMEOUT_SECS    handing over one message (default 30)
//
// Errors say which step failed (the settings, DNS, connecting, TLS, signing
// in, the sender, a refused recipient, the message) and never carry the
// password.

// SMTP TLS modes.
const (
	SMTPStartTLS = "starttls"
	SMTPImplicit = "implicit"
	SMTPNoTLS    = "none"
)

// SMTP sign-in methods.
const (
	SMTPAuthPlain = "plain"
	SMTPAuthLogin = "login"
	SMTPAuthNone  = "none"
)

// SMTPConfig is one SMTP server and how to reach it.
type SMTPConfig struct {
	Host           string
	Port           int
	TLS            string // SMTPStartTLS, SMTPImplicit or SMTPNoTLS
	CAFile         string
	Auth           string // SMTPAuthPlain, SMTPAuthLogin or SMTPAuthNone
	Username       string
	Password       string
	FromEmail      string
	FromName       string
	HeloName       string
	ConnectTimeout time.Duration
	SendTimeout    time.Duration
}

// Addr is host:port.
func (c SMTPConfig) Addr() string { return net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) }

// SMTPConfigFromEnv reads the NOTIFICATION_SMTP_* settings (getenv nil means
// os.Getenv) and checks them.
func SMTPConfigFromEnv(getenv func(string) string) (SMTPConfig, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	get := func(k string) string { return strings.TrimSpace(getenv("NOTIFICATION_SMTP_" + k)) }
	c := SMTPConfig{
		Host:     get("HOST"),
		TLS:      strings.ToLower(get("TLS")),
		CAFile:   get("CA_FILE"),
		Auth:     strings.ToLower(get("AUTH")),
		Username: get("USERNAME"),
		// a password may start or end with a space, but not with the line break a Secret made
		// from a file often keeps
		Password:  strings.TrimRight(getenv("NOTIFICATION_SMTP_PASSWORD"), "\r\n"),
		FromEmail: get("FROM_EMAIL"),
		FromName:  get("FROM_NAME"),
		HeloName:  get("HELO_NAME"),
	}
	cfgErr := func(format string, a ...any) (SMTPConfig, error) {
		return c, &SMTPError{Step: "settings", Host: c.Host, msg: fmt.Sprintf(format, a...)}
	}
	if p := get("PORT"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return cfgErr("NOTIFICATION_SMTP_PORT %q is not a port", p)
		}
		c.Port = n
	}
	if c.TLS == "" {
		c.TLS = SMTPStartTLS
		if c.Port == 465 {
			c.TLS = SMTPImplicit
		}
	}
	if c.Auth == "" {
		c.Auth = SMTPAuthNone
		if c.Username != "" {
			c.Auth = SMTPAuthPlain
		}
	}
	for k, d := range map[string]*time.Duration{"CONNECT_TIMEOUT_SECS": &c.ConnectTimeout, "SEND_TIMEOUT_SECS": &c.SendTimeout} {
		if v := get(k); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return cfgErr("NOTIFICATION_SMTP_%s %q is not a number of seconds", k, v)
			}
			*d = time.Duration(n) * time.Second
		}
	}
	return c, c.normalize()
}

// normalize fills defaults and checks the settings.
func (c *SMTPConfig) normalize() error {
	bad := func(format string, a ...any) error {
		return &SMTPError{Step: "settings", Host: c.Host, msg: fmt.Sprintf(format, a...)}
	}
	if c.TLS == "" {
		c.TLS = SMTPStartTLS
	}
	if c.Auth == "" {
		c.Auth = SMTPAuthNone
	}
	if c.ConnectTimeout <= 0 {
		c.ConnectTimeout = 10 * time.Second
	}
	if c.SendTimeout <= 0 {
		c.SendTimeout = 30 * time.Second
	}
	if c.Host == "" {
		return bad("NOTIFICATION_SMTP_HOST is not set")
	}
	switch c.TLS {
	case SMTPStartTLS, SMTPImplicit, SMTPNoTLS:
	default:
		return bad("NOTIFICATION_SMTP_TLS %q is not starttls, implicit or none", c.TLS)
	}
	if c.Port == 0 {
		c.Port = map[string]int{SMTPStartTLS: 587, SMTPImplicit: 465, SMTPNoTLS: 25}[c.TLS]
	}
	switch c.Auth {
	case SMTPAuthNone:
	case SMTPAuthPlain, SMTPAuthLogin:
		if c.TLS == SMTPNoTLS {
			return bad("NOTIFICATION_SMTP_AUTH=%s needs TLS: with NOTIFICATION_SMTP_TLS=none the password would cross the network in clear", c.Auth)
		}
		if c.Username == "" || c.Password == "" {
			return bad("NOTIFICATION_SMTP_AUTH=%s needs NOTIFICATION_SMTP_USERNAME and NOTIFICATION_SMTP_PASSWORD", c.Auth)
		}
	default:
		return bad("NOTIFICATION_SMTP_AUTH %q is not plain, login or none", c.Auth)
	}
	if c.FromEmail == "" {
		return bad("NOTIFICATION_SMTP_FROM_EMAIL is not set")
	}
	if _, err := mail.ParseAddress(c.FromEmail); err != nil || strings.ContainsAny(c.FromEmail, "<>\r\n") {
		return bad("NOTIFICATION_SMTP_FROM_EMAIL %q is not an email address", c.FromEmail)
	}
	if c.HeloName == "" {
		if h, err := os.Hostname(); err == nil && h != "" && !strings.ContainsAny(h, " \r\n") {
			c.HeloName = h
		} else {
			c.HeloName = "localhost"
		}
	}
	return nil
}

// SMTPError is a failed SMTP step. Step is one of settings, dns, connect,
// tls, ehlo, auth, sender, recipient, message.
type SMTPError struct {
	Step string
	Host string
	msg  string
}

func (e *SMTPError) Error() string {
	if e.Host == "" {
		return "smtp " + e.Step + ": " + e.msg
	}
	return "smtp " + e.Step + " (" + e.Host + "): " + e.msg
}

// fail builds the error of a step, with the password (and its encodings) taken
// out of whatever the underlying error says.
func (c SMTPConfig) fail(step, what string, err error) error {
	msg := what
	if err != nil {
		msg = what + ": " + err.Error()
	}
	if c.Password != "" {
		msg = strings.ReplaceAll(msg, c.Password, "[password]")
	}
	return &SMTPError{Step: step, Host: c.Addr(), msg: msg}
}

func (c SMTPConfig) tlsConfig() (*tls.Config, error) {
	tc := &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, c.fail("settings", "reading NOTIFICATION_SMTP_CA_FILE", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, c.fail("settings", "NOTIFICATION_SMTP_CA_FILE "+c.CAFile+" holds no PEM certificate", nil)
		}
		tc.RootCAs = pool
	}
	return tc, nil
}

// smtpSession is an open, greeted and (when configured) signed-in connection.
type smtpSession struct {
	cfg    SMTPConfig
	conn   net.Conn
	client *smtp.Client
	tls    *tls.ConnectionState
}

// open connects, says EHLO, starts TLS and signs in, all within the connect
// timeout (or ctx's deadline, if sooner).
func (c SMTPConfig) open(ctx context.Context) (*smtpSession, error) {
	tc, err := c.tlsConfig()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(c.ConnectTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	dctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	d := net.Dialer{}
	conn, err := d.DialContext(dctx, "tcp", c.Addr())
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) {
			return nil, c.fail("dns", "looking up "+c.Host, dnsErr)
		}
		return nil, c.fail("connect", "connecting", err)
	}
	_ = conn.SetDeadline(deadline)
	s := &smtpSession{cfg: c, conn: conn}
	if c.TLS == SMTPImplicit {
		tconn := tls.Client(conn, tc)
		if err := tconn.HandshakeContext(dctx); err != nil {
			_ = conn.Close()
			return nil, c.fail("tls", "the TLS handshake failed", err)
		}
		st := tconn.ConnectionState()
		s.tls, s.conn = &st, tconn
	}
	cl, err := smtp.NewClient(s.conn, c.Host)
	if err != nil {
		_ = s.conn.Close()
		if c.TLS == SMTPImplicit || s.tls != nil {
			return nil, c.fail("connect", "no SMTP greeting", err)
		}
		return nil, c.fail("connect", "no SMTP greeting (is this an implicit-TLS port? set NOTIFICATION_SMTP_TLS=implicit)", err)
	}
	s.client = cl
	if err := cl.Hello(c.HeloName); err != nil {
		s.close()
		return nil, c.fail("ehlo", "EHLO was refused", err)
	}
	if c.TLS == SMTPStartTLS {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			s.close()
			return nil, c.fail("tls", "the server does not offer STARTTLS, which NOTIFICATION_SMTP_TLS=starttls requires (use implicit for port 465; none only for a local relay)", nil)
		}
		if err := cl.StartTLS(tc); err != nil {
			s.close()
			return nil, c.fail("tls", "STARTTLS failed", err)
		}
		if st, ok := cl.TLSConnectionState(); ok {
			s.tls = &st
		}
	}
	if c.Auth != SMTPAuthNone {
		ok, mechs := cl.Extension("AUTH")
		if !ok {
			s.close()
			return nil, c.fail("auth", "the server offers no sign-in (AUTH), but NOTIFICATION_SMTP_AUTH="+c.Auth, nil)
		}
		want := strings.ToUpper(c.Auth)
		if !hasWord(mechs, want) {
			s.close()
			return nil, c.fail("auth", "the server does not offer AUTH "+want+" (it offers "+mechs+")", nil)
		}
		var a smtp.Auth
		if c.Auth == SMTPAuthPlain {
			a = &plainAuth{user: c.Username, pass: c.Password}
		} else {
			a = &loginAuth{user: c.Username, pass: c.Password}
		}
		if err := cl.Auth(a); err != nil {
			s.close()
			return nil, c.fail("auth", "signing in as "+c.Username+" failed", err)
		}
	}
	return s, nil
}

func (s *smtpSession) close() {
	if s.client != nil {
		_ = s.client.Close()
		return
	}
	_ = s.conn.Close()
}

func hasWord(list, w string) bool {
	for _, f := range strings.Fields(list) {
		if strings.EqualFold(f, w) {
			return true
		}
	}
	return false
}

// plainAuth is AUTH PLAIN, refused on a connection without TLS. (net/smtp's
// PlainAuth also insists that the server name match the host it was built
// with; the session already pins the TLS server name, so this one does not.)
type plainAuth struct{ user, pass string }

func (a *plainAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("refusing to send the password without TLS")
	}
	return "PLAIN", []byte("\x00" + a.user + "\x00" + a.pass), nil
}

func (a *plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected server challenge")
	}
	return nil, nil
}

// loginAuth is AUTH LOGIN (username, then password, each on the server's
// prompt), refused on a connection without TLS.
type loginAuth struct{ user, pass string }

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("refusing to send the password without TLS")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	p := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.HasPrefix(p, "user"):
		return []byte(a.user), nil
	case strings.HasPrefix(p, "pass"):
		return []byte(a.pass), nil
	}
	return nil, errors.New("unexpected LOGIN prompt")
}

// CheckSMTP connects to the server, says EHLO, starts TLS and signs in as
// configured, then quits without sending anything. It returns a short account
// of the connection, such as "smtp.example.com:587, STARTTLS, TLS 1.3, signed
// in as relay@example.com (PLAIN)".
func CheckSMTP(ctx context.Context, c SMTPConfig) (string, error) {
	if err := c.normalize(); err != nil {
		return "", err
	}
	s, err := c.open(ctx)
	if err != nil {
		return "", err
	}
	_ = s.client.Quit()
	s.close()
	parts := []string{c.Addr()}
	switch c.TLS {
	case SMTPStartTLS:
		parts = append(parts, "STARTTLS")
	case SMTPImplicit:
		parts = append(parts, "implicit TLS")
	default:
		parts = append(parts, "no TLS")
	}
	if s.tls != nil {
		parts = append(parts, tls.VersionName(s.tls.Version))
	}
	if c.Auth != SMTPAuthNone {
		parts = append(parts, "signed in as "+c.Username+" ("+strings.ToUpper(c.Auth)+")")
	} else {
		parts = append(parts, "no sign-in")
	}
	return strings.Join(parts, ", "), nil
}

// SendSMTP hands one message to the server: connect, EHLO, TLS, sign-in,
// MAIL FROM, RCPT TO, DATA. A nil error means the server accepted it.
func SendSMTP(ctx context.Context, c SMTPConfig, msg EmailMessage) error {
	if err := c.normalize(); err != nil {
		return err
	}
	from := mail.Address{Name: c.FromName, Address: c.FromEmail}
	if msg.From != "" {
		a, err := mail.ParseAddress(msg.From)
		if err != nil {
			return c.fail("sender", fmt.Sprintf("the sender %q is not an email address", msg.From), nil)
		}
		from = *a
	}
	to, err := mail.ParseAddress(strings.TrimSpace(msg.To))
	if err != nil {
		return c.fail("recipient", fmt.Sprintf("the recipient %q is not an email address", msg.To), nil)
	}
	body, err := buildMessage(from, *to, msg, time.Now())
	if err != nil {
		return c.fail("message", "building the message", err)
	}
	s, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	deadline := time.Now().Add(c.SendTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = s.conn.SetDeadline(deadline)
	if err := s.client.Mail(from.Address); err != nil {
		return c.fail("sender", "the server refused the sender "+from.Address, err)
	}
	if err := s.client.Rcpt(to.Address); err != nil {
		return c.fail("recipient", "the server refused the recipient "+to.Address, err)
	}
	w, err := s.client.Data()
	if err != nil {
		return c.fail("message", "the server refused DATA", err)
	}
	if _, err := w.Write(body); err != nil {
		_ = w.Close()
		return c.fail("message", "sending the message", err)
	}
	if err := w.Close(); err != nil {
		return c.fail("message", "the server refused the message", err)
	}
	_ = s.client.Quit()
	return nil
}

// headerSafe drops line breaks, so no value can start a header of its own.
func headerSafe(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' }), " ")
}

// buildMessage writes the RFC 5322 message: From, To, Subject, Date,
// Message-ID, and the text and HTML bodies (multipart/alternative when there
// are both; a template that gives HTML only gets a plain-text part made from
// it, as mail without one is often taken for spam).
func buildMessage(from, to mail.Address, msg EmailMessage, now time.Time) ([]byte, error) {
	from.Name, to.Name = headerSafe(from.Name), headerSafe(to.Name)
	text, htmlBody := msg.Text, msg.HTML
	if text == "" && htmlBody != "" {
		text = htmlToText(htmlBody)
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	domain := "localhost"
	if at := strings.LastIndex(from.Address, "@"); at >= 0 && at < len(from.Address)-1 {
		domain = from.Address[at+1:]
	}
	var b bytes.Buffer
	h := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	h("From", from.String())
	h("To", to.String())
	h("Subject", mime.QEncoding.Encode("utf-8", headerSafe(msg.Subject)))
	h("Date", now.Format(time.RFC1123Z))
	h("Message-ID", "<"+hex.EncodeToString(id)+"@"+domain+">")
	for _, kv := range SafeHeaders(msg.Headers) {
		h(kv[0], mime.QEncoding.Encode("utf-8", kv[1]))
	}
	h("MIME-Version", "1.0")
	part := func(w *bytes.Buffer, s string) error {
		qp := quotedprintable.NewWriter(w)
		if _, err := qp.Write([]byte(s)); err != nil {
			return err
		}
		return qp.Close()
	}
	if htmlBody == "" {
		h("Content-Type", `text/plain; charset="utf-8"`)
		h("Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		if err := part(&b, text); err != nil {
			return nil, err
		}
		return b.Bytes(), nil
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	h("Content-Type", `multipart/alternative; boundary="`+mw.Boundary()+`"`)
	b.WriteString("\r\n")
	for _, p := range []struct{ typ, s string }{{"text/plain", text}, {"text/html", htmlBody}} {
		hdr := textproto.MIMEHeader{}
		hdr.Set("Content-Type", p.typ+`; charset="utf-8"`)
		hdr.Set("Content-Transfer-Encoding", "quoted-printable")
		pw, err := mw.CreatePart(hdr)
		if err != nil {
			return nil, err
		}
		var pb bytes.Buffer
		if err := part(&pb, p.s); err != nil {
			return nil, err
		}
		if _, err := pw.Write(pb.Bytes()); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	b.Write(body.Bytes())
	return b.Bytes(), nil
}

var (
	reDropBlock = regexp.MustCompile(`(?is)<(style|script|head)\b[^>]*>.*?</(style|script|head)>`)
	reLink      = regexp.MustCompile(`(?is)<a\b[^>]*\bhref\s*=\s*["']([^"']+)["'][^>]*>(.*?)</a>`)
	reBreak     = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|h[1-6]|li|tr|table)>`)
	reTag       = regexp.MustCompile(`(?s)<[^>]*>`)
	reSpaces    = regexp.MustCompile(`[ \t]+`)
	reBlank     = regexp.MustCompile(`\n{3,}`)
)

// htmlToText is a plain-text reading of an HTML email: links as "text (url)",
// paragraphs and breaks as new lines, tags dropped, entities decoded.
func htmlToText(s string) string {
	s = reDropBlock.ReplaceAllString(s, "")
	s = reLink.ReplaceAllStringFunc(s, func(m string) string {
		g := reLink.FindStringSubmatch(m)
		label := strings.TrimSpace(reTag.ReplaceAllString(g[2], ""))
		if label == "" || label == g[1] {
			return g[1]
		}
		return label + " (" + g[1] + ")"
	})
	s = reBreak.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	lines := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(reSpaces.ReplaceAllString(l, " "))
	}
	return strings.TrimSpace(reBlank.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

// SMTPProvider is the "smtp" email provider.
type SMTPProvider struct{}

// Send sends msg with the NOTIFICATION_SMTP_* settings.
func (p *SMTPProvider) Send(ctx context.Context, msg EmailMessage) error {
	c, err := SMTPConfigFromEnv(nil)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, c.ConnectTimeout+c.SendTimeout)
	defer cancel()
	return SendSMTP(ctx, c, msg)
}

// Email sends msg and says whether the server accepted it.
func (p *SMTPProvider) Email(msg EmailMessage) bool { return p.Send(context.Background(), msg) == nil }

func (p *SMTPProvider) SMS(_ SMSMessage) bool       { return false }
func (p *SMTPProvider) Mobile(_ MobileMessage) bool { return false }
