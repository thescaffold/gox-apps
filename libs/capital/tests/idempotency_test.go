package tests

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

// A charge whose answer is lost (the connection drops after the provider charged) is retried with
// the same reference, and the card is charged once.

// dropAnswer closes the connection without answering.
func dropAnswer(t *testing.T, w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}

func TestStripeRetryChargesOnce(t *testing.T) {
	var mu sync.Mutex
	charged := 0
	results := map[string]string{} // Idempotency-Key → the first answer, as Stripe keeps it
	first := true
	api := stripeAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.URL.Path != "/v1/payment_intents" {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			t.Error("a charge without an Idempotency-Key")
		}
		if res, ok := results[key]; ok {
			fmt.Fprint(w, res)
			return true
		}
		charged++
		results[key] = `{"id":"pi_1","status":"succeeded"}`
		if first {
			first = false
			dropAnswer(t, w)
			return true
		}
		fmt.Fprint(w, results[key])
		return true
	})
	s := providers.NewStripe()
	resp, err := s.Charge(savedCard("stripe"), "u-1", "c-1", "w-1", "inv-1-1", 2400, "usd")
	if pe, ok := capitalpayment.IsProviderError(err); !ok || !pe.Temporary() {
		t.Fatalf("a lost answer: %+v, %v", resp, err)
	}
	resp, err = s.Charge(savedCard("stripe"), "u-1", "c-1", "w-1", "inv-1-1", 2400, "usd")
	if err != nil || !resp.Status {
		t.Fatalf("the retry: %+v, %v", resp, err)
	}
	if charged != 1 {
		t.Fatalf("charged %d times", charged)
	}
	r, _ := api.last("POST", "/v1/payment_intents")
	if r.Idempotency != "inv-1-1:pm_1" {
		t.Fatalf("Idempotency-Key %q", r.Idempotency)
	}
	// Another card under the same reference (PaymentService's next card after a decline) is
	// another request.
	other := savedCard("stripe")
	tok := "pm_2"
	other.Token = &tok
	if _, err := s.Charge(other, "u-1", "c-1", "w-1", "inv-1-1", 2400, "usd"); err != nil || charged != 2 {
		t.Fatalf("the next card: %v, charged %d", err, charged)
	}
	// Nothing else Stripe is asked carries a key.
	if r, _ := api.last("POST", "/v1/customers"); r.Idempotency != "" {
		t.Fatalf("a key on %s %s", r.Method, r.Path)
	}
}

func TestPaystackRetryChargesOnce(t *testing.T) {
	var mu sync.Mutex
	taken := map[string]float64{} // reference → amount
	first := true
	api, base := newStandIn(t, func(w http.ResponseWriter, r *http.Request, body string) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/transaction/charge_authorization":
			var in map[string]any
			_ = json.Unmarshal([]byte(body), &in)
			ref, _ := in["reference"].(string)
			if _, ok := taken[ref]; ok {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"status":false,"message":"Duplicate Transaction Reference"}`)
				return
			}
			taken[ref] = in["amount"].(float64)
			if first {
				first = false
				dropAnswer(t, w)
				return
			}
			fmt.Fprintf(w, `{"status":true,"data":{"status":"success","reference":%q}}`, ref)
		case strings.HasPrefix(r.URL.Path, "/transaction/verify/"):
			ref := strings.TrimPrefix(r.URL.Path, "/transaction/verify/")
			amount, ok := taken[ref]
			if !ok {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"status":false,"message":"Transaction reference not found"}`)
				return
			}
			fmt.Fprintf(w, `{"status":true,"data":{"status":"success","reference":%q,"amount":%v,"currency":"USD","gateway_response":"Approved"}}`, ref, amount)
		default:
			http.NotFound(w, r)
		}
	})
	t.Setenv("PSK_BASE_URL", base)
	t.Setenv("PSK_SECRET_KEY", "sk_test_paystack")
	p := providers.NewPaystack()
	if _, err := p.Charge(savedCard("paystack"), "u-1", "c-1", "w-1", "inv-1-1", 2400, "USD"); err == nil {
		t.Fatal("a lost answer was not an error")
	}
	resp, err := p.Charge(savedCard("paystack"), "u-1", "c-1", "w-1", "inv-1-1", 2400, "USD")
	if err != nil || !resp.Status {
		t.Fatalf("the retry: %+v, %v", resp, err)
	}
	if len(taken) != 1 || api.count("POST", "/transaction/charge_authorization") != 2 {
		t.Fatalf("taken %v", taken)
	}
	// The same reference for another amount is not taken for paid.
	if resp, err := p.Charge(savedCard("paystack"), "u-1", "c-1", "w-1", "inv-1-1", 9900, "USD"); err == nil {
		t.Fatalf("another amount under a used reference: %+v", resp)
	}
}
