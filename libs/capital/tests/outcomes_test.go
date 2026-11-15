package tests

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

// A charge or a verification either settles (paid; declined or refused, with the provider's
// reason and code; nil error) or does not (no answer, 5xx, 429, 409, a refused key: a
// *payment.ProviderError). Before, every failure was Status false, "Provider charge request
// failed", with a nil error.

type outcome struct {
	name       string
	status     int
	body       string
	wantPaid   bool
	wantCode   string
	wantMsg    string
	wantErr    bool
	wantStatus int  // the ProviderError's HTTP status
	temporary  bool // the ProviderError's Temporary()
}

func savedCard(provider string) *capitalprovider.Provider {
	tok, email := "pm_1", "o@example.test"
	if provider == "paystack" {
		tok = "AUTH_1"
	}
	meta, _ := json.Marshal(map[string]any{"customerId": "cus_1"})
	return &capitalprovider.Provider{Name: provider, Type: "card", Token: &tok, Email: &email, Currency: "usd", Country: "US", Meta: meta}
}

func checkOutcome(t *testing.T, c outcome, resp *capitalpayment.ProviderResponse, err error) {
	t.Helper()
	if c.wantErr {
		pe, ok := capitalpayment.IsProviderError(err)
		if !ok {
			t.Fatalf("want a ProviderError, got %+v, %v", resp, err)
		}
		if pe.StatusCode != c.wantStatus || pe.Temporary() != c.temporary {
			t.Fatalf("ProviderError %+v (temporary %v), want status %d temporary %v", pe, pe.Temporary(), c.wantStatus, c.temporary)
		}
		return
	}
	if err != nil || resp == nil {
		t.Fatalf("want an answer, got %+v, %v", resp, err)
	}
	if resp.Status != c.wantPaid || resp.Code != c.wantCode || (c.wantMsg != "" && resp.Message != c.wantMsg) {
		t.Fatalf("got status %v code %q message %q; want %v %q %q", resp.Status, resp.Code, resp.Message, c.wantPaid, c.wantCode, c.wantMsg)
	}
}

func TestStripeChargeOutcomes(t *testing.T) {
	for _, c := range []outcome{
		{name: "paid", status: 200, body: `{"id":"pi_1","status":"succeeded"}`, wantPaid: true},
		{name: "a decline with a decline code", status: 402, body: `{"error":{"type":"card_error","code":"card_declined","decline_code":"insufficient_funds","message":"Your card has insufficient funds."}}`,
			wantCode: "insufficient_funds", wantMsg: "Your card has insufficient funds."},
		{name: "a card that needs its holder", status: 402, body: `{"error":{"type":"card_error","code":"authentication_required","message":"Your card was declined. This transaction requires authentication."}}`,
			wantCode: "authentication_required", wantMsg: "Your card was declined. This transaction requires authentication."},
		{name: "a payment intent left without a payment method", status: 200, body: `{"id":"pi_1","status":"requires_payment_method","last_payment_error":{"type":"card_error","code":"card_declined","decline_code":"generic_decline","message":"Your card was declined."}}`,
			wantCode: "generic_decline", wantMsg: "Your card was declined."},
		{name: "processing", status: 200, body: `{"id":"pi_1","status":"processing"}`, wantCode: capitalpayment.CodePending},
		{name: "a refused request", status: 400, body: `{"error":{"type":"invalid_request_error","code":"resource_missing","message":"No such PaymentMethod: 'pm_1'"}}`,
			wantCode: "resource_missing", wantMsg: "No such PaymentMethod: 'pm_1'"},
		{name: "Stripe failed", status: 500, body: `{"error":{"type":"api_error","message":"Something went wrong on Stripe's end."}}`, wantErr: true, wantStatus: 500, temporary: true},
		{name: "throttled", status: 429, body: `{"error":{"type":"invalid_request_error","code":"rate_limit","message":"Too many requests"}}`, wantErr: true, wantStatus: 429, temporary: true},
		{name: "the same key still running", status: 409, body: `{"error":{"type":"idempotency_error","message":"There is currently another in-progress request using this Idempotent Key"}}`, wantErr: true, wantStatus: 409, temporary: true},
		{name: "the same key with other parameters", status: 400, body: `{"error":{"type":"idempotency_error","message":"Keys for idempotent requests can only be used with the same parameters they were first used with."}}`, wantErr: true, wantStatus: 400},
		{name: "a wrong key", status: 401, body: `{"error":{"type":"invalid_request_error","message":"Invalid API Key provided: sk_test_***"}}`, wantErr: true, wantStatus: 401},
	} {
		t.Run(c.name, func(t *testing.T) {
			stripeAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
				if r.URL.Path != "/v1/payment_intents" {
					return false
				}
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
				return true
			})
			resp, err := providers.NewStripe().Charge(savedCard("stripe"), "u-1", "c-1", "w-1", "inv-1-1", 2400, "usd")
			checkOutcome(t, c, resp, err)
		})
	}
}

