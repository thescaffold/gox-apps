package secrets

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIsSecretName(t *testing.T) {
	for _, n := range []string{"code", "Code", "otp", "otp_code", "passcode", "token", "hashed", "resetToken", "reset_token",
		"access-token", "password", "newPassword", "client_secret", "apiKey", "verificationCode", "resetCode",
		"magicLink", "magic_link", "ackUrl", "resetLink", "inviteUrl", "signature", "pin"} {
		if !IsSecretName(n) {
			t.Errorf("%q is not taken for a secret", n)
		}
	}
	for _, n := range []string{"owner", "ref", "name", "subject", "url", "link", "countryCode", "errorCode", "postalCode",
		"brand", "workspace", "source", "isReset", "isRegister", "baseUrl", "keyboard", "user", "project", "expires", "status"} {
		if IsSecretName(n) {
			t.Errorf("%q is taken for a secret", n)
		}
	}
}

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		// identity's invitation link: /invite/<32 base64url>
		"https://app.example.test/invite/Zk3vQ9_xT1mN8bL2aR5cW7yE0uH4jK6d": "https://app.example.test/invite/[redacted]",
		// on-call ack link: prefix + 48 hex
		"https://app.example.test/ack/oc_9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c5b4a3928": "https://app.example.test/ack/[redacted]",
		"https://app.example.test/verify?token=abc&source=register&x=1":                    "https://app.example.test/verify?token=[redacted]&source=register&x=1",
		"https://app.example.test/reset?code=123456":                                       "https://app.example.test/reset?code=[redacted]",
		"/invite/Zk3vQ9_xT1mN8bL2aR5cW7yE0uH4jK6d?from=mail":                               "/invite/[redacted]?from=mail",
		"https://app.example.test/login#access_token=eyJhbGciOiJIUzI1NiJ9xyz":              "https://app.example.test/login#[redacted]",
	} {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
	// what support needs stays: ids, slugs, plain pages
	for _, keep := range []string{
		"https://app.example.test/acme/PAY/pipelines/7b0e2c1a-3f4d-4e5b-8c9a-0d1e2f3a4b5c",
		"https://app.example.test/acme/settings/org/billing",
		"https://app.example.test/a/1",
		"not a url at all, 123456",
		"",
	} {
		if got := RedactURL(keep); got != keep {
			t.Errorf("RedactURL(%q) = %q, want it unchanged", keep, got)
		}
	}
}

// identity's email-verification payload (sendVerificationEmail)
const verification = `{"code":"482915","ref":"ada@example.test","owner":"ada@example.test",
	"hashed":"$2a$10$abcdefghijklmnopqrstuv","token":"%242a%2410%24abcdefghijklmnopqrstuv","source":"register",
	"isRegister":true,"isReset":false,"baseUrl":"https://app.example.test"}`

func TestRedactAVerificationPayload(t *testing.T) {
	red, changed := Redact(json.RawMessage(verification), nil)
	if !changed {
		t.Fatal("nothing redacted")
	}
	s := string(red)
	for _, leak := range []string{"482915", "abcdefghijklmnopqrstuv"} {
		if strings.Contains(s, leak) {
			t.Fatalf("%q survived: %s", leak, s)
		}
	}
	var m map[string]any
	_ = json.Unmarshal(red, &m)
	if m["owner"] != "ada@example.test" || m["source"] != "register" || m["baseUrl"] != "https://app.example.test" || m["isRegister"] != true {
		t.Fatalf("support's fields went too: %s", s)
	}
	if again, changed := Redact(red, nil); changed || string(again) != s {
		t.Fatal("redacting twice changed it again")
	}
}

func TestExplicitMarkingAndNesting(t *testing.T) {
	data := `{"owner":"a@example.test","number":991122,"account":{"pairing":"XK-22-PL","label":"laptop"},
		"items":[{"secretWord":"swordfish","n":1}],"text":"Open https://app.example.test/x/Zk3vQ9_xT1mN8bL2aR5cW7yE0uH4jK6d now"}`
	red, _ := Redact(json.RawMessage(data), []string{"number", "account.pairing"})
	s := string(red)
	for _, leak := range []string{"991122", "XK-22-PL", "Zk3vQ9_xT1mN8bL2aR5cW7yE0uH4jK6d"} {
		if strings.Contains(s, leak) {
			t.Fatalf("%q survived: %s", leak, s)
		}
	}
	if !strings.Contains(s, "laptop") || !strings.Contains(s, "swordfish") || !strings.Contains(s, "https://app.example.test/x/[redacted] now") {
		t.Fatalf("too much went: %s", s)
	}
}

func TestValuesAndScrub(t *testing.T) {
	vals := Values(json.RawMessage(verification), nil)
	html := `<p>Your code is 482915</p><a href="https://app.example.test/verify?token=%242a%2410%24abcdefghijklmnopqrstuv">go</a>`
	got := Scrub(html, vals)
	if strings.Contains(got, "482915") || strings.Contains(got, "abcdefghijklmnopqrstuv") {
		t.Fatalf("scrub left a secret: %s (values %q)", got, vals)
	}
	num := Values(json.RawMessage(`{"code":123456,"owner":"a@b.c"}`), nil)
	if len(num) != 1 || num[0] != "123456" {
		t.Fatalf("a numeric code: %q", num)
	}
}

func TestSealOpens(t *testing.T) {
	t.Setenv("NOTIFICATION_SEAL_KEY", "")
	t.Setenv("HMAC_KEY", "hmac-one")
	sealed, err := Seal([]byte(verification), "ref-1")
	if err != nil || !strings.HasPrefix(sealed, "v1.") || strings.Contains(sealed, "482915") {
		t.Fatalf("%q %v", sealed, err)
	}
	plain, err := Open(sealed, "ref-1")
	if err != nil || string(plain) != verification {
		t.Fatalf("open: %v", err)
	}
	if _, err := Open(sealed, "ref-2"); err == nil {
		t.Fatal("opened for another message")
	}
	t.Setenv("HMAC_KEY", "hmac-two")
	if _, err := Open(sealed, "ref-1"); err == nil {
		t.Fatal("opened with another key")
	}
	t.Setenv("NOTIFICATION_SEAL_KEY", "hmac-one")
	if _, err := Open(sealed, "ref-1"); err != nil {
		t.Fatalf("NOTIFICATION_SEAL_KEY is not preferred: %v", err)
	}
	if _, err := Open("plain text", "ref-1"); err != ErrNotSealed {
		t.Fatalf("%v", err)
	}
}
