package tests

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

// One Stripe customer per workspace: InitCheck finds the customer by billing email, so two
// workspaces with one email share it (and its cards); InitCheckFor creates a customer per
// workspace and then reuses the one the host keeps.

func TestStripeOneCustomerPerWorkspace(t *testing.T) {
	n := 0
	api := stripeAPI(t, func(w http.ResponseWriter, r *http.Request, body string) bool {
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/customers":
			// Stripe has a customer with this email already (another workspace's).
			fmt.Fprint(w, `{"object":"list","data":[{"id":"cus_shared","object":"customer"}]}`)
		case r.Method == "POST" && r.URL.Path == "/v1/customers":
			n++
			fmt.Fprintf(w, `{"id":"cus_ws%d","object":"customer"}`, n)
		case r.Method == "POST" && r.URL.Path == "/v1/checkout/sessions":
			fmt.Fprint(w, `{"id":"cs_test_setup","object":"checkout.session","mode":"setup","client_secret":"cs_test_setup_secret"}`)
		default:
			return false
		}
		return true
	})
	var s capitalpayment.CustomerCardChecker = providers.NewStripe()

	// The email lookup InitCheck does lands both workspaces on one customer.
	out, err := s.InitCheck("Ada", "", "billing@example.test", "u-1", "c-1", "w-1", 50, "USD")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := api.last("POST", "/v1/checkout/sessions"); r.Form().Get("customer") != "cus_shared" {
		t.Fatalf("InitCheck's customer %q", r.Form().Get("customer"))
	}
	_ = out

	// InitCheckFor with no customer: a new one for each workspace, never looked up by email.
	lookups := api.count("GET", "/v1/customers")
	a, err := s.InitCheckFor("", "Ada", "", "billing@example.test", "u-1", "c-1", "w-1", 50, "USD")
	if err != nil || a["customer"] != "cus_ws1" || a["check"] != capitalpayment.CheckSetup || a["reference"] != "cs_test_setup" {
		t.Fatalf("first workspace %v %v", a, err)
	}
	b, err := s.InitCheckFor("", "Bo", "", "billing@example.test", "u-2", "c-1", "w-2", 50, "USD")
	if err != nil || b["customer"] != "cus_ws2" {
		t.Fatalf("second workspace %v %v", b, err)
	}
	if api.count("GET", "/v1/customers") != lookups {
		t.Fatal("InitCheckFor looked a customer up by email")
	}
	if r, _ := api.last("POST", "/v1/customers"); r.Form().Get("metadata[workspaceId]") != "w-2" || r.Form().Get("email") != "billing@example.test" {
		t.Fatalf("the customer's form %v", r.Form())
	}
	if r, _ := api.last("POST", "/v1/checkout/sessions"); r.Form().Get("customer") != "cus_ws2" || r.Form().Get("mode") != "setup" {
		t.Fatalf("the second session's form %v", r.Form())
	}

	// The kept customer is reused: no customer is created.
	again, err := s.InitCheckFor("cus_ws1", "Ada", "", "billing@example.test", "u-1", "c-1", "w-1", 50, "USD")
	if err != nil || again["customer"] != "cus_ws1" || n != 2 {
		t.Fatalf("again %v %v (created %d)", again, err, n)
	}
	if r, _ := api.last("POST", "/v1/checkout/sessions"); r.Form().Get("customer") != "cus_ws1" {
		t.Fatalf("the kept customer's session %v", r.Form())
	}
}

func TestStripeKeptCustomerGone(t *testing.T) {
	api := stripeAPI(t, func(w http.ResponseWriter, r *http.Request, body string) bool {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/checkout/sessions":
			if strings.Contains(body, "customer=cus_deleted") {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"type":"invalid_request_error","code":"resource_missing","param":"customer","message":"No such customer: 'cus_deleted'"}}`)
				return true
			}
			fmt.Fprint(w, `{"id":"cs_test_2","object":"checkout.session","mode":"setup","client_secret":"cs_test_2_secret"}`)
		case r.Method == "POST" && r.URL.Path == "/v1/customers":
			fmt.Fprint(w, `{"id":"cus_new","object":"customer"}`)
		default:
			return false
		}
		return true
	})
	out, err := providers.NewStripe().InitCheckFor("cus_deleted", "Ada", "", "o@example.test", "u-1", "c-1", "w-1", 50, "USD")
	if err != nil || out["customer"] != "cus_new" || out["reference"] != "cs_test_2" {
		t.Fatalf("a deleted customer %v %v", out, err)
	}
	if api.count("POST", "/v1/checkout/sessions") != 2 || api.count("GET", "/v1/customers") != 0 {
		t.Fatal("not retried once on a new customer")
	}
	// Another refusal is the host's error, not a new customer.
	api2 := stripeAPI(t, func(w http.ResponseWriter, r *http.Request, body string) bool {
		if r.Method == "POST" && r.URL.Path == "/v1/checkout/sessions" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error","code":"parameter_invalid_empty","message":"Bad currency"}}`)
			return true
		}
		return false
	})
	if _, err := providers.NewStripe().InitCheckFor("cus_1", "Ada", "", "o@example.test", "u-1", "c-1", "w-1", 50, ""); err == nil {
		t.Fatal("a refused session opened")
	}
	if api2.count("POST", "/v1/customers") != 0 {
		t.Fatal("a refusal other than a missing customer made a customer")
	}
}

func TestFakeKeepsTheCustomer(t *testing.T) {
	f := providers.NewFake("stripe")
	a, _ := f.InitCheckFor("", "", "", "billing@example.test", "", "", "w-1", 0, "USD")
	b, _ := f.InitCheckFor("", "", "", "billing@example.test", "", "", "w-2", 0, "USD")
	if a["customer"] == "" || a["customer"] == b["customer"] {
		t.Fatalf("customers %v %v", a["customer"], b["customer"])
	}
	c, _ := f.InitCheckFor(a["customer"].(string), "", "", "billing@example.test", "", "", "w-1", 0, "USD")
	resp, err := f.VerifyCheck("", "", "w-1", c["reference"].(string), 0, "USD")
	if err != nil || !resp.Status {
		t.Fatalf("verify %+v %v", resp, err)
	}
	if got := resp.Data.(capitalpayment.CardLinkData).Meta["customerId"]; got != a["customer"] {
		t.Fatalf("the saved card's customer %v, want %v", got, a["customer"])
	}
}
