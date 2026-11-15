package tests

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

// A card check saves a card for later charges and keeps no money: Stripe Checkout in setup mode
// charges nothing; Paystack takes its smallest charge and VerifyCheck refunds it.

const setupSession = `{"id":"cs_test_setup","object":"checkout.session","mode":"setup","status":"complete","payment_status":"no_payment_required",
	"amount_total":null,"currency":"usd","customer":"cus_1","customer_details":{"email":"o@example.test"},"setup_intent":%s}`

const savedPM = `{"id":"pm_9","object":"payment_method","customer":"cus_1","card":{"brand":"visa","last4":"4242","fingerprint":"fp_9","country":"US","exp_month":12,"exp_year":2031}}`

func TestStripeCardCheckChargesNothing(t *testing.T) {
	for _, c := range []struct {
		name, setupIntent string
		paths             []string // more GETs Stripe is asked
	}{
		{"the session's SetupIntent expanded", `{"id":"seti_1","object":"setup_intent","status":"succeeded","payment_method":` + savedPM + `}`, nil},
		{"the SetupIntent and payment method by id", `"seti_1"`, []string{"/v1/setup_intents/seti_1", "/v1/payment_methods/pm_9"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := stripeAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
				switch {
				case r.Method == "POST" && r.URL.Path == "/v1/checkout/sessions":
					fmt.Fprint(w, `{"id":"cs_test_setup","object":"checkout.session","mode":"setup","client_secret":"cs_test_setup_secret"}`)
				case r.URL.Path == "/v1/checkout/sessions/cs_test_setup":
					fmt.Fprintf(w, setupSession, c.setupIntent)
				case r.URL.Path == "/v1/setup_intents/seti_1":
					fmt.Fprint(w, `{"id":"seti_1","object":"setup_intent","status":"succeeded","payment_method":"pm_9"}`)
				case r.URL.Path == "/v1/payment_methods/pm_9":
					fmt.Fprint(w, savedPM)
				default:
					return false
				}
				return true
			})
			var s capitalpayment.CardChecker = providers.NewStripe()
			out, err := s.InitCheck("Ada", "", "o@example.test", "u-1", "c-1", "w-1", 50, "USD")
			if err != nil || out["reference"] != "cs_test_setup" || out["secret"] != "cs_test_setup_secret" || out["check"] != capitalpayment.CheckSetup {
				t.Fatalf("init check %v, %v", out, err)
			}
			r, _ := api.last("POST", "/v1/checkout/sessions")
			f := r.Form()
			if f.Get("mode") != "setup" || f.Get("currency") != "usd" || f.Get("customer") != "cus_1" || f.Get("payment_method_types[0]") != "card" ||
				f.Get("setup_intent_data[metadata][workspaceId]") != "w-1" || f.Get("metadata[workspaceId]") != "w-1" {
				t.Fatalf("setup session form %v", f)
			}
			for k := range f {
				if strings.HasPrefix(k, "line_items") || strings.HasPrefix(k, "payment_intent_data") {
					t.Fatalf("a setup session with %s", k)
				}
			}
			resp, err := s.VerifyCheck("u-1", "c-1", "w-1", "cs_test_setup", 50, "USD")
			if err != nil || resp == nil || !resp.Status {
				t.Fatalf("verify check %+v, %v", resp, err)
			}
			cards, _ := resp.Data.([]capitalpayment.CardLinkData)
			if len(cards) != 1 || cards[0].Token != "pm_9" || cards[0].Signature != "fp_9" || cards[0].Email != "o@example.test" ||
				cards[0].Meta["customerId"] != "cus_1" || cards[0].Meta["last4"] != "4242" || cards[0].Meta["expiry"] != "12/2031" {
				t.Fatalf("cards %+v", resp.Data)
			}
			if r, _ := api.last("GET", "/v1/checkout/sessions/cs_test_setup"); !strings.Contains(r.Query, "setup_intent.payment_method") {
				t.Fatalf("the session was read without its SetupIntent: %q", r.Query)
			}
			for _, p := range c.paths {
				if api.count("GET", p) != 1 {
					t.Fatalf("GET %s not asked", p)
				}
			}
			if api.count("POST", "/v1/payment_intents") != 0 || api.count("GET", "/v1/customers/cus_1/payment_methods") != 0 {
				t.Fatal("a card check charged or listed cards")
			}
		})
	}
}

