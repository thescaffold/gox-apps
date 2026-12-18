package provider

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestSafeHeadersDropsReservedInvalidAndInjected(t *testing.T) {
	got := SafeHeaders(map[string]string{
		"List-Unsubscribe": "<https://x.test/u?t=1>",
		"X-Tag":            "a\r\nBcc: evil@example.test",
		"Bcc":              "evil@example.test",
		"subject":          "other",
		"Bad Name":         "x",
		"Empty":            "  ",
	})
	if len(got) != 2 || got[0][0] != "List-Unsubscribe" || got[1][0] != "X-Tag" || strings.ContainsAny(got[1][1], "\r\n") {
		t.Fatalf("got %q", got)
	}
}

func TestBuildMessageWritesExtraHeaders(t *testing.T) {
	b, err := buildMessage(mail.Address{Address: "a@example.test"}, mail.Address{Address: "b@example.test"},
		EmailMessage{Subject: "hi", Text: "t", Headers: map[string]string{
			"List-Unsubscribe": "<https://x.test/u>", "List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
			"To": "evil@example.test", "X-Note": "x\r\nBcc: evil@example.test",
		}}, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	m, err := mail.ReadMessage(strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Header.Get("List-Unsubscribe") != "<https://x.test/u>" || m.Header.Get("List-Unsubscribe-Post") != "List-Unsubscribe=One-Click" {
		t.Fatalf("headers missing:\n%s", b)
	}
	if m.Header.Get("Bcc") != "" || len(m.Header["To"]) != 1 || m.Header.Get("To") != "<b@example.test>" {
		t.Fatalf("a header was injected or replaced:\n%s", b)
	}
}

func TestHeadersFromData(t *testing.T) {
	h := headersFrom(map[string]any{"emailHeaders": map[string]any{"X-A": "1", "X-B": 2}})
	if len(h) != 1 || h["X-A"] != "1" {
		t.Fatalf("%v", h)
	}
	if headersFrom(map[string]any{}) != nil {
		t.Fatal("no headers expected")
	}
}

func TestEmailSenderErrorsReachTheCallerAndUnknownNamesFail(t *testing.T) {
	resetCircuits()
	refused := errors.New("sub-account suspended")
	var got EmailMessage
	RegisterEmailSender("errsender", func(_ context.Context, m EmailMessage) error { got = m; return refused })
	RegisterEmailSender("oksender", func(context.Context, EmailMessage) error { return nil })
	s := &ProviderService{}
	msg := EmailMessage{To: "ada@example.test", Headers: map[string]string{"X-A": "1"}}
	if _, err := s.emailProviderErr("errsender", msg); !errors.Is(err, refused) {
		t.Fatalf("err = %v", err)
	}
	if got.Headers["X-A"] != "1" {
		t.Fatal("headers not passed to the sender")
	}
	if used, err := s.emailProviderErr("errsender,oksender", msg); err != nil || used != "oksender" {
		t.Fatalf("failover: %s %v", used, err)
	}
	if _, err := s.emailProviderErr("nosuch", msg); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("unknown provider: %v", err)
	}
}
