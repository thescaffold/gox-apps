package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/migrations"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Needs CAPITAL_TEST_DB_URL (a scratch Postgres database; the budget tables are made and
// emptied on it), like capital's other integration tests.

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }

var dec1 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

func catalogs() []*budget.Catalog {
	hourly := func(m float64) int64 { return budget.Dollars(m) / 730 }
	origine := &budget.Catalog{
		Product: "origine", Currency: "USD", TrialCap: budget.Dollars(12.50),
		Items: []budget.Item{
			{SKU: "db-xs", Kind: budget.Hourly, Unit: "instance hour", Price: hourly(17), Halt: budget.Pause},
			{SKU: "minute", Kind: budget.Counted, Unit: "minute", Price: budget.Dollars(0.006), Halt: budget.BlockNew},
			{SKU: "seat", Kind: budget.SeatDay, Unit: "seat", Price: budget.Dollars(12), Halt: budget.Keep, Reserve: true},
			{SKU: "support-pack", Kind: budget.FlatMonthly, Unit: "workspace", Price: budget.Dollars(20), Halt: budget.Keep, Reserve: true, MinBand: budget.Dollars(50)},
		},
		Bands: []budget.Band{
			{Key: "o-free", Hidden: true, Included: map[string]int64{"minute": budget.Units(500)}},
			{Key: "o-25", Amount: budget.Dollars(25)},
			{Key: "o-50", Amount: budget.Dollars(50)},
			{Key: "o-any", Composable: true, Amount: budget.Dollars(5), Step: budget.Dollars(1), Max: budget.Dollars(1000)},
		},
	}
	envelope := &budget.Catalog{
		Product: "envelope", Currency: "USD", TrialCap: budget.Dollars(5),
		Items: []budget.Item{
			{SKU: "storage", Kind: budget.GBMonth, Unit: "GB-month", Price: budget.Dollars(0.075), Halt: budget.Keep, Reserve: true},
			{SKU: "credit", Kind: budget.Counted, Unit: "credit", Budget: "assistant", Price: budget.Dollars(0.033), Halt: budget.BlockNew},
		},
		Bands: []budget.Band{
			{Key: "p-5", Amount: budget.Dollars(5)},
			{Key: "a-5", Budget: "assistant", Amount: budget.Dollars(5)},
			{Key: "a-10", Budget: "assistant", Amount: budget.Dollars(10)},
			{Key: "a-any", Budget: "assistant", Composable: true, Amount: budget.Dollars(5), Step: budget.Dollars(1), Max: budget.Dollars(1000)},
		},
	}
	ngn := func(v float64) map[string]int64 { return map[string]int64{"NGN": budget.Dollars(v)} }
	// two currencies, with composable bands for the main budget and an add-on
	naira := &budget.Catalog{
		Product: "naira", Currency: "USD", TrialCap: budget.Dollars(5), TrialCapPrices: ngn(7000),
		Items: []budget.Item{
			{SKU: "minute", Kind: budget.Counted, Unit: "minute", Price: budget.Dollars(0.01), Prices: ngn(14), Halt: budget.BlockNew},
			{SKU: "credit", Kind: budget.Counted, Unit: "credit", Budget: "assistant", Price: budget.Dollars(0.033), Prices: ngn(46), Halt: budget.BlockNew},
		},
		Bands: []budget.Band{
			{Key: "n-free", Hidden: true, Included: map[string]int64{"minute": budget.Units(50)}},
			{Key: "n-any", Composable: true, Amount: budget.Dollars(5), Prices: ngn(7000), Step: budget.Dollars(1), StepPrices: ngn(1000), Max: budget.Dollars(1000), MaxPrices: ngn(1_000_000)},
			{Key: "na-any", Budget: "assistant", Composable: true, Amount: budget.Dollars(5), Prices: ngn(7000), Step: budget.Dollars(1), StepPrices: ngn(1000), Max: budget.Dollars(1000), MaxPrices: ngn(1_000_000)},
		},
	}
	return []*budget.Catalog{origine, envelope, naira}
}

