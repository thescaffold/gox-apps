package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	notificationlog "github.com/thescaffold/gox-apps/libs/notification/app/log"
	ntxhttp "github.com/thescaffold/gox-packages/libs/core/http"
)

// smsServer stands in for an SMS provider and keeps what it was sent.
type smsServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
	last   *http.Request
	answer func(w http.ResponseWriter)
}

func newSMSServer(t *testing.T, answer func(w http.ResponseWriter)) *smsServer {
	t.Helper()
	s := &smsServer{answer: answer}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		s.mu.Lock()
		s.bodies, s.last = append(s.bodies, body), r
		s.mu.Unlock()
		s.answer(w)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *smsServer) count() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.bodies) }

func says(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { w.WriteHeader(status); _, _ = io.WriteString(w, body) }
}

// hangUp drops the connection after the request was read.
func hangUp(w http.ResponseWriter) {
	c, _, _ := w.(http.Hijacker).Hijack()
	_ = c.Close()
}

const (
	termiiOK = `{"code":"ok","message_id":"1","message":"Successfully Sent"}`
	atOK     = `{"SMSMessageData":{"Message":"Sent to 1/1","Recipients":[{"status":"Success","statusCode":101,"number":"+2348030000001"}]}}`
)

func smsFixture(t *testing.T, termii, at func(http.ResponseWriter)) (*ProviderService, *smsServer, *smsServer) {
	t.Helper()
	resetCircuits()
	a, b := newSMSServer(t, termii), newSMSServer(t, at)
	t.Setenv("TERMII_BASE_URL", a.URL)
	t.Setenv("TERMII_API_KEY", "test-key")
	t.Setenv("TERMII_SENDER_ID", "School")
	t.Setenv("AFRICASTALKING_BASE_URL", b.URL)
	t.Setenv("AFRICASTALKING_USERNAME", "sandbox")
	t.Setenv("AFRICASTALKING_API_KEY", "test-key")
	t.Setenv("AFRICASTALKING_SENDER_ID", "School")
	t.Setenv("NOTIFICATION_SMS_DEFAULT_PROVIDER", "termii,africastalking")
	client := ntxhttp.New("")
	client.HTTPClient.Timeout = 300 * time.Millisecond
	return &ProviderService{termii: &TermiiProvider{client: client}, africastalking: &AfricastalkingProvider{client: client}}, a, b
}

var hello = SMSMessage{To: "+2348030000001", Text: "Hello"}

func TestSMSRequestsAsTheProvidersExpectThem(t *testing.T) {
	s, termii, at := smsFixture(t, says(200, termiiOK), says(201, atOK))
	if used, err := s.SendSMS(context.Background(), hello); err != nil || used != "termii" || at.count() != 0 {
		t.Fatalf("%s %v, second provider asked %d times", used, err, at.count())
	}
	b := termii.bodies[0]
	if b["to"] != "2348030000001" || b["sms"] != "Hello" || b["from"] != "School" || b["channel"] != "generic" || b["api_key"] != "test-key" || termii.last.URL.Path != "/api/sms/send" {
		t.Errorf("termii got %v", b)
	}
	t.Setenv("TERMII_CHANNEL", "dnd")
	if _, err := s.SendSMS(context.Background(), hello); err != nil || termii.bodies[1]["channel"] != "dnd" {
		t.Errorf("TERMII_CHANNEL: %v %v", termii.bodies[1], err)
	}
	t.Setenv("NOTIFICATION_SMS_DEFAULT_PROVIDER", "africastalking")
	if used, err := s.SendSMS(context.Background(), hello); err != nil || used != "africastalking" {
		t.Fatal(used, err)
	}
	b = at.bodies[0]
	if b["message"] != "Hello" || b["phoneNumbers"].([]any)[0] != "+2348030000001" || at.last.Header.Get("apiKey") != "test-key" || at.last.URL.Path != "/messaging/bulk" {
		t.Errorf("africastalking got %v", b)
	}
}

