package providers

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
)

// Stripe Tax for charges the host makes itself (Charge, off session): the host asks Stripe to
// work out the tax on an amount for a customer's address and tax IDs (CalculateTax), adds it to
// what it charges, and once the charge is paid records the sale with Stripe (RecordTax), so
// Stripe's reports, filings and threshold monitoring know it. Stripe Tax must be turned on in
// the Stripe account, with its registrations.
//
// A sale to a registered business abroad comes back with no tax and ReverseCharge set: the
// invoice says the buyer accounts for the tax.

// TaxID is a customer's tax ID as Stripe types them (eu_vat, gb_vat, au_abn, …).
type TaxID struct {
	Type  string
	Value string
}

// TaxInput is one amount to tax.
type TaxInput struct {
	// Customer is the Stripe customer (cus_…), whose address Stripe uses; or the address below.
	Customer   string
	Country    string // ISO 3166-1 alpha-2
	PostalCode string // needed in the US and Canada
	State      string
	TaxIDs     []TaxID
	// Amount in the currency's minor units, before tax.
	Amount   int64
	Currency string
	// Reference names the line (unique per calculation), e.g. the invoice line.
	Reference string
	// TaxCode is Stripe's product tax code (txcd_…); "" uses the account's default.
	TaxCode string
}

// TaxLine is one tax Stripe applied (or why none was).
type TaxLine struct {
	Amount int64
	// Label is the tax's name and place, e.g. "VAT (DE)"; Percent its rate.
	Label   string
	Percent string
	// Reason is Stripe's taxability_reason (standard_rated, reverse_charge, not_collecting, …).
	Reason string
}

// TaxQuote is Stripe's calculation: the tax on top of the amount.
type TaxQuote struct {
	ID            string // taxcalc_…: RecordTax takes it
	Tax           int64
	Total         int64
	Lines         []TaxLine
	ReverseCharge bool
}

// CalculateTax asks Stripe for the tax on in.Amount (POST /v1/tax/calculations). A refused
// request (an address Stripe can't place, a malformed tax ID) is an error naming Stripe's reason.
func (s *Stripe) CalculateTax(in TaxInput) (*TaxQuote, error) {
	form := url.Values{}
	form.Set("currency", strings.ToLower(in.Currency))
	form.Set("line_items[0][amount]", strconv.FormatInt(in.Amount, 10))
	form.Set("line_items[0][reference]", orStr(in.Reference, "line-1"))
	form.Set("line_items[0][tax_behavior]", "exclusive")
	if in.TaxCode != "" {
		form.Set("line_items[0][tax_code]", in.TaxCode)
	}
	if in.Customer != "" && in.Country == "" {
		form.Set("customer", in.Customer)
	} else {
		form.Set("customer_details[address][country]", strings.ToUpper(in.Country))
		if in.PostalCode != "" {
			form.Set("customer_details[address][postal_code]", in.PostalCode)
		}
		if in.State != "" {
			form.Set("customer_details[address][state]", in.State)
		}
		form.Set("customer_details[address_source]", "billing")
		for i, id := range in.TaxIDs {
			form.Set(fmt.Sprintf("customer_details[tax_ids][%d][type]", i), id.Type)
			form.Set(fmt.Sprintf("customer_details[tax_ids][%d][value]", i), id.Value)
		}
	}
	resp, refused, err := s.do("tax", "POST", "/v1/tax/calculations", form)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return nil, &capitalpayment.ProviderError{Provider: "stripe", Op: "tax", StatusCode: refused.StatusCode, Code: refused.Code, Message: refused.Message}
	}
	q := &TaxQuote{ID: stripeID(resp["id"]), Tax: int64Of(resp["tax_amount_exclusive"]), Total: int64Of(resp["amount_total"])}
	breakdown, _ := resp["tax_breakdown"].([]any)
	for _, b := range breakdown {
		m, _ := b.(map[string]any)
		line := TaxLine{Amount: int64Of(m["amount"])}
		line.Reason, _ = m["taxability_reason"].(string)
		if d, _ := m["tax_rate_details"].(map[string]any); d != nil {
			line.Percent, _ = d["percentage_decimal"].(string)
			name, _ := d["display_name"].(string)
			where := ""
			if c, _ := d["country"].(string); c != "" {
				where = c
				if st, _ := d["state"].(string); st != "" {
					where += "-" + st
				}
			}
			line.Label = strings.TrimSpace(name)
			if where != "" {
				line.Label = strings.TrimSpace(line.Label + " (" + where + ")")
			}
		}
		if line.Reason == "reverse_charge" {
			q.ReverseCharge = true
		}
		q.Lines = append(q.Lines, line)
	}
	if q.Total == 0 {
		q.Total = in.Amount + q.Tax
	}
	return q, nil
}

// RecordTax records a paid sale with Stripe Tax from its calculation (POST
// /v1/tax/transactions/create_from_calculation), once per reference: Stripe refuses a second
// transaction with the same reference, which counts as recorded.
func (s *Stripe) RecordTax(calculation, reference string) error {
	form := url.Values{}
	form.Set("calculation", calculation)
	form.Set("reference", reference)
	_, refused, err := s.do("tax", "POST", "/v1/tax/transactions/create_from_calculation", form, "taxtx-"+reference)
	if err != nil {
		return err
	}
	if refused != nil && !strings.Contains(strings.ToLower(refused.Message), "already") {
		return &capitalpayment.ProviderError{Provider: "stripe", Op: "tax", StatusCode: refused.StatusCode, Code: refused.Code, Message: refused.Message}
	}
	return nil
}

func int64Of(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}

// TaxIDType is Stripe's tax ID type for a country's business tax ID ("" when Stripe Tax has
// none for it): VAT in the EU, the UK, Norway, Switzerland; the GST and ABN numbers elsewhere.
func TaxIDType(country string) string {
	switch c := strings.ToUpper(country); c {
	case "AT", "BE", "BG", "CY", "CZ", "DE", "DK", "EE", "ES", "FI", "FR", "GR", "HR", "HU", "IE", "IT", "LT", "LU", "LV", "MT", "NL", "PL", "PT", "RO", "SE", "SI", "SK":
		return "eu_vat"
	case "GB":
		return "gb_vat"
	case "NO":
		return "no_vat"
	case "CH":
		return "ch_vat"
	case "AU":
		return "au_abn"
	case "NZ":
		return "nz_gst"
	case "CA":
		return "ca_bn"
	case "IN":
		return "in_gst"
	case "ZA":
		return "za_vat"
	case "SG":
		return "sg_gst"
	case "AE":
		return "ae_trn"
	case "SA":
		return "sa_vat"
	case "JP":
		return "jp_trn"
	case "KR":
		return "kr_brn"
	case "IS":
		return "is_vat"
	case "TR":
		return "tr_tin"
	}
	return ""
}