func fixture(t *testing.T) (*Engine, *clock) {
	t.Helper()
	dsn := os.Getenv("CAPITAL_TEST_DB_URL")
	if dsn == "" {
		t.Skip("CAPITAL_TEST_DB_URL not set; skipping integration test")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(8)
	t.Cleanup(func() { _ = sqlDB.Close() })
	q := (&sql.Query{}).With(&sql.Db{DB: db})
	if err := (&migrations.CreateCapitalBudgets{}).Run(q); err != nil {
		t.Fatal(err)
	}
	if err := (&migrations.AddCapitalBudgetCharges{}).Run(q); err != nil { // MoveToFree voids charges
		t.Fatal(err)
	}
	for _, tbl := range []string{"Subscriptions", "Accounts", "Ledger", "Invoices", "Events", "Charges"} {
		if err := db.Exec(fmt.Sprintf(`TRUNCATE "CapitalBudget%s"`, tbl)).Error; err != nil {
			t.Fatal(err)
		}
	}
	c := &clock{t: dec1}
	e, err := New(db, catalogs()...)
	if err != nil {
		t.Fatal(err)
	}
	return e.WithClock(c.now), c
}

var ctx = context.Background()

// events returns the stored events of typ, and marks every stored event published.
func events(t *testing.T, e *Engine, typ string) []map[string]any {
	t.Helper()
	rows, err := e.Unpublished(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	var ids []int64
	for _, r := range rows {
		ids = append(ids, r.ID)
		if r.Type == typ {
			var m map[string]any
			_ = json.Unmarshal(r.Payload, &m)
			out = append(out, m)
		}
	}
	if err := e.MarkPublished(ctx, ids...); err != nil {
		t.Fatal(err)
	}
	return out
}

// allEvents returns every stored event by type, and marks them published.
func allEvents(t *testing.T, e *Engine) map[string][]map[string]any {
	t.Helper()
	rows, err := e.Unpublished(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]map[string]any{}
	var ids []int64
	for _, r := range rows {
		ids = append(ids, r.ID)
		var m map[string]any
		_ = json.Unmarshal(r.Payload, &m)
		out[r.Type] = append(out[r.Type], m)
	}
	if err := e.MarkPublished(ctx, ids...); err != nil {
		t.Fatal(err)
	}
	return out
}

func spent(t *testing.T, e *Engine, ws, product, budgetName string) int64 {
	t.Helper()
	s, err := e.Get(ctx, ws, product)
	if err != nil {
		t.Fatal(err)
	}
	if a := s.Accounts[budgetName]; a != nil {
		return a.Spent()
	}
	return -1
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSubscribeAndIdempotentRecord(t *testing.T) {
	e, _ := fixture(t)
	sub, err := e.Subscribe(ctx, "ws1", "origine", "o-25", Options{})
	must(t, err)
	if sub.State != budget.StateTrial {
		t.Fatalf("state %s", sub.State)
	}
	if _, err := e.Subscribe(ctx, "ws1", "origine", "o-25", Options{}); !errors.Is(err, ErrExists) {
		t.Errorf("second subscribe: %v", err)
	}
	must(t, e.Record(ctx, "ws1", "origine", "minute", budget.Units(100), "job-1"))
	must(t, e.Record(ctx, "ws1", "origine", "minute", budget.Units(100), "job-1")) // a retry
	if got := spent(t, e, "ws1", "origine", ""); got != budget.Dollars(0.6) {
		t.Errorf("spent %d after a repeated key", got)
	}
}

// Writers at the same moment add up exactly: the subscription row is locked.
func TestConcurrentRecords(t *testing.T) {
	e, _ := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "origine", "o-25", Options{})
	must(t, err)
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- e.Record(ctx, "ws1", "origine", "minute", budget.Units(10), fmt.Sprintf("k%d", i))
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
	if got := spent(t, e, "ws1", "origine", ""); got != budget.Dollars(1.2) {
		t.Errorf("spent %d, want $1.20", got)
	}
}

func TestHiddenBand(t *testing.T) {
	e, _ := fixture(t)
	if _, err := e.Subscribe(ctx, "ws1", "origine", "o-free", Options{}); !errors.Is(err, ErrNotOffered) {
		t.Errorf("hidden band offered: %v", err)
	}
	sub, err := e.Subscribe(ctx, "ws1", "origine", "o-free", Options{AllowHidden: true})
	must(t, err)
	if sub.State != budget.StateActive {
		t.Errorf("free band: %s", sub.State)
	}
}

// BG-11, BG-12: a card mid-month charges the rest of the month; the 1st closes December and
// charges January.
func TestConversionAndRenewal(t *testing.T) {
	e, c := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "origine", "o-25", Options{})
	must(t, err)
	must(t, e.Reserve(ctx, "ws1", "origine", "seat", budget.Units(1), "seat-1"))
	events(t, e, "")
	c.set(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	must(t, e.AddCard(ctx, "ws1", "origine"))
	ch := events(t, e, budget.EvChargeDue)
	if len(ch) != 1 || ch[0]["reason"] != budget.ChargeConversion || ch[0]["amount"].(float64) != float64(budget.Dollars(12.5)) {
		t.Fatalf("conversion charge: %v", ch)
	}
	c.set(time.Date(2027, 1, 1, 1, 0, 0, 0, time.UTC))
	must(t, e.Tick(ctx))
	all := allEvents(t, e)
	if inv := all[budget.EvInvoice]; len(inv) != 1 {
		t.Errorf("December's invoice: %v", inv)
	}
	if ch := all[budget.EvChargeDue]; len(ch) != 1 || ch[0]["reason"] != budget.ChargeRenewal {
		t.Errorf("renewal charge: %v", ch)
	}
	s, err := e.Get(ctx, "ws1", "origine")
	must(t, err)
	a := s.Accounts[""]
	if a.Period != "2027-01" || a.Amount != budget.Dollars(25) || a.Reserved != budget.Dollars(12) {
		t.Errorf("January: %+v", a)
	}
}

// BG-11, BG-18: no card by day 14 halts; day 28 deletes.
func TestTrialEndsAndDeletes(t *testing.T) {
	e, c := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "origine", "o-25", Options{})
	must(t, err)
	c.set(dec1.Add(11 * day))
	must(t, e.Tick(ctx))
	if r := events(t, e, budget.EvTrialReminder); len(r) != 1 {
		t.Errorf("day 11 reminder: %v", r)
	}
	c.set(dec1.Add(14 * day))
	must(t, e.Tick(ctx))
	if h := events(t, e, budget.EvSubscriptionHalted); len(h) != 1 {
		t.Errorf("halt: %v", h)
	}
	d, err := e.Check(ctx, "ws1", "origine", "minute", budget.Micro)
	must(t, err)
	if d.Allow || d.Reason != "account_halted" {
		t.Errorf("check while halted: %+v", d)
	}
	c.set(dec1.Add(28 * day))
	must(t, e.Tick(ctx))
	if d := events(t, e, budget.EvDeleted); len(d) != 1 {
		t.Errorf("deleted: %v", d)
	}
	if err := e.Record(ctx, "ws1", "origine", "minute", budget.Micro, ""); !errors.Is(err, ErrDeleted) {
		t.Errorf("record after deletion: %v", err)
	}
}

// BG-17: a failed renewal gets 7 days of grace, then halts; paying resumes.
func TestFailedRenewal(t *testing.T) {
	e, c := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "origine", "o-25", Options{})
	must(t, err)
	must(t, e.AddCard(ctx, "ws1", "origine"))
	c.set(time.Date(2027, 1, 1, 0, 30, 0, 0, time.UTC))
	must(t, e.Tick(ctx))
	must(t, e.RenewalFailed(ctx, "ws1", "origine"))
	c.set(time.Date(2027, 1, 8, 1, 0, 0, 0, time.UTC))
	must(t, e.Tick(ctx))
	s, err := e.Get(ctx, "ws1", "origine")
	must(t, err)
	if s.Subscription.State != budget.StateHalted || s.Subscription.Cause != budget.CausePaymentFailed {
		t.Fatalf("after grace: %+v", s.Subscription)
	}
	must(t, e.Paid(ctx, "ws1", "origine"))
	s, _ = e.Get(ctx, "ws1", "origine")
	if s.Subscription.State != budget.StateActive {
		t.Errorf("after paying: %s", s.Subscription.State)
	}
}

