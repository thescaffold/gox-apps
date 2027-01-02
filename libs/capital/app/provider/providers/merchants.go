package providers

import (
	"fmt"
	"os"
	"strings"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
)

// MerchantsFromEnv are the providers the environment sets up for one-off payments, and which of
// them takes which currency:
//
//	PAYMENTS_ROUTES   "NGN:paystack,*:stripe" (the default): a provider for each currency, * for the rest
//	PAYMENTS_FAKE     1: stand-ins under both names, and nothing real
//	PSK_SECRET_KEY, PSK_PUBLIC_KEY   Paystack
//	STR_SECRET_KEY, STR_PUBLIC_KEY   Stripe
//
// A route to a provider that is not set up is a currency nothing takes. Card checks and budgets do
// not read the routes: they have providers of their own (budgets.CardProvidersFromEnv).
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
		out.Rails = append(out.Rails, capitalpayment.MerchantRail{Provider: NewPaystack(), PublicKey: os.Getenv("PSK_PUBLIC_KEY")})
	}
	if os.Getenv("STR_SECRET_KEY") != "" {
		out.Rails = append(out.Rails, capitalpayment.MerchantRail{Provider: NewStripe(), PublicKey: os.Getenv("STR_PUBLIC_KEY")})
	}
	return out, nil
}
