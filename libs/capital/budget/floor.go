package budget

import (
	"fmt"
	"time"
)

// Floor is the least band can be for a workspace holding held (seats, flat features, storage
// on hand): a whole month of each held item beyond what band includes, in currency (the
// catalogue's when ""). Origine BUDGETS.md §4: a band must be at least the sum of its reserved
// items, and the picker greys out bands that are too small.
func Floor(cat *Catalog, band Band, held map[string]int64, currency string, now time.Time) (int64, error) {
	var total int64
	for sku, qty := range held {
		it, ok := cat.Item(sku, now)
		if !ok {
			continue // withdrawn: no longer held
		}
		p, ok := it.PriceIn(currency, cat.Currency)
		if !ok {
			return 0, fmt.Errorf("%w: %s in %s", ErrNoPrice, sku, currency)
		}
		total += Cost(p, max(qty-band.Included[sku], 0))
	}
	return total, nil
}