// BG-28, BG-36: the Assistant is off until turned on, needs a card, and has its own budget.
func TestAssistantAddon(t *testing.T) {
	e, _ := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "envelope", "p-5", Options{})
	must(t, err)
	d, err := e.Check(ctx, "ws1", "envelope", "credit", budget.Micro)
	must(t, err)
	if d.Allow || d.Reason != "addon_off" {
		t.Errorf("credit before opting in: %+v", d)
	}
	if err := e.AddonOn(ctx, "ws1", "envelope", "a-5"); !errors.Is(err, ErrCardRequired) {
		t.Errorf("add-on without a card: %v", err)
	}
	must(t, e.AddCard(ctx, "ws1", "envelope"))
	events(t, e, "")
	must(t, e.AddonOn(ctx, "ws1", "envelope", "a-5"))
	if ch := events(t, e, budget.EvChargeDue); len(ch) != 1 || ch[0]["reason"] != budget.ChargeAddon {
		t.Errorf("add-on charge: %v", ch)
	}
	must(t, e.Record(ctx, "ws1", "envelope", "credit", budget.Units(200), "q1")) // $6.60 > $5
	d, _ = e.Check(ctx, "ws1", "envelope", "credit", budget.Micro)
	if d.Allow || d.Reason != "halted" {
		t.Errorf("credits past the add-on's budget: %+v", d)
	}
	d, _ = e.Check(ctx, "ws1", "envelope", "storage", budget.Units(1))
	if !d.Allow {
		t.Errorf("the band is untouched by the add-on: %+v", d)
	}
	if got := spent(t, e, "ws1", "envelope", ""); got != 0 {
		t.Errorf("the band paid for credits: %d", got)
	}
}

