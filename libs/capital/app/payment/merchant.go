package payment

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// One-off payments a buyer makes in the browser, for something the host sells itself or for a
// merchant it serves: a shop, a school, a creator. With Purchase.Account the money goes straight
// to the merchant's own account at the provider (a Paystack subaccount, a connected Stripe
// account), and the host keeps Purchase.Fee of it. Nothing here is on unless a host uses it.
//
// The order of things, for a host that gives value for a payment:
//
//  1. Write down the payment with a reference of its own (NewReference) before OpenPurchase, so
//     that a lost answer is found again.
//  2. Hand the browser what OpenPurchase answers.
//  3. Ask ReadPurchase, whoever says it was paid: the browser, a job, a webhook. Give value only
//     when PaidFor says it is this payment, in full.
//
// The provider's account may be shared with other products. Ours is strict: a payment that does
// not carry the product's own tag is never taken for the product's, and never refunded by it.

// Purchase is a one-off payment to open.
type Purchase struct {
	Reference string // the host's own, from NewReference
	Product   string // the client name the payment is tagged with
	Workspace string
	User      string
	Email     string
	// Description is what the buyer sees they pay for.
	Description string
	Amount      int64 // the smallest unit of Currency
	Currency    string
	// Account is the merchant's account at the provider; "" pays the host's own.
	Account string
	// Fee is what the host keeps of Amount when Account is set, in the same unit. The provider's
	// own fee is the merchant's to bear.
	Fee int64
	// Channels are the ways it may be paid, as the provider names them (Paystack: card,
	// bank_transfer, ussd; Stripe: payment method types). None: all the account can take.
	Channels []string
	// Meta is the host's own custom data (the order it is for), given back by ReadPurchase.
	Meta map[string]string
	// ReturnURL is where the provider sends the buyer back from a page of its own, for methods
	// that need one.
	ReturnURL string
	// Expires is until when it can be paid, where the provider has that (Stripe: 30 minutes to 24
	// hours from now). Zero: the provider's default.
	Expires time.Time
}

// OpenedPurchase is what the browser needs to pay, and what to keep to ask about it.
type OpenedPurchase struct {
	// ID is what ReadPurchase takes: keep it with the payment.
	ID string
	// AccessCode: Paystack's popup goes on with it (resumeTransaction). Secret: Stripe.js's
	// client secret. One of the two is set, or neither for a stand-in.
	AccessCode, Secret string
}

// States of a payment (Purchased.State).
const (
	PurchaseOpen     = "open"     // not paid, and it still can be
	PurchasePending  = "pending"  // on its way: a transfer, a bank's answer
	PurchasePaid     = "paid"     // the provider has the money
	PurchaseFailed   = "failed"   // the last try was refused (Paystack's popup lets the buyer try again), or it can't be paid any more
	PurchaseReversed = "reversed" // it was paid, and all of it went back
	PurchaseUnknown  = "unknown"  // the provider has no such payment
)

// Purchased is a payment as the provider has it now.
type Purchased struct {
	ID        string
	Reference string
	State     string
	Amount    int64 // what was paid, in the smallest unit of Currency
	Currency  string
	Channel   string // card, bank_transfer, ussd, …
	Message   string
	// Product is the tag it carries, "" for none. Meta is all its custom data.
	Product string
	Meta    map[string]string
	// Account is the merchant's account it was paid to, "" for the host's own.
	Account string
	// Transaction is the provider's id of the money taken, which refunds are made on.
	Transaction string
	// ProviderFee is what the provider kept, in Currency. FeeKnown is false until the provider
	// says, or when it keeps its fee in another currency.
	ProviderFee int64
	FeeKnown    bool
	PaidAt      time.Time
	// Disputed: the buyer's bank is taking a paid payment back, or has (Stripe; Paystack tells of
	// disputes in its dashboard only).
	Disputed bool
}

// Ours reports whether the payment carries product's own tag. Another tag, and none at all, are
// not ours: the account may be shared.
func (p *Purchased) Ours(product string) bool {
	return p != nil && p.Product != "" && strings.EqualFold(p.Product, tagOf(product))
}

// What a paid payment can be wrong about (PaidFor).
var (
	ErrNotPaid       = errors.New("payment: it is not paid")
	ErrNotOurs       = errors.New("payment: it does not carry this product's tag")
	ErrOtherPayment  = errors.New("payment: it is another payment")
	ErrWrongCurrency = errors.New("payment: it was paid in another currency")
	ErrWrongAmount   = errors.New("payment: another amount was paid")
	ErrWrongAccount  = errors.New("payment: it was paid to another account")
)

