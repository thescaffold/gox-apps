package budget

import (
	"fmt"
	"strings"
	"time"
)

// rate is what an amount in from is in to, as a fraction: the catalogue's own two prices for a
// month of one band, since prices in a second currency are set by hand and no exchange rate is kept.
func (c *Catalog) rate(from, to string) (num, den int64, ok bool) {
	if strings.EqualFold(from, to) {
		return 1, 1, true
	}
	for _, b := range c.Bands {
		f, ok1 := b.AmountIn(from, c.Currency)
		t, ok2 := b.AmountIn(to, c.Currency)
		if ok1 && ok2 && f > 0 && t > 0 {
			return t, f, true
		}
	}
	return 0, 0, false
}

// Convert is amount of the currency from in currency to, at the rate the catalogue's prices have;
// false when it has no price in one of them.
func (c *Catalog) Convert(amount int64, from, to string) (int64, bool) {
	num, den, ok := c.rate(from, to)
	if !ok {
		return 0, false
	}
	return mulDiv(amount, num, den), true
}

// BandIn is the band that stands for the one with key in currency: itself, or for a composed
// budget the nearest amount offered in that currency.
func (c *Catalog) BandIn(key, from, currency string) (Band, error) {
	band, ok := c.Band(key)
	if !ok {
		return Band{}, fmt.Errorf("%w: no band %s", ErrInvalid, key)
	}
	cur, composed := band.ComposedCurrency()
	if !composed {
		if _, ok := band.AmountIn(currency, c.Currency); !ok {
			return Band{}, fmt.Errorf("%w: %s in %s", ErrNoPrice, key, currency)
		}
		return band, nil
	}
	if strings.EqualFold(cur, currency) {
		return band, nil
	}
	base, ok := c.Composable(band.Budget)
	num, den, priced := c.rate(from, currency)
	amount, known := band.AmountIn(from, c.Currency)
	least, step, most, offered := base.limitsIn(currency, c.Currency)
	if !ok || !priced || !known || !offered {
		return Band{}, fmt.Errorf("%w: %s in %s", ErrNoPrice, key, currency)
	}
	amount = max(mulDiv(amount, num, den), least)
	amount = least + (amount-least+step/2)/step*step
	if most > 0 {
		amount = min(amount, most)
	}
	next, ok := c.ComposedKey(base, currency, amount)
	if !ok {
		return Band{}, fmt.Errorf("%w: %s in %s", ErrNoPrice, key, currency)
	}
	band, _ = c.Band(next)
	return band, nil
}

// InCurrency is a's month on band in currency, with what it spent, its limits and its halts kept:
// for a budget nobody has paid for (a trial, a free band).
func (a *Account) InCurrency(cat *Catalog, band Band, currency string, now time.Time) (*Account, error) {
	currency = strings.ToUpper(currency)
	num, den, ok := cat.rate(a.Currency, currency)
	if !ok && a.Spent() == 0 && a.Amount == 0 {
		num, den, ok = 1, 1, true // nothing to convert
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoPrice, currency)
	}
	open, err := Open(cat, a.Workspace, band, currency, a.Policy, a.Trial, now)
	if err != nil {
		return nil, err
	}
	to := func(n int64) int64 { return mulDiv(n, num, den) }
	all := func(m map[string]int64) map[string]int64 {
		out := copyMap(m)
		for k, v := range out {
			out[k] = to(v)
		}
		return out
	}
	next := *a
	next.Currency, next.BandKey, next.BandAmount = currency, band.Key, open.BandAmount
	next.Amount = to(a.Amount) // a trial's is what is left of its cap, not the cap again
	next.Reserved, next.Used, next.Absorbed = to(a.Reserved), to(a.Used), to(a.Absorbed)
	next.Lines, next.GroupCaps, next.GroupUsed = all(a.Lines), all(a.GroupCaps), all(a.GroupUsed)
	if a.Override != nil {
		o := *a.Override
		o.Amount, o.Base = to(o.Amount), to(o.Base)
		next.Override = &o
	}
	next.Running = copyMap(a.Running)
	for id, r := range next.Running {
		if it, ok := cat.Item(r.SKU, now); ok {
			if p, ok := it.PriceIn(currency, cat.Currency); ok {
				r.Price = p
				next.Running[id] = r
				continue
			}
		}
		return nil, fmt.Errorf("%w: %s in %s", ErrNoPrice, r.SKU, currency)
	}
	return &next, nil
}
