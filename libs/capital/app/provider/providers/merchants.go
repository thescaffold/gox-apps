package providers

import (
	"fmt"
	"os"
	"strings"
	"time"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
)

// merchantTimeout is how long one call about a one-off payment may take. A call that hangs would
// hold up whatever asks: a job, or a buyer.
const merchantTimeout = 25 * time.Second

// SetTimeout ends each call to Paystack after d, as no answer (a *ProviderError that settles
// nothing). Without it, or with 0, a call waits as long as Paystack does.
func (p *Paystack) SetTimeout(d time.Duration) { p.client.Timeout = d }

// SetTimeout ends each call to Stripe after d, as no answer (a *ProviderError that settles
// nothing). Without it, or with 0, a call waits as long as Stripe does.
func (s *Stripe) SetTimeout(d time.Duration) { s.client.Timeout = d }

// MerchantsFromEnv are the providers the environment sets up for one-off payments, and which of
// them takes which currency:
//
//	PAYMENTS_ROUTES   "NGN:paystack,*:stripe" (the default): a provider for each currency, * for the rest
//	PAYMENTS_FAKE     1: stand-ins under both names, and nothing real
//	PSK_SECRET_KEY, PSK_PUBLIC_KEY   Paystack
//	STR_SECRET_KEY, STR_PUBLIC_KEY   Stripe
//
// A route to a provider that is not set up is a currency nothing takes. Card checks and budgets do
// not read the routes: they have providers of their own (budgets.CardProvidersFromEnv). A call of
// these providers ends after 25 seconds.
func MerchantsFromEnv() (*capitalpayment.Merchants, error) {
	text := strings.TrimSpace(os.Getenv("PAYMENTS_ROUTES"))
	if text == "" {
		text = capitalpayment.DefaultRoutes
	}
	routes, err := capitalpayment.ParseRoutes(text)
	if err != nil {
		return nil, fmt.Errorf("PAYMENTS_ROUTES: %w", err)
	}
	out := &capitalpayment.Merchants{Routes: routes}
	if v := strings.ToLower(os.Getenv("PAYMENTS_FAKE")); v == "1" || v == "true" {
		out.Rails = []capitalpayment.MerchantRail{{Provider: NewFakeMerchant("paystack"), Fake: true}, {Provider: NewFakeMerchant("stripe"), Fake: true}}
		return out, nil
	}
	if os.Getenv("PSK_SECRET_KEY") != "" {
		p := NewPaystack()
		p.SetTimeout(merchantTimeout)
		out.Rails = append(out.Rails, capitalpayment.MerchantRail{Provider: p, PublicKey: os.Getenv("PSK_PUBLIC_KEY")})
	}
	if os.Getenv("STR_SECRET_KEY") != "" {
		s := NewStripe()
		s.SetTimeout(merchantTimeout)
		out.Rails = append(out.Rails, capitalpayment.MerchantRail{Provider: s, PublicKey: os.Getenv("STR_PUBLIC_KEY")})
	}
	return out, nil
}
