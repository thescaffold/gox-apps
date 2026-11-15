package tests

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

var webhookBody = []byte(`{"id":"evt_1","type":"payment_intent.succeeded","data":{"object":{"metadata":{"reference":"inv-1-1"}}}}`)

// stripeHeader signs as Stripe documents it, independently of capital's SignStripe.
func stripeHeader(ts int64, secrets ...string) string {
	h := fmt.Sprintf("t=%d", ts)
	for _, s := range secrets {
		mac := hmac.New(sha256.New, []byte(s))
		fmt.Fprintf(mac, "%d.%s", ts, webhookBody)
		h += ",v1=" + hex.EncodeToString(mac.Sum(nil))
	}
	return h
}

func TestStripeWebhookSignature(t *testing.T) {
	now := time.Now().Unix()
	for _, c := range []struct {
		name, header, secret string
		body                 []byte
		tolerance            time.Duration
		want                 error
	}{
		{"signed", stripeHeader(now, "whsec_a"), "whsec_a", webhookBody, 0, nil},
		{"one of two signatures (a secret being rolled)", stripeHeader(now, "whsec_old", "whsec_a"), "whsec_a", webhookBody, 0, nil},
		{"SignStripe", providers.SignStripe(webhookBody, "whsec_a", time.Now()), "whsec_a", webhookBody, 0, nil},
		{"another secret", stripeHeader(now, "whsec_b"), "whsec_a", webhookBody, 0, providers.ErrBadSignature},
		{"another body", stripeHeader(now, "whsec_a"), "whsec_a", append([]byte(nil), append(webhookBody, ' ')...), 0, providers.ErrBadSignature},
		{"too old", stripeHeader(now-10*60, "whsec_a"), "whsec_a", webhookBody, 0, providers.ErrSignatureTooOld},
		{"from the future", stripeHeader(now+10*60, "whsec_a"), "whsec_a", webhookBody, 0, providers.ErrSignatureTooOld},
		{"old but within a longer tolerance", stripeHeader(now-10*60, "whsec_a"), "whsec_a", webhookBody, 15 * time.Minute, nil},
		{"no header", "", "whsec_a", webhookBody, 0, providers.ErrNoSignature},
		{"no v1", fmt.Sprintf("t=%d,v0=abc", now), "whsec_a", webhookBody, 0, providers.ErrMalformedSignature},
		{"no time", "v1=abc", "whsec_a", webhookBody, 0, providers.ErrMalformedSignature},
		{"no secret set", stripeHeader(now, ""), "", webhookBody, 0, providers.ErrNoWebhookSecret},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := providers.VerifyStripeSignature(c.header, c.body, c.secret, c.tolerance); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

func TestPaystackWebhookSignature(t *testing.T) {
	mac := hmac.New(sha512.New, []byte("sk_test_a"))
	mac.Write(webhookBody)
	good := hex.EncodeToString(mac.Sum(nil))
	for _, c := range []struct {
		name, header, secret string
		body                 []byte
		want                 error
	}{
		{"signed", good, "sk_test_a", webhookBody, nil},
		{"SignPaystack", providers.SignPaystack(webhookBody, "sk_test_a"), "sk_test_a", webhookBody, nil},
		{"another key", good, "sk_test_b", webhookBody, providers.ErrBadSignature},
		{"another body", good, "sk_test_a", append([]byte(nil), append(webhookBody, ' ')...), providers.ErrBadSignature},
		{"no header", "", "sk_test_a", webhookBody, providers.ErrNoSignature},
		{"no key set", good, "", webhookBody, providers.ErrNoWebhookSecret},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := providers.VerifyPaystackSignature(c.header, c.body, c.secret); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}
