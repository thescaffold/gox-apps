package tests

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/app/payment"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
)

func TestRoutes(t *testing.T) {
	r, err := payment.ParseRoutes(" ngn:Paystack , GHS:paystack,*:stripe")
	if err != nil {
		t.Fatal(err)
	}
	for cur, want := range map[string]string{"NGN": "paystack", "ngn": "paystack", "GHS": "paystack", "USD": "stripe", "": "", "*": "", "DOLLARS": ""} {
		if got := r.For(cur); got != want {
			t.Errorf("%q goes to %q, want %q", cur, got, want)
		}
	}
	only, _ := payment.ParseRoutes("NGN:paystack")
	if only.For("USD") != "" {
		t.Error("a currency nobody was named for")
	}
	for _, bad := range []string{"NGN", "NGN:", "naira:paystack", "NGN:a,NGN:b", "*:a,*:b"} {
		if _, err := payment.ParseRoutes(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

func TestMerchantsFromEnv(t *testing.T) {
	for _, k := range []string{"PAYMENTS_ROUTES", "PAYMENTS_FAKE", "PSK_SECRET_KEY", "STR_SECRET_KEY"} {
		t.Setenv(k, "")
	}
	m, err := providers.MerchantsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.For("NGN"); ok {
		t.Error("a provider with no keys set")
	}
	t.Setenv("PSK_SECRET_KEY", "k")
	t.Setenv("PSK_PUBLIC_KEY", "pk")
	if m, _ = providers.MerchantsFromEnv(); m == nil {
		t.Fatal("no merchants")
	}
	if r, ok := m.For("NGN"); !ok || r.Provider.Name() != "paystack" || r.PublicKey != "pk" || r.Fake {
		t.Errorf("naira = %+v %v", r, ok)
	}
	if _, ok := m.For("USD"); ok {
		t.Error("dollars with no Stripe")
	}
	t.Setenv("PAYMENTS_FAKE", "1")
	t.Setenv("PAYMENTS_ROUTES", "*:paystack")
	m, _ = providers.MerchantsFromEnv()
	if r, ok := m.For("USD"); !ok || r.Provider.Name() != "paystack" || !r.Fake {
		t.Errorf("dollars by another route = %+v %v", r, ok)
	}
	t.Setenv("PAYMENTS_ROUTES", "nonsense")
	if _, err := providers.MerchantsFromEnv(); err == nil {
		t.Error("routes nobody can read")
	}
}

func write(w http.ResponseWriter, code int, v any) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

var purchase = payment.Purchase{Reference: "shop-pay-1", Product: "shop", Workspace: "ws1", User: "u1", Email: "buyer@example.com", Description: "A course",
	Amount: 1_500_000, Currency: "NGN", Account: "ACCT_1", Fee: 75_000, Channels: []string{"card", "bank_transfer"}, Meta: map[string]string{"order": "o1"}}

func TestPaystackMerchant(t *testing.T) {
	tx := map[string]any{"id": 4099260516.0, "reference": "shop-pay-1", "status": "success", "amount": 1_500_000, "currency": "NGN", "channel": "bank_transfer",
		"fees": 32_500, "paid_at": "2027-01-02T10:00:00.000Z", "subaccount": map[string]any{"subaccount_code": "ACCT_1"},
		"metadata": map[string]any{"product": "shop", "data": map[string]any{"order": "o1"}}}
	refunds := []any{}
	s, url := newStandIn(t, func(w http.ResponseWriter, r *http.Request, body string) {
		in := map[string]any{}
		_ = json.Unmarshal([]byte(body), &in)
		switch {
		case r.URL.Path == "/transaction/initialize" && in["reference"] == "used":
			write(w, 400, map[string]any{"status": false, "message": "Duplicate Transaction Reference"})
		case r.URL.Path == "/transaction/initialize":
			write(w, 200, map[string]any{"status": true, "data": map[string]any{"access_code": "ac_1", "reference": in["reference"]}})
		case r.URL.Path == "/transaction/verify/shop-pay-1":
			write(w, 200, map[string]any{"status": true, "data": tx})
		case strings.HasPrefix(r.URL.Path, "/transaction/verify/"):
			write(w, 400, map[string]any{"status": false, "message": "Transaction reference not found.", "code": "transaction_not_found"})
		case r.URL.Path == "/refund" && r.Method == "GET":
			write(w, 200, map[string]any{"status": true, "data": refunds})
		case r.URL.Path == "/refund":
			rf := map[string]any{"id": 9.0, "amount": in["amount"], "status": "pending", "merchant_note": in["merchant_note"]}
			refunds = append(refunds, rf)
			write(w, 200, map[string]any{"status": true, "data": rf})
		case r.URL.Path == "/subaccount" || r.URL.Path == "/subaccount/ACCT_1":
			write(w, 200, map[string]any{"status": true, "data": map[string]any{"subaccount_code": "ACCT_1", "business_name": "A school", "settlement_bank": "A Bank",
				"account_number": "0123456789", "active": true, "is_verified": false, "currency": "NGN", "metadata": `{"product":"shop"}`}})
		case r.URL.Path == "/bank" && r.URL.Query().Get("next") == "":
			write(w, 200, map[string]any{"status": true, "data": []any{map[string]any{"code": "001", "name": "One", "active": true}}, "meta": map[string]any{"next": "p2"}})
		case r.URL.Path == "/bank":
			write(w, 200, map[string]any{"status": true, "data": []any{map[string]any{"code": "002", "name": "Two"}, map[string]any{"code": "003", "name": "Shut", "active": false}}})
		case r.URL.Path == "/bank/resolve":
			write(w, 200, map[string]any{"status": true, "data": map[string]any{"account_name": "A SCHOOL LTD"}})
		default:
			write(w, 500, map[string]any{"message": "no " + r.URL.Path})
		}
	})
	t.Setenv("PSK_BASE_URL", url)
	t.Setenv("PSK_SECRET_KEY", "k")
	p := providers.NewPaystack()

	open, err := p.OpenPurchase(purchase)
	if err != nil || open.AccessCode != "ac_1" || open.ID != "shop-pay-1" {
		t.Fatalf("open = %+v %v", open, err)
	}
	req, _ := s.last("POST", "/transaction/initialize")
	var sent map[string]any
	_ = json.Unmarshal([]byte(req.Body), &sent)
	if sent["subaccount"] != "ACCT_1" || sent["bearer"] != "subaccount" || sent["transaction_charge"] != 75_000.0 || sent["amount"] != 1_500_000.0 {
		t.Errorf("sent = %v", sent)
	}
	if meta, _ := sent["metadata"].(map[string]any); meta["product"] != "shop" {
		t.Errorf("custom data = %v", sent["metadata"])
	}
	free := purchase
	free.Fee = 0
	if _, err := p.OpenPurchase(free); err != nil {
		t.Fatal(err)
	}
	if req, _ = s.last("POST", "/transaction/initialize"); strings.Contains(req.Body, "transaction_charge") {
		t.Error("no fee still sends a charge: Paystack would read 0 as its own rule")
	}
	used := purchase
	used.Reference = "used"
	if _, err := p.OpenPurchase(used); !payment.IsReferenceUsed(err) || !payment.Refusal(err) {
		t.Errorf("a used reference: %v", err)
	}

	got, err := p.ReadPurchase("shop-pay-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != payment.PurchasePaid || got.Account != "ACCT_1" || got.ProviderFee != 32_500 || !got.FeeKnown || got.Transaction != "4099260516" ||
		got.Meta["order"] != "o1" || got.PaidAt.IsZero() || got.PaidFor(purchase) != nil {
		t.Errorf("read = %+v, %v", got, got.PaidFor(purchase))
	}
	for name, c := range map[string]struct {
		change func(p *payment.Purchase)
		err    error
	}{
		"another product":  {func(p *payment.Purchase) { p.Product = "other" }, payment.ErrNotOurs},
		"another payment":  {func(p *payment.Purchase) { p.Reference = "x" }, payment.ErrOtherPayment},
		"another currency": {func(p *payment.Purchase) { p.Currency = "USD" }, payment.ErrWrongCurrency},
		"a higher price":   {func(p *payment.Purchase) { p.Amount++ }, payment.ErrWrongAmount},
		"another account":  {func(p *payment.Purchase) { p.Account = "ACCT_2" }, payment.ErrWrongAccount},
	} {
		in := purchase
		c.change(&in)
		if err := got.PaidFor(in); !errors.Is(err, c.err) {
			t.Errorf("%s: %v, want %v", name, err, c.err)
		}
	}
	tx["metadata"] = ""
	if got, _ = p.ReadPurchase("shop-pay-1", ""); got.Ours("shop") || !errors.Is(got.PaidFor(purchase), payment.ErrNotOurs) {
		t.Error("a payment with no tag was taken for ours")
	}
	for status, want := range map[string]string{"abandoned": payment.PurchaseOpen, "ongoing": payment.PurchaseOpen, "pending": payment.PurchasePending,
		"failed": payment.PurchaseFailed, "reversed": payment.PurchaseReversed} {
		tx["status"] = status
		if got, _ = p.ReadPurchase("shop-pay-1", ""); got.State != want {
			t.Errorf("%s is %s, want %s", status, got.State, want)
		}
	}
	if got, err = p.ReadPurchase("never", ""); err != nil || got.State != payment.PurchaseUnknown {
		t.Errorf("a payment nobody made = %+v %v", got, err)
	}

	back := payment.RefundInput{Reference: "shop-ref-1", Transaction: "4099260516", Amount: 500_000, Currency: "NGN", Reason: "left early"}
	for i := 0; i < 2; i++ {
		if r, err := p.RefundPurchase(back); err != nil || r.State != payment.RefundPending || r.Amount != 500_000 {
			t.Fatalf("refund = %+v %v", r, err)
		}
	}
	if n := s.count("POST", "/refund"); n != 1 {
		t.Errorf("%d refunds were made under one reference", n)
	}
	refunds[0].(map[string]any)["status"] = "processed"
	if r, _ := p.ReadRefund(back); r.State != payment.RefundDone {
		t.Errorf("refund = %+v", r)
	}
	if r, _ := p.ReadRefund(payment.RefundInput{Reference: "shop-ref-2", Transaction: "4099260516"}); r.State != payment.RefundUnknown {
		t.Errorf("a refund nobody made = %+v", r)
	}

	acc, err := p.CreateAccount(payment.AccountInput{Product: "shop", Workspace: "ws1", Name: "A school", Bank: "001", Number: "0123456789"})
	if err != nil || acc.ID != "ACCT_1" || !acc.Ready || acc.Last4 != "6789" || acc.Product != "shop" {
		t.Errorf("account = %+v %v", acc, err)
	}
	if acc, err = p.ReadAccount("ACCT_1"); err != nil || !acc.Ready || acc.Verified {
		t.Errorf("account read = %+v %v", acc, err)
	}
	if banks, err := p.Banks("NGN"); err != nil || len(banks) != 2 {
		t.Errorf("banks = %v %v", banks, err)
	}
	if name, err := p.ResolveBank("001", "0123456789"); err != nil || name != "A SCHOOL LTD" {
		t.Errorf("resolved = %q %v", name, err)
	}
	if _, err := p.AccountLink("ACCT_1", "", ""); !errors.Is(err, payment.ErrNotSupported) {
		t.Errorf("link = %v", err)
	}
}

func TestStripeMerchant(t *testing.T) {
	session := map[string]any{"id": "cs_1", "client_secret": "cs_secret", "client_reference_id": "shop-pay-2", "status": "complete", "payment_status": "paid",
		"amount_total": 12_000, "currency": "usd", "metadata": map[string]any{"product": "shop", "order": "o1", "reference": "shop-pay-2"},
		"payment_intent": map[string]any{"id": "pi_1", "status": "succeeded", "application_fee_amount": 600, "latest_charge": map[string]any{"id": "ch_1", "amount": 12_000,
			"amount_refunded": 0, "created": 1_798_800_000, "payment_method_details": map[string]any{"type": "card"}, "balance_transaction": map[string]any{"currency": "usd", "fee": 978,
				"fee_details": []any{map[string]any{"type": "stripe_fee", "amount": 378}, map[string]any{"type": "application_fee", "amount": 600}}}}}}
	account := map[string]any{"id": "acct_1", "charges_enabled": false, "payouts_enabled": false, "details_submitted": false, "country": "GB", "default_currency": "gbp",
		"metadata": map[string]any{"product": "shop"}, "requirements": map[string]any{"currently_due": []any{"external_account"}, "disabled_reason": "requirements.past_due"}}
	refunds := []any{}
	on := map[string]string{}
	s, url := newStandIn(t, func(w http.ResponseWriter, r *http.Request, body string) {
		on[r.Method+" "+r.URL.Path] = r.Header.Get("Stripe-Account")
		switch {
		case r.URL.Path == "/v1/checkout/sessions":
			write(w, 200, session)
		case r.URL.Path == "/v1/checkout/sessions/cs_1":
			write(w, 200, session)
		case r.URL.Path == "/v1/refunds" && r.Method == "GET":
			write(w, 200, map[string]any{"data": refunds})
		case r.URL.Path == "/v1/refunds":
			rf := map[string]any{"id": "re_1", "amount": 4_000, "status": "succeeded", "metadata": map[string]any{"reference": "shop-ref-1"}}
			refunds = append(refunds, rf)
			write(w, 200, rf)
		case r.URL.Path == "/v1/accounts" || r.URL.Path == "/v1/accounts/acct_1":
			write(w, 200, account)
		case r.URL.Path == "/v1/account_links":
			write(w, 200, map[string]any{"url": "https://connect.stripe.example/x"})
		default:
			write(w, 404, map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": "resource_missing", "message": "No such thing"}})
		}
	})
	t.Setenv("STR_BASE_URL", url)
	t.Setenv("STR_SECRET_KEY", "k")
	p := providers.NewStripe()
	in := purchase
	in.Reference, in.Currency, in.Amount, in.Fee, in.Account, in.Channels = "shop-pay-2", "USD", 12_000, 600, "acct_1", nil
	in.Expires = time.Unix(1_798_900_000, 0)
	open, err := p.OpenPurchase(in)
	if err != nil || open.ID != "cs_1" || open.Secret != "cs_secret" {
		t.Fatalf("open = %+v %v", open, err)
	}
	req, _ := s.last("POST", "/v1/checkout/sessions")
	f := req.Form()
	if on["POST /v1/checkout/sessions"] != "acct_1" || req.Idempotency != "open:shop-pay-2" {
		t.Errorf("opened on %q under %q", on["POST /v1/checkout/sessions"], req.Idempotency)
	}
	for k, want := range map[string]string{"mode": "payment", "ui_mode": "custom", "payment_intent_data[application_fee_amount]": "600", "metadata[product]": "shop",
		"payment_intent_data[metadata][product]": "shop", "metadata[order]": "o1", "line_items[0][price_data][unit_amount]": "12000", "client_reference_id": "shop-pay-2",
		"expires_at": "1798900000", "adaptive_pricing[enabled]": "false"} {
		if got := f.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	got, err := p.ReadPurchase("cs_1", "acct_1")
	if err != nil || got.PaidFor(in) != nil || got.ProviderFee != 378 || !got.FeeKnown || got.Transaction != "pi_1" || got.Channel != "card" || got.Meta["order"] != "o1" {
		t.Errorf("read = %+v %v %v", got, err, got.PaidFor(in))
	}
	pi := session["payment_intent"].(map[string]any)
	charge := pi["latest_charge"].(map[string]any)
	charge["disputed"] = true
	if was := got.Disputed; was {
		t.Error("disputed before anybody did")
	}
	if got, _ = p.ReadPurchase("cs_1", "acct_1"); !got.Disputed || got.State != payment.PurchasePaid {
		t.Errorf("a disputed payment = %+v", got)
	}
	pi["latest_charge"].(map[string]any)["balance_transaction"].(map[string]any)["currency"] = "gbp"
	if got, _ = p.ReadPurchase("cs_1", "acct_1"); got.FeeKnown {
		t.Error("a fee in another currency was taken for the payment's")
	}
	for _, c := range []struct{ status, paid, intent, want string }{{"open", "unpaid", "requires_payment_method", payment.PurchaseOpen}, {"expired", "unpaid", "", payment.PurchaseFailed},
		{"complete", "unpaid", "processing", payment.PurchasePending}, {"complete", "unpaid", "requires_payment_method", payment.PurchaseFailed}} {
		session["status"], session["payment_status"], pi["status"] = c.status, c.paid, c.intent
		if got, _ = p.ReadPurchase("cs_1", "acct_1"); got.State != c.want {
			t.Errorf("%+v is %s", c, got.State)
		}
	}
	if got, err = p.ReadPurchase("cs_9", "acct_1"); err != nil || got.State != payment.PurchaseUnknown {
		t.Errorf("a session nobody made = %+v %v", got, err)
	}

	back := payment.RefundInput{Reference: "shop-ref-1", Transaction: "pi_1", Account: "acct_1", Amount: 4_000, Currency: "USD", ReturnFee: true}
	for i := 0; i < 2; i++ {
		if r, err := p.RefundPurchase(back); err != nil || r.State != payment.RefundDone || r.Amount != 4_000 {
			t.Fatalf("refund = %+v %v", r, err)
		}
	}
	if s.count("POST", "/v1/refunds") != 1 || on["POST /v1/refunds"] != "acct_1" {
		t.Errorf("%d refunds, on %q", s.count("POST", "/v1/refunds"), on["POST /v1/refunds"])
	}
	req, _ = s.last("POST", "/v1/refunds")
	if f := req.Form(); f.Get("refund_application_fee") != "true" || f.Get("amount") != "4000" || req.Idempotency != "refund:shop-ref-1" {
		t.Errorf("refund sent = %v", f)
	}

	acc, err := p.CreateAccount(payment.AccountInput{Product: "shop", Workspace: "ws1", Name: "A school", Country: "GB"})
	if err != nil || acc.Ready || len(acc.Missing) != 1 || acc.Message != "requirements.past_due" || acc.Product != "shop" {
		t.Errorf("account = %+v %v", acc, err)
	}
	if link, err := p.AccountLink("acct_1", "https://a.example/back", ""); err != nil || link != "https://connect.stripe.example/x" {
		t.Errorf("link = %q %v", link, err)
	}
	account["charges_enabled"], account["payouts_enabled"], account["details_submitted"] = true, true, true
	if acc, _ = p.ReadAccount("acct_1"); !acc.Ready || !acc.Submitted {
		t.Errorf("account = %+v", acc)
	}
}

// TestMerchantNoAnswer: a provider that does not answer is an error, never "unpaid".
func TestMerchantNoAnswer(t *testing.T) {
	_, url := newStandIn(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		write(w, 502, map[string]any{"message": "bad gateway"})
	})
	t.Setenv("PSK_BASE_URL", url)
	t.Setenv("STR_BASE_URL", url)
	for _, p := range []payment.Merchant{providers.NewPaystack(), providers.NewStripe()} {
		_, a := p.ReadPurchase("x", "")
		_, b := p.OpenPurchase(payment.Purchase{Reference: "r", Product: "shop", Amount: 100, Currency: "USD"})
		_, c := p.RefundPurchase(payment.RefundInput{Reference: "r", Transaction: "t", Amount: 1})
		for i, err := range []error{a, b, c} {
			if pe, ok := payment.IsProviderError(err); !ok || !pe.Temporary() || payment.Refusal(err) {
				t.Errorf("%s call %d: %v", p.Name(), i, err)
			}
		}
	}
}

func TestFakeMerchant(t *testing.T) {
	f := providers.NewFakeMerchant("paystack")
	buy := func(ref, email string) *payment.Purchased {
		t.Helper()
		in := purchase
		in.Reference, in.Email = ref, email
		if _, err := f.OpenPurchase(in); err != nil {
			t.Fatal(err)
		}
		if got, _ := f.ReadPurchase(ref, ""); got.State != payment.PurchaseOpen {
			t.Fatalf("before it is paid: %+v", got)
		}
		if err := f.PayPurchase(ref); err != nil {
			t.Fatal(err)
		}
		got, err := f.ReadPurchase(ref, "")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	in := purchase
	in.Reference = "a"
	if got := buy("a", "x@example.com"); got.PaidFor(in) != nil {
		t.Errorf("paid = %+v", got)
	}
	if got := buy("b", "x+decline@example.com"); got.State != payment.PurchaseFailed {
		t.Errorf("declined = %+v", got)
	}
	if got := buy("c", "x+pending@example.com"); got.State != payment.PurchasePending {
		t.Errorf("pending = %+v", got)
	}
	_ = f.PayPurchase("c")
	if got, _ := f.ReadPurchase("c", ""); got.State != payment.PurchasePaid {
		t.Errorf("settled = %+v", got)
	}
	half := payment.RefundInput{Reference: "r1", Transaction: "fake_a", Amount: in.Amount / 2}
	for i := 0; i < 2; i++ {
		if r, err := f.RefundPurchase(half); err != nil || r.State != payment.RefundPending {
			t.Fatalf("refund = %+v %v", r, err)
		}
	}
	if r, _ := f.ReadRefund(half); r.State != payment.RefundDone || f.Calls("r1") != 1 {
		t.Errorf("refund = %+v after %d calls", r, f.Calls("r1"))
	}
	half.Reference, half.Amount = "r2", in.Amount
	if _, err := f.RefundPurchase(half); !payment.Refusal(err) {
		t.Errorf("more than is left: %v", err)
	}
	s := providers.NewFakeMerchant("stripe")
	acc, err := s.CreateAccount(payment.AccountInput{Name: "A school"})
	if err != nil || acc.Ready {
		t.Fatalf("account = %+v %v", acc, err)
	}
	if link, _ := s.AccountLink(acc.ID, "https://a.example/back", ""); link != "https://a.example/back" {
		t.Errorf("link = %q", link)
	}
	if acc, _ = s.ReadAccount(acc.ID); !acc.Ready {
		t.Errorf("account after its page = %+v", acc)
	}
}

// A provider that takes the call and never answers holds nobody up: the call ends, and settles nothing.
func TestMerchantTimeout(t *testing.T) {
	gate := make(chan struct{})
	_, url := newStandIn(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		select {
		case <-gate:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(gate) })
	t.Setenv("PSK_BASE_URL", url)
	t.Setenv("STR_BASE_URL", url)
	p, s := providers.NewPaystack(), providers.NewStripe()
	p.SetTimeout(50 * time.Millisecond)
	s.SetTimeout(50 * time.Millisecond)
	for _, m := range []payment.Merchant{p, s} {
		_, err := m.ReadPurchase("x", "")
		if _, ok := payment.IsProviderError(err); !ok || payment.Refusal(err) {
			t.Errorf("%s: %v", m.Name(), err)
		}
		if _, err := m.RefundPurchase(payment.RefundInput{Reference: "r", Transaction: "1", Amount: 1, Currency: "NGN"}); err == nil {
			t.Errorf("%s: a refund nobody answered for", m.Name())
		}
	}
}