// A composed add-on budget (Envelope §32): turned on at any amount, raised now with a charge,
// lowered from the next month, renewed at its amount, and only in the account's currency.
func TestComposedAddon(t *testing.T) {
	e, c := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "envelope", "p-5", Options{})
	must(t, err)
	must(t, e.AddCard(ctx, "ws1", "envelope"))
	events(t, e, "")
	assistant := func() *budget.Account {
		t.Helper()
		s, err := e.Get(ctx, "ws1", "envelope")
		must(t, err)
		return s.Accounts["assistant"]
	}

	if err := e.AddonOn(ctx, "ws1", "envelope", "a-any:USD:4"); !errors.Is(err, ErrUnknownBand) {
		t.Errorf("below the least: %v", err)
	}
	must(t, e.AddonOn(ctx, "ws1", "envelope", "a-any:USD:5"))
	if ch := events(t, e, budget.EvChargeDue); len(ch) != 1 || ch[0]["reason"] != budget.ChargeAddon {
		t.Errorf("add-on charge: %v", ch)
	}
	if a := assistant(); a == nil || a.BandKey != "a-any:USD:5" || a.BandAmount != budget.Dollars(5) {
		t.Fatalf("add-on on: %+v", a)
	}

	c.set(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	must(t, e.AddonOn(ctx, "ws1", "envelope", "a-any:USD:12")) // raised: at once, with a charge
	if ch := events(t, e, budget.EvChargeDue); len(ch) != 1 || ch[0]["reason"] != budget.ChargeAddon {
		t.Errorf("raise charge: %v", ch)
	}
	if a := assistant(); a.BandKey != "a-any:USD:12" || a.BandAmount != budget.Dollars(12) {
		t.Errorf("raised: %s %d", a.BandKey, a.BandAmount)
	}
	must(t, e.AddonOn(ctx, "ws1", "envelope", "a-any:USD:6")) // lowered: from the next month
	if ch := events(t, e, budget.EvChargeDue); len(ch) != 0 {
		t.Errorf("a lower add-on charged: %v", ch)
	}
	if a := assistant(); a.BandKey != "a-any:USD:12" {
		t.Errorf("lowered at once: %s", a.BandKey)
	}

	c.set(time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC))
	if a := assistant(); a == nil || a.BandKey != "a-any:USD:6" || a.Amount != budget.Dollars(6) {
		t.Errorf("January's add-on: %+v", a)
	}
	must(t, e.Record(ctx, "ws1", "envelope", "credit", budget.Units(100), "q1")) // $3.30 of $6
	d, _ := e.Check(ctx, "ws1", "envelope", "credit", budget.Micro)
	if !d.Allow {
		t.Errorf("credits within the add-on: %+v", d)
	}
	if got := spent(t, e, "ws1", "envelope", ""); got != 0 {
		t.Errorf("the band paid for credits: %d", got)
	}

	must(t, e.AddonOff(ctx, "ws1", "envelope", "assistant"))
	c.set(time.Date(2027, 2, 1, 0, 10, 0, 0, time.UTC))
	if a := assistant(); a != nil && a.Period == "2027-02" {
		t.Errorf("February's add-on after it was turned off: %+v", a)
	}
}

