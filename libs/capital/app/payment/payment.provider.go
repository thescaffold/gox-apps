package payment

import (
	"errors"
	"fmt"
	"net/http"

	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
)

// What a provider's answer means (Verify, Charge, Refund):
//
//   - (resp, nil) with resp.Status true: done (verified, paid, refunded).
//   - (resp, nil) with resp.Status false: the provider answered and nothing was taken. A card
//     declined, a session not completed, a request the provider refused. resp.Message is the
//     provider's reason as it gave it, resp.Code its code (Stripe's decline_code or code; see the
//     Code constants for the others).
//   - (nil, err): no answer that settles it. The network failed, the provider timed out or
//     failed (5xx), throttled (429), conflicted (409), or refused the key (401, 403). A Charge
//     that returns an error may have charged: retry it with the same reference, never a new one,
//     and the provider's idempotency makes it charge once. err is a *ProviderError.
//
// Before v0.1.0 the providers returned a nil error for all of these, with Status false.

// Codes a ProviderResponse carries besides the provider's own.
const (
	// CodeDeclined: the provider declined without a code of its own (Paystack's failed charge;
	// its reason is in Message, from gateway_response).
	CodeDeclined = "declined"
	// CodeInvalidRequest: the provider refused the request itself (a 400 or 404) without a code
	// of its own; nothing was taken.
	CodeInvalidRequest = "invalid_request"
	// CodePending: the provider accepted the charge but has not settled it. Its webhook confirms
	// it later; do not charge again under another reference meanwhile.
	CodePending = "pending"
	// CodeRefundFailed: a card check (VerifyCheck) confirmed the card, which is saved (Status is
	// true), but refunding what the check took failed: call Refund again for the reference.
	CodeRefundFailed = "refund_failed"
)

// ProviderError is a provider call with no answer that settles it (see above).
type ProviderError struct {
	Provider   string // stripe, paystack
	Op         string // init, verify, charge, refund
	StatusCode int    // the HTTP status; 0 when no answer came
	Code       string // the provider's error code or type, when it gave one
	Message    string // the provider's message, when it gave one
	Err        error  // the transport's error, when no answer came
}

func (e *ProviderError) Error() string {
	switch {
	case e.Err != nil:
		return fmt.Sprintf("%s %s: %v", e.Provider, e.Op, e.Err)
	case e.Message != "":
		return fmt.Sprintf("%s %s: %d %s", e.Provider, e.Op, e.StatusCode, e.Message)
	}
	return fmt.Sprintf("%s %s: %d %s", e.Provider, e.Op, e.StatusCode, http.StatusText(e.StatusCode))
}

func (e *ProviderError) Unwrap() error { return e.Err }

// Temporary reports whether the same call may succeed later: no answer came, or the provider
// failed (5xx), throttled (429) or was busy with the same idempotent request (409). A refused
// key (401, 403) is not temporary.
func (e *ProviderError) Temporary() bool {
	return e.StatusCode == 0 || e.StatusCode == http.StatusConflict || e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= 500
}

// IsProviderError reports whether err is (or wraps) a *ProviderError, and returns it.
func IsProviderError(err error) (*ProviderError, bool) {
	var pe *ProviderError
	if errors.As(err, &pe) {
		return pe, true
	}
	return nil, false
}

// How a card check keeps no money, as InitCheck reports it under "check".
const (
	// CheckSetup: the provider saves the card without charging it (Stripe Checkout in setup
	// mode). The browser shows no amount.
	CheckSetup = "setup"
	// CheckRefund: the provider has to take an amount to save the card (Paystack); the browser
	// charges the amount the host gives it, and VerifyCheck refunds it.
	CheckRefund = "refund"
)

// CardChecker is a Provider that saves a card for later charges and keeps no money: a card
// check. Init and Verify stay as they were (Init with an amount takes that amount).
type CardChecker interface {
	Provider
	// InitCheck opens a card check, as Init opens a payment. Its answer has "reference" (and
	// Stripe's "secret") as Init's, and "check": CheckSetup or CheckRefund. amount is what a
	// CheckRefund provider takes and gives back; a CheckSetup provider ignores it.
	InitCheck(firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error)
	// VerifyCheck finishes the card check of reference as Verify does (the same answers, the
	// saved card in Data), and gives back what the check took. When the card was saved but the
	// refund failed, Status stays true and Code is CodeRefundFailed: call Refund again.
	VerifyCheck(userID, clientID, workspaceID, reference string, amount float64, currency string) (*ProviderResponse, error)
}

// CustomerCardChecker is a CardChecker that keeps one provider customer per workspace instead of
// one per email. InitCheck finds the provider's customer by the billing email, so two workspaces
// with one billing email share a customer (and its saved cards). A host that stores the customer
// id the first check answers with, and passes it to every later check, keeps them apart.
type CustomerCardChecker interface {
	CardChecker
	// InitCheckFor is InitCheck for the provider's customer id customer. With customer "", or a
	// customer the provider no longer has, it creates a customer for the workspace (never looked
	// up by email). The answer's "customer" names the customer the check saves the card on.
	InitCheckFor(customer, firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error)
}

// Taken is what became of a payment the browser made with the provider under a reference.
type Taken struct {
	// Paid: the provider has the money. Pending: it may still come (a transfer on its way).
	// Neither: nothing was taken so far.
	Paid, Pending bool
	// Amount is what was paid, in the provider's smallest unit of Currency.
	Amount   int64
	Currency string
	Channel  string // card, bank_transfer, ussd, …
	Message  string
	// Product is the product the payment is tagged with (Tag); "" when it carries none.
	Product string
}

// PaymentReader is a Provider that says what was paid under a reference, whatever it was paid
// with. Verify is for saving a card: it refuses a payment that can't be charged again.
type PaymentReader interface {
	Provider
	// Paid reads the payment of reference. An error is no answer (a *ProviderError): ask again.
	Paid(reference string) (*Taken, error)
}

// ChargeReader is a Provider that says what became of a charge it may have taken, without charging
// again: after an answer was lost, or while a charge is settling.
type ChargeReader interface {
	Provider
	// Settled answers as Charge would for the charge of reference, made on a card of card's
	// customer. (nil, nil): the provider has no such charge, so it may be made. An error is no
	// answer: ask again.
	Settled(card *capitalprovider.Provider, reference string, amount float64, currency string) (*ProviderResponse, error)
}

// OpenInput is a payment to open with the provider from the server.
type OpenInput struct {
	Reference, Product, WorkspaceID, UserID, Email string
	Amount                                         int64 // the provider's smallest unit of Currency
	Currency                                       string
	Channels                                       []string // none: all the account can take
}

// Opener is a Provider whose browser payments can be opened by the server, which fixes the amount
// and the product's tag; the browser goes on with the access code it answers.
type Opener interface {
	Provider
	Open(in OpenInput) (accessCode string, err error)
}

// Refunder is a Provider that gives back a payment.
type Refunder interface {
	// Refund refunds the transaction of reference: amount of it (the provider's smallest unit),
	// or all of it when amount is 0. Status true means the provider accepted the refund (it may
	// still be processing) or had already made it.
	Refund(reference string, amount float64, currency string) (*ProviderResponse, error)
}
