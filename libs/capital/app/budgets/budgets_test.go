package budgets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/awesome-goose/goose/types"
	"github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/collect"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	"github.com/thescaffold/gox-apps/libs/capital/migrations"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var dec1 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func hourly(m float64) int64 { return budget.Dollars(m) / 730 }

func origine() *budget.Catalog {
	return &budget.Catalog{
		Product: "origine", Currency: "USD", TrialCap: budget.Dollars(12.50),
		Items: []budget.Item{
			{SKU: "db-xs", Kind: budget.Hourly, Unit: "instance hour", Price: hourly(17), Halt: budget.Pause,
				Cost: hourly(10.11 * 0.9), FeeBP: 1000, MarginBP: 3500},
			{SKU: "minute", Kind: budget.Counted, Unit: "minute", Price: budget.Dollars(0.006), Halt: budget.BlockNew},
			{SKU: "old", Kind: budget.Counted, Unit: "minute", Price: budget.Dollars(0.008), Halt: budget.BlockNew,
				To: dec1.AddDate(0, -1, 0)},
		},
		Bands: []budget.Band{
			{Key: "o-free", Hidden: true, Included: map[string]int64{"minute": budget.Units(500)}},
			{Key: "o-25", Amount: budget.Dollars(25)},
			{Key: "o-50", Amount: budget.Dollars(50)},
		},
	}
}

func reset(t *testing.T) {
	t.Helper()
	mu.Lock()
	catalogs, authorizer, stepUp, publisher, collector, built, builtOn, billingEmail = map[string]*budget.Catalog{}, nil, nil, nil, nil, nil, nil, nil
	clock = func() time.Time { return dec1 }
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		catalogs, authorizer, stepUp, publisher, collector, built, builtOn, billingEmail = map[string]*budget.Catalog{}, nil, nil, nil, nil, nil, nil, nil
		clock = time.Now
		mu.Unlock()
	})
}

func envelope(t *testing.T, out types.Output) response.Envelope {
	t.Helper()
	env, ok := out.Data().(response.Envelope)
	if !ok {
		t.Fatalf("output data is %T", out.Data())
	}
	return env
}

func TestPublicAndStaffCatalogs(t *testing.T) {
	c := origine()
	raw, _ := json.Marshal(Public(c, dec1))
	s := string(raw)
	for _, banned := range []string{`"cost"`, `"feeBP"`, `"marginBP"`, `"o-free"`, `"old"`, `"breakEven"`} {
		if strings.Contains(s, banned) {
			t.Errorf("public catalogue shows %s: %s", banned, s)
		}
	}
	if !strings.Contains(s, `"o-25"`) || !strings.Contains(s, `"db-xs"`) {
		t.Fatalf("public catalogue lost the offer: %s", s)
	}

	st := Staff(c)
	raw, _ = json.Marshal(st)
	s = string(raw)
	for _, want := range []string{`"cost"`, `"breakEven"`, `"actualBP"`, `"o-free"`, `"old"`} {
		if !strings.Contains(s, want) {
			t.Errorf("staff catalogue lacks %s", want)
		}
	}
	db := st.Items[0]
	if db.BreakEven != db.Item.BreakEven() || db.ActualBP <= 0 || db.ActualBP >= 10_000 {
		t.Fatalf("staff db-xs = %+v", db)
	}
}

func TestRegisterAndProduct(t *testing.T) {
	reset(t)
	if _, err := product(""); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("nothing registered: %v", err)
	}
	loss := origine()
	loss.Items[0].Price = loss.Items[0].Cost // below break-even once the fee is allowed for
	if err := Register(loss); err == nil {
		t.Fatal("a price below break-even was registered")
	}
	if err := Register(origine()); err != nil {
		t.Fatal(err)
	}
	if p, err := product(""); err != nil || p != "origine" {
		t.Fatalf("the only product: %q %v", p, err)
	}
	other := origine()
	other.Product = "octopus"
	if err := Register(other); err != nil {
		t.Fatal(err)
	}
	if _, err := product(""); !errors.Is(err, engine.ErrUnknownProduct) {
		t.Fatalf("two products, none named: %v", err)
	}
	if _, err := product("nope"); !errors.Is(err, engine.ErrUnknownProduct) {
		t.Fatalf("unknown product: %v", err)
	}
	if got := Products(); fmt.Sprint(got) != "[octopus origine]" {
		t.Fatalf("products = %v", got)
	}
}

