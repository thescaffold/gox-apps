package wallet_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/collect"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	"github.com/thescaffold/gox-apps/libs/capital/budget/wallet"
	"github.com/thescaffold/gox-apps/libs/capital/migrations"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Needs CAPITAL_TEST_DB_URL (a scratch Postgres database; its budget and wallet tables are emptied).

const (
	ws   = "ws-1"
	prod = "origine"
	day  = 24 * time.Hour
)

func naira(n float64) int64 { return budget.Dollars(n) }

// psk is Paystack as the tests script it: what each reference was paid, and card charges.
type psk struct {
	mu      sync.Mutex
	n       int
	taken   map[string]*payment.Taken
	down    bool
	charges []string // answers to come: paid, declined, unknown
	charged int
}

func (p *psk) Name() string { return "paystack" }
func (p *psk) Init(_, _, _, _, _, _ string, _ float64, _ string) (map[string]any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	return map[string]any{"reference": fmt.Sprintf("PSK-%d", p.n)}, nil
}
func (p *psk) Verify(_, _, _, _ string, _ float64, _ string) (*payment.ProviderResponse, error) {
	return nil, errors.New("not used")
}
func (p *psk) Paid(ref string) (*payment.Taken, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return nil, &payment.ProviderError{Provider: "paystack", Op: "verify", Err: errors.New("timeout")}
	}
	if t := p.taken[ref]; t != nil {
		c := *t
		return &c, nil
	}
	return &payment.Taken{}, nil
}
func (p *psk) Charge(_ *capitalprovider.Provider, _, _, _, _ string, _ float64, _ string) (*payment.ProviderResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.charged++
	a := "paid"
	if len(p.charges) > 0 {
		a, p.charges = p.charges[0], p.charges[1:]
	}
	switch a {
	case "declined":
		return &payment.ProviderResponse{Code: "declined", Message: "no"}, nil
	case "unknown":
		return nil, &payment.ProviderError{Err: errors.New("timeout")}
	}
	return &payment.ProviderResponse{Status: true}, nil
}
func (p *psk) pay(ref string, n float64, cur string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.taken[ref] = &payment.Taken{Paid: true, Amount: int64(n * 100), Currency: cur, Channel: "bank_transfer"}
}

type card struct{ on bool }

func (c *card) Card(context.Context, string) (*capitalprovider.Provider, error) {
	if !c.on {
		return nil, collect.ErrNoCard
	}
	return &capitalprovider.Provider{Name: "paystack", Currency: "NGN"}, nil
}

type rig struct {
	*testing.T
	db   *gorm.DB
	eng  *engine.Engine
	col  *collect.Collector
	svc  *wallet.Service
	pay  *psk
	card *card
	mu   sync.Mutex
	t    time.Time
	ctx  context.Context
}

func (r *rig) now() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.t }
func (r *rig) at(t time.Time) { r.mu.Lock(); r.t = t; r.mu.Unlock() }
func (r *rig) must(err error) {
	r.Helper()
	if err != nil {
		r.Fatal(err)
	}
}
func (r *rig) tick()    { r.Helper(); r.must(r.eng.Tick(r.ctx)) }
func (r *rig) collect() { r.Helper(); _, err := r.col.Run(r.ctx, 50); r.must(err) }
func (r *rig) sub() *budget.Subscription {
	r.Helper()
	s, err := r.eng.Get(r.ctx, ws, prod)
	r.must(err)
	return s.Subscription
}
func (r *rig) balance() int64 {
	r.Helper()
	w, err := wallet.Get(r.ctx, r.db, ws, prod)
	r.must(err)
	return w.Balance
}
func (r *rig) holds(what string, want int64) {
	r.Helper()
	if got := r.balance(); got != want {
		r.Fatalf("%s: the wallet holds %d, want %d", what, got, want)
	}
	// the ledger always adds up to the balance
	var sum int64
	r.must(r.db.Raw(`SELECT COALESCE(SUM("amount"), 0)::bigint FROM "CapitalBudgetWalletEntries"`).Row().Scan(&sum))
	if sum != want {
		r.Fatalf("%s: the ledger adds up to %d, the balance is %d", what, sum, want)
	}
}
func (r *rig) is(what string, want budget.State) {
	r.Helper()
	if got := r.sub().State; got != want {
		r.Fatalf("%s: %s, want %s", what, got, want)
	}
}
func (r *rig) events(typ string) int {
	r.Helper()
	var n int64
	r.must(r.db.Model(&engine.EventRow{}).Where(`"type" = ?`, typ).Count(&n).Error)
	return int(n)
}

