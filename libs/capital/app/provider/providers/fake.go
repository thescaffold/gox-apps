package providers

import (
	"errors"
	"strings"
	"sync"

	"github.com/google/uuid"
	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
)

// Fake is an in-memory payment.Provider for development and tests: no keys, no network, nothing
// charged. Init (and InitCheck) issue references; Verify accepts the references this Fake issued
// and returns a test card (country NG for "paystack", US otherwise); Charge pays a card Verify
// returned, unless its email asks otherwise:
//
//	"+decline"      the charge is declined (Status false, Code card_declined)
//	"+unreachable"  the provider does not answer (a *payment.ProviderError)
//
// A card check (InitCheck, VerifyCheck) charges nothing, as Stripe's setup mode; Refund accepts
// any reference. InitCheckFor keeps the customer the host passes, or makes a new one, as Stripe's.
type Fake struct {
	name      string
	mu        sync.Mutex
	refs      map[string]string // reference → email
	customers map[string]string // reference → customer (InitCheckFor)
	amounts   map[string]int64  // reference → what Init was asked to take
	currency  map[string]string
}

// NewFake is a Fake registered under name (stripe, paystack, …).
func NewFake(name string) *Fake {
	return &Fake{name: name, refs: map[string]string{}, customers: map[string]string{}, amounts: map[string]int64{}, currency: map[string]string{}}
}

func (f *Fake) Name() string { return f.name }

func (f *Fake) Init(_, _, email, _, _, _ string, amount float64, currency string) (map[string]any, error) {
	ref := "FAKE-" + strings.ToUpper(f.name) + "-" + uuid.NewString()
	f.mu.Lock()
	f.refs[ref] = email
	f.amounts[ref], f.currency[ref] = int64(amount), strings.ToUpper(currency)
	f.mu.Unlock()
	return map[string]any{"reference": ref, "secret": "fake_secret_" + ref}, nil
}

func (f *Fake) Verify(_, _, workspaceID, reference string, _ float64, cur string) (*capitalpayment.ProviderResponse, error) {
	f.mu.Lock()
	email, ok := f.refs[reference]
	f.mu.Unlock()
	if !ok {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Charge verification failed. Invalid transaction reference"}, nil
	}
	country := "US"
	if f.name == "paystack" {
		country = "NG"
	}
	f.mu.Lock()
	customer := f.customers[reference]
	f.mu.Unlock()
	if customer == "" {
		customer = "fake_cus_" + workspaceID
	}
	return &capitalpayment.ProviderResponse{Status: true, Title: "Payment", Message: "Payment successfully verified", Data: capitalpayment.CardLinkData{
		Type: "card", Signature: "fake-card-" + workspaceID, Email: email, Token: "fake_tok_" + reference, Country: country,
		Meta: map[string]any{"first6": "visa", "last4": "4242", "expiry": "12/2030", "customerId": customer, "currency": cur},
	}}, nil
}

func (f *Fake) Charge(provider *capitalprovider.Provider, _, _, _, reference string, amount float64, _ string) (*capitalpayment.ProviderResponse, error) {
	if provider == nil || provider.Token == nil || !strings.HasPrefix(*provider.Token, "fake_tok_") {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Provider charge request failed", Code: capitalpayment.CodeInvalidRequest}, nil
	}
	if provider.Email != nil && strings.Contains(*provider.Email, "+unreachable") {
		return nil, &capitalpayment.ProviderError{Provider: f.name, Op: "charge", Err: errors.New("fake: the provider did not answer")}
	}
	if provider.Email != nil && strings.Contains(*provider.Email, "+decline") {
		return &capitalpayment.ProviderResponse{Status: false, Title: "Payment", Message: "Your card was declined", Code: "card_declined"}, nil
	}
	return &capitalpayment.ProviderResponse{Status: true, Title: "Payment", Message: "Provider charge successful",
		Data: map[string]any{"reference": reference, "amount": amount}}, nil
}

// InitCheck opens a card check that charges nothing.
func (f *Fake) InitCheck(firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error) {
	out, err := f.Init(firstName, lastName, email, userID, clientID, workspaceID, amount, currency)
	if out != nil {
		out["check"] = capitalpayment.CheckSetup
	}
	return out, err
}

// InitCheckFor opens a card check on customer, or on a new customer when it is "".
func (f *Fake) InitCheckFor(customer, firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error) {
	out, err := f.InitCheck(firstName, lastName, email, userID, clientID, workspaceID, amount, currency)
	if err != nil {
		return nil, err
	}
	if customer == "" {
		customer = "fake_cus_" + uuid.NewString()
	}
	f.mu.Lock()
	f.customers[out["reference"].(string)] = customer
	f.mu.Unlock()
	out["customer"] = customer
	return out, nil
}

// VerifyCheck is Verify: the check took nothing.
func (f *Fake) VerifyCheck(userID, clientID, workspaceID, reference string, amount float64, currency string) (*capitalpayment.ProviderResponse, error) {
	return f.Verify(userID, clientID, workspaceID, reference, amount, currency)
}

// Paid says the payment of a reference this Fake issued was made in full; an email with "+pending"
// leaves it on its way, as a bank transfer.
func (f *Fake) Paid(reference string) (*capitalpayment.Taken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	email, ok := f.refs[reference]
	switch {
	case !ok:
		return &capitalpayment.Taken{Message: "Transaction reference not found"}, nil
	case strings.Contains(email, "+unreachable"):
		return nil, &capitalpayment.ProviderError{Provider: f.name, Op: "verify", Err: errors.New("fake: the provider did not answer")}
	}
	out := &capitalpayment.Taken{Amount: f.amounts[reference], Currency: f.currency[reference], Channel: "bank_transfer"}
	out.Pending = strings.Contains(email, "+pending")
	out.Paid = !out.Pending
	return out, nil
}

// Refund accepts every refund.
func (f *Fake) Refund(reference string, _ float64, _ string) (*capitalpayment.ProviderResponse, error) {
	return &capitalpayment.ProviderResponse{Status: true, Title: "Refund", Message: "Refund queued", Data: map[string]any{"reference": reference, "status": "pending"}}, nil
}

var (
	_ capitalpayment.CustomerCardChecker = (*Fake)(nil)
	_ capitalpayment.Refunder            = (*Fake)(nil)
	_ capitalpayment.PaymentReader       = (*Fake)(nil)
	_ capitalpayment.PaymentReader       = (*Paystack)(nil)
)

// CalculateTax is Stripe Tax's stand-in: no tax, reverse-charged when the buyer gives a tax ID
// (development and tests; nothing is sent anywhere).
func (f *Fake) CalculateTax(in TaxInput) (*TaxQuote, error) {
	q := &TaxQuote{ID: "taxcalc_fake_" + orStr(in.Reference, "line-1"), Total: in.Amount}
	if len(in.TaxIDs) > 0 {
		q.ReverseCharge = true
		q.Lines = []TaxLine{{Reason: "reverse_charge"}}
	}
	return q, nil
}

// RecordTax is RecordTax's stand-in: nothing to record.
func (f *Fake) RecordTax(string, string) error { return nil }
