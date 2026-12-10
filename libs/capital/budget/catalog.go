package budget

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Kind is how an item is measured and charged (BG-4).
type Kind string

const (
	// Hourly items run for a time (an app instance, a database node): Price is per hour, accrued
	// from Start to Stop.
	Hourly Kind = "hourly"
	// Counted items are recorded as they happen (an email, a pipeline minute, a lookup).
	Counted Kind = "counted"
	// GBMonth items are stored (storage): Price is per GB for a whole month. What is on hand at
	// the start of the month is reserved (BG-19); growth is charged pro rata.
	GBMonth Kind = "gb_month"
	// SeatDay items are seats: Price is per seat for a whole month, reserved at the start of the
	// month for the seats held, and pro rata for seats added during it.
	SeatDay Kind = "seat_day"
	// FlatMonthly items are a fixed price a month (a pack, a dedicated IP, a support tier).
	FlatMonthly Kind = "flat_monthly"
	// Licence items are sold as licences (Private Cloud, Envelope's private edition): charged by
	// their own terms, never drawn from a budget.
	Licence Kind = "licence"
)

func (k Kind) valid() bool {
	switch k {
	case Hourly, Counted, GBMonth, SeatDay, FlatMonthly, Licence:
		return true
	}
	return false
}

// Halt is what happens to an item when its budget halts (BG-4, §2).
type Halt string

const (
	// BlockNew refuses new use; what exists keeps working.
	BlockNew Halt = "block_new"
	// Pause stops or scales to zero what is running; data is kept.
	Pause Halt = "pause"
	// Keep is never halted (seats, packs, storage on hand): halting SSO would lock everyone out.
	Keep Halt = "keep"
)

func (h Halt) valid() bool { return h == BlockNew || h == Pause || h == Keep }

// BandBudget names the main budget: the band. Add-on budgets (Envelope's Assistant, BG-28)
// have their own names.
const BandBudget = ""

// Item is one priced catalogue entry (§2). Cost, FeeBP and MarginBP are internal: they never
// leave the server in a customer's view (BG-5), so they carry no JSON name.
type Item struct {
	SKU   string `json:"sku"`
	Kind  Kind   `json:"kind"`
	Unit  string `json:"unit"`
	Label string `json:"label,omitempty"`
	// Budget is the budget the item draws from: BandBudget, or an add-on's name.
	Budget string `json:"budget,omitempty"`
	// Price is per unit (Hourly: per hour; GBMonth, SeatDay, FlatMonthly: per month), in
	// micro-units of the catalogue's currency.
	Price int64 `json:"price"`
	// Prices are set by hand per other currency (BG-15, Origine's plans.Currencies): "NGN".
	Prices map[string]int64 `json:"prices,omitempty"`
	Halt   Halt             `json:"halt"`
	// Reserve is set for items charged in full at the start of the month (BG-6, BG-19).
	Reserve bool `json:"reserve,omitempty"`
	// MinBand is the smallest band amount that may carry the item (the Support pack from $250).
	MinBand int64 `json:"minBand,omitempty"`
	// Group caps a set of items together (the trial's $2 of enrichment and verification, BG-30).
	Group string `json:"group,omitempty"`

	Cost     int64 `json:"-"` // what one unit costs, loaded (§2)
	FeeBP    int   `json:"-"` // payment-fee allowance, basis points
	MarginBP int   `json:"-"` // margin, basis points
	// AllowLoss lets Validate accept a price below break-even (a deliberate loss leader).
	AllowLoss bool `json:"-"`

	// From and To bound the catalogue version the item belongs to (BG-16); zero is open.
	From time.Time `json:"from,omitempty"`
	To   time.Time `json:"to,omitempty"`
}

// PriceIn is the item's price in currency: its hand-set price, or Price in the catalogue's
// own currency.
func (it Item) PriceIn(currency, base string) (int64, bool) {
	if currency == "" || strings.EqualFold(currency, base) || it.Price == 0 {
		return it.Price, true
	}
	p, ok := it.Prices[strings.ToUpper(currency)]
	return p, ok
}

func (it Item) activeAt(t time.Time) bool {
	return (it.From.IsZero() || !t.Before(it.From)) && (it.To.IsZero() || t.Before(it.To))
}

// BreakEven is the lowest price that pays the item's cost and its fee allowance.
func (it Item) BreakEven() int64 { return mulDiv(it.Cost, 10_000, int64(10_000-it.FeeBP)) }

