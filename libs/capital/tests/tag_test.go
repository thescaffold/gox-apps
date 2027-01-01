package tests

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

// Every payment says which product it is for: the products share one account at each provider.

func paystackAPI(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body string)) *standIn {
	t.Helper()
	api, base := newStandIn(t, handle)
	t.Setenv("PSK_BASE_URL", base)
	t.Setenv("PSK_SECRET_KEY", "sk_test_paystack")
	return api
}

func TestReferenceNamesTheProduct(t *testing.T) {
	p := providers.NewPaystack()
	for client, want := range map[string]string{
		"envelope":                             `^envelope-(chk|pay)-[a-z0-9]{32}$`,
		"Origine":                              `^origine-(chk|pay)-[a-z0-9]{32}$`,
		"3f0c2d1e-0000-4000-8000-000000000001": `^PSK-`, // an id is not a product's name
		"":                                     `^PSK-`,
	} {
		chk, err := p.InitCheck("", "", "a@b.c", "u", client, "w", 100_00, "NGN")
		if err != nil {
			t.Fatal(err)
		}
		pay, err := p.Init("", "", "a@b.c", "u", client, "w", 100_00, "NGN")
		if err != nil {
			t.Fatal(err)
		}
		for _, out := range []map[string]any{chk, pay} {
			if ref, _ := out["reference"].(string); !regexp.MustCompile(want).MatchString(ref) {
				t.Errorf("client %q: reference %q, want %s", client, ref, want)
			}
		}
	}
}

func TestPaystackPaymentsAreTagged(t *testing.T) {
	api := paystackAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path == "/transaction/initialize" {
			fmt.Fprint(w, `{"status":true,"data":{"authorization_url":"https://checkout.paystack.com/x","access_code":"ac_1","reference":"envelope-chk-1"}}`)
			return
		}
		fmt.Fprint(w, `{"status":true,"data":{"status":"success"}}`)
	})
	p := providers.NewPaystack()
	tagged := func(m map[string]any) {
		t.Helper()
		fields, _ := m["custom_fields"].([]any)
		if m["product"] != "envelope" || m["workspaceId"] != "w-1" || len(fields) != 1 || fields[0].(map[string]any)["value"] != "envelope" {
			t.Fatalf("custom data %v", m)
		}
	}

	if _, err := p.Charge(savedCard("paystack"), "u-1", "envelope", "w-1", "envelope-bud-1-1", 2400, "NGN"); err != nil {
		t.Fatal(err)
	}
	r, _ := api.last("POST", "/transaction/charge_authorization")
	var charge struct {
		Metadata string `json:"metadata"` // a string of JSON, as this call takes it
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(r.Body), &charge); err != nil || json.Unmarshal([]byte(charge.Metadata), &meta) != nil {
		t.Fatalf("charge body %s (%v)", r.Body, err)
	}
	tagged(meta)

	in := capitalpayment.OpenInput{Reference: "envelope-chk-1", Product: "envelope", WorkspaceID: "w-1", UserID: "u-1", Email: "a@b.c",
		Amount: 100_00, Currency: "ngn", Channels: []string{"card"}}
	code, err := p.Open(in)
	if err != nil || code != "ac_1" {
		t.Fatalf("open: %q, %v", code, err)
	}
	r, _ = api.last("POST", "/transaction/initialize")
	var open struct {
		Email, Currency, Reference string
		Amount                     int64
		Channels                   []string
		Metadata                   map[string]any
	}
	if err := json.Unmarshal([]byte(r.Body), &open); err != nil {
		t.Fatal(err)
	}
	if open.Amount != 100_00 || open.Currency != "NGN" || open.Reference != in.Reference || open.Email != "a@b.c" || len(open.Channels) != 1 {
		t.Fatalf("opened %+v", open)
	}
	tagged(open.Metadata)
	in.Reference = "envelope-chk-2" // the answer names another
	if _, err := p.Open(in); err == nil {
		t.Fatal("an answer for another reference was taken")
	}
}

func TestStripePaymentsAreTagged(t *testing.T) {
	api := stripeAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.URL.Path != "/v1/payment_intents" {
			return false
		}
		fmt.Fprint(w, `{"id":"pi_1","status":"succeeded"}`)
		return true
	})
	s := providers.NewStripe()
	if _, err := s.InitCheckFor("", "A", "B", "a@b.c", "u-1", "envelope", "w-1", 0, "USD"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Charge(savedCard("stripe"), "u-1", "envelope", "w-1", "envelope-bud-1-1", 2400, "usd"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/customers", "/v1/checkout/sessions", "/v1/payment_intents"} {
		r, _ := api.last("POST", path)
		if r.Form().Get("metadata[product]") != "envelope" || r.Form().Get("metadata[clientId]") != "envelope" {
			t.Errorf("%s: %v", path, r.Form())
		}
	}
	if r, _ := api.last("POST", "/v1/checkout/sessions"); r.Form().Get("setup_intent_data[metadata][product]") != "envelope" {
		t.Errorf("the setup intent is not tagged: %v", r.Form())
	}
}

