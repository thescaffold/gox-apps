package tests

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

const (
	liveProduct = "captest"
	liveEmail   = "capital-test@example.com"
	liveAmount  = 10000.0 // kobo
)

// TestPaystackLive runs the provider against Paystack's own test mode. CAPITAL_PAYSTACK_KEY_FILE
// names a file holding a test secret key; without it the test is skipped, and a live key is refused.
func TestPaystackLive(t *testing.T) {
	file := os.Getenv("CAPITAL_PAYSTACK_KEY_FILE")
	if file == "" {
		t.Skip("CAPITAL_PAYSTACK_KEY_FILE not set")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(key, "sk_test_") {
		t.Fatal("the key is not a Paystack test secret key (sk_test_…); nothing was sent")
	}
	oldKey, hadKey := os.LookupEnv("PSK_SECRET_KEY")
	oldBase, hadBase := os.LookupEnv("PSK_BASE_URL")
	os.Setenv("PSK_SECRET_KEY", key)
	os.Unsetenv("PSK_BASE_URL")
	p := providers.NewPaystack()
	restore := func(name, old string, had bool) {
		if had {
			os.Setenv(name, old)
		} else {
			os.Unsetenv(name)
		}
	}
	restore("PSK_SECRET_KEY", oldKey, hadKey)
	restore("PSK_BASE_URL", oldBase, hadBase)
	ref := func(kind string) string { return capitalpayment.NewReference(liveProduct, kind, "PSK") }

	t.Run("a payment opened by the server carries the product", func(t *testing.T) {
		t.Parallel()
		r := ref(capitalpayment.KindPay)
		code, err := p.Open(capitalpayment.OpenInput{Email: liveEmail, Amount: int64(liveAmount), Currency: "NGN", Reference: r, Product: liveProduct, WorkspaceID: "ws", UserID: "user"})
		if err != nil || code == "" {
			t.Fatalf("open: code %q, %v", code, err)
		}
		got, err := p.Paid(r)
		if err != nil {
			t.Fatal(err)
		}
		if got.Paid || got.Product != liveProduct {
			t.Fatalf("an unpaid payment reads %+v", got)
		}
	})

	t.Run("a reference Paystack never got has no outcome", func(t *testing.T) {
		t.Parallel()
		out, err := p.Settled(nil, ref(capitalpayment.KindBudget), liveAmount, "NGN")
		if out != nil || err != nil {
			t.Fatalf("got %+v, %v", out, err)
		}
	})

	t.Run("a saved card is charged once per reference, tagged, and refunded", func(t *testing.T) {
		t.Parallel()
		card := liveCard(t, key, ref(capitalpayment.KindCheck), "4084084084084081", "408")
		r := capitalpayment.NewReference(liveProduct, capitalpayment.KindBudget, "PSK") + "-1"
		for try := 1; try <= 2; try++ { // the second is a retry after a lost answer
			out, err := p.Charge(card, "user", liveProduct, "ws", r, liveAmount, "NGN")
			if err != nil || !out.Status {
				t.Fatalf("charge %d: %+v, %v", try, out, err)
			}
		}
		if out, err := p.Settled(card, r, liveAmount, "NGN"); err != nil || out == nil || !out.Status {
			t.Fatalf("settled: %+v, %v", out, err)
		}
		got, err := p.Paid(r)
		if err != nil || !got.Paid || got.Product != liveProduct {
			t.Fatalf("paid: %+v, %v", got, err)
		}
		if out, err := p.Verify("user", "otherproduct", "ws", r, liveAmount, "NGN"); err != nil || out.Status {
			t.Fatalf("another product took the payment: %+v, %v", out, err)
		}
		if out, err := p.Refund(r, 0, "NGN"); err != nil || !out.Status {
			t.Fatalf("refund: %+v, %v", out, err)
		}
	})

	t.Run("a declined reference stays declined and a new one is charged", func(t *testing.T) {
		t.Parallel()
		good := liveCard(t, key, ref(capitalpayment.KindCheck), "4084084084084081", "408")
		r := ref(capitalpayment.KindBudget)
		answer := livePost(t, key, "/charge", map[string]any{"email": liveEmail, "amount": int64(liveAmount), "currency": "NGN", "reference": r + "-1",
			"card": liveCardBody("4084080000005408", "001")})
		out, err := p.Settled(good, r+"-1", liveAmount, "NGN")
		if err != nil || out == nil || out.Status || out.Code != capitalpayment.CodeDeclined {
			t.Fatalf("Paystack's declining test card did not leave a declined payment: %+v, %v (answer %v)", out, err, answer["message"])
		}
		out, err = p.Charge(good, "user", liveProduct, "ws", r+"-1", liveAmount, "NGN")
		if err != nil || out.Status || out.Code != capitalpayment.CodeDeclined {
			t.Fatalf("the declined reference again, on a good card: %+v, %v", out, err)
		}
		out, err = p.Charge(good, "user", liveProduct, "ws", r+"-2", liveAmount, "NGN")
		if err != nil || !out.Status {
			t.Fatalf("a new reference: %+v, %v", out, err)
		}
	})
}

func liveCardBody(number, cvv string) map[string]any {
	return map[string]any{"number": number, "cvv": cvv, "expiry_month": "12", "expiry_year": "2030"}
}

// liveCard pays once with one of Paystack's published test cards, for a card that can be charged again.
func liveCard(t *testing.T, key, reference, number, cvv string) *capitalprovider.Provider {
	t.Helper()
	answer := livePost(t, key, "/charge", map[string]any{"email": liveEmail, "amount": int64(liveAmount), "currency": "NGN", "reference": reference, "card": liveCardBody(number, cvv)})
	data, _ := answer["data"].(map[string]any)
	authz, _ := data["authorization"].(map[string]any)
	token, _ := authz["authorization_code"].(string)
	if data["status"] != "success" || token == "" {
		t.Fatalf("no reusable test card: status %v, message %v", data["status"], answer["message"])
	}
	email, currency := liveEmail, "NGN"
	card := &capitalprovider.Provider{}
	card.Token, card.Email, card.Currency = &token, &email, currency
	return card
}

func livePost(t *testing.T, key, path string, body map[string]any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", "https://api.paystack.co"+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s answered %d, unreadable", path, resp.StatusCode)
	}
	return out
}