// PaidFor says whether the payment settles in: paid, tagged for its product, under its reference,
// in its currency, in full and to its account. Anything else is an error that says what is wrong
// (errors.Is), and then no value may be given for it.
func (p *Purchased) PaidFor(in Purchase) error {
	switch {
	case p == nil || p.State != PurchasePaid:
		return ErrNotPaid
	case !p.Ours(in.Product):
		return ErrNotOurs
	case p.Reference != in.Reference:
		return ErrOtherPayment
	case !strings.EqualFold(p.Currency, in.Currency):
		return fmt.Errorf("%w: %s, not %s", ErrWrongCurrency, strings.ToUpper(p.Currency), strings.ToUpper(in.Currency))
	case p.Amount != in.Amount:
		return fmt.Errorf("%w: %d, not %d", ErrWrongAmount, p.Amount, in.Amount)
	case p.Account != in.Account:
		return ErrWrongAccount
	}
	return nil
}

// RefundInput is a refund to make.
type RefundInput struct {
	// Reference is the host's own name for this refund: a refund asked twice under one reference
	// is made once.
	Reference string
	// Transaction and Account are the payment's, from Purchased.
	Transaction, Account string
	Amount               int64
	Currency             string
	Reason               string
	// ReturnFee gives the merchant the host's fee back in the proportion refunded, where the
	// provider can (Stripe).
	ReturnFee bool
}

// States of a refund.
const (
	RefundPending = "pending" // the provider has it, and the money is not back yet
	RefundDone    = "done"    // the provider says the money went back
	RefundFailed  = "failed"  // the provider says it did not and will not
	RefundUnknown = "unknown" // the provider has no such refund
)

// Refunded is a refund as the provider has it now.
type Refunded struct {
	ID, Reference, State, Message string
	Amount                        int64
}

// Merchant is a provider that takes one-off payments, for the host or for a merchant, and gives
// them back. Errors are a *ProviderError: no answer that settles it (or a refusal of the call
// itself, when its StatusCode is 400 to 404): ask again under the same reference.
type Merchant interface {
	Name() string
	// OpenPurchase opens a payment. Opening again under one reference either answers the same
	// payment (Stripe) or is refused as used (Paystack, IsReferenceUsed): then open another under a
	// new reference; the first is still found by ReadPurchase.
	OpenPurchase(in Purchase) (*OpenedPurchase, error)
	// ReadPurchase is the payment of id (OpenedPurchase.ID, or for Paystack the reference) on
	// account. One the provider doesn't have is PurchaseUnknown, not an error.
	ReadPurchase(id, account string) (*Purchased, error)
	// RefundPurchase gives back Amount of a payment. It looks for a refund under the reference
	// first, so that one whose answer was lost is not made twice. Two calls at the same moment are
	// the host's to prevent, and so is a call soon after one without an answer: the provider may
	// still be making that one (Paystack has no idempotency key for refunds). Ask ReadRefund for a
	// while first.
	RefundPurchase(in RefundInput) (*Refunded, error)
	// ReadRefund is the refund of in.Reference.
	ReadRefund(in RefundInput) (*Refunded, error)
}

// AccountInput is a merchant's account to make. Bank and Number are for a provider that pays out
// to a bank account it is told (Paystack); Country for one that asks the merchant for the rest on
// its own pages (Stripe).
type AccountInput struct {
	Product, Workspace, Name, Email, Country, Currency string
	Bank, Number                                       string
}

// Account is a merchant's account at the provider, as it is now.
type Account struct {
	ID string
	// Ready: it can be paid, and paid out. Nothing is sold to an account that isn't.
	Ready bool
	// Submitted: the merchant has told the provider all it asked so far.
	Submitted bool
	// Verified: the provider has checked the merchant, where it says so apart from Ready.
	Verified bool
	// Missing is what the provider still asks for, in its own words.
	Missing []string
	Message string
	Name    string
	Bank    string
	Last4   string
	Product string // the tag it carries
	Country string
	// Currency is what it is settled in.
	Currency string
}

// Bank is a bank merchants can be paid out to.
type Bank struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// ErrNotSupported: the provider has no such thing (bank lists at Stripe, onboarding pages at
// Paystack).
var ErrNotSupported = errors.New("payment: this provider does not have that")

