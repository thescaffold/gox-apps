package provider

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSMTP is a small SMTP server for the provider's tests: EHLO, STARTTLS,
// AUTH PLAIN and LOGIN, MAIL, RCPT, DATA, QUIT, over plain TCP or implicit TLS.
type fakeSMTP struct {
	t        *testing.T
	ln       net.Listener
	cert     tls.Certificate
	caFile   string
	implicit bool // TLS from the first byte
	starttls bool // offer STARTTLS
	silent   bool // accept, never greet
	user     string
	pass     string
	refuse   string // a recipient refused with 550

	mu       sync.Mutex
	commands []string
	messages []string
	tlsSeen  bool
}

func newFakeSMTP(t *testing.T, configure func(*fakeSMTP)) *fakeSMTP {
	t.Helper()
	f := &fakeSMTP{t: t, starttls: true, user: "relay@example.test", pass: "s3cret-Pa55", refuse: "nobody@example.test"}
	f.cert, f.caFile = selfSigned(t)
	if configure != nil {
		configure(f)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if f.implicit {
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{f.cert}})
	}
	f.ln = ln
	go f.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return f
}

func (f *fakeSMTP) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

// config is a client configuration for this server that trusts its CA.
func (f *fakeSMTP) config() SMTPConfig {
	tlsMode := SMTPStartTLS
	if f.implicit {
		tlsMode = SMTPImplicit
	}
	return SMTPConfig{
		Host: "127.0.0.1", Port: f.port(), TLS: tlsMode, CAFile: f.caFile,
		Auth: SMTPAuthPlain, Username: f.user, Password: f.pass,
		FromEmail: "no-reply@example.test", FromName: "Origine",
		ConnectTimeout: 3 * time.Second, SendTimeout: 3 * time.Second,
	}
}

func (f *fakeSMTP) record(cmd string) {
	f.mu.Lock()
	f.commands = append(f.commands, cmd)
	f.mu.Unlock()
}

func (f *fakeSMTP) got() (cmds, msgs []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.commands...), append([]string(nil), f.messages...)
}

func (f *fakeSMTP) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.session(c)
	}
}

func (f *fakeSMTP) session(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if f.silent {
		time.Sleep(5 * time.Second)
		return
	}
	_, secure := c.(*tls.Conn)
	r, w := bufio.NewReader(c), bufio.NewWriter(c)
	say := func(lines ...string) {
		for _, l := range lines {
			_, _ = w.WriteString(l + "\r\n")
		}
		_ = w.Flush()
	}
	read := func() (string, bool) {
		l, err := r.ReadString('\n')
		if err != nil {
			return "", false
		}
		return strings.TrimRight(l, "\r\n"), true
	}
	authed := false
	say("220 fake.example.test ESMTP")
	for {
		line, ok := read()
		if !ok {
			return
		}
		verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		if verb == "AUTH" {
			f.record("AUTH " + strings.Fields(line)[1])
		} else {
			f.record(line)
		}
		switch verb {
		case "EHLO", "HELO":
			ext := []string{"250-fake.example.test", "250-8BITMIME"}
			if f.starttls && !secure {
				ext = append(ext, "250-STARTTLS")
			}
			if secure {
				ext = append(ext, "250-AUTH PLAIN LOGIN")
			}
			ext = append(ext, "250 SIZE 10240000")
			say(ext...)
		case "STARTTLS":
			if !f.starttls || secure {
				say("502 not offered")
				continue
			}
			say("220 go ahead")
			tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{f.cert}})
			if err := tc.Handshake(); err != nil {
				return
			}
			c, secure = tc, true
			f.mu.Lock()
			f.tlsSeen = true
			f.mu.Unlock()
			r, w = bufio.NewReader(c), bufio.NewWriter(c)
		case "AUTH":
			fields := strings.Fields(line)
			var user, pass string
			switch strings.ToUpper(fields[1]) {
			case "PLAIN":
				resp := ""
				if len(fields) > 2 {
					resp = fields[2]
				} else {
					say("334 ")
					resp, _ = read()
				}
				b, _ := base64.StdEncoding.DecodeString(resp)
				parts := strings.Split(string(b), "\x00")
				if len(parts) == 3 {
					user, pass = parts[1], parts[2]
				}
			case "LOGIN":
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				l, _ := read()
				b, _ := base64.StdEncoding.DecodeString(l)
				user = string(b)
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				l, _ = read()
				b, _ = base64.StdEncoding.DecodeString(l)
				pass = string(b)
			}
			if user == f.user && pass == f.pass {
				authed = true
				say("235 2.7.0 Authentication successful")
			} else {
				say("535 5.7.8 Authentication credentials invalid")
			}
		case "MAIL":
			if f.user != "" && !authed {
				say("530 5.7.0 Authentication required")
				continue
			}
			say("250 OK")
		case "RCPT":
			if f.refuse != "" && strings.Contains(line, f.refuse) {
				say("550 5.1.1 No such user")
				continue
			}
			say("250 OK")
		case "DATA":
			say("354 End data with <CR><LF>.<CR><LF>")
			var msg strings.Builder
			for {
				l, ok := read()
				if !ok {
					return
				}
				if l == "." {
					break
				}
				msg.WriteString(strings.TrimPrefix(l, ".") + "\r\n")
			}
			f.mu.Lock()
			f.messages = append(f.messages, msg.String())
			f.mu.Unlock()
			say("250 OK queued")
		case "RSET", "NOOP":
			say("250 OK")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("500 unknown")
		}
	}
}

// selfSigned makes a certificate for 127.0.0.1 and localhost and writes it as
// a CA file.
func selfSigned(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "fake smtp"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return cert, ca
}
