package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	notificationlog "github.com/thescaffold/gox-apps/libs/notification/app/log"
	"github.com/thescaffold/gox-apps/libs/notification/pkg/sms"
	ntxhttp "github.com/thescaffold/gox-packages/libs/core/http"
)

// ErrOutcomeUnknown means an SMS provider was reached but did not say whether it took the message
// (it timed out, broke off or answered with a server error), so the message may have been sent.
// Any other error means it was not.
var ErrOutcomeUnknown = errors.New("the provider's answer is not known, the message may have been sent")

// OutcomeUnknown reports whether err leaves open that the message went out.
func OutcomeUnknown(err error) bool { return errors.Is(err, ErrOutcomeUnknown) }

// SMSSender sends one SMS and says why it did not go. Wrap ErrOutcomeUnknown when it may have.
type SMSSender func(ctx context.Context, msg SMSMessage) error

// RegisterSMSSender adds (or replaces) a named SMS provider that reports errors. It takes
// precedence over a RegisterSMSProvider of the same name.
func RegisterSMSSender(name string, send SMSSender) {
	customMu.Lock()
	customSMSErr[name] = send
	customMu.Unlock()
}

var stopOnUnknown atomic.Bool

// StopSMSOnUnknownOutcome chooses what failover does when a provider's outcome is unknown. Off, the
// default, the next provider is tried: the message is more likely to arrive, and may arrive twice.
// On, failover stops there: the message is never sent twice, and may not arrive. Such failures
// count towards the circuit breaker either way, so an ailing provider is soon passed over.
func StopSMSOnUnknownOutcome(on bool) { stopOnUnknown.Store(on) }

// SendSMS sends msg now through the configured provider(s) and names the one used. It keeps no log
// and asks no gate: it is for a host with its own queue and rules.
func (s *ProviderService) SendSMS(ctx context.Context, msg SMSMessage) (string, error) {
	return s.smsProviderErr(ctx, resolveProvider("sms"), msg)
}

// SMSRequest is an SMS about to be sent for a notification. Text may hold a code: never log it.
type SMSRequest struct {
	Reference   string
	Key         string
	Type        string // TypeSecurity for codes and security notices
	UserId      string
	WorkspaceId string
	To          string
	Text        string
	sms.Size
}

// SMSGate decides whether an SMS may go out; its error is recorded on the notification instead.
type SMSGate func(ctx context.Context, r SMSRequest) error

var gate struct {
	mu sync.RWMutex
	fn SMSGate
}

// SetSMSGate has every SMS a notification sends pass g first (a budget, a limit per number). None
// is set by default; nil removes it.
func SetSMSGate(g SMSGate) {
	gate.mu.Lock()
	gate.fn = g
	gate.mu.Unlock()
}

func askSMSGate(ctx context.Context, log *notificationlog.Log, to, text string) error {
	gate.mu.RLock()
	g := gate.fn
	gate.mu.RUnlock()
	if g == nil {
		return nil
	}
	return g(ctx, SMSRequest{
		Reference: log.Reference, Key: log.Key, Type: derefStr(log.Type), UserId: derefStr(log.UserId),
		WorkspaceId: derefStr(log.WorkspaceId), To: to, Text: text, Size: sms.Measure(text),
	})
}

// postSMS posts body as JSON and returns the provider's JSON answer. Its error says whether the
// message may have been taken: nothing was sent when no connection was made or the provider
// answered 4xx; a break after that, a timeout or a 5xx leaves it unknown.
func postSMS(ctx context.Context, client *ntxhttp.Client, url string, body any, headers map[string]string) (map[string]any, error) {
	hc := &http.Client{Timeout: 30 * time.Second}
	if client != nil && client.HTTPClient != nil {
		hc = client.HTTPClient
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("accept", "application/json")
	req.Header.Set("content-type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		if connected.Load() {
			return nil, fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
		}
		return nil, fmt.Errorf("could not reach the provider: %w", err)
	}
	defer resp.Body.Close()
	answer, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout:
		return nil, fmt.Errorf("refused with %d: %s", resp.StatusCode, brief(string(answer)))
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, fmt.Errorf("%w: it answered %d", ErrOutcomeUnknown, resp.StatusCode)
	}
	var out map[string]any
	if readErr != nil || json.Unmarshal(answer, &out) != nil {
		return nil, fmt.Errorf("%w: its answer could not be read", ErrOutcomeUnknown)
	}
	return out, nil
}

// brief is a provider's words, short enough for a log line.
func brief(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "..."
	}
	return s
}