// A composed budget is in one currency: another than the account's is refused, on subscribe,
// a change and an add-on.
func TestComposedCurrency(t *testing.T) {
	e, _ := fixture(t)
	if _, err := e.Subscribe(ctx, "ws1", "naira", "na-any:USD:5", Options{}); !errors.Is(err, ErrUnknownBand) {
		t.Errorf("an add-on band as the main one: %v", err)
	}
	if _, err := e.Subscribe(ctx, "ws1", "naira", "n-any:USD:16", Options{Currency: "NGN"}); !errors.Is(err, ErrCurrency) {
		t.Errorf("a dollar budget on a naira account: %v", err)
	}
	if _, err := e.Subscribe(ctx, "ws1", "naira", "n-any:NGN:16000", Options{}); !errors.Is(err, ErrCurrency) {
		t.Errorf("a naira budget on a dollar account: %v", err)
	}
	_, err := e.Subscribe(ctx, "ws1", "naira", "n-any:NGN:16000", Options{Currency: "NGN"})
	must(t, err)
	must(t, e.AddCard(ctx, "ws1", "naira"))
	if err := e.Upgrade(ctx, "ws1", "naira", "n-any:USD:20"); !errors.Is(err, ErrCurrency) {
		t.Errorf("a dollar raise on a naira account: %v", err)
	}
	if err := e.Downgrade(ctx, "ws1", "naira", "n-any:USD:5"); !errors.Is(err, ErrCurrency) {
		t.Errorf("a dollar lowering on a naira account: %v", err)
	}
	must(t, e.Upgrade(ctx, "ws1", "naira", "n-any:NGN:20000"))
	if err := e.AddonOn(ctx, "ws1", "naira", "na-any:USD:5"); !errors.Is(err, ErrCurrency) {
		t.Errorf("a dollar add-on on a naira account: %v", err)
	}
	must(t, e.AddonOn(ctx, "ws1", "naira", "na-any:NGN:7000"))
	s, err := e.Get(ctx, "ws1", "naira")
	must(t, err)
	if a := s.Accounts["assistant"]; a == nil || a.Currency != "NGN" || a.BandAmount != budget.Dollars(7000) {
		t.Errorf("the naira add-on: %+v", a)
	}
}

// BG-31: with continue, each 25% step of overage is charged as it is crossed.
func TestOverageCharges(t *testing.T) {
	e, c := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "origine", "o-25", Options{Policy: budget.PolicyContinue})
	must(t, err)
	must(t, e.AddCard(ctx, "ws1", "origine"))
	c.set(dec1.Add(30 * day))
	events(t, e, "")
	must(t, e.Record(ctx, "ws1", "origine", "minute", budget.Units(40.0/0.006), "big")) // $40: $15 over
	ch := events(t, e, budget.EvChargeDue)
	if len(ch) != 2 || ch[0]["reason"] != budget.ChargeOverage || ch[1]["key"] == ch[0]["key"] {
		t.Errorf("overage charges: %v", ch)
	}
}

func TestUpgradeAndDowngrade(t *testing.T) {
	e, c := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "origine", "o-25", Options{})
	must(t, err)
	must(t, e.AddCard(ctx, "ws1", "origine"))
	c.set(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	events(t, e, "")
	must(t, e.Upgrade(ctx, "ws1", "origine", "o-50"))
	if ch := events(t, e, budget.EvChargeDue); len(ch) != 1 || ch[0]["amount"].(float64) != float64(budget.Dollars(12.5)) {
		t.Errorf("upgrade charge: %v", ch)
	}
	must(t, e.Downgrade(ctx, "ws1", "origine", "o-25"))
	c.set(time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC))
	s, err := e.Get(ctx, "ws1", "origine")
	must(t, err)
	if a := s.Accounts[""]; a.BandKey != "o-25" || a.Amount != budget.Dollars(25) {
		t.Errorf("January after the downgrade: %s %d", a.BandKey, a.Amount)
	}
}

