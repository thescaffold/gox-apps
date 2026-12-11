package budget

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

// origine is a slice of Origine's catalogue from BUDGETS.md (D-331): hourly sizes priced by
// the month over Origine's 730-hour month, as metering does (D-22).
func origine() *Catalog {
	hourly := func(monthly float64) int64 { return Dollars(monthly) / 730 }
	ngn := func(usd int64) map[string]int64 { return map[string]int64{"NGN": usd * 1400} }
	return &Catalog{
		Product: "origine", Currency: "USD",
		TrialCap:       Dollars(12.50),
		TrialCapPrices: ngn(Dollars(12.50)),
		TrialGroupCaps: map[string]int64{"lookups": Dollars(2)},
		Items: []Item{
			{SKU: "s-0", Kind: Hourly, Unit: "instance hour", Price: hourly(4), Prices: ngn(hourly(4)), Halt: Pause, Cost: hourly(1.95), FeeBP: 1000, MarginBP: 3500},
			{SKU: "db-xs", Kind: Hourly, Unit: "instance hour", Price: hourly(17), Prices: ngn(hourly(17)), Halt: Pause, Cost: hourly(9.10), FeeBP: 1000, MarginBP: 3500},
			{SKU: "db-s-1", Kind: Hourly, Unit: "instance hour", Price: hourly(34), Halt: Pause, Prices: map[string]int64{"NGN": hourly(47_600)}},
			{SKU: "pipeline-minute", Kind: Counted, Unit: "minute", Price: Dollars(0.006), Prices: ngn(Dollars(0.006)), Halt: BlockNew},
			{SKU: "storage", Kind: GBMonth, Unit: "GB-month", Price: Dollars(0.20), Prices: ngn(Dollars(0.20)), Halt: Keep, Reserve: true},
			{SKU: "seat", Kind: SeatDay, Unit: "seat", Price: Dollars(12), Prices: ngn(Dollars(12)), Halt: Keep, Reserve: true},
			{SKU: "support-pack", Kind: FlatMonthly, Unit: "workspace", Price: Dollars(99), Prices: ngn(Dollars(99)), Halt: Keep, Reserve: true, MinBand: Dollars(250)},
			{SKU: "lookup", Kind: Counted, Unit: "lookup", Price: Dollars(0.12), Prices: ngn(Dollars(0.12)), Halt: BlockNew, Group: "lookups"},
		},
		Bands: []Band{
			{Key: "o-free", Amount: 0, Hidden: true, Included: map[string]int64{"pipeline-minute": Units(500), "storage": Units(5)}},
			{Key: "o-10", Amount: Dollars(10), Prices: map[string]int64{"NGN": Dollars(14_000)}},
			{Key: "o-25", Amount: Dollars(25), Prices: ngn(Dollars(25))},
			{Key: "o-50", Amount: Dollars(50), Prices: ngn(Dollars(50))},
			{Key: "o-100", Amount: Dollars(100), Prices: ngn(Dollars(100))},
			{Key: "o-250", Amount: Dollars(250), Prices: ngn(Dollars(250))},
			{Key: "o-custom", Custom: true},
		},
	}
}

var dec1 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func mustOpen(t *testing.T, cat *Catalog, band string, policy Policy, trial bool, now time.Time) *Account {
	t.Helper()
	b, ok := cat.Band(band)
	if !ok {
		t.Fatalf("no band %s", band)
	}
	a, err := Open(cat, "ws1", b, "", policy, trial, now)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func item(t *testing.T, cat *Catalog, sku string) Item {
	t.Helper()
	it, ok := cat.Item(sku, dec1)
	if !ok {
		t.Fatalf("no item %s", sku)
	}
	return it
}

func types(evs []Event) []string {
	var out []string
	for _, e := range evs {
		s := e.Type
		if r, ok := e.Data["reason"]; ok {
			s += ":" + r.(string)
		}
		out = append(out, s)
	}
	return out
}

func has(evs []Event, typ string) bool {
	for _, e := range evs {
		if e.Type == typ {
			return true
		}
	}
	return false
}

func near(t *testing.T, what string, got int64, want float64) {
	t.Helper()
	if d := math.Abs(float64(got)/float64(Micro) - want); d > 0.01 {
		t.Errorf("%s = $%.4f, want $%.2f", what, float64(got)/float64(Micro), want)
	}
}

func TestMoney(t *testing.T) {
	if got := Cost(Dollars(0.20), Units(2.5)); got != Dollars(0.5) {
		t.Errorf("Cost = %d", got)
	}
	if got := mulDiv(math.MaxInt64/2, 4, 4); got != math.MaxInt64/2 {
		t.Errorf("mulDiv lost precision: %d", got)
	}
	if got := mulDiv(math.MaxInt64, 4, 2); got != math.MaxInt64 {
		t.Errorf("mulDiv overflow not clamped: %d", got)
	}
	mid := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) // half of December left
	near(t, "Prorate", Prorate(Dollars(25), mid), 12.50)
	near(t, "Prorate at start", Prorate(Dollars(25), dec1), 25)
	if Period(mid) != "2026-12" || !PeriodStartOf("2026-12").Equal(dec1) {
		t.Error("period round trip")
	}
	// §3.1: db-s-1 loaded $18.85 at a 10% fee and 35% margin is $34.27; break-even $20.94.
	near(t, "PriceFor", PriceFor(Dollars(18.85), 1000, 3500), 34.27)
	near(t, "BreakEven", Item{Cost: Dollars(18.85), FeeBP: 1000}.BreakEven(), 20.94)
}

