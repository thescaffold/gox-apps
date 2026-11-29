package tests

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

// Stripe Tax: a calculation for an address and tax ID, its breakdown read back, and the sale
// recorded once paid.
func TestStripeTax(t *testing.T) {
	api := stripeAPI(t, func(w http.ResponseWriter, r *http.Request, body string) bool {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/tax/calculations":
			if strings.Contains(body, "tax_ids") {
				fmt.Fprint(w, `{"id":"taxcalc_2","amount_total":288000,"tax_amount_exclusive":0,"tax_breakdown":[{"amount":0,"taxability_reason":"reverse_charge","tax_rate_details":{"display_name":"VAT","percentage_decimal":"0.0","country":"DE"}}]}`)
				return true
			}
			fmt.Fprint(w, `{"id":"taxcalc_1","amount_total":342720,"tax_amount_exclusive":54720,"tax_breakdown":[{"amount":54720,"taxability_reason":"standard_rated","tax_rate_details":{"display_name":"VAT","percentage_decimal":"19.0","country":"DE"}}]}`)
		case r.Method == "POST" && r.URL.Path == "/v1/tax/transactions/create_from_calculation":
			fmt.Fprint(w, `{"id":"tax_1","object":"tax.transaction"}`)
		default:
			return false
		}
		return true
	})
	s := providers.NewStripe()
	q, err := s.CalculateTax(providers.TaxInput{Country: "de", Amount: 288000, Currency: "USD", Reference: "inv-1"})
	if err != nil || q.ID != "taxcalc_1" || q.Tax != 54720 || q.Total != 342720 || q.ReverseCharge || len(q.Lines) != 1 || q.Lines[0].Label != "VAT (DE)" || q.Lines[0].Percent != "19.0" {
		t.Fatalf("calculation %+v %v", q, err)
	}
	r, _ := api.last("POST", "/v1/tax/calculations")
	f := r.Form()
	if f.Get("currency") != "usd" || f.Get("customer_details[address][country]") != "DE" || f.Get("line_items[0][amount]") != "288000" || f.Get("line_items[0][tax_behavior]") != "exclusive" {
		t.Fatalf("calculation form %v", f)
	}
	q, err = s.CalculateTax(providers.TaxInput{Country: "DE", TaxIDs: []providers.TaxID{{Type: providers.TaxIDType("DE"), Value: "DE123456789"}}, Amount: 288000, Currency: "usd"})
	if err != nil || q.Tax != 0 || !q.ReverseCharge {
		t.Fatalf("reverse charge %+v %v", q, err)
	}
	if r, _ := api.last("POST", "/v1/tax/calculations"); r.Form().Get("customer_details[tax_ids][0][type]") != "eu_vat" {
		t.Fatalf("tax id form %v", r.Form())
	}
	if err := s.RecordTax("taxcalc_1", "inv-1"); err != nil {
		t.Fatal(err)
	}
	if r, _ := api.last("POST", "/v1/tax/transactions/create_from_calculation"); r.Form().Get("calculation") != "taxcalc_1" || r.Form().Get("reference") != "inv-1" {
		t.Fatalf("transaction form %v", r.Form())
	}
}

// A request Stripe refuses (an address it can't place) is an error naming its reason.
func TestStripeTaxRefused(t *testing.T) {
	stripeAPI(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.URL.Path == "/v1/tax/calculations" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error","code":"customer_tax_location_invalid","message":"We could not determine the customer's tax location"}}`)
			return true
		}
		return false
	})
	if _, err := providers.NewStripe().CalculateTax(providers.TaxInput{Country: "US", Amount: 100, Currency: "usd"}); err == nil {
		t.Fatal("refused, and no error")
	}
}
