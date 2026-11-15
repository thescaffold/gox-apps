package payment

import (
	"errors"
	"fmt"
	"net/http"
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
