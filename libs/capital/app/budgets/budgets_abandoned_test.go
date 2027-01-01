package budgets

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/app/payment"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
)

// till is a Paystack whose checks are paid, or not, as the test says, and that counts refunds.
type till struct {
	refundingFake
	paid     map[string]bool
	refunded map[string]int
	opened   []payment.OpenInput
}

func (p *till) Paid(reference string) (*payment.Taken, error) {
	if !p.paid[reference] {
		return &payment.Taken{Message: "Transaction reference not found"}, nil
	}
	return &payment.Taken{Paid: true, Amount: 100_00, Currency: "NGN", Channel: "card"}, nil
}

func (p *till) Refund(reference string, amount float64, currency string) (*payment.ProviderResponse, error) {
	p.refunded[reference]++
	return p.refundingFake.Refund(reference, amount, currency)
}

func (p *till) Open(in payment.OpenInput) (string, error) {
	p.opened = append(p.opened, in)
	return "ac_1", nil
}

// A browser that can go on with a check the server opened gets its access code; one that says
// nothing opens it itself, as before.
func TestCheckOpenedByTheServer(t *testing.T) {
	db := cardsFixture(t)
	reset(t)
	if err := Register(origine()); err != nil {
		t.Fatal(err)
	}
	p := &till{refundingFake: refundingFake{providers.NewFake("paystack")}}
	SetCardProviders("octopus", CardProvider{Provider: p, Currencies: []string{"NGN"}, Check: 100_00, Fake: true})
	e, err := Engine(db)
	if err != nil {
		t.Fatal(err)
	}
	me := ntxctx.NTXContext{UserID: "u1", WorkspaceID: "ws-open", User: map[string]any{"email": "a@example.com"}}
	s, err := StartCard(context.Background(), db, e, me, "origine", CardStartDto{Currency: "NGN"})
	if err != nil || s.AccessCode != "" || len(p.opened) != 0 {
		t.Fatalf("without resume: %+v, %v", s, err)
	}
	s, err = StartCard(context.Background(), db, e, me, "origine", CardStartDto{Currency: "NGN", Resume: true})
	if err != nil || s.AccessCode != "ac_1" || len(p.opened) != 1 {
		t.Fatalf("with resume: %+v, %v", s, err)
	}
	if in := p.opened[0]; in.Reference != s.Reference || in.Product != "octopus" || in.Amount != 100_00 || in.Currency != "NGN" ||
		in.Email != "a@example.com" || len(in.Channels) != 1 || in.Channels[0] != "card" {
		t.Fatalf("opened %+v", in)
	}
}

// A check that was paid, and whose page was closed before it was confirmed, is given back: nothing
// else would notice. One nobody paid is let go in the end.
func TestAnAbandonedCheckIsGivenBack(t *testing.T) {
	db := cardsFixture(t)
	reset(t)
	ctx := context.Background()
	if err := Register(origine()); err != nil {
		t.Fatal(err)
	}
	p := &till{refundingFake: refundingFake{providers.NewFake("paystack")}, paid: map[string]bool{}, refunded: map[string]int{}}
	SetCardProviders("octopus", CardProvider{Provider: p, Currencies: []string{"NGN"}, Check: 100_00, Fake: true})
	e, err := Engine(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	old := clock
	clock = func() time.Time { return now }
	t.Cleanup(func() { clock = old })
	open := func(ws string) string {
		t.Helper()
		s, err := StartCard(ctx, db, e, ntxctx.NTXContext{UserID: "u1", WorkspaceID: ws, User: map[string]any{"email": ws + "@example.com"}}, "origine", CardStartDto{Currency: "NGN"})
		if err != nil {
			t.Fatal(err)
		}
		return s.Reference
	}
	state := func(ref string) string {
		t.Helper()
		var chk CardCheck
		if err := db.Where(`"reference" = ?`, ref).Take(&chk).Error; err != nil {
			t.Fatal(err)
		}
		return chk.State
	}
	pass := func(after time.Duration) {
		t.Helper()
		now = now.Add(after)
		if _, err := RetryRefunds(ctx, db, 20); err != nil {
			t.Fatal(err)
		}
	}
	closed, unpaid := open("ws-closed"), open("ws-unpaid")
	p.paid[closed] = true

	pass(30 * time.Minute) // its owner may still be at it
	if p.refunded[closed] != 0 || state(closed) != CheckOpen {
		t.Fatalf("given back after half an hour: %s", state(closed))
	}
	pass(31 * time.Minute)
	if p.refunded[closed] != 1 || state(closed) != CheckRefunded {
		t.Fatalf("an abandoned check: %s, refunded %d times", state(closed), p.refunded[closed])
	}
	// its owner comes back after all: told so, rather than shown no card
	late := ntxctx.NTXContext{UserID: "u1", WorkspaceID: "ws-closed"}
	if _, err := ConfirmCard(ctx, db, e, late, "origine", closed); !errors.Is(err, ErrCardDeclined) {
		t.Fatalf("confirmed after it was given back: %v", err)
	}
	pass(time.Hour)
	if p.refunded[closed] != 1 || p.refunded[unpaid] != 0 || state(unpaid) != CheckOpen {
		t.Fatalf("refunds %v, the unpaid one is %s", p.refunded, state(unpaid))
	}
	pass(8 * 24 * time.Hour)
	if state(unpaid) != "expired" || p.refunded[unpaid] != 0 {
		t.Fatalf("the unpaid check is %s, refunds %v", state(unpaid), p.refunded)
	}
}
