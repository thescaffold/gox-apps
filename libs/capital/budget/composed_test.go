package budget

import (
	"strings"
	"testing"
)

// A composable band (Origine D-381): a workspace's budget is any amount from the least, in steps,
// up to the most, per currency; the key names it and Band resolves it like any band.
func composedCatalog() *Catalog {
	return &Catalog{
		Product: "origine", Currency: "USD", TrialCap: Dollars(12.5), TrialCapPrices: map[string]int64{"NGN": Dollars(17500)},
		Items: []Item{
			{SKU: "seat", Kind: SeatDay, Unit: "seat", Price: Dollars(4), Prices: map[string]int64{"NGN": Dollars(5000)}, Halt: Keep, Reserve: true},
			{SKU: "support-pack", Kind: FlatMonthly, Unit: "workspace", Price: Dollars(99), Prices: map[string]int64{"NGN": Dollars(138600)}, Halt: Keep, Reserve: true, MinBand: Dollars(250)},
		},
		Bands: []Band{
			{Key: "o-25", Amount: Dollars(25), Prices: map[string]int64{"NGN": Dollars(35000)}, Hidden: true},
			{Key: "o-any", Composable: true, Amount: Dollars(5), Prices: map[string]int64{"NGN": Dollars(7000)},
				Step: Dollars(1), StepPrices: map[string]int64{"NGN": Dollars(1000)},
				Max: Dollars(1000), MaxPrices: map[string]int64{"NGN": Dollars(1400000)},
				Included: map[string]int64{"seat": Units(1)}},
		},
	}
}

func TestComposedKeys(t *testing.T) {
	c := composedCatalog()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	cb, ok := c.Composable(BandBudget)
	if !ok {
		t.Fatal("no composable band")
	}
	key, ok := c.ComposedKey(cb, "NGN", Dollars(22000))
	if !ok || key != "o-any:NGN:22000" {
		t.Fatalf("key %q %v", key, ok)
	}
	b, ok := c.Band(key)
	if !ok || b.Composable || b.Included["seat"] != Units(1) {
		t.Fatalf("resolved %+v %v", b, ok)
	}
	if amt, ok := b.AmountIn("NGN", "USD"); !ok || amt != Dollars(22000) {
		t.Fatalf("NGN amount %d %v", amt, ok)
	}
	if _, ok := b.AmountIn("USD", "USD"); !ok {
		t.Fatal("a composed band has its catalogue-currency amount (for MinBand)")
	}
	if usd, ok := c.Band("o-any:USD:16"); !ok || usd.Amount != Dollars(16) || len(usd.Prices) != 0 {
		t.Fatalf("USD %+v %v", usd, ok)
	}
	for _, bad := range []string{"o-any:NGN:6000", "o-any:NGN:22500", "o-any:NGN:1401000", "o-any:USD:4", "o-any:USD:16.5", "o-any:EUR:20", "o-25:NGN:22000", "o-any:NGN:022000", "o-any"} {
		if b, ok := c.Band(bad); ok && bad != "o-any" {
			t.Errorf("%s resolved to %+v", bad, b)
		}
	}
	if b, _ := c.Band("o-any"); !b.Composable {
		t.Error("the bare key is the composable band itself")
	}
	for _, l := range c.Ladder(BandBudget) {
		if l.Composable {
			t.Error("the composable band is not on the ladder")
		}
	}
}

// BandFor suggests the least composed budget that covers a month, and meets a pack's MinBand.
func TestComposedBandFor(t *testing.T) {
	c := composedCatalog()
	b, ok := c.BandFor(BandBudget, "NGN", Dollars(21336))
	if !ok || b.Key != "o-any:NGN:22000" {
		t.Fatalf("BandFor %+v %v", b, ok)
	}
	b, ok = c.bandFor(BandBudget, "USD", Dollars(10), Dollars(250))
	if !ok || b.Key != "o-any:USD:250" {
		t.Fatalf("with a MinBand %+v %v", b, ok)
	}
	if _, ok := c.BandFor(BandBudget, "USD", Dollars(1001)); ok {
		t.Fatal("past the most is custom")
	}
}

func TestComposableValidation(t *testing.T) {
	c := composedCatalog()
	c.Bands[1].StepPrices = nil
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "no NGN step") {
		t.Fatalf("a currency without a step: %v", err)
	}
	c = composedCatalog()
	c.Bands = append(c.Bands, Band{Key: "o-more", Composable: true, Amount: Dollars(5), Step: Dollars(1), Prices: map[string]int64{"NGN": 1}, StepPrices: map[string]int64{"NGN": 1}, MaxPrices: map[string]int64{"NGN": 1}})
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "second composable") {
		t.Fatalf("two composable bands: %v", err)
	}
	c = composedCatalog()
	c.Bands[0].Key = "o:25"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "colon") {
		t.Fatalf("a colon in a key: %v", err)
	}
	if FormatDecimal(Dollars(12.5)) != "12.5" || FormatDecimal(Dollars(22000)) != "22000" {
		t.Fatal("FormatDecimal")
	}
}
