package budget

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A catalogue file is how a product writes its catalogue down (BUDGETS.md §2: "every product
// declares its catalogue as data"), for people to read and review:
//
//   - amounts are decimal strings in the currency's main unit: "0.006", "17", "12.50";
//   - an hourly item's amounts (price, prices, cost) are per month of 730 hours (D-22), the way
//     sizes are sold; the loader divides them;
//   - included quantities are decimal units: "500" minutes, "15" GB;
//   - costs, fees and margins sit beside the prices; Catalog keeps them off its JSON;
//   - from and to are dates (2026-12-01) or RFC 3339 times.
//
// Unknown fields are refused, so a typo is not a silent default.
//
//	{"product": "origine", "currency": "USD", "trialCap": "12.50",
//	 "items": [{"sku": "s-0", "kind": "hourly", "unit": "instance hour", "price": "4",
//	            "prices": {"NGN": "5600"}, "cost": "1.95", "feeBP": 1000, "marginBP": 3500,
//	            "halt": "pause"}],
//	 "bands": [{"key": "o-25", "amount": "25", "prices": {"NGN": "35000"}}]}
type fileCatalog struct {
	Product        string            `json:"product"`
	Currency       string            `json:"currency"`
	Note           string            `json:"note,omitempty"`
	TrialCap       string            `json:"trialCap,omitempty"`
	TrialCapPrices map[string]string `json:"trialCapPrices,omitempty"`
	TrialGroupCaps map[string]string `json:"trialGroupCaps,omitempty"`
	// TrialGraceHours: how long a trial at its budget keeps what runs before it halts.
	TrialGraceHours int `json:"trialGraceHours,omitempty"`
	Items          []fileItem        `json:"items"`
	Bands          []fileBand        `json:"bands"`
}

type fileItem struct {
	SKU       string            `json:"sku"`
	Kind      Kind              `json:"kind"`
	Unit      string            `json:"unit"`
	Label     string            `json:"label,omitempty"`
	Note      string            `json:"note,omitempty"`
	Budget    string            `json:"budget,omitempty"`
	Price     string            `json:"price"`
	Prices    map[string]string `json:"prices,omitempty"`
	Cost      string            `json:"cost,omitempty"`
	FeeBP     int               `json:"feeBP,omitempty"`
	MarginBP  int               `json:"marginBP,omitempty"`
	AllowLoss bool              `json:"allowLoss,omitempty"`
	Halt      Halt              `json:"halt"`
	Reserve   bool              `json:"reserve,omitempty"`
	MinBand   string            `json:"minBand,omitempty"`
	Group     string            `json:"group,omitempty"`
	From      string            `json:"from,omitempty"`
	To        string            `json:"to,omitempty"`
}

type fileBand struct {
	Key      string            `json:"key"`
	Budget   string            `json:"budget,omitempty"`
	Note     string            `json:"note,omitempty"`
	Amount   string            `json:"amount"`
	Prices   map[string]string `json:"prices,omitempty"`
	Included map[string]string `json:"included,omitempty"`
	Hidden   bool              `json:"hidden,omitempty"`
	Custom   bool              `json:"custom,omitempty"`
	// A composable band (Band.Composable): amount and prices are the least, step and stepPrices
	// the increment, max and maxPrices the most.
	Composable bool              `json:"composable,omitempty"`
	Step       string            `json:"step,omitempty"`
	StepPrices map[string]string `json:"stepPrices,omitempty"`
	Max        string            `json:"max,omitempty"`
	MaxPrices  map[string]string `json:"maxPrices,omitempty"`
}

// HoursPerMonth is the month an hourly item's monthly price is spread over (D-22).
const HoursPerMonth = 730

// ParseCatalog reads a catalogue file and validates it (Validate).
func ParseCatalog(data []byte) (*Catalog, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f fileCatalog
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	var errs []error
	amount := func(what, s string) int64 {
		if s == "" {
			return 0
		}
		v, err := ParseDecimal(s)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", what, err))
		}
		return v
	}
	amounts := func(what string, m map[string]string, per int64) map[string]int64 {
		if len(m) == 0 {
			return nil
		}
		out := make(map[string]int64, len(m))
		for k, s := range m {
			out[k] = perHour(amount(what+" "+k, s), per)
		}
		return out
	}
	when := func(what, s string) time.Time {
		if s == "" {
			return time.Time{}
		}
		for _, layout := range []string{"2006-01-02", time.RFC3339} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC()
			}
		}
		errs = append(errs, fmt.Errorf("%s: %q is not a date", what, s))
		return time.Time{}
	}

	c := &Catalog{Product: f.Product, Currency: f.Currency,
		TrialCap:       amount("trialCap", f.TrialCap),
		TrialCapPrices: amounts("trialCapPrices", f.TrialCapPrices, 1),
		TrialGroupCaps: amounts("trialGroupCaps", f.TrialGroupCaps, 1), TrialGraceHours: f.TrialGraceHours}
	for _, it := range f.Items {
		per := int64(1)
		if it.Kind == Hourly {
			per = HoursPerMonth
		}
		w := "item " + it.SKU
		c.Items = append(c.Items, Item{SKU: it.SKU, Kind: it.Kind, Unit: it.Unit, Label: it.Label, Budget: it.Budget,
			Price:  perHour(amount(w+" price", it.Price), per),
			Prices: amounts(w+" prices", it.Prices, per),
			Cost:   perHour(amount(w+" cost", it.Cost), per),
			FeeBP:  it.FeeBP, MarginBP: it.MarginBP, AllowLoss: it.AllowLoss,
			Halt: it.Halt, Reserve: it.Reserve, MinBand: amount(w+" minBand", it.MinBand), Group: it.Group,
			From: when(w+" from", it.From), To: when(w+" to", it.To)})
		if it.Price == "" {
			errs = append(errs, fmt.Errorf("%s: no price", w))
		}
		if it.FeeBP < 0 || it.MarginBP < 0 || it.FeeBP+it.MarginBP >= 10_000 {
			errs = append(errs, fmt.Errorf("%s: fee %d bp + margin %d bp must be under 100%%", w, it.FeeBP, it.MarginBP))
		}
	}
	for _, b := range f.Bands {
		w := "band " + b.Key
		c.Bands = append(c.Bands, Band{Key: b.Key, Budget: b.Budget, Amount: amount(w+" amount", b.Amount),
			Prices: amounts(w+" prices", b.Prices, 1), Included: amounts(w+" included", b.Included, 1),
			Hidden: b.Hidden, Custom: b.Custom, Composable: b.Composable,
			Step: amount(w+" step", b.Step), StepPrices: amounts(w+" stepPrices", b.StepPrices, 1),
			Max: amount(w+" max", b.Max), MaxPrices: amounts(w+" maxPrices", b.MaxPrices, 1)})
		if b.Amount == "" && !b.Custom {
			errs = append(errs, fmt.Errorf("%s: no amount (write \"0\" for a free band)", w))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("catalog %s: %w", f.Product, err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// perHour is a monthly amount spread over per hours, to the nearest micro-unit (per 1: as is).
func perHour(v, per int64) int64 {
	if per <= 1 {
		return v
	}
	if v < 0 {
		return -perHour(-v, per)
	}
	return (v + per/2) / per
}

// ParseDecimal reads "12.50", "0.00039" or "-3" as micro-units. More than six decimal places
// is refused rather than rounded.
func ParseDecimal(s string) (int64, error) {
	t := strings.TrimSpace(s)
	neg := strings.HasPrefix(t, "-")
	t = strings.TrimPrefix(t, "-")
	whole, frac, _ := strings.Cut(t, ".")
	frac = strings.TrimRight(frac, "0")
	if whole == "" && frac == "" || len(frac) > 6 || !digits(whole) || !digits(frac) || len(whole) > 12 {
		return 0, fmt.Errorf("%q is not a decimal amount (at most 6 decimal places)", s)
	}
	var v int64
	for _, r := range whole {
		v = v*10 + int64(r-'0')
	}
	f := frac + strings.Repeat("0", 6-len(frac))
	var fv int64
	for _, r := range f {
		fv = fv*10 + int64(r-'0')
	}
	v = v*Micro + fv
	if neg {
		v = -v
	}
	return v, nil
}

func digits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
