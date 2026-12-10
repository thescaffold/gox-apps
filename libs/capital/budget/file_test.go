package budget

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const sample = `{
  "product": "origine", "currency": "USD", "trialCap": "12.50",
  "trialCapPrices": {"NGN": "17500"},
  "items": [
    {"sku": "s-0", "kind": "hourly", "unit": "instance hour", "price": "4", "prices": {"NGN": "5600"},
     "cost": "1.95", "feeBP": 1000, "marginBP": 3500, "halt": "pause"},
    {"sku": "minute", "kind": "counted", "unit": "minute", "price": "0.006", "prices": {"NGN": "8.4"}, "halt": "block_new"},
    {"sku": "support", "kind": "flat_monthly", "unit": "workspace", "price": "99", "prices": {"NGN": "138600"},
     "halt": "keep", "reserve": true, "minBand": "250"},
    {"sku": "old", "kind": "counted", "unit": "minute", "price": "0.008", "prices": {"NGN": "11.2"}, "halt": "block_new",
     "to": "2026-12-01"},
    {"sku": "licence", "kind": "licence", "unit": "seat-year", "price": "240", "halt": "keep"}
  ],
  "bands": [
    {"key": "free", "amount": "0", "hidden": true, "included": {"minute": "500"}},
    {"key": "o-25", "amount": "25", "prices": {"NGN": "35000"}},
    {"key": "o-250", "amount": "250", "prices": {"NGN": "350000"}},
    {"key": "custom", "custom": true}
  ]
}`