// MerchantAccounts is a Merchant that keeps accounts for merchants.
type MerchantAccounts interface {
	Merchant
	CreateAccount(in AccountInput) (*Account, error)
	// UpdateAccount changes where a merchant is paid out to, where the provider is told (Paystack).
	UpdateAccount(id string, in AccountInput) (*Account, error)
	ReadAccount(id string) (*Account, error)
	// AccountLink is a page of the provider's where the merchant finishes setting the account up.
	// It works once and for some minutes: make one when it is asked for.
	AccountLink(id, returnURL, refreshURL string) (string, error)
	Banks(currency string) ([]Bank, error)
	// ResolveBank is the name a bank account is held under, for the merchant to check before it is
	// paid out to.
	ResolveBank(bank, number string) (string, error)
}

// StandIn is a Merchant that only plays one (development and tests): the host has it pay what the
// browser would have paid.
type StandIn interface {
	Merchant
	PayPurchase(id string) error
}

// IsReferenceUsed reports whether the provider refused to open a payment because it has one under
// that reference already.
func IsReferenceUsed(err error) bool {
	pe, ok := IsProviderError(err)
	return ok && pe.Code == CodeReferenceUsed
}

// CodeReferenceUsed is the code of a payment refused because its reference was used before.
const CodeReferenceUsed = "reference_used"

// Refusal reports whether err is the provider's answer to the request itself (a 400, 402 or 404):
// the same call will be refused again.
func Refusal(err error) bool {
	pe, ok := IsProviderError(err)
	return ok && (pe.StatusCode == 400 || pe.StatusCode == 402 || pe.StatusCode == 404)
}

func tagOf(client string) string {
	if t := ProductTag(client); t != "" {
		return t
	}
	return client
}

// Routes says which provider takes a payment in which currency.
type Routes struct {
	by    map[string]string
	other string
}

// DefaultRoutes: naira through Paystack, every other currency through Stripe.
const DefaultRoutes = "NGN:paystack,*:stripe"

// ParseRoutes reads "NGN:paystack,GHS:paystack,*:stripe": a provider for each currency, and with *
// one for all the others. Without a * the currencies not named are not taken.
func ParseRoutes(s string) (Routes, error) {
	out := Routes{by: map[string]string{}}
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		cur, name, ok := strings.Cut(part, ":")
		cur, name = strings.ToUpper(strings.TrimSpace(cur)), strings.ToLower(strings.TrimSpace(name))
		switch {
		case !ok || name == "" || (cur != "*" && !isCurrency(cur)):
			return Routes{}, fmt.Errorf("payment: routes: %q is not CURRENCY:provider", part)
		case cur == "*" && out.other != "", out.by[cur] != "":
			return Routes{}, fmt.Errorf("payment: routes: %s is there twice", cur)
		case cur == "*":
			out.other = name
		default:
			out.by[cur] = name
		}
	}
	return out, nil
}

func isCurrency(s string) bool {
	if len(s) != 3 {
		return false
	}
	for _, r := range s {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

// For is the name of the provider for currency, "" when none takes it.
func (r Routes) For(currency string) string {
	cur := strings.ToUpper(strings.TrimSpace(currency))
	if !isCurrency(cur) {
		return ""
	}
	if p := r.by[cur]; p != "" {
		return p
	}
	return r.other
}

// MerchantRail is a provider set up for one-off payments.
type MerchantRail struct {
	Provider Merchant
	// PublicKey is the provider's publishable key, for the browser.
	PublicKey string
	// Fake marks a stand-in: the browser shows no page of a provider.
	Fake bool
}

// Merchants are the providers a host takes one-off payments with, chosen by currency.
type Merchants struct {
	Routes Routes
	Rails  []MerchantRail
}

// For is the provider for a payment in currency.
func (m *Merchants) For(currency string) (MerchantRail, bool) {
	if m == nil {
		return MerchantRail{}, false
	}
	return m.Named(m.Routes.For(currency))
}

// Named is the provider called name: of a payment made before the routes changed.
func (m *Merchants) Named(name string) (MerchantRail, bool) {
	if m == nil || name == "" {
		return MerchantRail{}, false
	}
	for _, r := range m.Rails {
		if r.Provider != nil && r.Provider.Name() == name {
			return r, true
		}
	}
	return MerchantRail{}, false
}
