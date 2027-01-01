package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/thescaffold/gox-apps/libs/capital/budget"
)

// SetCurrency moves ws's budget to currency while nobody has paid for it: in a trial (or after one
// ended unpaid) and on a free band. A budget of a picked amount moves to the nearest amount offered
// in the new currency; the trial's end, what was used and what is included stay. It is refused
// (budget.ErrState) once a card is saved, money is in the wallet, a charge is open or an add-on is on.
// A budget already in currency is left as it is.
func (e *Engine) SetCurrency(ctx context.Context, ws, product, currency string) error {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency == "" {
		return fmt.Errorf("%w: name a currency", budget.ErrInvalid)
	}
	return e.do(ctx, ws, product, func(s *state) error {
		from := strings.ToUpper(s.currency)
		if from == "" {
			from = strings.ToUpper(s.cat.Currency)
		}
		if from == currency {
			return nil
		}
		band, ok := s.cat.Band(s.sub.BandKey)
		if !ok {
			return fmt.Errorf("%w: %s", ErrUnknownBand, s.sub.BandKey)
		}
		free := band.Amount == 0 && !band.Custom && s.sub.State == budget.StateActive
		switch {
		case !s.sub.Convertible() && !free:
			return fmt.Errorf("%w: the budget is already paid in %s", budget.ErrState, from)
		case s.sub.Card:
			return fmt.Errorf("%w: a card that pays in %s is saved", budget.ErrState, from)
		case len(s.sub.Addons) > 0:
			return fmt.Errorf("%w: an add-on is paid in %s", budget.ErrState, from)
		}
		var open int64
		if err := s.tx.Table("CapitalBudgetCharges").Where(`"workspace_id" = ? AND "product" = ? AND "state" IN ?`, ws, product, []string{"due", "declined", "pending"}).
			Count(&open).Error; err != nil {
			return err
		}
		if open > 0 {
			return fmt.Errorf("%w: a payment in %s is under way", budget.ErrState, from)
		}
		if e.funds != nil {
			have, err := e.funds(s.tx, ws, product, from)
			if err != nil {
				return err
			}
			if have > 0 {
				return fmt.Errorf("%w: the wallet holds %s", budget.ErrState, from)
			}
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
			a, err = budget.Open(s.cat, ws, next, currency, budget.PolicyHalt, true, s.now)
		}
		if err != nil {
			return err
		}
		s.sub.BandKey, s.sub.NextBandKey, s.currency = next.Key, waiting, currency
		s.accounts[budget.BandBudget], s.dirty[budget.BandBudget] = a, true
		s.emit(budget.Event{Type: budget.EvCurrency, Workspace: ws, Product: product, At: s.now, Data: map[string]any{"from": from, "to": currency, "band": next.Key}})
		return nil
	})
}
