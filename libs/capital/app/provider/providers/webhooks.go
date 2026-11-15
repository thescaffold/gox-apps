package providers

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Webhook signatures. A host checks the raw body of a provider's webhook before reading it:
//
//	err := providers.VerifyStripeSignature(r.Header.Get("Stripe-Signature"), body, os.Getenv("STR_WEBHOOK_SECRET"), 0)
//	err := providers.VerifyPaystackSignature(r.Header.Get("X-Paystack-Signature"), body, os.Getenv("PSK_SECRET_KEY"))
var (
	ErrNoWebhookSecret    = errors.New("capital: no webhook secret is set")
	ErrNoSignature        = errors.New("capital: the webhook is not signed")
	ErrBadSignature       = errors.New("capital: the webhook signature does not match")
	ErrSignatureTooOld    = errors.New("capital: the webhook signature is outside the tolerance")
	ErrMalformedSignature = errors.New("capital: the webhook signature header is malformed")
)

// DefaultStripeTolerance is how far a Stripe signature's time may be from now (Stripe's
// libraries use five minutes).
const DefaultStripeTolerance = 5 * time.Minute

// VerifyStripeSignature checks Stripe's Stripe-Signature header ("t=<unix>,v1=<hex>[,v1=…]") over
// the raw body with the endpoint's signing secret (whsec_…): an HMAC-SHA256 of "<t>.<body>". Any
// v1 signature may match (Stripe sends one per secret while a secret is rolled). The time must be
// within tolerance of now, either way (0: DefaultStripeTolerance), against replays.
func VerifyStripeSignature(header string, body []byte, secret string, tolerance time.Duration) error {
	if secret == "" {
		return ErrNoWebhookSecret
	}
	if strings.TrimSpace(header) == "" {
		return ErrNoSignature
	}
	if tolerance <= 0 {
		tolerance = DefaultStripeTolerance
	}
	var ts string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(sigs) == 0 {
		return ErrMalformedSignature
	}
	if d := time.Since(time.Unix(sec, 0)); d > tolerance || d < -tolerance {
		return ErrSignatureTooOld
	}
	want := stripeMAC(ts, body, secret)
	for _, s := range sigs {
		if hmac.Equal([]byte(s), []byte(want)) {
			return nil
		}
	}
	return ErrBadSignature
}

func stripeMAC(ts string, body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// SignStripe is the Stripe-Signature header Stripe would send for body at t (hosts' tests).
func SignStripe(body []byte, secret string, t time.Time) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	return fmt.Sprintf("t=%s,v1=%s", ts, stripeMAC(ts, body, secret))
}

// VerifyPaystackSignature checks Paystack's X-Paystack-Signature header: the hex HMAC-SHA512 of the
// raw body with the secret key (sk_…). Paystack's signature carries no time; Paystack also
// documents the addresses its webhooks come from.
func VerifyPaystackSignature(header string, body []byte, secret string) error {
	if secret == "" {
		return ErrNoWebhookSecret
	}
	header = strings.TrimSpace(header)
	if header == "" {
		return ErrNoSignature
	}
	if !hmac.Equal([]byte(strings.ToLower(header)), []byte(SignPaystack(body, secret))) {
		return ErrBadSignature
	}
	return nil
}

// SignPaystack is the X-Paystack-Signature header Paystack would send for body (hosts' tests).
func SignPaystack(body []byte, secret string) string {
	mac := hmac.New(sha512.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}