// PriceFor is §2's formula: loaded cost ÷ (1 − fee − margin), rounded up to a whole micro-unit.
func PriceFor(cost int64, feeBP, marginBP int) int64 {
	d := int64(10_000 - feeBP - marginBP)
	if cost <= 0 || d <= 0 {
		return 0
	}
	return (cost*10_000 + d - 1) / d
}

// Band is one rung of a product's ladder (BG-7), or of an add-on's (BG-36).
type Band struct {
	Key string `json:"key"`
	// Budget is BandBudget for the product's ladder, or an add-on's name.
	Budget string `json:"budget,omitempty"`
	// Amount is the band's monthly price and budget, in the catalogue's currency; 0 is free.
	Amount int64            `json:"amount"`
	Prices map[string]int64 `json:"prices,omitempty"`
	// Included are quantities per month that cost nothing (a free plan's allowances, "the $50
	// band includes SSO", BG-22), by SKU, in micro-units.
	Included map[string]int64 `json:"included,omitempty"`
	// Hidden bands are not offered (Origine's Free, BG-3); a workspace already on one keeps it.
	Hidden bool `json:"hidden,omitempty"`
	// Custom bands are arranged with sales; their amount is set per workspace.
	Custom bool `json:"custom,omitempty"`
}

// AmountIn is the band's price in currency.
func (b Band) AmountIn(currency, base string) (int64, bool) {
	if currency == "" || strings.EqualFold(currency, base) || (b.Amount == 0 && !b.Custom) {
		return b.Amount, true
	}
	p, ok := b.Prices[strings.ToUpper(currency)]
	return p, ok
}

// Catalog is a product's price list and ladders.
type Catalog struct {
	Product  string `json:"product"`
	Currency string `json:"currency"` // the currency Price and Amount are in: "USD"
	Items    []Item `json:"items"`
	Bands    []Band `json:"bands"`
	// TrialCap bounds a trial's budget (BG-30): the lower of the band and this. 0 is no trial.
	TrialCap int64 `json:"trialCap,omitempty"`
	// TrialCapPrices is TrialCap in other currencies, set by hand.
	TrialCapPrices map[string]int64 `json:"trialCapPrices,omitempty"`
	// TrialGroupCaps bounds groups of items during a trial ("lookups": $2).
	TrialGroupCaps map[string]int64 `json:"trialGroupCaps,omitempty"`
}

// Item is the item sold as sku at t.
func (c *Catalog) Item(sku string, t time.Time) (Item, bool) {
	for _, it := range c.Items {
		if it.SKU == sku && it.activeAt(t) {
			return it, true
		}
	}
	return Item{}, false
}

// Band is the band with key, on any budget.
func (c *Catalog) Band(key string) (Band, bool) {
	for _, b := range c.Bands {
		if b.Key == key {
			return b, true
		}
	}
	return Band{}, false
}

// Ladder is the bands offered for budget, smallest first: hidden and custom bands left out.
func (c *Catalog) Ladder(budget string) []Band {
	var out []Band
	for _, b := range c.Bands {
		if b.Budget == budget && !b.Hidden && !b.Custom {
			out = append(out, b)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Amount < out[j].Amount })
	return out
}

// BandFor is the smallest band of budget's ladder whose price in currency ("" is the
// catalogue's) is at least monthly, in that currency.
func (c *Catalog) BandFor(budget, currency string, monthly int64) (Band, bool) {
	return c.bandFor(budget, currency, monthly, 0)
}

// bandFor is BandFor for a band that also meets minBase, a MinBand in the catalogue's currency.
func (c *Catalog) bandFor(budget, currency string, monthly, minBase int64) (Band, bool) {
	for _, b := range c.Ladder(budget) {
		amt, ok := b.AmountIn(currency, c.Currency)
		if ok && amt >= monthly && b.Amount >= minBase {
			return b, true
		}
	}
	return Band{}, false
}

// meetsMin says whether the band keyed key (bandAmount in the account's currency, for a band no
// longer in the catalogue) carries an item whose MinBand is minBase, in the catalogue's
// currency. Custom bands carry everything.
func (c *Catalog) meetsMin(key string, bandAmount, minBase int64, currency string) bool {
	if b, ok := c.Band(key); ok {
		return b.Custom || b.Amount >= minBase
	}
	return (currency == "" || strings.EqualFold(currency, c.Currency)) && bandAmount >= minBase
}