func TestPaystackChargeOutcomes(t *testing.T) {
	for _, c := range []outcome{
		{name: "paid", status: 200, body: `{"status":true,"message":"Charge attempted","data":{"status":"success","reference":"inv-1-1","gateway_response":"Approved"}}`, wantPaid: true},
		{name: "declined", status: 200, body: `{"status":true,"message":"Charge attempted","data":{"status":"failed","reference":"inv-1-1","gateway_response":"Insufficient Funds"}}`,
			wantCode: capitalpayment.CodeDeclined, wantMsg: "Insufficient Funds"},
		{name: "pending", status: 200, body: `{"status":true,"message":"Charge attempted","data":{"status":"pending","reference":"inv-1-1"}}`, wantCode: capitalpayment.CodePending},
		{name: "a refused request", status: 400, body: `{"status":false,"message":"Invalid authorization code"}`, wantCode: capitalpayment.CodeInvalidRequest, wantMsg: "Invalid authorization code"},
		{name: "Paystack failed", status: 503, body: `{"status":false,"message":"Service unavailable"}`, wantErr: true, wantStatus: 503, temporary: true},
		{name: "a wrong key", status: 401, body: `{"status":false,"message":"Invalid key"}`, wantErr: true, wantStatus: 401},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, base := newStandIn(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			})
			t.Setenv("PSK_BASE_URL", base)
			t.Setenv("PSK_SECRET_KEY", "sk_test_paystack")
			resp, err := providers.NewPaystack().Charge(savedCard("paystack"), "u-1", "c-1", "w-1", "inv-1-1", 2400, "USD")
			checkOutcome(t, c, resp, err)
		})
	}
}

func TestNoAnswerIsAnErrorNotADecline(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close() // nothing listens there now
	t.Setenv("STR_BASE_URL", gone.URL)
	t.Setenv("PSK_BASE_URL", gone.URL)
	for _, p := range []capitalpayment.Provider{providers.NewStripe(), providers.NewPaystack()} {
		resp, err := p.Charge(savedCard(p.Name()), "u-1", "c-1", "w-1", "inv-1-1", 2400, "usd")
		pe, ok := capitalpayment.IsProviderError(err)
		if !ok || resp != nil || pe.StatusCode != 0 || !pe.Temporary() || pe.Op != "charge" || pe.Provider != p.Name() {
			t.Fatalf("%s charge with nothing listening: %+v, %v", p.Name(), resp, err)
		}
		resp, err = p.Verify("u-1", "c-1", "w-1", "ref-1", 50, "usd")
		if _, ok := capitalpayment.IsProviderError(err); !ok || resp != nil {
			t.Fatalf("%s verify with nothing listening: %+v, %v", p.Name(), resp, err)
		}
	}
}

func TestVerifyOutcomes(t *testing.T) {
	t.Run("stripe: an unknown session is a known failure", func(t *testing.T) {
		stripeAPI(t, nil) // 404 resource_missing for the session
		resp, err := providers.NewStripe().Verify("u-1", "c-1", "w-1", "cs_unknown", 50, "usd")
		if err != nil || resp == nil || resp.Status || resp.Code != "resource_missing" {
			t.Fatalf("%+v, %v", resp, err)
		}
	})
	t.Run("stripe: Stripe failing is an error", func(t *testing.T) {
		stripeAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
			w.WriteHeader(502)
			return true
		})
		if resp, err := providers.NewStripe().Verify("u-1", "c-1", "w-1", "cs_1", 50, "usd"); err == nil {
			t.Fatalf("%+v", resp)
		}
	})
	t.Run("paystack: a failed transaction gives its reason", func(t *testing.T) {
		_, base := newStandIn(t, func(w http.ResponseWriter, r *http.Request, _ string) {
			fmt.Fprint(w, `{"status":true,"data":{"reference":"ref-1","status":"failed","amount":50,"currency":"USD","gateway_response":"Declined"}}`)
		})
		t.Setenv("PSK_BASE_URL", base)
		resp, err := providers.NewPaystack().Verify("u-1", "c-1", "w-1", "ref-1", 50, "USD")
		if err != nil || resp == nil || resp.Status || resp.Message != "Declined" || resp.Code != "failed" {
			t.Fatalf("%+v, %v", resp, err)
		}
	})
}
