package collect

import (
	"strings"
	"testing"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
)

// strict is a provider that, like Paystack, takes a reference once: asked again under one it has
// seen, it answers with what became of the first charge, whatever card is offered.
type strict struct {
	*fake
	seen map[string]*payment.ProviderResponse
}

func (s *strict) Charge(c *capitalprovider.Provider, u, cl, ws, ref string, amount float64, cur string) (*payment.ProviderResponse, error) {
	if r, ok := s.seen[ref]; ok {
		return r, nil
	}
	r, err := s.fake.Charge(c, u, cl, ws, ref, amount, cur)
	if err == nil {
		s.seen[ref] = r
	}
	return r, err
}

// A declined charge is really tried again: under a new reference, since the provider would
// otherwise only repeat its first answer.
func TestADeclineIsRetriedUnderANewReference(t *testing.T) {
	r := setup(t)
	r.col.providers["stripe"] = &strict{fake: r.pay, seen: map[string]*payment.ProviderResponse{}}
	r.subscribe(t, "ws1")
	first := r.charges(t, "ws1")[0].Reference
	r.pay.script("declined", "paid")
	if res := r.run(t); res.Declined != 1 {
		t.Fatalf("first try = %+v", res)
	}
	if _, err := r.col.Retry(ctx, "ws1"); err != nil { // a new card was saved
		t.Fatal(err)
	}
	if res := r.run(t); res.Paid != 1 {
		t.Fatalf("with a new card = %+v", res)
	}
	paid := r.charges(t, "ws1")[0]
	if paid.Reference == first || r.pay.last().ref != paid.Reference {
		t.Fatalf("reference %q after %q; charged under %q", paid.Reference, first, r.pay.last().ref)
	}
}

// reader is a provider that can say what became of a charge.
type reader struct {
	*fake
	answer *payment.ProviderResponse // nil: it has no such charge
	err    error
	asked  []string
}

func (s *reader) Settled(_ *capitalprovider.Provider, ref string, _ float64, _ string) (*payment.ProviderResponse, error) {
	s.asked = append(s.asked, ref)
	return s.answer, s.err
}

// A charge that has not settled is read, not made again: Stripe forgets an idempotency key after a
// day, and a new card would be another request altogether.
func TestAnUnsettledChargeIsReadNotChargedAgain(t *testing.T) {
	r := setup(t)
	p := &reader{fake: r.pay, answer: &payment.ProviderResponse{Code: payment.CodePending}}
	r.col.providers["stripe"] = p
	r.subscribe(t, "ws1")
	r.pay.script("unknown")
	r.run(t)
	ref := r.charges(t, "ws1")[0].Reference
	r.clk.add(15 * time.Minute)
	if res := r.run(t); res.Pending != 1 {
		t.Fatalf("read as pending = %+v", res)
	}
	r.clk.add(30 * time.Hour)
	p.answer = &payment.ProviderResponse{Status: true}
	if res := r.run(t); res.Paid != 1 {
		t.Fatalf("read as paid = %+v", res)
	}
	if r.pay.n() != 1 || len(p.asked) != 2 || p.asked[0] != ref || p.asked[1] != ref {
		t.Fatalf("charged %d times, read %v", r.pay.n(), p.asked)
	}
}

// What the provider never received is charged, under the same reference; no answer to the reading
// leaves it for later.
func TestAChargeTheProviderNeverGotIsMade(t *testing.T) {
	r := setup(t)
	p := &reader{fake: r.pay}
	r.col.providers["stripe"] = p
	r.subscribe(t, "ws1")
	r.pay.script("unknown")
	r.run(t)
	p.err = &payment.ProviderError{Provider: "stripe", Op: "charge"}
	r.clk.add(15 * time.Minute)
	if res := r.run(t); res.Unknown != 1 || r.pay.n() != 1 {
		t.Fatalf("no answer to the reading = %+v, charged %d times", res, r.pay.n())
	}
	p.err = nil
	r.clk.add(15 * time.Minute)
	if res := r.run(t); res.Paid != 1 || r.pay.n() != 2 || r.pay.calls[0].ref != r.pay.calls[1].ref {
		t.Fatalf("%+v, calls %+v", res, r.pay.calls)
	}
}

func TestReferencesNameTheProduct(t *testing.T) {
	r := setup(t)
	r.subscribe(t, "ws1")
	ref := r.charges(t, "ws1")[0].Reference
	if !strings.HasPrefix(ref, "origine-bud-") || !strings.HasSuffix(ref, "-1") || len(ref) > 64 ||
		strings.Trim(ref, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		t.Fatalf("reference %q", ref)
	}
}