func TestStripeCardCheckNotConfirmed(t *testing.T) {
	for _, c := range []struct{ name, session, wantCode string }{
		{"the card was refused", fmt.Sprintf(setupSession, `{"id":"seti_1","status":"requires_payment_method","last_setup_error":{"type":"card_error","code":"card_declined","decline_code":"do_not_honor","message":"Your card was declined."}}`), "do_not_honor"},
		{"the session is still open", `{"id":"cs_test_setup","mode":"setup","status":"open","payment_status":"no_payment_required"}`, "open"},
	} {
		t.Run(c.name, func(t *testing.T) {
			stripeAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
				if r.URL.Path != "/v1/checkout/sessions/cs_test_setup" {
					return false
				}
				fmt.Fprint(w, c.session)
				return true
			})
			resp, err := providers.NewStripe().VerifyCheck("u-1", "c-1", "w-1", "cs_test_setup", 50, "USD")
			if err != nil || resp == nil || resp.Status || resp.Code != c.wantCode {
				t.Fatalf("%+v, %v", resp, err)
			}
		})
	}
}

// paystackCheckAPI verifies any reference as a successful 50-cent charge of a reusable card and
// answers refunds with refund.
func paystackCheckAPI(t *testing.T, refundStatus int, refundBody string) *standIn {
	api, base := newStandIn(t, func(w http.ResponseWriter, r *http.Request, body string) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/transaction/verify/"):
			fmt.Fprintf(w, `{"status":true,"data":{"reference":%q,"status":"success","amount":50,"currency":"USD","gateway_response":"Approved",
				"authorization":{"authorization_code":"AUTH_1","reusable":true,"signature":"SIG_1","country_code":"NG","bin":"408408","last4":"4081","exp_month":"12","exp_year":"2030","bank":"Test Bank"},
				"customer":{"email":"o@example.test"}}}`, strings.TrimPrefix(r.URL.Path, "/transaction/verify/"))
		case r.URL.Path == "/refund":
			w.WriteHeader(refundStatus)
			fmt.Fprint(w, refundBody)
		default:
			http.NotFound(w, r)
		}
	})
	t.Setenv("PSK_BASE_URL", base)
	t.Setenv("PSK_SECRET_KEY", "sk_test_paystack")
	return api
}

func TestPaystackCardCheckIsRefunded(t *testing.T) {
	for _, c := range []struct {
		name, refund, wantCode string
		refundStatus           int
	}{
		{"refunded", `{"status":true,"message":"Refund has been queued for processing","data":{"status":"pending"}}`, "", 200},
		{"already refunded", `{"status":false,"message":"Transaction has been fully reversed"}`, "", 400},
		{"the refund failed", `{"status":false,"message":"Service unavailable"}`, capitalpayment.CodeRefundFailed, 503},
		{"the refund was refused", `{"status":false,"message":"Refund amount cannot be greater than transaction amount"}`, capitalpayment.CodeRefundFailed, 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := paystackCheckAPI(t, c.refundStatus, c.refund)
			var p capitalpayment.CardChecker = providers.NewPaystack()
			out, err := p.InitCheck("Ada", "", "o@example.test", "u-1", "c-1", "w-1", 50, "USD")
			ref, _ := out["reference"].(string)
			if err != nil || !strings.HasPrefix(ref, "PSK") || out["check"] != capitalpayment.CheckRefund {
				t.Fatalf("init check %v, %v", out, err)
			}
			resp, err := p.VerifyCheck("u-1", "c-1", "w-1", ref, 50, "USD")
			if err != nil || resp == nil || !resp.Status || resp.Code != c.wantCode {
				t.Fatalf("verify check %+v, %v", resp, err)
			}
			if card, ok := resp.Data.(capitalpayment.CardLinkData); !ok || card.Token != "AUTH_1" {
				t.Fatalf("the card was not kept: %+v", resp.Data)
			}
			r, ok := api.last("POST", "/refund")
			if !ok || r.Body != fmt.Sprintf(`{"transaction":%q}`, ref) {
				t.Fatalf("refund request %+v", r)
			}
		})
	}
}

func TestPaystackRefundsPart(t *testing.T) {
	api := paystackCheckAPI(t, 200, `{"status":true,"message":"Refund has been queued for processing","data":{"status":"pending"}}`)
	resp, err := providers.NewPaystack().Refund("inv-1-2", 1200, "USD")
	if err != nil || !resp.Status {
		t.Fatalf("%+v, %v", resp, err)
	}
	if r, _ := api.last("POST", "/refund"); r.Body != `{"amount":1200,"currency":"USD","transaction":"inv-1-2"}` {
		t.Fatalf("refund request %s", r.Body)
	}
}
