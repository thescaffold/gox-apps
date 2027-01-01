package engine

import (
	"errors"
	"testing"

	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"gorm.io/gorm"
)

func TestSetCurrencyInATrial(t *testing.T) {
	e, c := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "naira", "n-any:USD:25", Options{})
	must(t, err)
	must(t, e.Record(ctx, "ws1", "naira", "minute", budget.Units(100), "k1")) // $1
	before, err := e.Get(ctx, "ws1", "naira")
	must(t, err)
	c.set(dec1.Add(3 * day))
	must(t, e.SetCurrency(ctx, "ws1", "naira", "ngn"))
	s, err := e.Get(ctx, "ws1", "naira")
	must(t, err)
	a := s.Accounts[budget.BandBudget]
	if s.Subscription.BandKey != "n-any:NGN:35000" || a.BandKey != "n-any:NGN:35000" || a.Currency != "NGN" {
		t.Fatalf("band %s / %s in %s", s.Subscription.BandKey, a.BandKey, a.Currency)
	}
	if a.BandAmount != budget.Dollars(35_000) || a.Amount != budget.Dollars(7_000) || a.Used != budget.Dollars(1_400) || a.Lines["minute"] != budget.Dollars(1_400) || !a.Trial {
		t.Fatalf("account: %+v", a)
	}
	if s.Subscription.State != budget.StateTrial || !s.Subscription.TrialEnds.Equal(before.Subscription.TrialEnds) {
		t.Fatalf("the trial moved: %+v", s.Subscription)
	}
	// what was counted stays counted once, and new use is priced in the new currency
	must(t, e.Record(ctx, "ws1", "naira", "minute", budget.Units(100), "k1"))
	must(t, e.Record(ctx, "ws1", "naira", "minute", budget.Units(10), "k2"))
	if got := spent(t, e, "ws1", "naira", budget.BandBudget); got != budget.Dollars(1_540) {
		t.Fatalf("spent %d", got)
	}
	must(t, e.SetCurrency(ctx, "ws1", "naira", "NGN")) // already there
	must(t, e.SetCurrency(ctx, "ws1", "naira", "USD"))
	if s, err = e.Get(ctx, "ws1", "naira"); err != nil || s.Subscription.BandKey != "n-any:USD:25" || s.Accounts[budget.BandBudget].Used != budget.Dollars(1.10) {
		t.Fatalf("back: %+v %v", s.Accounts[budget.BandBudget], err)
	}
	if ev := events(t, e, budget.EvCurrency); len(ev) != 2 || ev[0]["from"] != "USD" || ev[0]["to"] != "NGN" {
		t.Fatalf("events: %v", ev)
	}
	if err := e.SetCurrency(ctx, "ws1", "naira", "EUR"); !errors.Is(err, budget.ErrNoPrice) {
		t.Fatalf("a currency with no prices: %v", err)
	}
}

func TestSetCurrencyOnAFreeBand(t *testing.T) {
	e, _ := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "naira", "n-free", Options{AllowHidden: true})
	must(t, err)
	must(t, e.Record(ctx, "ws1", "naira", "minute", budget.Units(20), "k1"))
	must(t, e.SetCurrency(ctx, "ws1", "naira", "NGN"))
	s, err := e.Get(ctx, "ws1", "naira")
	must(t, err)
	a := s.Accounts[budget.BandBudget]
	if s.Subscription.State != budget.StateActive || a.Currency != "NGN" || a.Amount != 0 || a.Included["minute"] != budget.Units(30) {
		t.Fatalf("free: %+v", a)
	}
}

func TestSetCurrencyAfterAnEndedTrial(t *testing.T) {
	e, c := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "naira", "n-any:USD:25", Options{})
	must(t, err)
	c.set(dec1.Add(20 * day))
	must(t, e.Tick(ctx))
	must(t, e.SetCurrency(ctx, "ws1", "naira", "NGN"))
	must(t, e.AddCard(ctx, "ws1", "naira"))
	s, err := e.Get(ctx, "ws1", "naira")
	must(t, err)
	if s.Subscription.State != budget.StateActive || s.Accounts[budget.BandBudget].Currency != "NGN" {
		t.Fatalf("converted: %+v", s.Accounts[budget.BandBudget])
	}
	if ev := events(t, e, budget.EvChargeDue); len(ev) != 1 || ev[0]["currency"] != "NGN" {
		t.Fatalf("charged: %v", ev)
	}

	// halted in one month, moved in the next, when no account is open
	_, err = e.Subscribe(ctx, "ws2", "naira", "n-any:USD:25", Options{})
	must(t, err)
	c.set(dec1.Add(36 * day)) // the trial ended on 4 January; deletion is on the 18th
	must(t, e.Tick(ctx))
	must(t, e.SetCurrency(ctx, "ws2", "naira", "NGN"))
	if s, err = e.Get(ctx, "ws2", "naira"); err != nil || s.Subscription.State != budget.StateHalted || s.Subscription.BandKey != "n-any:NGN:35000" {
		t.Fatalf("halted: %+v %v", s.Subscription, err)
	}
}

func TestSetCurrencyRefused(t *testing.T) {
	e, _ := fixture(t)
	_, err := e.Subscribe(ctx, "paid", "naira", "n-any:USD:25", Options{})
	must(t, err)
	must(t, e.AddCard(ctx, "paid", "naira"))
	if err := e.SetCurrency(ctx, "paid", "naira", "NGN"); !errors.Is(err, budget.ErrState) {
		t.Fatalf("a paid budget: %v", err)
	}
	_, err = e.Subscribe(ctx, "carded", "naira", "n-free", Options{AllowHidden: true})
	must(t, err)
	must(t, e.AddCard(ctx, "carded", "naira"))
	if err := e.SetCurrency(ctx, "carded", "naira", "NGN"); !errors.Is(err, budget.ErrState) {
		t.Fatalf("with a card saved: %v", err)
	}
	_, err = e.Subscribe(ctx, "funded", "naira", "n-any:USD:25", Options{})
	must(t, err)
	e.WithFunds(func(_ *gorm.DB, ws, _, currency string) (int64, error) {
		if ws == "funded" && currency == "USD" {
			return budget.Dollars(3), nil
		}
		return 0, nil
	})
	if err := e.SetCurrency(ctx, "funded", "naira", "NGN"); !errors.Is(err, budget.ErrState) {
		t.Fatalf("with money in the wallet: %v", err)
	}
	if err := e.SetCurrency(ctx, "nobody", "naira", "NGN"); !errors.Is(err, ErrNoSubscription) {
		t.Fatalf("no budget: %v", err)
	}
}