func TestCatalogValidate(t *testing.T) {
	cat := origine()
	if err := cat.Validate(); err != nil {
		t.Fatalf("Origine's catalogue: %v", err)
	}
	bad := origine()
	bad.Items = append(bad.Items,
		Item{SKU: "db-s-1-old", Kind: Hourly, Halt: Pause, Price: Dollars(15) / 730, Cost: Dollars(18.85) / 730, FeeBP: 1000},
		Item{SKU: "s-0", Kind: Hourly, Halt: Pause, Price: 1, From: dec1},
		Item{SKU: "x", Kind: "weekly", Halt: Pause},
	)
	bad.Bands = append(bad.Bands, Band{Key: "o-10", Included: map[string]int64{"nope": 1}})
	err := bad.Validate()
	for _, want := range []string{"below break-even", "two versions overlap", "unknown kind", "repeated", "unknown item nope"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate should report %q; got %v", want, err)
		}
	}
	lossLeader := origine()
	lossLeader.Items = append(lossLeader.Items, Item{SKU: "promo", Kind: Counted, Halt: BlockNew, Price: 1, Prices: map[string]int64{"NGN": 1400}, Cost: 100, AllowLoss: true})
	if err := lossLeader.Validate(); err != nil {
		t.Errorf("AllowLoss: %v", err)
	}
}

func TestLadderAndBandFor(t *testing.T) {
	cat := origine()
	var keys []string
	for _, b := range cat.Ladder(BandBudget) {
		keys = append(keys, b.Key)
	}
	if got := strings.Join(keys, ","); got != "o-10,o-25,o-50,o-100,o-250" {
		t.Errorf("ladder = %s (free is hidden, custom is not offered)", got)
	}
	if b, _ := cat.BandFor(BandBudget, "", Dollars(34)); b.Key != "o-50" {
		t.Errorf("BandFor($34) = %s", b.Key)
	}
	if _, ok := cat.BandFor(BandBudget, "", Dollars(1000)); ok {
		t.Error("nothing on the ladder covers $1,000")
	}
}

// BG-34: the $25 band runs a db-xs and an s-0 all month without halting.
func TestTwentyFiveCoversAppAndDatabase(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-25", PolicyHalt, false, dec1)
	for _, e := range []struct{ id, sku string }{{"db1", "db-xs"}, {"app1", "s-0"}} {
		d := a.Check(cat, item(t, cat, e.sku), Micro, dec1)
		if !d.Allow || d.Warn {
			t.Fatalf("%s on $25: %+v", e.sku, d)
		}
		if _, err := a.Start(cat, e.id, item(t, cat, e.sku), Micro, dec1); err != nil {
			t.Fatal(err)
		}
	}
	inv := a.Close(cat)
	// 744 hours in December at the 730-hour rate: (17 + 4) × 744/730 = $21.40
	near(t, "December", inv.Spent, 21.40)
	if a.Halted || inv.Due != 0 {
		t.Errorf("halted=%v due=%d", a.Halted, inv.Due)
	}
}

