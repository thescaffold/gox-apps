package engine

import (
	"errors"
	"testing"

	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"gorm.io/gorm"
)

func TestInvoicesAndRelay(t *testing.T) {
	e, c := fixture(t)
	if _, err := e.Subscribe(ctx, "ws-r", "origine", "o-25", Options{}); err != nil {
		t.Fatal(err)
	}
	if err := e.AddCard(ctx, "ws-r", "origine"); err != nil {
		t.Fatal(err)
	}
	if err := e.Record(ctx, "ws-r", "origine", "minute", budget.Units(100), "m-1"); err != nil {
		t.Fatal(err)
	}
	c.set(dec1.AddDate(0, 1, 1)) // 2 January: December closes
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}

	inv, err := e.Invoices(ctx, "ws-r", "origine", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv) != 1 || inv[0].Period != "2026-12" || inv[0].Spent != budget.Units(100)*budget.Dollars(0.006)/budget.Micro {
		t.Fatalf("invoices = %+v", inv)
	}
	if _, err := e.Invoices(ctx, "ws-r", "nope", 0); !errors.Is(err, ErrUnknownProduct) {
		t.Fatalf("unknown product: %v", err)
	}

	// A failing handler publishes nothing and is shown the same event again.
	boom := errors.New("boom")
	var first string
	n, err := e.Relay(ctx, 100, func(ev budget.Event) error { first = ev.Type; return boom })
	if n != 0 || !errors.Is(err, boom) {
		t.Fatalf("relay with failure: n=%d err=%v", n, err)
	}
	var seen []budget.Event
	n, err = e.Relay(ctx, 100, func(ev budget.Event) error { seen = append(seen, ev); return nil })
	if err != nil || n == 0 || seen[0].Type != first {
		t.Fatalf("relay: n=%d err=%v first=%s seen=%v", n, err, first, seen)
	}
	charges := 0
	for _, ev := range seen {
		if ev.Workspace != "ws-r" || ev.Product != "origine" {
			t.Fatalf("event %+v", ev)
		}
		if ev.Type == budget.EvChargeDue {
			charges++
			if _, ok := ev.Data["amount"].(int64); !ok {
				t.Fatalf("amount is %T, want int64", ev.Data["amount"])
			}
			if _, ok := ev.Data["key"].(string); !ok {
				t.Fatalf("charge without a key: %v", ev.Data)
			}
		}
	}
	if charges < 2 { // the conversion, and January's renewal
		t.Fatalf("charges = %d in %v", charges, seen)
	}
	if n, err := e.Relay(ctx, 100, func(budget.Event) error { return nil }); n != 0 || err != nil {
		t.Fatalf("second relay: n=%d err=%v", n, err)
	}
}

// A record made in the caller's transaction is gone with it.
func TestWithDBJoinsTheCallersTransaction(t *testing.T) {
	e, _ := fixture(t)
	if _, err := e.Subscribe(ctx, "ws-tx", "origine", "o-25", Options{}); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("caller failed")
	err := e.db.Transaction(func(tx *gorm.DB) error {
		if err := e.WithDB(tx).Record(ctx, "ws-tx", "origine", "minute", budget.Units(100), "tx-1"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	s, err := e.Get(ctx, "ws-tx", "origine")
	if err != nil || s.Accounts[budget.BandBudget].Used != 0 {
		t.Fatalf("rolled back, but used = %d (%v)", s.Accounts[budget.BandBudget].Used, err)
	}
	err = e.db.Transaction(func(tx *gorm.DB) error {
		return e.WithDB(tx).Record(ctx, "ws-tx", "origine", "minute", budget.Units(100), "tx-1")
	})
	if s, _ = e.Get(ctx, "ws-tx", "origine"); err != nil || s.Accounts[budget.BandBudget].Used == 0 {
		t.Fatalf("committed, but used = %d (%v)", s.Accounts[budget.BandBudget].Used, err)
	}
}