// A refusal always fails over. An unknown outcome does by default, and does not once the host
// chose never to send twice.
func TestSMSFailoverByOutcome(t *testing.T) {
	slow := func(w http.ResponseWriter) { time.Sleep(600 * time.Millisecond); _, _ = io.WriteString(w, termiiOK) }
	for _, c := range []struct {
		name    string
		first   func(http.ResponseWriter)
		unknown bool
	}{
		{"a refusal", says(400, `{"code":"400","message":"Insufficient balance"}`), false},
		{"a refusal in a 200", says(200, `{"code":"error","message":"Invalid sender"}`), false},
		{"rate limited", says(429, `{}`), false},
		{"a server error", says(500, `oops`), true},
		{"a gateway timeout", says(504, ``), true},
		{"a timeout", slow, true},
		{"a dropped connection", hangUp, true},
		{"an unreadable answer", says(200, `<html>`), true},
		{"an answer with no code", says(200, `{}`), true},
	} {
		for _, stop := range []bool{false, true} {
			StopSMSOnUnknownOutcome(stop)
			s, termii, at := smsFixture(t, c.first, says(201, atOK))
			used, err := s.SendSMS(context.Background(), hello)
			if termii.count() != 1 {
				t.Errorf("%s: the first provider was asked %d times", c.name, termii.count())
			}
			if stop && c.unknown {
				if at.count() != 0 || !OutcomeUnknown(err) || used != "termii" {
					t.Errorf("%s, stopping: %s %v; the second provider was asked %d times", c.name, used, err, at.count())
				}
			} else if at.count() != 1 || err != nil || used != "africastalking" {
				t.Errorf("%s, stop %v: %s %v; the second provider was asked %d times", c.name, stop, used, err, at.count())
			}
		}
	}
	StopSMSOnUnknownOutcome(false)
}

func TestSMSProviderThatCannotBeReachedIsNotUnknown(t *testing.T) {
	StopSMSOnUnknownOutcome(true)
	defer StopSMSOnUnknownOutcome(false)
	s, _, at := smsFixture(t, nil, says(201, atOK))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERMII_BASE_URL", "http://"+l.Addr().String())
	_ = l.Close() // nothing listens there now
	if used, err := s.SendSMS(context.Background(), hello); err != nil || used != "africastalking" || at.count() != 1 {
		t.Fatalf("%s %v", used, err)
	}
}

// Unknown outcomes open the circuit, so an ailing first provider stops swallowing messages.
func TestSMSUnknownOutcomesOpenTheCircuit(t *testing.T) {
	StopSMSOnUnknownOutcome(true)
	defer StopSMSOnUnknownOutcome(false)
	t.Setenv("NOTIFICATION_BREAKER_FAILS", "2")
	s, termii, at := smsFixture(t, says(503, ``), says(201, atOK))
	for i := 0; i < 5; i++ {
		_, _ = s.SendSMS(context.Background(), hello)
	}
	if termii.count() != 2 || at.count() != 3 {
		t.Fatalf("termii %d, africastalking %d; want 2 and 3", termii.count(), at.count())
	}
}

func TestAfricastalkingRecipientStatus(t *testing.T) {
	for body, want := range map[string]string{
		`{"SMSMessageData":{"Recipients":[{"status":"Queued","statusCode":102}]}}`:              "sent",
		`{"SMSMessageData":{"Recipients":[{"status":"UserInBlacklist","statusCode":406}]}}`:     "refused",
		`{"SMSMessageData":{"Recipients":[{"status":"InternalServerError","statusCode":500}]}}`: "unknown",
		`{"SMSMessageData":{"Message":"InvalidSenderId","Recipients":[]}}`:                      "refused",
		`{}`: "unknown",
	} {
		s, _, _ := smsFixture(t, nil, says(201, body))
		err := s.africastalking.Send(context.Background(), hello)
		got := "refused"
		if err == nil {
			got = "sent"
		} else if OutcomeUnknown(err) {
			got = "unknown"
		}
		if got != want {
			t.Errorf("%s: %s (%v), want %s", body, got, err, want)
		}
	}
}

func TestRegisteredSMSSender(t *testing.T) {
	resetCircuits()
	RegisterSMSSender("broken", func(context.Context, SMSMessage) error { return errors.New("no credit") })
	if _, err := (&ProviderService{}).smsProviderErr(context.Background(), "broken", hello); err == nil || err.Error() != "no credit" {
		t.Fatal(err)
	}
}

func TestSMSGateSeesTheMessage(t *testing.T) {
	typ, ws := TypeSecurity, "w1"
	l := &notificationlog.Log{Reference: "r", Key: "code", Type: &typ, WorkspaceId: &ws}
	if err := askSMSGate(context.Background(), l, "+234", "x"); err != nil {
		t.Fatal("with no gate everything passes:", err)
	}
	var got SMSRequest
	SetSMSGate(func(_ context.Context, r SMSRequest) error { got = r; return errors.New("over the limit") })
	defer SetSMSGate(nil)
	err := askSMSGate(context.Background(), l, "+234", strings.Repeat("a", 161))
	if err == nil || got.Type != TypeSecurity || got.WorkspaceId != "w1" || got.Reference != "r" || got.Segments != 2 || got.To != "+234" {
		t.Fatalf("%v %+v", err, got)
	}
}
