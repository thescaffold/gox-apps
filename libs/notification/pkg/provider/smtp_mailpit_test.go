package provider

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The SMTP provider against a real server: Mailpit with STARTTLS required and
// a sign-in. Skipped unless NOTIFICATION_SMTP_TEST_ADDR names it, e.g.
//
//	NOTIFICATION_SMTP_TEST_ADDR=127.0.0.1:1025      the SMTP port (STARTTLS)
//	NOTIFICATION_SMTP_TEST_API=http://127.0.0.1:8025 Mailpit's web API
//	NOTIFICATION_SMTP_TEST_CA_FILE=/path/ca.pem     the CA of its certificate
//	NOTIFICATION_SMTP_TEST_USERNAME / _PASSWORD     a sign-in it accepts
//
// (the provider's README shows the docker run line).
func TestSMTPAgainstMailpit(t *testing.T) {
	addr := os.Getenv("NOTIFICATION_SMTP_TEST_ADDR")
	if addr == "" {
		t.Skip("NOTIFICATION_SMTP_TEST_ADDR not set")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portStr)
	c := SMTPConfig{
		Host: host, Port: port, TLS: SMTPStartTLS, CAFile: os.Getenv("NOTIFICATION_SMTP_TEST_CA_FILE"),
		Auth: SMTPAuthPlain, Username: os.Getenv("NOTIFICATION_SMTP_TEST_USERNAME"), Password: os.Getenv("NOTIFICATION_SMTP_TEST_PASSWORD"),
		FromEmail: "no-reply@example.test", FromName: "Mailpit test",
	}
	if c.Username == "" {
		c.Auth = SMTPAuthNone
	}

	summary, err := CheckSMTP(context.Background(), c)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	t.Logf("check: %s", summary)

	subject := "smtp test " + strconv.FormatInt(time.Now().UnixNano(), 36)
	for _, auth := range []string{c.Auth, SMTPAuthLogin} {
		if auth == SMTPAuthLogin && c.Auth == SMTPAuthNone {
			continue
		}
		cc := c
		cc.Auth = auth
		if err := SendSMTP(context.Background(), cc, EmailMessage{
			To: "ada@example.test", Subject: subject + " " + auth, HTML: "<p>Your code is <b>482915</b>.</p>",
		}); err != nil {
			t.Fatalf("send (%s): %v", auth, err)
		}
	}

	if c.Username != "" {
		bad := c
		bad.Password = "certainly-wrong-password"
		err := SendSMTP(context.Background(), bad, EmailMessage{To: "ada@example.test", Subject: subject, HTML: "<p>x</p>"})
		if err == nil || stepOf(t, err) != "auth" || strings.Contains(err.Error(), bad.Password) {
			t.Fatalf("a wrong password: %v", err)
		}
		plain := c
		plain.TLS, plain.Auth, plain.Username, plain.Password = SMTPNoTLS, SMTPAuthNone, "", ""
		if err := SendSMTP(context.Background(), plain, EmailMessage{To: "ada@example.test", Subject: subject, HTML: "<p>x</p>"}); err == nil {
			t.Fatal("the server took mail without TLS or sign-in; start it with STARTTLS and auth required")
		}
	}

	api := os.Getenv("NOTIFICATION_SMTP_TEST_API")
	if api == "" {
		return
	}
	var got struct {
		Messages []struct {
			ID      string `json:"ID"`
			Subject string `json:"Subject"`
		} `json:"messages"`
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		res, err := http.Get(api + "/api/v1/search?query=" + url.QueryEscape(`subject:"`+subject+`"`))
		if err == nil {
			_ = json.NewDecoder(res.Body).Decode(&got)
			_ = res.Body.Close()
		}
		if len(got.Messages) >= 1 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(got.Messages) == 0 {
		t.Fatalf("mailpit has no message %q", subject)
	}
	res, err := http.Get(api + "/api/v1/message/" + got.Messages[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var m struct {
		From      struct{ Address, Name string }
		MessageID string
		Text      string
		HTML      string
	}
	if err := json.NewDecoder(res.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m.From.Address != "no-reply@example.test" || m.From.Name != "Mailpit test" || m.MessageID == "" ||
		!strings.Contains(m.Text, "Your code is 482915.") || !strings.Contains(m.HTML, "<b>482915</b>") {
		t.Fatalf("mailpit got %+v", m)
	}
}