func TestAuthorize(t *testing.T) {
	reset(t)
	ctx := context.Background()
	me := ntxctx.NTXContext{UserID: "u1", WorkspaceID: "ws1"}
	if err := authorize(ctx, ntxctx.NTXContext{UserID: "u1"}, "origine", Read); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("no workspace: %v", err)
	}
	if err := authorize(ctx, me, "origine", Read); err != nil {
		t.Fatalf("read without an authorizer: %v", err)
	}
	if err := authorize(ctx, me, "origine", Manage); !errors.Is(err, ErrForbidden) {
		t.Fatalf("manage without an authorizer: %v", err)
	}
	SetAuthorizer(func(_ context.Context, c ntxctx.NTXContext, _ string, act Action) error {
		if act == Manage && c.UserID != "owner" {
			return errors.New("only the owner manages billing")
		}
		return nil
	})
	err := authorize(ctx, me, "origine", Manage)
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "only the owner") {
		t.Fatalf("authorizer refusal: %v", err)
	}
	if err := authorize(ctx, ntxctx.NTXContext{UserID: "owner", WorkspaceID: "ws1"}, "origine", Manage); err != nil {
		t.Fatalf("owner: %v", err)
	}
}

func TestFailCodes(t *testing.T) {
	cases := map[error]int{
		ErrNoWorkspace:                                    http.StatusBadRequest,
		fmt.Errorf("%w: x", ErrForbidden):                 http.StatusForbidden,
		ErrNotConfigured:                                  http.StatusServiceUnavailable,
		engine.ErrNoSubscription:                          http.StatusNotFound,
		engine.ErrExists:                                  http.StatusConflict,
		engine.ErrDeleted:                                 http.StatusGone,
		engine.ErrCardRequired:                            http.StatusPaymentRequired,
		budget.ErrState:                                   http.StatusConflict,
		fmt.Errorf("%w: zzz", engine.ErrUnknownItem):      http.StatusBadRequest,
		fmt.Errorf("%w: o-free", engine.ErrNotOffered):    http.StatusBadRequest,
		errors.New("connection refused"):                  http.StatusInternalServerError,
		fmt.Errorf("%w: NGN", budget.ErrNoPrice):          http.StatusBadRequest,
		fmt.Errorf("%w: hourly", budget.ErrInvalid):       http.StatusBadRequest,
		fmt.Errorf("%w: x", engine.ErrUnknownProduct):     http.StatusBadRequest,
		fmt.Errorf("%w: o-99", engine.ErrUnknownBand):     http.StatusBadRequest,
		fmt.Errorf("%w: o-25", engine.ErrBandTooSmall):    http.StatusConflict,
		fmt.Errorf("wrapped: %w", engine.ErrCardRequired): http.StatusPaymentRequired,
		ErrStepUpRequired:                                 http.StatusForbidden,
		fmt.Errorf("host: %w", ErrStepUpTOTPRequired):     http.StatusForbidden,
	}
	for err, want := range cases {
		if got := fail(err).Code(); got != want {
			t.Errorf("%v → %d, want %d", err, got, want)
		}
	}
}