// fund pays n into the wallet, start to credit.
func (r *rig) fund(n float64) *wallet.Funding {
	r.Helper()
	s, err := r.svc.Start(r.ctx, ws, prod, "u1", "a@b.c", naira(n))
	r.must(err)
	r.pay.pay(s.Reference, n, "NGN")
	f, err := r.svc.Confirm(r.ctx, ws, s.Reference)
	r.must(err)
	if f.State != wallet.FundingCredited {
		r.Fatalf("funding is %s", f.State)
	}
	return f
}

// setup subscribes ws to a ₦35,000 budget at start, on trial.
func setup(t *testing.T, start time.Time) *rig {
	t.Helper()
	dsn := os.Getenv("CAPITAL_TEST_DB_URL")
	if dsn == "" {
		t.Skip("CAPITAL_TEST_DB_URL not set; skipping integration test")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := db.DB()
	t.Cleanup(func() { _ = raw.Close() })
	q := (&sql.Query{}).With(&sql.Db{DB: db})
	for _, m := range []sql.Migration{&migrations.CreateCapitalBudgets{}, &migrations.AddCapitalBudgetCharges{}, &migrations.AddCapitalBudgetWallets{}} {
		if err := m.Run(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec(`TRUNCATE "CapitalBudgetSubscriptions", "CapitalBudgetAccounts", "CapitalBudgetLedger", "CapitalBudgetInvoices",
		"CapitalBudgetEvents", "CapitalBudgetCharges", "CapitalBudgetWallets", "CapitalBudgetWalletEntries", "CapitalBudgetWalletFundings"`).Error; err != nil {
		t.Fatal(err)
	}
	r := &rig{T: t, db: db, t: start, ctx: context.Background(), pay: &psk{taken: map[string]*payment.Taken{}}, card: &card{}}
	cat := &budget.Catalog{Product: prod, Currency: "USD", TrialCap: budget.Dollars(12.5), TrialCapPrices: map[string]int64{"NGN": naira(17_500)},
		Items: []budget.Item{{SKU: "minute", Kind: budget.Counted, Unit: "minute", Price: budget.Dollars(0.006), Prices: map[string]int64{"NGN": naira(8.4)}, Halt: budget.BlockNew}},
		Bands: []budget.Band{{Key: "o-25", Amount: budget.Dollars(25), Prices: map[string]int64{"NGN": naira(35_000)}},
			{Key: "o-50", Amount: budget.Dollars(50), Prices: map[string]int64{"NGN": naira(70_000)}}}}
	r.eng, err = engine.New(db, cat)
	r.must(err)
	r.eng.WithClock(r.now).WithFunds(wallet.Available)
	r.col = collect.New(db, r.eng, r.card, "origine", r.pay).WithClock(r.now).WithWallet(wallet.Pay)
	r.eng.WithPublisher(r.col.Enqueue)
	r.svc = wallet.New(db, r.eng, "origine", wallet.Rail{Provider: r.pay, Currencies: []string{"NGN"}, Min: 100_00}).WithClock(r.now)
	r.svc.Credited = func(ctx context.Context, ws string) { _, err := r.col.Retry(ctx, ws); r.must(err) }
	_, err = r.eng.Subscribe(r.ctx, ws, prod, "o-25", engine.Options{Currency: "NGN"})
	r.must(err)
	return r
}

func date(m time.Month, d, h int) time.Time {
	y := 2027
	if m == time.December {
		y = 2026
	}
	return time.Date(y, m, d, h, 0, 0, 0, time.UTC)
}

// A payment below the budget is kept and converts nothing; reaching the budget converts, once,
// however often and however many at once report it.
func TestFundingConvertsOnce(t *testing.T) {
	r := setup(t, date(12, 21, 0))
	r.fund(10_000)
	r.is("below the budget", budget.StateTrial)
	r.holds("below the budget", naira(10_000))

	s, err := r.svc.Start(r.ctx, ws, prod, "u1", "a@b.c", naira(25_000))
	r.must(err)
	r.pay.pay(s.Reference, 25_000, "NGN")
	r.at(date(1, 1, 0).Add(12 * time.Hour))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.svc.Confirm(r.ctx, "", s.Reference); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	r.holds("credited once", naira(35_000))
	r.is("at the budget", budget.StateActive)
	if n := r.events(budget.EvTrialConverted); n != 1 {
		t.Fatalf("converted %d times", n)
	}
	if r.sub().Card {
		t.Fatal("a wallet is not a card")
	}
	wg = sync.WaitGroup{}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = r.col.Run(r.ctx, 50) }()
	}
	wg.Wait()
	r.holds("the rest of January taken once", naira(35_000)-budget.Prorate(naira(35_000), r.now()))
	r.is("paid", budget.StateActive)
}

// Funded with exactly the budget on the 28th: short on the 1st, nothing is taken, the grace
// starts, and funding it pays at once.
func TestShortRenewalThenFunded(t *testing.T) {
	r := setup(t, date(12, 28, 0))
	n, err := r.eng.WalletNeed(r.ctx, ws, prod)
	r.must(err)
	rest := budget.Prorate(naira(35_000), r.now())
	if n.Minimum != naira(35_000) || n.Suggested != naira(35_000)+rest {
		t.Fatalf("asked for %d, suggested %d", n.Minimum, n.Suggested)
	}
	r.fund(35_000)
	r.collect()
	left := naira(35_000) - rest
	r.holds("December's rest", left)
	r.at(date(1, 1, 0).Add(time.Minute))
	r.tick()
	r.collect()
	r.is("short on the 1st", budget.StateGrace)
	r.holds("nothing taken", left)
	r.fund(35_000)
	r.collect()
	r.is("funded", budget.StateActive)
	r.holds("January taken", left)
}

// A wallet funded with what is suggested lasts through the renewal; a trial that ends with its
// wallet full converts instead of halting, and one halted at its end runs again when funded, in
// its own currency, a month later too.
func TestTrialEndAndHalt(t *testing.T) {
	r := setup(t, date(12, 28, 0))
	n, _ := r.eng.WalletNeed(r.ctx, ws, prod)
	r.fund(float64((n.Suggested+999_999)/budget.Micro) + 1)
	r.collect()
	r.at(date(1, 1, 0).Add(time.Minute))
	r.tick()
	r.collect()
	r.is("suggested", budget.StateActive)

	r = setup(t, date(1, 20, 0)) // ends 3 February
	r.at(date(2, 3, 1))
	r.tick()
	r.is("ended without money", budget.StateHalted)
	r.fund(35_000)
	r.is("funded after the halt", budget.StateActive)

	r = setup(t, date(1, 16, 0)) // ends 30 January
	r.at(date(1, 30, 1))
	r.tick()
	r.is("ended in January", budget.StateHalted)
	r.at(date(2, 2, 0))
	r.fund(35_000)
	r.is("funded in February", budget.StateActive)
	s, err := r.eng.Get(r.ctx, ws, prod)
	r.must(err)
	if a := s.Accounts[budget.BandBudget]; a.Currency != "NGN" || a.BandAmount != naira(35_000) {
		t.Fatalf("February opened in %s at %d", a.Currency, a.BandAmount)
	}
}

// The wallet pays what it covers; else the card does. What a card may have paid (no answer) is
// never taken from the wallet as well.
func TestCardAndWallet(t *testing.T) {
	r := setup(t, date(1, 1, 0))
	r.fund(35_000)
	r.collect() // January, whole
	r.holds("January", 0)
	r.card.on = true
	r.must(r.eng.AddCard(r.ctx, ws, prod))
	r.pay.charges = []string{"declined", "unknown", "paid"}
	r.at(date(2, 1, 0).Add(time.Minute))
	r.tick()
	r.collect() // the wallet is empty: the card, declined
	r.is("declined", budget.StateGrace)
	r.at(date(2, 2, 1))
	r.collect() // no answer
	r.fund(35_000)
	r.collect() // it may have paid: asked again, the wallet left alone
	r.is("the card paid", budget.StateActive)
	r.holds("the card paid", naira(35_000))
	if r.pay.charged != 3 {
		t.Fatalf("the card was charged %d times", r.pay.charged)
	}
	r.at(date(3, 1, 0).Add(time.Minute))
	r.tick()
	r.collect()
	r.holds("March from the wallet", 0)
	if r.pay.charged != 3 {
		t.Fatal("the card was charged for March too")
	}
}

// Without a card, a bigger band needs its difference in the wallet, money already owed doesn't
// count, and going past the budget is refused.
func TestLimitsWithoutACard(t *testing.T) {
	r := setup(t, date(1, 1, 0))
	r.fund(40_000)
	// January's charge is queued, not taken: only ₦5,000 is free
	err := r.eng.Upgrade(r.ctx, ws, prod, "o-50")
	var short *engine.ShortError
	if !errors.As(err, &short) || short.Need != naira(35_000) || short.Have != naira(5_000) {
		t.Fatalf("a bigger budget without the money: %v", err)
	}
	if err := r.eng.SetPolicy(r.ctx, ws, prod, budget.BandBudget, budget.PolicyContinue, nil); !errors.Is(err, engine.ErrCardRequired) {
		t.Fatalf("past the budget without a card: %v", err)
	}
	r.collect()
	r.fund(30_000)
	r.must(r.eng.Upgrade(r.ctx, ws, prod, "o-50"))
	r.collect()
	r.holds("both taken", 0)
}

func TestReminders(t *testing.T) {
	r := setup(t, date(1, 1, 0))
	r.fund(35_000)
	r.collect()
	for _, c := range []struct {
		at   time.Time
		want int
	}{{date(1, 14, 23), 0}, {date(1, 15, 7), 0}, {date(1, 15, 8), 1}, {date(1, 15, 20), 1}, {date(1, 22, 9), 2}, {date(1, 29, 9), 3}} {
		r.at(c.at)
		r.tick()
		if n := r.events(budget.EvWalletReminder); n != c.want {
			t.Fatalf("%s: %d reminders, want %d", c.at, n, c.want)
		}
	}
	r.fund(35_000) // enough for February: the last day is quiet
	r.at(date(1, 31, 9))
	r.tick()
	if n := r.events(budget.EvWalletReminder); n != 3 {
		t.Fatalf("reminded with a full wallet (%d)", n)
	}
	r.at(date(2, 15, 9)) // February is taken; March is short
	r.tick()
	r.collect()
	r.at(date(2, 15, 10))
	r.tick()
	if n := r.events(budget.EvWalletReminder); n != 4 {
		t.Fatalf("February's first reminder: %d", n)
	}
}

// What the browser and the webhook miss is found by the sweep; another currency is held, another
// workspace's payment is not shown, and a provider that doesn't answer credits nothing.
func TestSweepAndOddPayments(t *testing.T) {
	r := setup(t, date(12, 21, 0))
	late, err := r.svc.Start(r.ctx, ws, prod, "u1", "a@b.c", naira(5_000))
	r.must(err)
	r.pay.taken[late.Reference] = &payment.Taken{Pending: true, Channel: "bank_transfer"}
	f, err := r.svc.Confirm(r.ctx, ws, late.Reference)
	r.must(err)
	if f.State != wallet.FundingPending {
		t.Fatalf("a transfer on its way is %s", f.State)
	}
	if _, err := r.svc.Confirm(r.ctx, "ws-2", late.Reference); !errors.Is(err, wallet.ErrNoFunding) {
		t.Fatalf("another workspace's payment: %v", err)
	}
	r.pay.pay(late.Reference, 4_000, "NGN") // less than asked: what came is what counts
	r.pay.down = true
	r.at(r.now().Add(15 * time.Minute))
	if _, err := r.svc.Sweep(r.ctx, 10); err == nil {
		t.Fatal("no answer went unreported")
	}
	r.holds("no answer", 0)
	r.pay.down = false
	r.at(r.now().Add(time.Hour))
	n, err := r.svc.Sweep(r.ctx, 10)
	r.must(err)
	if n != 1 {
		t.Fatalf("swept %d", n)
	}
	r.holds("swept", naira(4_000))

	usd, err := r.svc.Start(r.ctx, ws, prod, "u1", "a@b.c", naira(5_000))
	r.must(err)
	r.pay.pay(usd.Reference, 5_000, "USD")
	f, err = r.svc.Confirm(r.ctx, ws, usd.Reference)
	r.must(err)
	if f.State != wallet.FundingHeld {
		t.Fatalf("dollars into a naira wallet: %s", f.State)
	}
	r.holds("dollars held", naira(4_000))
	other, err := r.svc.Start(r.ctx, ws, prod, "u1", "a@b.c", naira(5_000))
	r.must(err)
	r.pay.pay(other.Reference, 5_000, "NGN")
	r.pay.taken[other.Reference].Product = "another"
	f, err = r.svc.Confirm(r.ctx, ws, other.Reference)
	r.must(err)
	if f.State != wallet.FundingHeld {
		t.Fatalf("another product's payment: %s", f.State)
	}
	r.holds("another product's held", naira(4_000))
	for _, bad := range []int64{0, -naira(500), naira(50), naira(500) + 1} {
		if _, err := r.svc.Start(r.ctx, ws, prod, "u1", "a@b.c", bad); !errors.Is(err, wallet.ErrAmount) {
			t.Fatalf("an amount of %d: %v", bad, err)
		}
	}
}

// Nothing but the sweep hears of a late transfer, so on the first day it asks every half hour.
func TestSweepAsksOftenOnTheFirstDay(t *testing.T) {
	r := setup(t, date(12, 21, 0))
	f, err := r.svc.Start(r.ctx, ws, prod, "u1", "a@b.c", naira(5_000))
	r.must(err)
	end := r.now().Add(20 * time.Hour)
	for r.now().Before(end) {
		r.at(r.now().Add(time.Minute))
		_, err := r.svc.Sweep(r.ctx, 10)
		r.must(err)
	}
	r.pay.pay(f.Reference, 5_000, "NGN")
	r.at(r.now().Add(31 * time.Minute))
	n, err := r.svc.Sweep(r.ctx, 10)
	r.must(err)
	if n != 1 {
		t.Fatalf("a transfer 20 hours later was not seen within half an hour")
	}
}

// opener is Paystack opening payments from the server.
type opener struct {
	*psk
	opened []payment.OpenInput
}

func (o *opener) Open(in payment.OpenInput) (string, error) {
	if o.down {
		return "", &payment.ProviderError{Provider: "paystack", Op: "init"}
	}
	o.opened = append(o.opened, in)
	return "ac_1", nil
}

func TestOpenFromTheServer(t *testing.T) {
	r := setup(t, date(12, 21, 0))
	set, err := r.svc.Start(r.ctx, ws, prod, "u1", "a@b.c", naira(5_000))
	r.must(err)
	r.must(r.svc.Open(r.ctx, ws, "u1", set)) // a provider that can't: the browser opens it as before
	if set.AccessCode != "" {
		t.Fatalf("access code %q", set.AccessCode)
	}
	o := &opener{psk: r.pay}
	svc := wallet.New(r.db, r.eng, "envelope", wallet.Rail{Provider: o, Currencies: []string{"NGN"}, Min: 100_00})
	r.must(svc.Open(r.ctx, ws, "u1", set))
	if set.AccessCode != "ac_1" || len(o.opened) != 1 {
		t.Fatalf("access code %q, opened %+v", set.AccessCode, o.opened)
	}
	if in := o.opened[0]; in.Reference != set.Reference || in.Product != "envelope" || in.Amount != 5_000_00 || in.Currency != "NGN" || in.WorkspaceID != ws {
		t.Fatalf("opened %+v", in)
	}
	r.pay.down = true
	if err := svc.Open(r.ctx, ws, "u1", set); !errors.Is(err, wallet.ErrUnavailable) {
		t.Fatalf("no answer: %v", err)
	}
}

// Staff corrections are made once per reference and never below zero; a trial they extend runs on.
func TestStaff(t *testing.T) {
	r := setup(t, date(1, 1, 0))
	for i := 0; i < 2; i++ {
		_, err := r.svc.Correct(r.ctx, ws, prod, naira(1_000), "NGN", "receipt-1", "paid by transfer", "staff-1")
		r.must(err)
	}
	r.holds("corrected once", naira(1_000))
	if _, err := r.svc.Correct(r.ctx, ws, prod, -naira(2_000), "NGN", "refund-1", "given back", "staff-1"); !errors.Is(err, wallet.ErrShort) {
		t.Fatalf("below zero: %v", err)
	}
	if _, err := r.svc.Correct(r.ctx, ws, prod, naira(9_000), "NGN", "receipt-1", "again", "staff-1"); !errors.Is(err, wallet.ErrReference) {
		t.Fatalf("a used reference: %v", err)
	}
	r.at(date(1, 15, 1))
	r.tick()
	r.is("the trial ended", budget.StateHalted)
	if err := r.eng.ExtendTrial(r.ctx, ws, prod, date(1, 10, 0), "staff-1", "x"); !errors.Is(err, budget.ErrInvalid) {
		t.Fatalf("extended into the past: %v", err)
	}
	r.must(r.eng.ExtendTrial(r.ctx, ws, prod, date(1, 25, 0), "staff-1", "Paystack has no cards"))
	r.is("extended", budget.StateTrial)
	r.tick()
	r.is("still on trial", budget.StateTrial)
	r.at(date(1, 25, 1))
	r.tick()
	r.is("the new end", budget.StateHalted)
}