// BG-27: a pack turned on is reserved from now; off, it is released from the next month; a pack
// with a lowest band is refused below it.
func TestHold(t *testing.T) {
	e, _ := fixture(t)
	_, err := e.Subscribe(ctx, "ws-h", "origine", "o-25", Options{})
	must(t, err)
	held := func() map[string]int64 {
		s, err := e.Get(ctx, "ws-h", "origine")
		must(t, err)
		return s.Accounts[""].Held
	}
	err = e.Hold(ctx, "ws-h", "origine", "support-pack", budget.Units(1), "sp-1")
	if !errors.Is(err, budget.ErrInvalid) || !strings.Contains(err.Error(), "o-50") {
		t.Fatalf("support pack on o-25: %v", err)
	}
	if err := e.Hold(ctx, "ws-h", "origine", "minute", budget.Units(1), "m-1"); !errors.Is(err, budget.ErrInvalid) {
		t.Fatalf("a counted item held: %v", err)
	}
	must(t, e.Hold(ctx, "ws-h", "origine", "seat", budget.Units(3), "s-3"))
	if h := held(); h["seat"] != budget.Units(3) {
		t.Fatalf("held %v", h)
	}
	must(t, e.Hold(ctx, "ws-h", "origine", "seat", budget.Units(1), "s-1"))
	if h := held(); h["seat"] != budget.Units(1) {
		t.Fatalf("released to %v", h)
	}
	must(t, e.Upgrade(ctx, "ws-h", "origine", "o-50"))
	must(t, e.Hold(ctx, "ws-h", "origine", "support-pack", budget.Units(1), "sp-2"))
	must(t, e.Hold(ctx, "ws-h", "origine", "support-pack", 0, ""))
	if h := held(); h["support-pack"] != 0 {
		t.Fatalf("support pack off: %v", h)
	}
}

// Origine BUDGETS.md §4: a band must be at least a month of what is held. The summary gives each
// band's floor for the picker; a smaller band is refused, until less is held.
func TestBandFloor(t *testing.T) {
	e, _ := fixture(t)
	_, err := e.Subscribe(ctx, "ws-f", "origine", "o-50", Options{})
	must(t, err)
	must(t, e.AddCard(ctx, "ws-f", "origine"))
	must(t, e.Hold(ctx, "ws-f", "origine", "seat", budget.Units(3), "f-3"))
	s, err := e.Get(ctx, "ws-f", "origine")
	must(t, err)
	if s.Floors["o-25"] != budget.Dollars(36) || s.Floors["o-50"] != budget.Dollars(36) {
		t.Fatalf("floors %v", s.Floors)
	}
	if err := e.Downgrade(ctx, "ws-f", "origine", "o-25"); !errors.Is(err, ErrBandTooSmall) {
		t.Fatalf("o-25 under three $12 seats: %v", err)
	}
	must(t, e.Hold(ctx, "ws-f", "origine", "seat", budget.Units(2), "f-2"))
	must(t, e.Downgrade(ctx, "ws-f", "origine", "o-25"))
}

// A composed budget (Origine D-381) subscribes, upgrades, downgrades and renews like a band.
func TestComposedBudget(t *testing.T) {
	e, c := fixture(t)
	if _, err := e.Subscribe(ctx, "ws1", "origine", "o-any", Options{}); err == nil {
		t.Fatal("the bare composable band is not a budget")
	}
	if _, err := e.Subscribe(ctx, "ws1", "origine", "o-any:USD:4", Options{}); err == nil {
		t.Fatal("below the least")
	}
	_, err := e.Subscribe(ctx, "ws1", "origine", "o-any:USD:16", Options{})
	must(t, err)
	s, err := e.Get(ctx, "ws1", "origine")
	must(t, err)
	if a := s.Accounts[""]; a.BandAmount != budget.Dollars(16) || a.Amount != budget.Dollars(12.5) {
		t.Fatalf("trial: band %d, spendable %d", a.BandAmount, a.Amount)
	}
	must(t, e.AddCard(ctx, "ws1", "origine"))
	c.set(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	events(t, e, "")
	must(t, e.Upgrade(ctx, "ws1", "origine", "o-any:USD:47"))
	if ch := events(t, e, budget.EvChargeDue); len(ch) != 1 || ch[0]["amount"].(float64) != float64(budget.Dollars(15.5)) {
		t.Errorf("upgrade charge, half of $31: %v", ch)
	}
	if err := e.Downgrade(ctx, "ws1", "origine", "o-any:USD:50"); err == nil {
		t.Error("a downgrade must be smaller")
	}
	must(t, e.Downgrade(ctx, "ws1", "origine", "o-any:USD:20"))
	c.set(time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC))
	s, err = e.Get(ctx, "ws1", "origine")
	must(t, err)
	if a := s.Accounts[""]; a.BandKey != "o-any:USD:20" || a.Amount != budget.Dollars(20) {
		t.Errorf("January after the downgrade: %s %d", a.BandKey, a.Amount)
	}
}