// Another product's payment is never taken for this one's, whichever way Paystack gives the
// custom data back; one from before the tag still is.
func TestPaystackTagIsChecked(t *testing.T) {
	for _, c := range []struct {
		meta, product string
		ok            bool
	}{
		{`{"product":"envelope"}`, "envelope", true},
		{`"{\"product\":\"envelope\"}"`, "envelope", true},
		{`{"product":"origine"}`, "origine", false},
		{`"{\"product\":\"origine\"}"`, "origine", false},
		{`""`, "", true},
		{`null`, "", true},
		{`0`, "", true},
	} {
		paystackAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) {
			fmt.Fprintf(w, `{"status":true,"data":{"status":"success","reference":"ref-1","amount":10000,"currency":"NGN","metadata":%s,
				"customer":{"email":"a@b.c"},"authorization":{"authorization_code":"AUTH_1","reusable":true,"signature":"SIG_1"}}}`, c.meta)
		})
		p := providers.NewPaystack()
		resp, err := p.Verify("u", "envelope", "w", "ref-1", 100_00, "NGN")
		if err != nil || resp.Status != c.ok {
			t.Errorf("metadata %s: verified %+v, %v; want %v", c.meta, resp, err, c.ok)
		}
		if got, err := p.Paid("ref-1"); err != nil || !got.Paid || got.Product != c.product {
			t.Errorf("metadata %s: paid %+v, %v; want product %q", c.meta, got, err, c.product)
		}
	}
}

func TestPaystackSettled(t *testing.T) {
	for _, c := range []struct {
		name, body, code string
		status           int
		none, paid, fail bool
	}{
		{name: "paid", status: 200, body: `{"status":true,"data":{"status":"success","reference":"r-1","amount":2400}}`, paid: true},
		{name: "declined", status: 200, body: `{"status":true,"data":{"status":"failed","reference":"r-1","amount":2400}}`, code: capitalpayment.CodeDeclined},
		{name: "on its way", status: 200, body: `{"status":true,"data":{"status":"pending","reference":"r-1","amount":2400}}`, code: capitalpayment.CodePending},
		{name: "never got it", status: 400, body: `{"status":false,"message":"Transaction reference not found"}`, none: true},
		{name: "another refusal", status: 400, body: `{"status":false,"message":"Something else"}`, fail: true},
		{name: "another amount", status: 200, body: `{"status":true,"data":{"status":"success","reference":"r-1","amount":9900}}`, fail: true},
		{name: "down", status: 503, body: `{}`, fail: true},
	} {
		api := paystackAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) { w.WriteHeader(c.status); fmt.Fprint(w, c.body) })
		resp, err := providers.NewPaystack().Settled(nil, "r-1", 2400, "NGN")
		checkSettled(t, c.name, resp, err, c.none, c.paid, c.fail, c.code)
		if api.count("POST", "/transaction/charge_authorization") != 0 {
			t.Errorf("%s: reading charged", c.name)
		}
	}
}

func TestStripeSettled(t *testing.T) {
	pi := func(ref, status string) string {
		return fmt.Sprintf(`{"id":"pi","status":%q,"metadata":{"reference":%q}}`, status, ref)
	}
	for _, c := range []struct {
		name, body, code string
		status           int
		none, paid, fail bool
	}{
		{name: "paid", status: 200, body: pi("other", "processing") + "," + pi("r-1", "succeeded"), paid: true},
		{name: "paid on an earlier card", status: 200, body: pi("r-1", "requires_payment_method") + "," + pi("r-1", "succeeded"), paid: true},
		{name: "on its way", status: 200, body: pi("r-1", "processing") + "," + pi("r-1", "requires_payment_method"), code: capitalpayment.CodePending},
		{name: "declined", status: 200, body: pi("r-1", "requires_payment_method"), code: "requires_payment_method"},
		{name: "never got it", status: 200, body: pi("other", "succeeded"), none: true},
		{name: "down", status: 500, body: "", fail: true},
	} {
		api := stripeAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
			if r.Method != "GET" || r.URL.Path != "/v1/payment_intents" {
				return false
			}
			w.WriteHeader(c.status)
			fmt.Fprintf(w, `{"data":[%s]}`, c.body)
			return true
		})
		resp, err := providers.NewStripe().Settled(savedCard("stripe"), "r-1", 2400, "usd")
		checkSettled(t, c.name, resp, err, c.none, c.paid, c.fail, c.code)
		if r, _ := api.last("GET", "/v1/payment_intents"); !strings.Contains(r.Query, "customer=cus_") {
			t.Errorf("%s: asked %q", c.name, r.Query)
		}
	}
}

func checkSettled(t *testing.T, name string, resp *capitalpayment.ProviderResponse, err error, none, paid, fail bool, code string) {
	t.Helper()
	switch {
	case fail:
		if _, ok := capitalpayment.IsProviderError(err); !ok || resp != nil {
			t.Errorf("%s: %+v, %v; want no answer", name, resp, err)
		}
	case err != nil:
		t.Errorf("%s: %v", name, err)
	case none:
		if resp != nil {
			t.Errorf("%s: %+v, want no such charge", name, resp)
		}
	case resp == nil || resp.Status != paid || (!paid && resp.Code != code):
		t.Errorf("%s: %+v; want paid %v, code %q", name, resp, paid, code)
	}
}