func dbFixture(t *testing.T) *gorm.DB {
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
	if err := (&migrations.CreateCapitalBudgets{}).Run((&sql.Query{}).With(&sql.Db{DB: db})); err != nil {
		t.Fatal(err)
	}
	if err := (&migrations.AddCapitalBudgetCharges{}).Run((&sql.Query{}).With(&sql.Db{DB: db})); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"Subscriptions", "Accounts", "Ledger", "Invoices", "Events", "Charges"} {
		if err := db.Exec(fmt.Sprintf(`TRUNCATE "CapitalBudget%s"`, tbl)).Error; err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestControllerFlow(t *testing.T) {
	db := dbFixture(t)
	reset(t)
	c := &BudgetController{svc: &BudgetService{gorm: db}}

	if got := c.Catalog(&CatalogDto{}).Code(); got != http.StatusServiceUnavailable {
		t.Fatalf("catalogue with nothing registered: %d", got)
	}
	if err := Register(origine()); err != nil {
		t.Fatal(err)
	}
	me := ntxctx.NTXContext{UserID: "u1", WorkspaceID: "ws-c"}
	status := func(name string, out types.Output, want int) response.Envelope {
		t.Helper()
		env := envelope(t, out)
		if out.Code() != want {
			t.Fatalf("%s: %d %s %s, want %d", name, out.Code(), env.Code, env.Message, want)
		}
		return env
	}

	env := status("catalog", c.Catalog(&CatalogDto{}), 200)
	if pub, ok := env.Data.(*budget.Catalog); !ok || len(pub.Bands) != 2 {
		t.Fatalf("public catalogue = %#v", env.Data)
	}
	status("staff catalog", c.StaffCatalog(&CatalogDto{Product: "origine"}), 200)
	status("summary before subscribing", c.Summary(&SummaryDto{NTX: me}), http.StatusNotFound)
	status("subscribe without an authorizer", c.Subscribe(&SubscribeDto{NTX: me, Band: "o-25"}), http.StatusForbidden)
	status("summary without a workspace", c.Summary(&SummaryDto{NTX: ntxctx.NTXContext{UserID: "u1"}}), http.StatusBadRequest)

	SetAuthorizer(func(context.Context, ntxctx.NTXContext, string, Action) error { return nil })
	status("subscribe with an unknown policy", c.Subscribe(&SubscribeDto{NTX: me, Band: "o-25", Policy: "sometimes"}), http.StatusBadRequest)
	status("subscribe to a hidden band", c.Subscribe(&SubscribeDto{NTX: me, Band: "o-free"}), http.StatusBadRequest)
	env = status("subscribe", c.Subscribe(&SubscribeDto{NTX: me, Band: "o-25"}), http.StatusCreated)
	if sub := env.Data.(*budget.Subscription); sub.State != budget.StateTrial {
		t.Fatalf("subscribed into %s", sub.State)
	}
	status("subscribe twice", c.Subscribe(&SubscribeDto{NTX: me, Band: "o-25"}), http.StatusConflict)

	status("record without a workspace", c.Record(&UsageDto{SKU: "minute", Qty: budget.Units(1)}), http.StatusBadRequest)
	status("record", c.Record(&UsageDto{Workspace: "ws-c", SKU: "minute", Qty: budget.Units(100), Key: "k1"}), 200)
	status("record again", c.Record(&UsageDto{Workspace: "ws-c", SKU: "minute", Qty: budget.Units(100), Key: "k1"}), 200)
	status("record hours of an hourly item", c.Record(&UsageDto{Workspace: "ws-c", SKU: "db-xs", Qty: budget.Units(2), Key: "h1"}), 200)
	status("record an unknown item", c.Record(&UsageDto{Workspace: "ws-c", SKU: "zzz", Qty: budget.Units(1)}), http.StatusBadRequest)
	status("start", c.Start(&UsageDto{Workspace: "ws-c", Entity: "db-1", SKU: "db-xs", Qty: budget.Units(1)}), 200)

	env = status("check", c.InternalCheck(&UsageDto{Workspace: "ws-c", SKU: "db-xs", Qty: budget.Units(1)}), 200)
	if d := env.Data.(budget.Decision); !d.Allow {
		t.Fatalf("check = %+v", d)
	}
	status("caller check", c.Check(&CheckDto{NTX: me, SKU: "minute", Qty: budget.Units(1)}), 200)

	env = status("summary", c.Summary(&SummaryDto{NTX: me}), 200)
	sum := env.Data.(*engine.Summary)
	if band := sum.Accounts[budget.BandBudget]; band == nil || band.Used == 0 {
		t.Fatalf("summary = %+v", sum)
	}

	status("card", c.Card(&UsageDto{Workspace: "ws-c"}), 200)
	status("upgrade", c.Upgrade(&BandDto{NTX: me, Band: "o-50"}), 200)
	status("upgrade to a smaller band", c.Upgrade(&BandDto{NTX: me, Band: "o-25"}), http.StatusBadRequest)
	status("downgrade", c.Downgrade(&BandDto{NTX: me, Band: "o-25"}), 200)
	status("policy", c.SetPolicy(&PolicyDto{NTX: me, Policy: "continue"}), 200)
	status("bad policy", c.SetPolicy(&PolicyDto{NTX: me, Policy: "sometimes"}), http.StatusBadRequest)
	status("invoices", c.Invoices(&InvoicesDto{NTX: me}), 200)
	status("staff summary", c.Workspace(&WorkspaceDto{Workspace: "ws-c"}), 200)
	status("stop", c.Stop(&UsageDto{Workspace: "ws-c", Entity: "db-1"}), 200)
	status("tick", c.Tick(&TickDto{}), 200)
}

type stripe struct{ declines int }

func (f *stripe) Name() string { return "stripe" }
func (f *stripe) Init(_, _, _, _, _, _ string, _ float64, _ string) (map[string]any, error) {
	return nil, nil
}
func (f *stripe) Verify(_, _, _, _ string, _ float64, _ string) (*payment.ProviderResponse, error) {
	return nil, nil
}
func (f *stripe) Charge(_ *capitalprovider.Provider, _, _, _, _ string, _ float64, _ string) (*payment.ProviderResponse, error) {
	if f.declines > 0 {
		f.declines--
		return &payment.ProviderResponse{Status: false, Code: "card_declined"}, nil
	}
	return &payment.ProviderResponse{Status: true}, nil
}

type oneCard struct{}

func (oneCard) Card(context.Context, string) (*capitalprovider.Provider, error) {
	return &capitalprovider.Provider{Name: "stripe", Type: "card", Currency: "usd"}, nil
}

func TestCollectorRoutes(t *testing.T) {
	db := dbFixture(t)
	reset(t)
	c := &BudgetController{svc: &BudgetService{gorm: db}}
	if err := Register(origine()); err != nil {
		t.Fatal(err)
	}
	SetAuthorizer(func(context.Context, ntxctx.NTXContext, string, Action) error { return nil })
	me := ntxctx.NTXContext{UserID: "u1", WorkspaceID: "ws-k"}
	if got := c.Collect(&TickDto{}).Code(); got != http.StatusServiceUnavailable {
		t.Fatalf("collect without a collector: %d", got)
	}
	if got := c.Charges(&InvoicesDto{NTX: me}).Code(); got != http.StatusServiceUnavailable {
		t.Fatalf("charges without a collector: %d", got)
	}
	e, err := Engine(db)
	if err != nil {
		t.Fatal(err)
	}
	pay := &stripe{declines: 1}
	SetCollector(collect.New(db, e, oneCard{}, "origine", pay).WithClock(clock))

	if out := c.Subscribe(&SubscribeDto{NTX: me, Band: "o-25"}); out.Code() != http.StatusCreated {
		t.Fatalf("subscribe: %d", out.Code())
	}
	if out := c.Card(&UsageDto{Workspace: "ws-k"}); out.Code() != 200 { // converts: the conversion charge is queued
		t.Fatalf("card: %d", out.Code())
	}
	res := envelope(t, c.Collect(&TickDto{})).Data.(collect.Result)
	if res.Declined != 1 {
		t.Fatalf("first collect = %+v", res)
	}
	// a new card: the declined charge is due again at once, and pays
	if out := c.Card(&UsageDto{Workspace: "ws-k"}); out.Code() != 200 {
		t.Fatalf("second card: %d", out.Code())
	}
	if res = envelope(t, c.Collect(&TickDto{})).Data.(collect.Result); res.Paid != 1 {
		t.Fatalf("second collect = %+v", res)
	}
	ch := envelope(t, c.Charges(&InvoicesDto{NTX: me})).Data.([]collect.Charge)
	if len(ch) != 1 || ch[0].State != collect.StatePaid || ch[0].Declines != 1 {
		t.Fatalf("charges = %+v", ch)
	}
}
