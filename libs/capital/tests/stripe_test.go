package tests

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

// stripeAPI answers the calls capital's Stripe makes, as Stripe documents them.
func stripeAPI(t *testing.T, more func(w http.ResponseWriter, r *http.Request, body string) bool) *standIn {
	t.Helper()
	s, base := newStandIn(t, func(w http.ResponseWriter, r *http.Request, body string) {
		if more != nil && more(w, r, body) {
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/customers":
			fmt.Fprint(w, `{"object":"list","data":[]}`)
		case r.Method == "POST" && r.URL.Path == "/v1/customers":
			fmt.Fprint(w, `{"id":"cus_1","object":"customer"}`)
		case r.Method == "POST" && r.URL.Path == "/v1/checkout/sessions":
			fmt.Fprint(w, `{"id":"cs_test_1","object":"checkout.session","client_secret":"cs_test_1_secret"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","code":"resource_missing","message":"Unrecognized request URL (%s: %s)"}}`, r.Method, r.URL.Path)
		}
	})
	t.Setenv("STR_BASE_URL", base+"/")
	t.Setenv("STR_SECRET_KEY", "sk_test_capital")
	return s
}

func TestStripeBaseURL(t *testing.T) {
	api := stripeAPI(t, nil)
	out, err := providers.NewStripe().Init("Ada", "Lovelace", "ada@example.test", "u-1", "c-1", "w-1", 50, "usd")
	if err != nil {
		t.Fatal(err)
	}
	if out["reference"] != "cs_test_1" || out["secret"] != "cs_test_1_secret" {
		t.Fatalf("init answered %v", out)
	}
	for _, c := range []struct{ method, path string }{{"GET", "/v1/customers"}, {"POST", "/v1/customers"}, {"POST", "/v1/checkout/sessions"}} {
		r, ok := api.last(c.method, c.path)
		if !ok {
			t.Fatalf("no %s %s reached STR_BASE_URL", c.method, c.path)
		}
		if !strings.HasPrefix(r.Auth, "Basic ") {
			t.Fatalf("%s %s without the secret key", c.method, c.path)
		}
		// every call names the API version, whatever the account's default (ui_mode custom needs Basil)
		if r.Version != providers.StripeAPIVersion {
			t.Fatalf("%s %s with Stripe-Version %q, want %s", c.method, c.path, r.Version, providers.StripeAPIVersion)
		}
	}
	if r, _ := api.last("POST", "/v1/checkout/sessions"); r.Form().Get("mode") != "payment" || r.Form().Get("customer") != "cus_1" {
		t.Fatalf("checkout session form %v", r.Form())
	}
}

// A payment-mode session (Init) is verified as before: paid, at least the amount, and the
// customer's cards listed.
func TestStripeVerifiesAPaidSession(t *testing.T) {
	stripeAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
		switch {
		case r.URL.Path == "/v1/checkout/sessions/cs_test_1":
			fmt.Fprint(w, `{"id":"cs_test_1","mode":"payment","status":"complete","payment_status":"paid","amount_total":50,"currency":"usd","customer_details":{"email":"o@example.test"},"setup_intent":null}`)
		case r.Method == "GET" && r.URL.Path == "/v1/customers":
			fmt.Fprint(w, `{"data":[{"id":"cus_1"}]}`)
		case r.URL.Path == "/v1/customers/cus_1/payment_methods":
			fmt.Fprint(w, `{"data":[{"id":"pm_1","card":{"fingerprint":"fp_1","brand":"visa","last4":"4242","country":"US","exp_month":12,"exp_year":2030}}]}`)
		default:
			return false
		}
		return true
	})
	s := providers.NewStripe()
	resp, err := s.Verify("u-1", "c-1", "w-1", "cs_test_1", 50, "usd")
	if err != nil || !resp.Status {
		t.Fatalf("%+v, %v", resp, err)
	}
	if resp, err := s.Verify("u-1", "c-1", "w-1", "cs_test_1", 100, "usd"); err != nil || resp.Status {
		t.Fatalf("less than the amount verified: %+v, %v", resp, err)
	}
}