func TestParseCatalog(t *testing.T) {
	c, err := ParseCatalog([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	s0, _ := c.Item("s-0", dec1)
	if s0.Price != (4*Micro+365)/730 || s0.Prices["NGN"] != (5600*Micro+365)/730 || s0.Cost != (1_950_000+365)/730 {
		t.Fatalf("s-0 = %+v", s0)
	}
	if got := Cost(s0.Price, 730*Micro); got < Dollars(3.99) || got > Dollars(4.01) {
		t.Fatalf("730 hours of s-0 = %d", got)
	}
	m, _ := c.Item("minute", dec1)
	if m.Price != 6000 || m.Prices["NGN"] != 8_400_000 {
		t.Fatalf("minute = %+v", m)
	}
	if _, ok := c.Item("old", dec1); ok {
		t.Fatal("an item that ended on 1 December is still sold")
	}
	sup, _ := c.Item("support", dec1)
	if sup.MinBand != Dollars(250) || !sup.Reserve {
		t.Fatalf("support = %+v", sup)
	}
	free, _ := c.Band("free")
	if free.Included["minute"] != Units(500) || !free.Hidden {
		t.Fatalf("free = %+v", free)
	}
	if c.TrialCap != Dollars(12.5) || c.TrialCapPrices["NGN"] != Dollars(17_500) {
		t.Fatalf("trial caps %d %v", c.TrialCap, c.TrialCapPrices)
	}
	if got := c.Currencies(); len(got) != 1 || got[0] != "NGN" {
		t.Fatalf("currencies = %v", got)
	}
}

func TestParseCatalogRefuses(t *testing.T) {
	cases := map[string]struct{ from, to, want string }{
		"a typo":              {`"halt": "pause"}`, `"halt": "pause", "pirce": "3"}`, "unknown field"},
		"too many decimals":   {`"price": "0.006"`, `"price": "0.0060001"`, "decimal"},
		"not a number":        {`"price": "0.006"`, `"price": "six"`, "decimal"},
		"below break-even":    {`"price": "4", "prices": {"NGN": "5600"}`, `"price": "2", "prices": {"NGN": "2800"}`, "below break-even"},
		"no naira price":      {`"price": "0.006", "prices": {"NGN": "8.4"}`, `"price": "0.006"`, "minute: no NGN price"},
		"band without naira":  {`{"key": "o-25", "amount": "25", "prices": {"NGN": "35000"}}`, `{"key": "o-25", "amount": "25"}`, "band o-25: no NGN price"},
		"band without amount": {`{"key": "o-25", "amount": "25", "prices": {"NGN": "35000"}}`, `{"key": "o-25", "prices": {"NGN": "35000"}}`, "no amount"},
		"bad date":            {`"to": "2026-12-01"`, `"to": "1 Dec"`, "not a date"},
		"fee and margin":      {`"feeBP": 1000, "marginBP": 3500`, `"feeBP": 5000, "marginBP": 5000`, "under 100%"},
		"no price":            {`"price": "0.008", `, ``, "no price"},
	}
	for name, c := range cases {
		if !strings.Contains(sample, c.from) {
			t.Fatalf("%s: the sample has no %s", name, c.from)
		}
		_, err := ParseCatalog([]byte(strings.Replace(sample, c.from, c.to, 1)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestParseDecimal(t *testing.T) {
	ok := map[string]int64{"0": 0, "12.50": 12_500_000, "0.00039": 390, "-3": -3_000_000, "1.000000": Micro, ".5": 500_000, "7.": 7 * Micro}
	for s, want := range ok {
		if got, err := ParseDecimal(s); err != nil || got != want {
			t.Errorf("%q = %d, %v; want %d", s, got, err, want)
		}
	}
	for _, s := range []string{"", ".", "1e3", "1,000", "0.0000001", "--1", "1.2.3", "9999999999999"} {
		if _, err := ParseDecimal(s); err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
}

// A naira workspace is suggested the band that covers it in naira, and the Support pack's $250
// minimum is the band's dollar amount, not its naira one.
func TestNairaBandsAndMinBand(t *testing.T) {
	cat := origine()
	b, _ := cat.Band("o-25")
	a, err := Open(cat, "ws1", b, "NGN", PolicyHalt, false, dec1)
	if err != nil {
		t.Fatal(err)
	}
	if a.Amount != Dollars(35_000) {
		t.Fatalf("o-25 in naira = %d", a.Amount)
	}
	d := a.Check(cat, item(t, cat, "db-s-1"), Units(1), dec1)
	if d.Suggest != "o-50" {
		t.Fatalf("db-s-1 (₦47,600) on ₦35,000: %+v", d)
	}
	d = a.Check(cat, item(t, cat, "support-pack"), Units(1), dec1)
	if d.Allow || d.Reason != "min_band" || d.Suggest != "o-250" {
		t.Fatalf("support pack on o-25 in naira: %+v", d)
	}
	if got, _ := cat.BandFor(BandBudget, "NGN", Dollars(60_000)); got.Key != "o-50" {
		t.Fatalf("BandFor ₦60,000 = %s", got.Key)
	}
	b250, _ := cat.Band("o-250")
	a250, _ := Open(cat, "ws2", b250, "NGN", PolicyHalt, false, dec1)
	if d := a250.Check(cat, item(t, cat, "support-pack"), Units(1), dec1); !d.Allow {
		t.Fatalf("support pack on o-250 in naira: %+v", d)
	}
}

// Origine reports instance hours as amounts (BUDGETS.md §8): 730 hours of db-xs is its month,
// and a free band's included hours are used first.
func TestRecordedHours(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-25", PolicyHalt, false, dec1)
	if _, err := a.Record(cat, item(t, cat, "db-xs"), Units(730), dec1.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := a.Spent(); got < Dollars(16.99) || got > Dollars(17.01) {
		t.Fatalf("730 hours of db-xs = %d", got)
	}
	free := mustOpen(t, cat, "o-free", PolicyHalt, false, dec1)
	free.Included["db-xs"] = Units(730)
	if _, err := free.Record(cat, item(t, cat, "db-xs"), Units(700), dec1); err != nil || free.Spent() != 0 {
		t.Fatalf("included hours: spent %d, %v", free.Spent(), err)
	}
	if _, err := free.Record(cat, item(t, cat, "db-xs"), Units(40), dec1); err != nil || free.Spent() == 0 {
		t.Fatalf("hours past the included ones cost nothing: %v", err)
	}
	lic := Item{SKU: "licence", Kind: Licence, Halt: Keep, Price: Dollars(240)}
	if _, err := a.Record(cat, lic, Units(1), dec1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a licence was recorded: %v", err)
	}
}