// The seat limit (Origine D-382, Octopus BL-8): picked on subscribe, never below the members,
// paid for by the band; more seats start now, fewer at renewal; Change orders band and seats so
// both fit.
func TestSeatLimit(t *testing.T) {
	e, c := fixture(t)
	members := 2
	e.WithMembers(func(context.Context, string, string) (int, error) { return members, nil })
	if _, err := e.Subscribe(ctx, "ws1", "origine", "o-any:USD:30", Options{Seats: 3}); !errors.Is(err, ErrBandTooSmall) {
		t.Fatalf("3 seats at $12 are more than $30: %v", err)
	}
	if _, err := e.Subscribe(ctx, "ws1", "origine", "o-any:USD:30", Options{Seats: 1}); !errors.Is(err, ErrSeatsTooFew) {
		t.Fatalf("1 seat for 2 members: %v", err)
	}
	sub, err := e.Subscribe(ctx, "ws1", "origine", "o-any:USD:30", Options{Seats: 2})
	must(t, err)
	if sub.Seats != 2 {
		t.Fatalf("seats %d", sub.Seats)
	}
	if err := e.SetSeats(ctx, "ws1", "origine", 3); !errors.Is(err, ErrBandTooSmall) {
		t.Fatalf("a third seat needs a bigger budget: %v", err)
	}
	must(t, e.Change(ctx, "ws1", "origine", "o-any:USD:40", 3))
	s, err := e.Get(ctx, "ws1", "origine")
	must(t, err)
	if s.Subscription.Seats != 3 || s.Subscription.BandKey != "o-any:USD:40" {
		t.Fatalf("after the change: %d seats on %s", s.Subscription.Seats, s.Subscription.BandKey)
	}
	if err := e.Change(ctx, "ws1", "origine", "o-any:USD:20", 1); !errors.Is(err, ErrSeatsTooFew) {
		t.Fatalf("fewer seats than members: %v", err)
	}
	members = 1
	if err := e.Change(ctx, "ws1", "origine", "o-any:USD:20", 3); !errors.Is(err, ErrBandTooSmall) {
		t.Fatalf("$20 for 3 seats at $12: %v", err)
	}
	must(t, e.Change(ctx, "ws1", "origine", "o-any:USD:20", 1))
	s, err = e.Get(ctx, "ws1", "origine")
	must(t, err)
	if sb := s.Subscription; sb.Seats != 3 || sb.NextSeats != 1 || sb.NextBandKey != "o-any:USD:20" {
		t.Fatalf("fewer seats and a smaller budget wait for renewal: %+v", sb)
	}
	must(t, e.AddCard(ctx, "ws1", "origine"))
	c.set(time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC))
	s, err = e.Get(ctx, "ws1", "origine")
	must(t, err)
	if sb := s.Subscription; sb.Seats != 1 || sb.NextSeats != 0 || sb.BandKey != "o-any:USD:20" {
		t.Fatalf("January: %+v", sb)
	}
	if err := e.Change(ctx, "ws1", "origine", "", 2); !errors.Is(err, ErrBandTooSmall) {
		t.Fatalf("two $12 seats on $20: %v", err)
	}
	must(t, e.Change(ctx, "ws1", "origine", "o-any:USD:24", 2))
	s, _ = e.Get(ctx, "ws1", "origine")
	if s.Subscription.Seats != 2 || s.Subscription.BandKey != "o-any:USD:24" {
		t.Fatalf("a bigger budget and a seat more start now: %+v", s.Subscription)
	}
	_, err = e.Subscribe(ctx, "ws2", "envelope", "p-5", Options{})
	must(t, err)
	if err := e.SetSeats(ctx, "ws2", "envelope", 2); !errors.Is(err, ErrNoSeats) {
		t.Fatalf("envelope sells no seats: %v", err)
	}
}

