package collect

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	"github.com/thescaffold/gox-apps/libs/capital/migrations"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Needs CAPITAL_TEST_DB_URL (a scratch Postgres database; capital's budget, account and
// provider tables are made and emptied on it).

var dec1 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time         { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration)    { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }
func (c *clock) set(t time.Time)        { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func ptr[T any](v T) *T                 { return &v }
func (c *clock) since(t time.Time) bool { return !c.now().Before(t) }

// fake is a provider whose answers are scripted: "paid", "declined", "pending", "unknown".
type fake struct {
	mu      sync.Mutex
	name    string
	answers []string
	calls   []call
}

type call struct {
	ws, ref, currency string
	amount            float64
}

func (f *fake) Name() string { return f.name }
func (f *fake) Init(_, _, _, _, _, _ string, _ float64, _ string) (map[string]any, error) {
	return nil, nil
}
func (f *fake) Verify(_, _, _, _ string, _ float64, _ string) (*payment.ProviderResponse, error) {
	return nil, nil
}
func (f *fake) Charge(_ *capitalprovider.Provider, _, _, ws, ref string, amount float64, cur string) (*payment.ProviderResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{ws: ws, ref: ref, currency: cur, amount: amount})
	a := "paid"
	if len(f.answers) > 0 {
		a, f.answers = f.answers[0], f.answers[1:]
	}
	switch a {
	case "declined":
		return &payment.ProviderResponse{Status: false, Code: "card_declined", Message: "Your card was declined."}, nil
	case "pending":
		return &payment.ProviderResponse{Status: false, Code: payment.CodePending}, nil
	case "unknown":
		return nil, &payment.ProviderError{Err: errors.New("timeout")}
	}
	return &payment.ProviderResponse{Status: true}, nil
}

func (f *fake) script(a ...string) { f.mu.Lock(); f.answers = append(f.answers, a...); f.mu.Unlock() }
func (f *fake) n() int             { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }
func (f *fake) last() call         { f.mu.Lock(); defer f.mu.Unlock(); return f.calls[len(f.calls)-1] }

type cards map[string]*capitalprovider.Provider

func (m cards) Card(_ context.Context, ws string) (*capitalprovider.Provider, error) {
	if c, ok := m[ws]; ok {
		return c, nil
	}
	return nil, ErrNoCard
}

func catalog() *budget.Catalog {
	return &budget.Catalog{Product: "origine", Currency: "USD", TrialCap: budget.Dollars(12.5),
		TrialCapPrices: map[string]int64{"NGN": budget.Dollars(17_500)},
		Items: []budget.Item{{SKU: "minute", Kind: budget.Counted, Unit: "minute", Price: budget.Dollars(0.006),
			Prices: map[string]int64{"NGN": budget.Dollars(8.4)}, Halt: budget.BlockNew}},
		Bands: []budget.Band{{Key: "o-25", Amount: budget.Dollars(25), Prices: map[string]int64{"NGN": budget.Dollars(35_000)}}}}
}

type rig struct {
	db   *gorm.DB
	eng  *engine.Engine
	col  *Collector
	clk  *clock
	pay  *fake
	card cards
}

func setup(t *testing.T) *rig {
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
	t.Cleanup(func() { _ = sqlDB.Close() })
	q := (&sql.Query{}).With(&sql.Db{DB: db})
	for _, m := range []sql.Migration{&migrations.CreateCapitalAccounts{}, &migrations.CreateCapitalProviders{},
		&migrations.CreateCapitalBudgets{}, &migrations.AddCapitalBudgetCharges{}} {
		if err := m.Run(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, tbl := range []string{"CapitalBudgetSubscriptions", "CapitalBudgetAccounts", "CapitalBudgetLedger",
		"CapitalBudgetInvoices", "CapitalBudgetEvents", "CapitalBudgetCharges", "CapitalProviders", "CapitalAccounts"} {
		if err := db.Exec(fmt.Sprintf(`TRUNCATE %q`, tbl)).Error; err != nil {
			t.Fatal(err)
		}
	}
	clk := &clock{t: dec1}
	eng, err := engine.New(db, catalog())
	if err != nil {
		t.Fatal(err)
	}
	eng.WithClock(clk.now)
	pay := &fake{name: "stripe"}
	card := cards{"ws1": {Name: "stripe", Type: "card", Currency: "usd", Token: ptr("pm_1")}}
	col := New(db, eng, card, "origine", pay).WithClock(clk.now)
	eng.WithPublisher(col.Enqueue)
	return &rig{db: db, eng: eng, col: col, clk: clk, pay: pay, card: card}
}

var ctx = context.Background()

func (r *rig) charges(t *testing.T, ws string) []Charge {
	t.Helper()
	out, err := r.col.Charges(ctx, ws, "origine", 0)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (r *rig) state(t *testing.T, ws string) budget.State {
	t.Helper()
	s, err := r.eng.Get(ctx, ws, "origine")
	if err != nil {
		t.Fatal(err)
	}
	return s.Subscription.State
}

func (r *rig) events(t *testing.T, typ string) int {
	t.Helper()
	var n int64
	if err := r.db.Model(&engine.EventRow{}).Where("type = ?", typ).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func (r *rig) run(t *testing.T) Result {
	t.Helper()
	res, err := r.col.Run(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// subscribe puts ws on o-25 and converts its trial with a card: the conversion charge is due.
func (r *rig) subscribe(t *testing.T, ws string) {
	t.Helper()
	if _, err := r.eng.Subscribe(ctx, ws, "origine", "o-25", engine.Options{}); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.AddCard(ctx, ws, "origine"); err != nil {
		t.Fatal(err)
	}
}

func TestConversionIsCharged(t *testing.T) {
	r := setup(t)
	r.subscribe(t, "ws1")
	ch := r.charges(t, "ws1")
	if len(ch) != 1 || ch[0].Reason != budget.ChargeConversion || ch[0].State != StateDue || ch[0].Amount != budget.Dollars(25) {
		t.Fatalf("queued = %+v", ch)
	}
	if res := r.run(t); res.Paid != 1 {
		t.Fatalf("run = %+v", res)
	}
	c := r.pay.last()
	if c.amount != 2500 || c.currency != "usd" || c.ref != ch[0].Reference || c.ws != "ws1" {
		t.Fatalf("charged %+v", c)
	}
	if got := r.charges(t, "ws1")[0]; got.State != StatePaid || got.PaidAt == nil || got.Attempts != 1 || got.Provider != "stripe" {
		t.Fatalf("after = %+v", got)
	}
	if r.events(t, budget.EvChargePaid) != 1 {
		t.Fatal("no charge.paid event")
	}
	if res := r.run(t); res != (Result{}) || r.pay.n() != 1 {
		t.Fatalf("a paid charge was tried again: %+v", res)
	}
}

func TestDeclinedRenewalGraceAndRecovery(t *testing.T) {
	r := setup(t)
	r.subscribe(t, "ws1")
	r.run(t) // conversion paid
	r.clk.set(dec1.AddDate(0, 1, 0).Add(time.Hour))
	if err := r.eng.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	r.pay.script("declined", "declined")
	if res := r.run(t); res.Declined != 1 {
		t.Fatalf("renewal run = %+v", res)
	}
	if st := r.state(t, "ws1"); st != budget.StateGrace {
		t.Fatalf("after a decline the subscription is %s", st)
	}
	renewal := r.charges(t, "ws1")[0]
	if renewal.Reason != budget.ChargeRenewal || renewal.State != StateDeclined || renewal.Declines != 1 || renewal.Code != "card_declined" ||
		!renewal.NextAt.Equal(r.clk.now().Add(day)) {
		t.Fatalf("declined = %+v", renewal)
	}
	if r.events(t, budget.EvChargeDeclined) != 1 {
		t.Fatal("no charge.declined event")
	}
	r.clk.add(23 * time.Hour)
	if res := r.run(t); res != (Result{}) {
		t.Fatalf("tried before the retry: %+v", res)
	}
	r.clk.add(time.Hour)
	if res := r.run(t); res.Declined != 1 {
		t.Fatalf("second try = %+v", res)
	}
	second := r.charges(t, "ws1")[0]
	if second.Declines != 2 || !second.NextAt.Equal(r.clk.now().Add(2*day)) {
		t.Fatalf("second decline = %+v", second)
	}
	// a new card: try now, and it pays
	if n, err := r.col.Retry(ctx, "ws1"); err != nil || n != 1 {
		t.Fatalf("retry = %d, %v", n, err)
	}
	if res := r.run(t); res.Paid != 1 {
		t.Fatalf("after a new card = %+v", res)
	}
	if st := r.state(t, "ws1"); st != budget.StateActive {
		t.Fatalf("paid, but the subscription is %s", st)
	}
	if r.pay.last().ref == renewal.Reference {
		t.Fatal("a retry after a decline used the declined reference")
	}
}

func TestUnknownAndPendingKeepTheReference(t *testing.T) {
	r := setup(t)
	r.subscribe(t, "ws1")
	r.pay.script("unknown", "pending", "paid")
	if res := r.run(t); res.Unknown != 1 {
		t.Fatalf("no answer = %+v", res)
	}
	ch := r.charges(t, "ws1")[0]
	if ch.State != StateDue || ch.Code != "unavailable" || !ch.NextAt.Equal(r.clk.now().Add(15*time.Minute)) {
		t.Fatalf("after no answer = %+v", ch)
	}
	if st := r.state(t, "ws1"); st != budget.StateActive {
		t.Fatalf("no answer is not a decline, but the subscription is %s", st)
	}
	r.clk.add(15 * time.Minute)
	if res := r.run(t); res.Pending != 1 {
		t.Fatalf("pending = %+v", res)
	}
	r.clk.add(time.Hour)
	if res := r.run(t); res.Paid != 1 {
		t.Fatalf("settled = %+v", res)
	}
	refs := map[string]bool{}
	for _, c := range r.pay.calls {
		refs[c.ref] = true
	}
	if len(refs) != 1 || r.pay.n() != 3 {
		t.Fatalf("calls = %+v", r.pay.calls)
	}
}

func TestNoCardCurrencyAndMissingProvider(t *testing.T) {
	r := setup(t)
	r.subscribe(t, "ws-nocard")
	if res := r.run(t); res.Declined != 1 {
		t.Fatalf("no card = %+v", res)
	}
	if ch := r.charges(t, "ws-nocard")[0]; ch.Code != "no_card" {
		t.Fatalf("no card = %+v", ch)
	}

	r.card["ws-ngn"] = &capitalprovider.Provider{Name: "stripe", Type: "card", Currency: "usd"}
	if _, err := r.eng.Subscribe(ctx, "ws-ngn", "origine", "o-25", engine.Options{Currency: "NGN"}); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.AddCard(ctx, "ws-ngn", "origine"); err != nil {
		t.Fatal(err)
	}
	r.clk.add(time.Minute)
	r.run(t)
	if ch := r.charges(t, "ws-ngn")[0]; ch.Code != "currency" || ch.Currency != "NGN" || ch.Amount != budget.Dollars(35_000) {
		t.Fatalf("currency = %+v", ch)
	}

	r.card["ws-ps"] = &capitalprovider.Provider{Name: "paystack", Type: "card", Currency: "NGN"}
	if _, err := r.eng.Subscribe(ctx, "ws-ps", "origine", "o-25", engine.Options{Currency: "NGN"}); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.AddCard(ctx, "ws-ps", "origine"); err != nil {
		t.Fatal(err)
	}
	r.clk.add(time.Minute)
	r.run(t)
	if ch := r.charges(t, "ws-ps")[0]; ch.State != StateDue || ch.Code != "unavailable" {
		t.Fatalf("a provider that isn't set up is not a decline: %+v", ch)
	}
	if n := r.pay.n(); n != 0 {
		t.Fatalf("stripe was called %d times", n)
	}
}

func TestVoidOnceDeleted(t *testing.T) {
	r := setup(t)
	r.subscribe(t, "ws1")
	r.pay.script("declined")
	r.run(t)
	// 7 days of grace, halt, 7 days more: deleted
	r.clk.add(15 * day)
	for i := 0; i < 3; i++ {
		if err := r.eng.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.eng.Get(ctx, "ws1", "origine"); !errors.Is(err, engine.ErrDeleted) {
		t.Fatalf("not deleted: %v", err)
	}
	calls := r.pay.n()
	if res := r.run(t); res.Void != 1 {
		t.Fatalf("after deletion = %+v", res)
	}
	if r.pay.n() != calls {
		t.Fatal("a deleted workspace was charged")
	}
	if r.events(t, budget.EvChargeVoid) != 1 {
		t.Fatal("no charge.void event")
	}
}

// Origine's A6 (D-392): a workspace its host deleted is cancelled. Its renewal is voided, not
// declined (no grace, no failed-payment notices), and a restore raises it again.
func TestCancelVoidsAndReinstateRaisesAgain(t *testing.T) {
	r := setup(t)
	r.subscribe(t, "ws1")
	r.run(t) // conversion paid
	r.clk.set(dec1.AddDate(0, 1, 0).Add(time.Hour))
	if err := r.eng.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.Cancel(ctx, "ws1", "origine"); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.Cancel(ctx, "ws1", "origine"); err != nil {
		t.Fatalf("cancelled twice: %v", err)
	}
	if _, err := r.eng.Get(ctx, "ws1", "origine"); !errors.Is(err, engine.ErrCancelled) || !errors.Is(err, engine.ErrDeleted) {
		t.Fatalf("cancelled answers %v", err)
	}
	if err := r.eng.Record(ctx, "ws1", "origine", "minute", 10, "k1"); !errors.Is(err, engine.ErrDeleted) {
		t.Fatalf("usage on a cancelled workspace: %v", err)
	}
	calls := r.pay.n()
	if res := r.run(t); res.Void != 1 || res.Declined != 0 {
		t.Fatalf("after cancelling = %+v", res)
	}
	if r.pay.n() != calls || r.events(t, budget.EvChargeDeclined) != 0 || r.events(t, budget.EvCancelled) != 1 {
		t.Fatal("a cancelled workspace was charged, declined or not announced")
	}
	r.clk.add(10 * day) // past a grace's length: nothing halts a cancelled workspace
	if err := r.eng.Tick(ctx); err != nil {
		t.Fatalf("tick with a cancelled workspace: %v", err)
	}
	// restored: active again, and the voided renewal is owed again under a new key
	if err := r.eng.Reinstate(ctx, "ws1", "origine"); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.Reinstate(ctx, "ws1", "origine"); err != nil {
		t.Fatalf("reinstated twice: %v", err)
	}
	if st := r.state(t, "ws1"); st != budget.StateActive {
		t.Fatalf("reinstated as %s", st)
	}
	var due []Charge
	for _, c := range r.charges(t, "ws1") {
		if c.State == StateDue {
			due = append(due, c)
		}
	}
	if len(due) != 1 || due[0].Reason != budget.ChargeRenewal || due[0].Amount != budget.Dollars(25) || !strings.Contains(due[0].Key, "#reinstated@") {
		t.Fatalf("raised again = %+v", due)
	}
	if res := r.run(t); res.Paid != 1 || r.pay.n() != calls+1 {
		t.Fatalf("after reinstating = %+v", res)
	}
	if r.events(t, budget.EvReinstated) != 1 {
		t.Fatal("no reinstated event")
	}
}

func TestRunnersClaimEachChargeOnce(t *testing.T) {
	r := setup(t)
	for i := 0; i < 12; i++ {
		ws := fmt.Sprintf("ws-%d", i)
		r.card[ws] = r.card["ws1"]
		r.subscribe(t, ws)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.col.Run(ctx, 5); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for r.pay.n() < 12 {
		if res := r.run(t); res == (Result{}) {
			break
		}
	}
	seen := map[string]int{}
	for _, c := range r.pay.calls {
		seen[c.ref]++
	}
	if len(seen) != 12 {
		t.Fatalf("%d charges were tried, want 12", len(seen))
	}
	for ref, n := range seen {
		if n != 1 {
			t.Fatalf("%s was charged %d times", ref, n)
		}
	}
}

func TestEnqueueThroughRelay(t *testing.T) {
	r := setup(t)
	r.eng.WithPublisher(nil)
	r.subscribe(t, "ws1")
	if len(r.charges(t, "ws1")) != 0 {
		t.Fatal("queued without a publisher")
	}
	if _, err := r.eng.Relay(ctx, 100, r.col.Handler(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.Relay(ctx, 100, r.col.Handler(ctx)); err != nil {
		t.Fatal(err)
	}
	ch := r.charges(t, "ws1")
	if len(ch) != 1 || ch[0].Amount != budget.Dollars(25) {
		t.Fatalf("relayed = %+v", ch)
	}
	if err := r.col.Enqueue(r.db, budget.Event{Type: budget.EvChargeDue, Workspace: "ws1", Product: "origine", Data: map[string]any{"amount": int64(1)}}); err == nil {
		t.Fatal("a charge without a key was queued")
	}
}

func TestAccountCards(t *testing.T) {
	r := setup(t)
	ins := func(table string, cols map[string]any) {
		t.Helper()
		if err := r.db.Table(table).Create(cols).Error; err != nil {
			t.Fatal(err)
		}
	}
	ins("CapitalAccounts", map[string]any{"id": "acc-1", "user_id": "u1", "client_id": "origine", "workspace_id": "ws1", "currency": "USD", "reference": "r1"})
	ins("CapitalAccounts", map[string]any{"id": "acc-2", "user_id": "u2", "client_id": "origine", "workspace_id": "ws2", "currency": "USD", "reference": "r2"})
	ins("CapitalProviders", map[string]any{"id": "p-old", "account_id": "acc-1", "name": "stripe", "type": "card", "currency": "usd", "country": "US", "primary": false, "created_at": dec1})
	ins("CapitalProviders", map[string]any{"id": "p-main", "account_id": "acc-1", "name": "stripe", "type": "card", "currency": "usd", "country": "US", "primary": true, "created_at": dec1.Add(-day)})
	ins("CapitalProviders", map[string]any{"id": "p-gone", "account_id": "acc-1", "name": "stripe", "type": "card", "currency": "usd", "country": "US", "primary": true, "created_at": dec1, "deleted_at": dec1})
	ins("CapitalProviders", map[string]any{"id": "p-other", "account_id": "acc-2", "name": "paystack", "type": "card", "currency": "NGN", "country": "NG", "created_at": dec1})
	ac := AccountCards{DB: r.db}
	if c, err := ac.Card(ctx, "ws1"); err != nil || c.Id != "p-main" {
		t.Fatalf("ws1 card = %+v, %v", c, err)
	}
	if c, err := ac.Card(ctx, "ws2"); err != nil || c.Id != "p-other" {
		t.Fatalf("ws2 card = %+v, %v", c, err)
	}
	if _, err := ac.Card(ctx, "ws3"); !errors.Is(err, ErrNoCard) {
		t.Fatalf("ws3: %v", err)
	}
}

func TestMinorAndReference(t *testing.T) {
	if Minor(budget.Dollars(25)) != 2500 || Minor(4_995_000) != 500 || Minor(4_994_999) != 499 || Minor(-5_000) != -1 {
		t.Fatal("Minor")
	}
	const key = "ws/p//renewal/2026-12"
	a := Reference("envelope", key, 1)
	if a != Reference("Envelope", key, 1) || !strings.HasPrefix(a, "envelope-bud-") {
		t.Fatalf("reference %s", a)
	}
	for _, b := range []string{Reference("envelope", "ws/p//renewal/2027-01", 1), Reference("envelope", key, 2), Reference("origine", key, 1)} {
		if a == b {
			t.Fatalf("two charges under %s", a)
		}
	}
	// the longest name, and a client that is no product's name, fit the column (64)
	if n := len(Reference("abcdefghijklmnopqrstuvwx", key, 9999)); n > 64 {
		t.Fatalf("a reference of %d characters", n)
	}
	if c := Reference("3f0c2d1e-0000-4000-8000-000000000001", key, 1); !strings.HasPrefix(c, "bud-") {
		t.Fatalf("reference %s", c)
	}
}
