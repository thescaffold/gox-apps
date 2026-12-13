package budgets

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/thescaffold/gox-apps/libs/capital/app/payment"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/collect"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	"github.com/thescaffold/gox-apps/libs/capital/migrations"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"gorm.io/gorm"
)

// flakyRefund is Paystack's check whose refund fails at confirm and the first retry.
type flakyRefund struct {
	refundingFake
	fails int
}

func (f *flakyRefund) VerifyCheck(userID, clientID, workspaceID, reference string, amount float64, currency string) (*payment.ProviderResponse, error) {
	resp, err := f.refundingFake.VerifyCheck(userID, clientID, workspaceID, reference, amount, currency)
	if resp != nil && resp.Status {
		resp.Code = payment.CodeRefundFailed
	}
	return resp, err
}

func (f *flakyRefund) Refund(reference string, amount float64, currency string) (*payment.ProviderResponse, error) {
	if f.fails > 0 {
		f.fails--
		return nil, &payment.ProviderError{Provider: "paystack", Op: "refund", Err: errors.New("no answer")}
	}
	return f.refundingFake.Refund(reference, amount, currency)
}

func cardsFixture(t *testing.T) *gorm.DB {
	db := dbFixture(t)
	q := (&sql.Query{}).With(&sql.Db{DB: db})
	for _, m := range []sql.Migration{&migrations.CreateCapitalAccounts{}, &migrations.CreateCapitalProviders{}, &migrations.AddCapitalBudgetCardChecks{}} {
		if err := m.Run(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec(`TRUNCATE "CapitalAccounts", "CapitalProviders", "CapitalBudgetCardChecks"`).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { SetCardProviders("") })
	return db
}

func TestCardFlow(t *testing.T) {
	db := cardsFixture(t)
	reset(t)
	ctx := context.Background()
	c := &BudgetController{svc: &BudgetService{gorm: db}}
	if err := Register(origine()); err != nil {
		t.Fatal(err)
	}
	SetAuthorizer(func(context.Context, ntxctx.NTXContext, string, Action) error { return nil })
	ngn := &flakyRefund{refundingFake: refundingFake{providers.NewFake("paystack")}, fails: 1}
	SetCardProviders("octopus",
		CardProvider{Provider: providers.NewFake("stripe"), Currencies: []string{"USD"}, PublicKey: "pk_test", Fake: true},
		CardProvider{Provider: ngn, Currencies: []string{"NGN"}, Check: 100_00, Fake: true})
	if got := len(CardProviders()); got != 2 {
		t.Fatalf("card providers = %d", got)
	}

	me := ntxctx.NTXContext{UserID: "u1", WorkspaceID: "ws-card", User: map[string]any{"email": "owner@example.com"}}
	other := ntxctx.NTXContext{UserID: "u2", WorkspaceID: "ws-other", User: map[string]any{"email": "x@example.com"}}
	status := func(what string, out interface{ Code() int }, want int) {
		t.Helper()
		if got := out.Code(); got != want {
			t.Fatalf("%s: %d, want %d", what, got, want)
		}
	}

	if card := envelope(t, c.CardShow(&SummaryDto{NTX: me})).Data.(*CardView); card != nil {
		t.Fatalf("a card before any was saved: %+v", card)
	}
	status("subscribe", c.Subscribe(&SubscribeDto{NTX: me, Band: "o-25"}), http.StatusCreated)
	status("start without an email", c.CardStart(&CardStartDto{NTX: ntxctx.NTXContext{UserID: "u1", WorkspaceID: "ws-card"}}), http.StatusBadRequest)
	status("start in a currency nobody takes", c.CardStart(&CardStartDto{NTX: other, Currency: "EUR"}), http.StatusServiceUnavailable)

	setup := envelope(t, c.CardStart(&CardStartDto{NTX: me})).Data.(*CardSetup)
	if setup.Provider != "stripe" || setup.Check != payment.CheckSetup || setup.Amount != 0 || setup.Currency != "USD" ||
		setup.PublicKey != "pk_test" || !setup.Fake || setup.Reference == "" || setup.Email != "owner@example.com" {
		t.Fatalf("setup = %+v", setup)
	}
	status("confirm another workspace's check", c.CardConfirm(&CardConfirmDto{NTX: other, Reference: setup.Reference}), http.StatusBadRequest)
	status("confirm without a reference", c.CardConfirm(&CardConfirmDto{NTX: me}), http.StatusBadRequest)

	card := envelope(t, c.CardConfirm(&CardConfirmDto{NTX: me, Reference: setup.Reference})).Data.(*CardView)
	if card == nil || card.Provider != "stripe" || card.Brand != "visa" || card.Last4 != "4242" || card.Expiry != "12/2030" ||
		card.Currency != "USD" || card.RefundPending {
		t.Fatalf("card = %+v", card)
	}
	e, _ := Engine(db)
	sum, err := e.Get(ctx, "ws-card", "origine")
	if err != nil || sum.Subscription.State != budget.StateActive || !sum.Subscription.Card {
		t.Fatalf("the trial did not convert: %+v %v", sum.Subscription, err)
	}
	again := envelope(t, c.CardConfirm(&CardConfirmDto{NTX: me, Reference: setup.Reference})).Data.(*CardView)
	if again == nil || again.Last4 != "4242" {
		t.Fatalf("confirming twice = %+v", again)
	}

	// the collector charges the saved card
	saved, err := (collect.AccountCards{DB: db}).Card(ctx, "ws-card")
	if err != nil || saved.Name != "stripe" || saved.Currency != "USD" || saved.Token == nil || *saved.Token == "" {
		t.Fatalf("saved card = %+v %v", saved, err)
	}
	var first CardCheck
	db.Where(`"reference" = ?`, setup.Reference).Take(&first)

	// a second card is opened on the workspace's own customer, and replaces the first
	setup2 := envelope(t, c.CardStart(&CardStartDto{NTX: me})).Data.(*CardSetup)
	var second CardCheck
	db.Where(`"reference" = ?`, setup2.Reference).Take(&second)
	if first.Customer == "" || second.Customer != first.Customer {
		t.Fatalf("customers: %q then %q", first.Customer, second.Customer)
	}
	status("confirm the second", c.CardConfirm(&CardConfirmDto{NTX: me, Reference: setup2.Reference}), 200)
	var n int64
	db.Table(`"CapitalProviders"`).Where(`"primary" = true AND "deleted_at" IS NULL`).Count(&n)
	if n != 1 {
		t.Fatalf("%d primary cards", n)
	}

	// Paystack: a check that takes ₦100 and gives it back; a refund that fails is tried again
	ng := ntxctx.NTXContext{UserID: "u3", WorkspaceID: "ws-ng", User: map[string]any{"email": "ng@example.com"}}
	ps := envelope(t, c.CardStart(&CardStartDto{NTX: ng, Currency: "ngn"})).Data.(*CardSetup)
	if ps.Provider != "paystack" || ps.Check != payment.CheckRefund || ps.Amount != 100_00 || ps.Currency != "NGN" {
		t.Fatalf("paystack setup = %+v", ps)
	}
	ngCard := envelope(t, c.CardConfirm(&CardConfirmDto{NTX: ng, Reference: ps.Reference})).Data.(*CardView)
	if ngCard == nil || ngCard.Provider != "paystack" || !ngCard.RefundPending { // no subscription yet: the card waits
		t.Fatalf("paystack card = %+v", ngCard)
	}
	if done, err := RetryRefunds(ctx, db, 10); err != nil || done != 0 {
		t.Fatalf("first retry: %d %v", done, err)
	}
	status("collect", func() interface{ Code() int } {
		SetCollector(collect.New(db, e, collect.AccountCards{DB: db}, "octopus", CardProviders()...).WithClock(clock))
		return c.Collect(&TickDto{})
	}(), 200)
	var chk CardCheck
	db.Where(`"reference" = ?`, ps.Reference).Take(&chk)
	if chk.State != CheckRefunded {
		t.Fatalf("after collect the check is %s (%s)", chk.State, chk.Message)
	}
	if v, _ := ShowCard(ctx, db, "ws-ng"); v == nil || v.RefundPending {
		t.Fatalf("paystack card after the refund = %+v", v)
	}
	if _, err := e.Get(ctx, "ws-ng", "origine"); !errors.Is(err, engine.ErrNoSubscription) {
		t.Fatalf("ws-ng: %v", err)
	}
}

// TestCardStepUp: with the host's step-up check set, a card check opens only once the caller has
// confirmed it is them; the refusal says which code to ask for.
func TestCardStepUp(t *testing.T) {
	db := cardsFixture(t)
	reset(t)
	c := &BudgetController{svc: &BudgetService{gorm: db}}
	if err := Register(origine()); err != nil {
		t.Fatal(err)
	}
	SetAuthorizer(func(context.Context, ntxctx.NTXContext, string, Action) error { return nil })
	SetCardProviders("octopus", CardProvider{Provider: providers.NewFake("stripe"), Currencies: []string{"USD"}, Fake: true})
	me := ntxctx.NTXContext{UserID: "u1", WorkspaceID: "ws-step", User: map[string]any{"email": "owner@example.com"}}
	if out := c.Subscribe(&SubscribeDto{NTX: me, Band: "o-25"}); out.Code() != http.StatusCreated {
		t.Fatalf("subscribe: %d", out.Code())
	}
	var asked []string
	SetStepUp(func(_ context.Context, caller ntxctx.NTXContext, token string) error {
		asked = append(asked, caller.UserID+":"+token)
		switch token {
		case "fresh":
			return nil
		case "backup-code":
			return fmt.Errorf("host: %w", ErrStepUpTOTPRequired)
		case "down":
			return errors.New("identity is down")
		}
		return ErrStepUpRequired
	})
	for _, tc := range []struct {
		token string
		code  int
		err   string
	}{
		{"", http.StatusForbidden, "step_up_required"},
		{"stale", http.StatusForbidden, "step_up_required"},
		{"backup-code", http.StatusForbidden, "step_up_totp_required"},
		{"down", http.StatusServiceUnavailable, "step_up_unavailable"},
		{"fresh", http.StatusCreated, ""},
	} {
		out := c.CardStart(&CardStartDto{NTX: me, StepUp: tc.token})
		if out.Code() != tc.code {
			t.Fatalf("token %q: %d, want %d", tc.token, out.Code(), tc.code)
		}
		if tc.err != "" {
			if got := envelope(t, out).Code; got != tc.err {
				t.Fatalf("token %q: code %q, want %q", tc.token, got, tc.err)
			}
		}
	}
	if len(asked) != 5 || asked[0] != "u1:" {
		t.Fatalf("asked = %v", asked)
	}
	// A caller the authorizer refuses is refused before anyone is asked for a code.
	SetAuthorizer(func(context.Context, ntxctx.NTXContext, string, Action) error { return ErrForbidden })
	if out := c.CardStart(&CardStartDto{NTX: me, StepUp: "fresh"}); out.Code() != http.StatusForbidden || len(asked) != 5 {
		t.Fatalf("refused caller: %d, asked %v", out.Code(), asked)
	}
}

func TestCardProvidersFromEnv(t *testing.T) {
	t.Setenv("PAYMENTS_FAKE", "1")
	ps := CardProvidersFromEnv()
	if len(ps) != 2 || ps[0].Provider.Name() != "stripe" || ps[1].Provider.Name() != "paystack" || ps[1].Check != 100_00 {
		t.Fatalf("fake providers = %+v", ps)
	}
	if _, ok := ps[1].Provider.(payment.CustomerCardChecker); !ok {
		t.Fatal("the fake Paystack is not a card checker")
	}
	t.Setenv("PAYMENTS_FAKE", "")
	t.Setenv("STR_SECRET_KEY", "")
	t.Setenv("PSK_SECRET_KEY", "")
	if ps := CardProvidersFromEnv(); len(ps) != 0 {
		t.Fatalf("no keys: %+v", ps)
	}
}

func TestBrandOf(t *testing.T) {
	for _, tc := range []struct {
		meta map[string]any
		want string
	}{
		{map[string]any{"brand": "mastercard", "first6": "visa"}, "mastercard"},
		{map[string]any{"first6": "visa"}, "visa"},
		{map[string]any{"first6": "408408", "type": "visa "}, "visa "},
		{map[string]any{"first6": "408408"}, ""},
	} {
		if got := brandOf(tc.meta); got != tc.want {
			t.Errorf("brandOf(%v) = %q, want %q", tc.meta, got, tc.want)
		}
	}
}

func TestBillingEmailFallback(t *testing.T) {
	reset(t)
	ctx := context.Background()
	none := ntxctx.NTXContext{UserID: "u1", WorkspaceID: "ws-1"}
	token := ntxctx.NTXContext{UserID: "u1", WorkspaceID: "ws-1", User: map[string]any{"email": "me@example.com"}}
	if got := emailOf(ctx, none, ""); got != "" {
		t.Fatalf("no email, no fallback = %q", got)
	}
	SetBillingEmail(func(_ context.Context, c ntxctx.NTXContext) string {
		return " " + c.UserID + "@product.test "
	})
	for _, tc := range []struct {
		what  string
		ntx   ntxctx.NTXContext
		asked string
		want  string
	}{
		{"asked wins", token, "asked@example.com", "asked@example.com"},
		{"the token's email next", token, "", "me@example.com"},
		{"an empty token email falls back", ntxctx.NTXContext{UserID: "u1", User: map[string]any{"email": ""}}, "", "u1@product.test"},
		{"no token email falls back", none, "", "u1@product.test"},
	} {
		if got := emailOf(ctx, tc.ntx, tc.asked); got != tc.want {
			t.Fatalf("%s: %q, want %q", tc.what, got, tc.want)
		}
	}
}