// Validate checks the catalogue: known kinds and halts, one item per SKU at any time, fee and
// margin that leave a positive divisor, and no price below break-even unless AllowLoss.
func (c *Catalog) Validate() error {
	var errs []error
	if c.Product == "" || c.Currency == "" {
		errs = append(errs, errors.New("catalog: product and currency are required"))
	}
	seen := map[string][]Item{}
	for _, it := range c.Items {
		switch {
		case it.SKU == "":
			errs = append(errs, errors.New("catalog: an item has no SKU"))
		case !it.Kind.valid():
			errs = append(errs, fmt.Errorf("catalog: %s: unknown kind %q", it.SKU, it.Kind))
		case !it.Halt.valid():
			errs = append(errs, fmt.Errorf("catalog: %s: unknown halt %q", it.SKU, it.Halt))
		case it.FeeBP < 0 || it.MarginBP < 0 || it.FeeBP+it.MarginBP >= 10_000:
			errs = append(errs, fmt.Errorf("catalog: %s: fee and margin must be under 100%%", it.SKU))
		case it.Price < 0:
			errs = append(errs, fmt.Errorf("catalog: %s: negative price", it.SKU))
		case it.Cost > 0 && it.Price < it.BreakEven() && !it.AllowLoss:
			errs = append(errs, fmt.Errorf("catalog: %s: price %d is below break-even %d", it.SKU, it.Price, it.BreakEven()))
		}
		for _, o := range seen[it.SKU] {
			if overlaps(o, it) {
				errs = append(errs, fmt.Errorf("catalog: %s: two versions overlap", it.SKU))
			}
		}
		seen[it.SKU] = append(seen[it.SKU], it)
	}
	keys := map[string]bool{}
	for _, b := range c.Bands {
		if b.Key == "" || keys[b.Key] {
			errs = append(errs, fmt.Errorf("catalog: band key %q is empty or repeated", b.Key))
		}
		keys[b.Key] = true
		if b.Amount < 0 {
			errs = append(errs, fmt.Errorf("catalog: band %s: negative amount", b.Key))
		}
		for sku := range b.Included {
			if len(seen[sku]) == 0 {
				errs = append(errs, fmt.Errorf("catalog: band %s includes unknown item %s", b.Key, sku))
			}
		}
	}
	errs = append(errs, c.priceLists()...)
	return errors.Join(errs...)
}

// Currencies are the other currencies the catalogue is priced in (any hand-set price names
// one), sorted.
func (c *Catalog) Currencies() []string {
	set := map[string]bool{}
	add := func(m map[string]int64) {
		for k := range m {
			set[strings.ToUpper(k)] = true
		}
	}
	for _, it := range c.Items {
		add(it.Prices)
	}
	for _, b := range c.Bands {
		add(b.Prices)
	}
	add(c.TrialCapPrices)
	delete(set, strings.ToUpper(c.Currency))
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// priceLists checks that every currency the catalogue is priced in prices everything: a gap
// would refuse a workspace's usage (ErrNoPrice) instead of charging it (Origine D-300 keeps its
// lists whole the same way).
func (c *Catalog) priceLists() []error {
	var errs []error
	for _, cur := range c.Currencies() {
		for _, it := range c.Items {
			if it.Kind == Licence {
				continue
			}
			if _, ok := it.PriceIn(cur, c.Currency); !ok {
				errs = append(errs, fmt.Errorf("catalog: %s: no %s price", it.SKU, cur))
			}
		}
		for _, b := range c.Bands {
			if _, ok := b.AmountIn(cur, c.Currency); !ok && !b.Custom {
				errs = append(errs, fmt.Errorf("catalog: band %s: no %s price", b.Key, cur))
			}
		}
		if c.TrialCap > 0 {
			if _, ok := c.TrialCapPrices[cur]; !ok {
				errs = append(errs, fmt.Errorf("catalog: no %s trial cap", cur))
			}
		}
	}
	return errs
}

func overlaps(a, b Item) bool {
	aEnd, bEnd := a.To, b.To
	startsBeforeEnd := func(s time.Time, e time.Time) bool { return e.IsZero() || s.Before(e) }
	return startsBeforeEnd(a.From, bEnd) && startsBeforeEnd(b.From, aEnd)
}