// D-422: staff override a trial's budget; the trial's band then moves and the raise stays; an
// override needs a positive amount; clearing it puts the cap back.
func TestStaffOverride(t *testing.T) {
	e, _ := fixture(t)
	_, err := e.Subscribe(ctx, "ws-o", "origine", "o-25", Options{})
	must(t, err)
	if err := e.Override(ctx, "ws-o", "origine", "", &budget.Override{Amount: 0}, "staff"); !errors.Is(err, budget.ErrInvalid) {
		t.Fatalf("a zero override: %v", err)
	}
	if err := e.Override(ctx, "ws-none", "origine", "", &budget.Override{Amount: 1}, "staff"); err == nil {
		t.Fatal("an override without a subscription")
	}
	must(t, e.Override(ctx, "ws-o", "origine", "", &budget.Override{Amount: budget.Dollars(40), Reason: "migration"}, "staff-1"))
	if ev := events(t, e, budget.EvOverride); len(ev) != 1 || ev[0]["by"] != "staff-1" {
		t.Fatalf("override event: %v", ev)
	}
	must(t, e.Upgrade(ctx, "ws-o", "origine", "o-50"))
	s, err := e.Get(ctx, "ws-o", "origine")
	must(t, err)
	if a := s.Accounts[""]; a.Amount != budget.Dollars(40) || a.BandKey != "o-50" {
		t.Fatalf("after the trial's upgrade: %s %d", a.BandKey, a.Amount)
	}
	must(t, e.Override(ctx, "ws-o", "origine", "", nil, "staff-2"))
	s, err = e.Get(ctx, "ws-o", "origine")
	must(t, err)
	if a := s.Accounts[""]; a.Override != nil || a.Amount != budget.Dollars(12.50) {
		t.Fatalf("cleared: %+v %d", a.Override, a.Amount)
	}
}

// A host with no way to take a card postpones: the trial runs on, and one that was already
// halted or marked deleted, even in an earlier month, is a trial again.
func TestPostpone(t *testing.T) {
	e, c := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "origine", "o-25", Options{})
	must(t, err)
	c.set(dec1.Add(10 * day))
	must(t, e.Postpone(ctx, "ws1", "origine", dec1.Add(24*day)))
	c.set(dec1.Add(20 * day))
	must(t, e.Tick(ctx))
	s, err := e.Get(ctx, "ws1", "origine")
	must(t, err)
	if s.Subscription.State != budget.StateTrial || !s.Subscription.TrialEnds.Equal(dec1.Add(24*day)) {
		t.Fatalf("postponed trial: %+v", s.Subscription)
	}
	c.set(dec1.Add(60 * day))
	must(t, e.Tick(ctx))
	if err := e.Record(ctx, "ws1", "origine", "minute", budget.Micro, ""); !errors.Is(err, ErrDeleted) {
		t.Fatalf("not deleted: %v", err)
	}
	must(t, e.Postpone(ctx, "ws1", "origine", dec1.Add(74*day)))
	s, err = e.Get(ctx, "ws1", "origine")
	must(t, err)
	if s.Subscription.State != budget.StateTrial || s.Accounts[budget.BandBudget] == nil {
		t.Fatalf("revived: %+v", s)
	}
	d, err := e.Check(ctx, "ws1", "origine", "minute", budget.Micro)
	must(t, err)
	if !d.Allow {
		t.Fatalf("a revived trial refuses use: %+v", d)
	}
}

// A halted workspace goes on the free band at once; one that is not halted does not, nor onto a
// band that costs anything.
func TestMoveToFree(t *testing.T) {
	e, c := fixture(t)
	_, err := e.Subscribe(ctx, "ws1", "origine", "o-25", Options{})
	must(t, err)
	if err := e.MoveToFree(ctx, "ws1", "origine", "o-free"); !errors.Is(err, budget.ErrState) {
		t.Fatalf("in a trial: %v", err)
	}
	c.set(dec1.Add(40 * day)) // halted in the month after the one it subscribed in
	must(t, e.Tick(ctx))
	if err := e.MoveToFree(ctx, "ws1", "origine", "o-25"); !errors.Is(err, ErrDeleted) && !errors.Is(err, ErrUnknownBand) {
		t.Fatalf("to a paid band: %v", err)
	}
	_, err = e.Subscribe(ctx, "ws2", "origine", "o-25", Options{})
	must(t, err)
	c.set(dec1.Add(55 * day))
	must(t, e.Tick(ctx))
	must(t, e.MoveToFree(ctx, "ws2", "origine", "o-free"))
	s, err := e.Get(ctx, "ws2", "origine")
	must(t, err)
	if s.Subscription.State != budget.StateActive || s.Subscription.BandKey != "o-free" || s.Accounts[budget.BandBudget].Amount != 0 {
		t.Fatalf("on free: %+v", s.Subscription)
	}
	if ev := events(t, e, budget.EvMovedToFree); len(ev) != 1 || ev[0]["cause"] != budget.CauseTrialEnded {
		t.Fatalf("events: %v", ev)
	}
	c.set(dec1.Add(120 * day))
	must(t, e.Tick(ctx))
	if s, err = e.Get(ctx, "ws2", "origine"); err != nil || s.Subscription.State != budget.StateActive {
		t.Fatalf("later: %+v %v", s, err)
	}
}