// BG-10: a db-s-1 on the $10 band warns with the hours left and suggests the $50 band.
func TestCheckWarnsAndSuggests(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-10", PolicyHalt, false, dec1)
	d := a.Check(cat, item(t, cat, "db-s-1"), Micro, dec1)
	if !d.Allow || !d.Warn || d.Suggest != "o-50" {
		t.Fatalf("decision = %+v", d)
	}
	if want := 10.0 / (34.0 / 730); math.Abs(d.HoursLeft-want) > 0.5 {
		t.Errorf("hours left = %.1f, want about %.0f", d.HoursLeft, want)
	}
}

func TestThresholdsAndHalt(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-10", PolicyHalt, false, dec1)
	mins := item(t, cat, "pipeline-minute")
	at := dec1.Add(30 * day)                      // the month's last day: no forecast alert on the way
	ev, _ := a.Record(cat, mins, Units(1500), at) // $9: 90%
	if got := strings.Join(types(ev), " "); got != EvThreshold {
		t.Fatalf("at 90%%: %s", got)
	}
	ev, _ = a.Record(cat, mins, Units(1), at) // $9.006: nothing new
	if len(ev) != 0 {
		t.Fatalf("repeated alert: %v", types(ev))
	}
	ev, _ = a.Record(cat, mins, Units(180), at) // $10.086: 100%, halt, $0.086 absorbed (under 2%)
	if got := strings.Join(types(ev), " "); got != EvThreshold+" "+EvHalted+":"+ReasonBudget {
		t.Fatalf("at 100%%: %s", got)
	}
	if a.Overage() != 0 || a.Absorbed == 0 {
		t.Errorf("overage %d absorbed %d", a.Overage(), a.Absorbed)
	}
	if d := a.Check(cat, mins, Micro, at); d.Allow || d.Reason != "halted" {
		t.Errorf("halted budget allowed new use: %+v", d)
	}
	if d := a.Check(cat, item(t, cat, "storage"), Units(1), at); !d.Allow {
		t.Error("keep items are never refused")
	}
	// late usage past the absorbed 2% is billed
	a.Record(cat, mins, Units(100), at)
	if inv := a.Close(cat); inv.Due <= 0 || inv.Absorbed != Dollars(0.2) {
		t.Errorf("invoice %+v", inv)
	}
}

// BG-9, BG-31: continue charges overage each 25% of the band and halts at 2× the band.
func TestContinueStepsAndCap(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-100", PolicyContinue, false, dec1)
	mins := item(t, cat, "pipeline-minute")
	at := dec1.Add(25 * day)
	ev, _ := a.Record(cat, mins, Units(100.0/0.006), at) // $100
	if has(ev, EvHalted) || has(ev, EvOverageStep) {
		t.Fatalf("at 100%% with continue: %v", types(ev))
	}
	ev, _ = a.Record(cat, mins, Units(60.0/0.006), at) // +$60 overage: steps at $25 and $50
	steps := 0
	for _, e := range ev {
		if e.Type == EvOverageStep {
			steps++
			if e.Data["amount"] != Dollars(25) {
				t.Errorf("step amount %v", e.Data["amount"])
			}
		}
	}
	if steps != 2 || a.Halted {
		t.Fatalf("steps %d halted %v: %v", steps, a.Halted, types(ev))
	}
	ev, _ = a.Record(cat, mins, Units(150.0/0.006), at) // overage $210: past the $200 cap
	if !has(ev, EvHalted) || a.HaltReason != ReasonOverageCap || a.StepsCharged != 8 {
		t.Fatalf("cap: %v steps %d", types(ev), a.StepsCharged)
	}
	inv := a.Close(cat)
	near(t, "overage billed", inv.Overage, 200)
	near(t, "overage due at close", inv.Due, 0)
}

// BG-30: a trial's budget is capped at $12.50 and its lookups at $2.
func TestTrialCaps(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-100", PolicyContinue, true, dec1)
	near(t, "trial budget", a.Amount, 12.50)
	look := item(t, cat, "lookup")
	ev, _ := a.Record(cat, look, Units(17), dec1.Add(day)) // $2.04
	if !has(ev, EvHalted) || !a.GroupHalted["lookups"] || a.Halted {
		t.Fatalf("group cap: %v", types(ev))
	}
	if d := a.Check(cat, look, Micro, dec1.Add(day)); d.Allow || d.Reason != "group" {
		t.Errorf("lookups after the cap: %+v", d)
	}
	if d := a.Check(cat, item(t, cat, "pipeline-minute"), Micro, dec1.Add(day)); !d.Allow {
		t.Errorf("other items still run: %+v", d)
	}
	// a trial never continues past 100%, whatever the policy says
	ev, _ = a.Record(cat, item(t, cat, "pipeline-minute"), Units(11.0/0.006), dec1.Add(day))
	if !a.Halted || has(ev, EvOverageStep) {
		t.Errorf("trial past 100%%: %v", types(ev))
	}
}

