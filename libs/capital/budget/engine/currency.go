package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/budget"
)

// SetCurrency moves ws's budget to currency while nobody has paid for it: in a trial (or after one
// ended unpaid), on a free band, and when the first payment failed. A budget of a picked amount
// moves to the nearest amount offered in the new currency; the trial's or the grace's end, what was
// used and what is included stay. What a failed first payment left owing is owed in the new
// currency instead. It is refused (budget.ErrState) once anything was paid, a card is saved, money
// is in the wallet, a provider may still settle a charge, or an add-on is on. A budget already in
// currency is left as it is.
func (e *Engine) SetCurrency(ctx context.Context, ws, product, currency string) error {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency == "" {
		return fmt.Errorf("%w: name a currency", budget.ErrInvalid)
	}
	return e.do(ctx, ws, product, func(s *state) error {
		from := s.cur()
		if from == currency {
			return nil
		}
		owed, err := s.movable()
		if err != nil {
			return err
		}
		next, err := s.cat.BandIn(s.sub.BandKey, from, currency)
		if err != nil {
			return err
		}
		waiting := s.sub.NextBandKey
		if waiting != "" {
			b, err := s.cat.BandIn(waiting, from, currency)
			if err != nil {
				return err
			}
			waiting = b.Key
		}
		a := s.accounts[budget.BandBudget]
		if a != nil {
			a, err = a.InCurrency(s.cat, next, currency, s.now)
		} else { // it halted in an earlier month: this one is opened, for the payment that restarts it
			a, err = budget.Open(s.cat, ws, next, currency, budget.PolicyHalt, s.sub.Convertible(), s.now)
		}
		if err != nil {
			return err
		}
		s.sub.BandKey, s.sub.NextBandKey, s.currency = next.Key, waiting, currency
		s.accounts[budget.BandBudget], s.dirty[budget.BandBudget] = a, true
		if owed > 0 {
			amount, ok := s.cat.Convert(owed, from, currency)
			if !ok {
				return fmt.Errorf("%w: %s", budget.ErrNoPrice, currency)
			}
			if err := s.tx.Exec(`UPDATE "CapitalBudgetCharges" SET "state" = 'void', "code" = 'moved_currency', "message" = ?, "next_at" = NULL, "updated_at" = ?
				WHERE "workspace_id" = ? AND "product" = ? AND "state" IN ('due', 'declined')`, "owed in "+currency+" instead", s.now, ws, product).Error; err != nil {
				return err
			}
			a.Policy = budget.PolicyHalt // going past the budget needs a card
			s.charge(a, amount, budget.ChargeConversion, a.Period+"@"+currency+"@"+s.now.UTC().Format(time.RFC3339Nano), s.now)
		}
		s.emit(budget.Event{Type: budget.EvCurrency, Workspace: ws, Product: product, At: s.now, Data: map[string]any{"from": from, "to": currency, "band": next.Key}})
		return nil
	})
}

// cur is the currency the budget is in.
func (s *state) cur() string {
	if s.currency == "" {
		return strings.ToUpper(s.cat.Currency)
	}
	return strings.ToUpper(s.currency)
}

// failed says whether a payment failed: in the grace, or halted after it.
func (s *state) failed() bool {
	return s.sub.State == budget.StateGrace || (s.sub.State == budget.StateHalted && s.sub.Cause == budget.CausePaymentFailed)
}

// unpaid is what ws still owes for product.
func (s *state) unpaid() (int64, error) {
	var n int64
	err := s.tx.Raw(`SELECT COALESCE(SUM("amount"), 0)::bigint FROM "CapitalBudgetCharges" WHERE "workspace_id" = ? AND "product" = ? AND "state" IN ('due', 'declined', 'pending')`,
		s.sub.Workspace, s.sub.Product).Row().Scan(&n)
	return n, err
}

// movable refuses (budget.ErrState) a budget whose currency can't change any more. owed is what a
// failed first payment left owing, 0 for any other budget.
func (s *state) movable() (owed int64, err error) {
	from, ws, product := s.cur(), s.sub.Workspace, s.sub.Product
	band, ok := s.cat.Band(s.sub.BandKey)
	if !ok {
		return 0, fmt.Errorf("%w: %s", ErrUnknownBand, s.sub.BandKey)
	}
	free := band.Amount == 0 && !band.Custom && s.sub.State == budget.StateActive
	switch {
	case !s.sub.Convertible() && !free && !s.failed():
		return 0, fmt.Errorf("%w: the budget is already paid in %s", budget.ErrState, from)
	case s.sub.Card:
		return 0, fmt.Errorf("%w: a card that pays in %s is saved", budget.ErrState, from)
	case len(s.sub.Addons) > 0:
		return 0, fmt.Errorf("%w: an add-on is paid in %s", budget.ErrState, from)
	}
	// A charge the provider may have taken without our knowing (collect: no answer yet) is under
	// way; one that was declined, or never tried, took nothing.
	var paid, open, left int64
	if err := s.tx.Raw(`SELECT count(*) FILTER (WHERE "state" = 'paid' AND "amount" > 0),
			count(*) FILTER (WHERE "state" = 'pending' OR ("state" IN ('due', 'declined') AND "attempts" > 0 AND "code" = 'unavailable')),
			COALESCE(SUM("amount") FILTER (WHERE "state" IN ('due', 'declined')), 0)::bigint
		FROM "CapitalBudgetCharges" WHERE "workspace_id" = ? AND "product" = ?`, ws, product).Row().Scan(&paid, &open, &left); err != nil {
		return 0, err
	}
	switch {
	case open > 0 || (!s.failed() && left > 0):
		return 0, fmt.Errorf("%w: a payment in %s is under way", budget.ErrState, from)
	case s.failed() && (paid > 0 || left == 0):
		return 0, fmt.Errorf("%w: the budget is already paid in %s", budget.ErrState, from)
	}
	if s.e.funds != nil {
		have, err := s.e.funds(s.tx, ws, product, from)
		if err != nil {
			return 0, err
		}
		if have+left > 0 { // funds leaves out what is owed
			return 0, fmt.Errorf("%w: the wallet holds %s", budget.ErrState, from)
		}
	}
	return left, nil
}
