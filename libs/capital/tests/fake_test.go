package tests

import (
	"testing"

	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

// The fakes: capital's provider contract without a provider, for development and hosts' tests.

func fakeCard(t *testing.T, f *providers.Fake, email string, check bool) *capitalprovider.Provider {
	t.Helper()
	init := f.Init
	if check {
		init = f.InitCheck
	}
	out, err := init("Ada", "", email, "u-1", "c-1", "w-9", 50, "usd")
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := out["reference"].(string)
	if check && out["check"] != capitalpayment.CheckSetup {
		t.Fatalf("init check %v", out)
	}
	resp, err := f.Verify("u-1", "c-1", "w-9", ref, 50, "usd")
	if err != nil || !resp.Status {
		t.Fatalf("verify %+v, %v", resp, err)
	}
	c := resp.Data.(capitalpayment.CardLinkData)
	return &capitalprovider.Provider{Name: f.Name(), Type: "card", Token: &c.Token, Email: &c.Email, Currency: "usd", Country: c.Country}
}

func TestFakes(t *testing.T) {
	stripe, paystack := providers.NewFake("stripe"), providers.NewFake("paystack")
	if resp, err := stripe.Verify("u-1", "c-1", "w-9", "FAKE-STRIPE-unknown", 50, "usd"); err != nil || resp.Status {
		t.Fatalf("an unknown reference verified: %+v", resp)
	}
	if resp, _ := paystack.Verify("u-1", "c-1", "w-9", mustRef(t, stripe), 50, "usd"); resp.Status {
		t.Fatal("one fake verified another's reference")
	}
	card := fakeCard(t, paystack, "o@example.test", false)
	if card.Country != "NG" || fakeCard(t, stripe, "o@example.test", true).Country != "US" {
		t.Fatalf("countries %s", card.Country)
	}
	for _, c := range []outcome{
		{name: "paid", wantPaid: true},
		{name: "+decline", wantCode: "card_declined", wantMsg: "Your card was declined"},
		{name: "+unreachable", wantErr: true, wantStatus: 0, temporary: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			email := "o@example.test"
			if c.name != "paid" {
				email = "o" + c.name + "@example.test"
			}
			resp, err := stripe.Charge(fakeCard(t, stripe, email, true), "u-1", "c-1", "w-9", "inv-1-1", 2400, "usd")
			checkOutcome(t, c, resp, err)
		})
	}
	tok := "pm_real"
	if resp, _ := stripe.Charge(&capitalprovider.Provider{Token: &tok}, "", "", "", "r", 1, "usd"); resp.Status {
		t.Fatal("a card the fake did not issue was charged")
	}
	if resp, err := paystack.Refund("inv-1-1", 0, "USD"); err != nil || !resp.Status {
		t.Fatalf("refund %+v, %v", resp, err)
	}
}

func mustRef(t *testing.T, f *providers.Fake) string {
	out, err := f.Init("", "", "o@example.test", "", "", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	return out["reference"].(string)
}