func TestFreeBandIncludedThenHalts(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-free", PolicyContinue, false, dec1)
	mins := item(t, cat, "pipeline-minute")
	if ev, _ := a.Record(cat, mins, Units(500), dec1.Add(day)); len(ev) != 0 || a.Spent() != 0 {
		t.Fatalf("included minutes charged: %v spent %d", types(ev), a.Spent())
	}
	if ev, _ := a.Record(cat, mins, Units(1), dec1.Add(day)); !has(ev, EvHalted) {
		t.Errorf("past a free band's allowance: %v", types(ev))
	}
}

func TestMinBand(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-100", PolicyHalt, false, dec1)
	d := a.Check(cat, item(t, cat, "support-pack"), Micro, dec1)
	if d.Allow || d.Reason != "min_band" || d.Suggest != "o-250" {
		t.Errorf("Support pack on $100: %+v", d)
	}
}

func TestReserveSeatsAndStorage(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-50", PolicyHalt, false, dec1)
	a.Reserve(cat, item(t, cat, "seat"), Units(3), dec1)
	a.Reserve(cat, item(t, cat, "storage"), Units(40), dec1)
	near(t, "reserved", a.Reserved, 36+8)
	mid := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	a.Reserve(cat, item(t, cat, "seat"), Units(1), mid) // a seat added halfway: half a month
	near(t, "reserved after a seat", a.Reserved, 50)
	if _, err := a.Reserve(cat, item(t, cat, "pipeline-minute"), Micro, dec1); err == nil {
		t.Error("counted items are not reserved")
	}
}

func TestForecastAlert(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-25", PolicyHalt, false, dec1)
	ev, _ := a.Record(cat, item(t, cat, "pipeline-minute"), Units(1000), dec1.Add(2*day)) // $6 in 2 days
	if !has(ev, EvForecast) {
		t.Errorf("$6 in two days forecasts past $25: %v", types(ev))
	}
}

// BG-13: an upgrade charges the rest of the month's difference, raises the budget and resumes.
func TestUpgradeResumes(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-10", PolicyHalt, false, dec1)
	mid := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	a.Record(cat, item(t, cat, "pipeline-minute"), Units(1700), mid) // $10.20: halted
	if !a.Halted {
		t.Fatal("not halted")
	}
	charge, ev, err := a.Upgrade(cat, mustBand(t, cat, "o-50"), mid)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "upgrade charge", charge, 20) // ($50 − $10) × half a month
	near(t, "budget", a.Amount, 30)
	if !has(ev, EvResumed) || a.Halted || a.Absorbed != 0 {
		t.Errorf("after upgrade: %v halted %v", types(ev), a.Halted)
	}
	if _, _, err := a.Upgrade(cat, mustBand(t, cat, "o-25"), mid); err == nil {
		t.Error("a downgrade must wait for renewal")
	}
}

func mustBand(t *testing.T, cat *Catalog, key string) Band {
	t.Helper()
	b, ok := cat.Band(key)
	if !ok {
		t.Fatalf("no band %s", key)
	}
	return b
}

// BG-12: renewal starts over (unused budget lost), carries running items, resumes a halt.
func TestRenew(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-10", PolicyHalt, false, dec1)
	a.Start(cat, "db1", item(t, cat, "db-s-1"), Micro, dec1)
	a.Accrue(cat, dec1.Add(20*day))
	if !a.Halted {
		t.Fatal("db-s-1 should use up $10 within 20 days")
	}
	jan1 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	next, ev, err := a.Renew(cat, mustBand(t, cat, "o-50"), jan1)
	if err != nil {
		t.Fatal(err)
	}
	if next.Period != "2027-01" || next.Spent() != 0 || next.Halted || !has(ev, EvResumed) {
		t.Errorf("renewed: %+v %v", next, types(ev))
	}
	if r := next.Running["db1"]; !r.Since.Equal(jan1) {
		t.Errorf("running item carried from %v", r.Since)
	}
}

