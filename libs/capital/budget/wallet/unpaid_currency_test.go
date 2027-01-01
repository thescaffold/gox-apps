package wallet_test

import (
	"errors"
	"testing"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/collect"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
)

// neverPaid is ws on a dollar budget whose first payment was declined: there was no card for it.
func neverPaid(t *testing.T) (*rig, int64) {
	t.Helper()
	r := setup(t, date(1, 1, 12))
	r.must(r.db.Exec(`TRUNCATE "CapitalBudgetSubscriptions", "CapitalBudgetAccounts", "CapitalBudgetEvents"`).Error)
	_, err := r.eng.Subscribe(r.ctx, ws, prod, "o-25", engine.Options{})
	r.must(err)
	r.must(r.eng.AddCard(r.ctx, ws, prod)) // converts; the card then goes, as if there never was one
	r.must(r.db.Exec(`UPDATE "CapitalBudgetSubscriptions" SET "data" = jsonb_set("data"::jsonb, '{card}', 'false') WHERE "workspace_id" = ?`, ws).Error)
	r.collect()
	r.is("nothing to charge", budget.StateGrace)
	return r, budget.Prorate(budget.Dollars(25), r.now())
}

func (r *rig) chargesIn(state string) (out []collect.Charge) {
	r.Helper()
	r.must(r.db.Where(`"state" = ?`, state).Order(`"id"`).Find(&out).Error)
	return out
}

func (r *rig) open() bool {
	r.Helper()
	s, err := r.eng.Get(r.ctx, ws, prod)
	r.must(err)
	return s.CurrencyOpen
}

// A budget whose first payment failed moves to naira with what it owes, and the wallet pays it.
func TestAFailedFirstPaymentMovesToNaira(t *testing.T) {
	r, owed := neverPaid(t)
	if !r.open() {
		t.Fatal("nobody paid, and the currency can't change")
	}
	ends := r.sub().GraceEnds
	r.must(r.eng.SetCurrency(r.ctx, ws, prod, "NGN"))
	r.collect()
	r.is("moved, still unpaid", budget.StateGrace)
	if !r.sub().GraceEnds.Equal(ends) {
		t.Fatal("moving gave more time")
	}
	due := r.chargesIn(collect.StateDeclined)
	if len(due) != 1 || due[0].Currency != "NGN" || due[0].Amount != owed*1400 {
		t.Fatalf("owed in naira: %+v, want %d", due, owed*1400)
	}
	if void := r.chargesIn(collect.StateVoid); len(void) != 1 || void[0].Currency != "USD" || void[0].Amount != owed {
		t.Fatalf("the dollars: %+v", void)
	}
	n, err := r.eng.WalletNeed(r.ctx, ws, prod)
	r.must(err)
	if n.Owed != owed*1400 || n.Currency != "NGN" {
		t.Fatalf("need: %+v", n)
	}

	r.fund(10_000) // less than it owes
	r.collect()
	r.is("short", budget.StateGrace)
	r.holds("nothing taken", naira(10_000))
	r.fund(35_000)
	r.collect()
	r.is("funded", budget.StateActive)
	r.holds("taken once", naira(45_000)-owed*1400)
	if r.open() {
		t.Fatal("paid, and the currency can still change")
	}
	if err := r.eng.SetCurrency(r.ctx, ws, prod, "USD"); !errors.Is(err, budget.ErrState) {
		t.Fatalf("after paying: %v", err)
	}
}

// It also moves back and forth, and after it halted; each move leaves one amount owed.
func TestAFailedFirstPaymentMovesOnceHalted(t *testing.T) {
	r, owed := neverPaid(t)
	for _, c := range []string{"NGN", "USD", "NGN"} {
		r.at(r.now().Add(time.Minute))
		r.must(r.eng.SetCurrency(r.ctx, ws, prod, c))
		r.collect()
	}
	r.at(r.now().Add(8 * day))
	r.tick()
	r.is("halted", budget.StateHalted)
	r.at(r.now().Add(time.Minute))
	r.must(r.eng.SetCurrency(r.ctx, ws, prod, "USD"))
	r.must(r.eng.SetCurrency(r.ctx, ws, prod, "USD")) // already there
	r.collect()
	if due := r.chargesIn(collect.StateDeclined); len(due) != 1 || due[0].Amount != owed {
		t.Fatalf("owed: %+v, want %d", due, owed)
	}
	r.at(r.now().Add(time.Minute))
	r.must(r.eng.SetCurrency(r.ctx, ws, prod, "NGN"))
	r.collect()
	r.fund(40_000)
	r.collect()
	r.is("paid after the halt", budget.StateActive)
	r.holds("taken once", naira(40_000)-owed*1400)
}

// It stays where it is once money moved, or may have.
func TestAFailedPaymentThatStays(t *testing.T) {
	for name, set := range map[string]string{
		"paid before":        `INSERT INTO "CapitalBudgetCharges" ("key", "reference", "workspace_id", "product", "reason", "amount", "currency", "state") VALUES ('k0', 'r0', 'ws-1', 'origine', 'renewal', 5, 'USD', 'paid')`,
		"waiting for a bank": `UPDATE "CapitalBudgetCharges" SET "state" = 'pending'`,
		"no answer yet":      `UPDATE "CapitalBudgetCharges" SET "code" = 'unavailable', "attempts" = 1`,
		"a card is saved":    `UPDATE "CapitalBudgetSubscriptions" SET "data" = jsonb_set("data"::jsonb, '{card}', 'true')`,
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := neverPaid(t)
			r.must(r.db.Exec(set).Error)
			if r.open() {
				t.Fatal("offered")
			}
			if err := r.eng.SetCurrency(r.ctx, ws, prod, "NGN"); !errors.Is(err, budget.ErrState) {
				t.Fatalf("moved: %v", err)
			}
		})
	}
}