// Held items are reserved again at renewal, in full, less what was released.
func TestHeldAtRenewal(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-50", PolicyHalt, false, dec1)
	a.Reserve(cat, item(t, cat, "seat"), Units(3), dec1)
	a.Reserve(cat, item(t, cat, "storage"), Units(10), dec1)
	a.Release("seat", Units(1))
	jan1 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	next, _, err := a.Renew(cat, mustBand(t, cat, "o-50"), jan1)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "January reserved", next.Reserved, 24+2)
	if next.Held["seat"] != Units(2) || next.Held["storage"] != Units(10) {
		t.Errorf("held %v", next.Held)
	}
}

// BG-11: a card mid-month gives the band prorated, without the trial's spending, and keeps
// what runs and what is held.
func TestConvertTrial(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-50", PolicyContinue, true, dec1)
	a.Reserve(cat, item(t, cat, "seat"), Units(1), dec1)
	a.Start(cat, "db1", item(t, cat, "db-xs"), Micro, dec1)
	a.Record(cat, item(t, cat, "pipeline-minute"), Units(2000), dec1.Add(day)) // $12: the trial halts
	if !a.Halted {
		t.Fatal("trial should be halted")
	}
	mid := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	next, ev, err := a.Convert(cat, mustBand(t, cat, "o-50"), mid)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "converted budget", next.Amount, 25)
	near(t, "seat for half a month", next.Reserved, 6)
	if next.Trial || next.Halted || next.Used != 0 || !has(ev, EvResumed) {
		t.Errorf("converted: %+v %v", next, types(ev))
	}
	if r := next.Running["db1"]; !r.Since.Equal(mid) {
		t.Errorf("db carried from %v", r.Since)
	}
}

func TestCurrency(t *testing.T) {
	cat := origine()
	a, err := Open(cat, "ws1", mustBand(t, cat, "o-10"), "NGN", PolicyHalt, false, dec1)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "NGN band", a.Amount, 14_000)
	if _, err := a.Start(cat, "db1", item(t, cat, "db-s-1"), Micro, dec1); err != nil {
		t.Errorf("db-s-1 has an NGN price: %v", err)
	}
	// A catalogue that skipped Validate can still have a gap: it refuses, never charges 0.
	for i := range cat.Items {
		if cat.Items[i].SKU == "pipeline-minute" {
			cat.Items[i].Prices = nil
		}
	}
	for i := range cat.Bands {
		if cat.Bands[i].Key == "o-25" {
			cat.Bands[i].Prices = nil
		}
	}
	if err := cat.Validate(); err == nil || !strings.Contains(err.Error(), "pipeline-minute: no NGN price") || !strings.Contains(err.Error(), "band o-25: no NGN price") {
		t.Errorf("Validate missed the gaps: %v", err)
	}
	if _, err := a.Record(cat, item(t, cat, "pipeline-minute"), Micro, dec1); !errors.Is(err, ErrNoPrice) {
		t.Errorf("no NGN price set by hand: %v", err)
	}
	if _, err := Open(cat, "ws1", mustBand(t, cat, "o-25"), "NGN", PolicyHalt, false, dec1); !errors.Is(err, ErrNoPrice) {
		t.Errorf("band without an NGN price: %v", err)
	}
}

// BG-30: a trial moved to a bigger band gets the lower of the new band and the cap, and a trial
// halted at the old budget runs again.
func TestTrialUpgrade(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-10", PolicyHalt, true, dec1)
	near(t, "trial budget", a.Amount, 10)
	if ev, _ := a.Record(cat, item(t, cat, "pipeline-minute"), Units(10.0/0.006), dec1.Add(day)); !has(ev, EvHalted) {
		t.Fatalf("$10 spent: %v", types(ev))
	}
	band, _ := cat.Band("o-25")
	ev := a.TrialUpgrade(cat, band, band.Amount, dec1.Add(2*day))
	near(t, "trial budget after the upgrade", a.Amount, 12.50)
	if a.BandKey != "o-25" || a.BandAmount != band.Amount {
		t.Errorf("band: %s %d", a.BandKey, a.BandAmount)
	}
	if a.Halted || !has(ev, EvResumed) {
		t.Errorf("not resumed: halted %v, %v", a.Halted, types(ev))
	}
}
