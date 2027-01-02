package providers

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
)

// FakeMerchant is an in-memory payment.Merchant for development and tests: no keys, no network,
// no money. A payment stays open until PayPurchase pays it, as the browser would. The buyer's
// email asks for other outcomes:
//
//	"+decline"      PayPurchase is refused
//	"+pending"      the first PayPurchase leaves it on its way, as a bank transfer; the next settles it
//	"+unreachable"  the provider does not answer
//
// A refund is pending when it is made and done when it is next read; with "+norefund" it fails.
// An account is ready at once as Paystack's, and as Stripe's once AccountLink was asked for.
type FakeMerchant struct {
	name string

	mu       sync.Mutex
	payments map[string]*fakePurchase
	accounts map[string]*capitalpayment.Account
	refunds  map[string]*capitalpayment.Refunded
	charges  map[string]int // calls that opened a payment or a refund, by reference (tests)
}

type fakePurchase struct {
	in    capitalpayment.Purchase
	state string
	at    time.Time
	back  int64
}

var _ capitalpayment.StandIn = (*FakeMerchant)(nil)
var _ capitalpayment.MerchantAccounts = (*FakeMerchant)(nil)

// NewFakeMerchant is a FakeMerchant that answers to name (stripe, paystack).
func NewFakeMerchant(name string) *FakeMerchant {
	return &FakeMerchant{name: name, payments: map[string]*fakePurchase{}, accounts: map[string]*capitalpayment.Account{},
		refunds: map[string]*capitalpayment.Refunded{}, charges: map[string]int{}}
}

func (f *FakeMerchant) Name() string { return f.name }

func (f *FakeMerchant) silent(op string) error {
	return &capitalpayment.ProviderError{Provider: f.name, Op: op, Err: errors.New("fake: the provider did not answer")}
}

func (f *FakeMerchant) refuse(op, code, msg string) error {
	return &capitalpayment.ProviderError{Provider: f.name, Op: op, StatusCode: http.StatusBadRequest, Code: code, Message: msg}
}

func (f *FakeMerchant) OpenPurchase(in capitalpayment.Purchase) (*capitalpayment.OpenedPurchase, error) {
	if strings.Contains(in.Email, "+unreachable") {
		return nil, f.silent("init")
	}
	if in.Amount <= 0 || in.Fee < 0 || (in.Account != "" && in.Fee >= in.Amount) {
		return nil, f.refuse("init", capitalpayment.CodeInvalidRequest, "fake: an amount it can't take")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.payments[in.Reference] != nil {
		return nil, f.refuse("init", capitalpayment.CodeReferenceUsed, "Duplicate Transaction Reference")
	}
	f.payments[in.Reference] = &fakePurchase{in: in, state: capitalpayment.PurchaseOpen}
	f.charges[in.Reference]++
	return &capitalpayment.OpenedPurchase{ID: in.Reference}, nil
}

// PayPurchase pays the payment of id, as the buyer would in the browser.
func (f *FakeMerchant) PayPurchase(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.payments[id]
	switch {
	case p == nil:
		return f.refuse("pay", capitalpayment.CodeInvalidRequest, "Transaction reference not found")
	case strings.Contains(p.in.Email, "+decline"):
		p.state = capitalpayment.PurchaseFailed
	case strings.Contains(p.in.Email, "+pending") && p.state != capitalpayment.PurchasePending:
		p.state = capitalpayment.PurchasePending
	default:
		p.state, p.at = capitalpayment.PurchasePaid, time.Now().UTC()
	}
	return nil
}

func (f *FakeMerchant) ReadPurchase(id, _ string) (*capitalpayment.Purchased, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.payments[id]
	if p == nil {
		return &capitalpayment.Purchased{ID: id, Reference: id, State: capitalpayment.PurchaseUnknown, Message: "Transaction reference not found"}, nil
	}
	if strings.Contains(p.in.Email, "+unreachable") {
		return nil, f.silent("verify")
	}
	out := &capitalpayment.Purchased{ID: id, Reference: p.in.Reference, State: p.state, Amount: p.in.Amount, Currency: strings.ToUpper(p.in.Currency),
		Channel: "card", Product: orStr(capitalpayment.ProductTag(p.in.Product), p.in.Product), Meta: map[string]string{}, Account: p.in.Account,
		Transaction: "fake_" + id, PaidAt: p.at}
	for k, v := range p.in.Meta {
		out.Meta[k] = v
	}
	if len(p.in.Channels) > 0 {
		out.Channel = p.in.Channels[0]
	}
	switch p.state {
	case capitalpayment.PurchasePaid:
		// 1.5%, so that reports have something to subtract
		out.ProviderFee, out.FeeKnown = p.in.Amount*15/1000, true
		if p.back >= p.in.Amount {
			out.State = capitalpayment.PurchaseReversed
		}
	case capitalpayment.PurchaseFailed:
		out.Message = "Your card was declined"
	}
	return out, nil
}

func (f *FakeMerchant) RefundPurchase(in capitalpayment.RefundInput) (*capitalpayment.Refunded, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.refunds[in.Reference]; r != nil {
		out := *r
		return &out, nil
	}
	p := f.payments[strings.TrimPrefix(in.Transaction, "fake_")]
	if p == nil || p.state != capitalpayment.PurchasePaid || in.Amount <= 0 || p.back+in.Amount > p.in.Amount {
		return nil, f.refuse("refund", capitalpayment.CodeInvalidRequest, "fake: nothing to give back, or less than asked")
	}
	r := &capitalpayment.Refunded{ID: "fake_rf_" + uuid.NewString(), Reference: in.Reference, State: capitalpayment.RefundPending, Amount: in.Amount}
	if !strings.Contains(p.in.Email, "+norefund") {
		p.back += in.Amount
	}
	f.refunds[in.Reference] = r
	f.charges[in.Reference]++
	out := *r
	return &out, nil
}

func (f *FakeMerchant) ReadRefund(in capitalpayment.RefundInput) (*capitalpayment.Refunded, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.refunds[in.Reference]
	if r == nil {
		return &capitalpayment.Refunded{Reference: in.Reference, State: capitalpayment.RefundUnknown}, nil
	}
	if r.State == capitalpayment.RefundPending {
		r.State = capitalpayment.RefundDone
		if p := f.payments[strings.TrimPrefix(in.Transaction, "fake_")]; p != nil && strings.Contains(p.in.Email, "+norefund") {
			r.State, r.Message = capitalpayment.RefundFailed, "fake: the refund failed"
		}
	}
	out := *r
	return &out, nil
}

// Calls is how often a payment or refund was made under reference (tests).
func (f *FakeMerchant) Calls(reference string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.charges[reference]
}

const fakeAccount = "acct_fake_"

func (f *FakeMerchant) CreateAccount(in capitalpayment.AccountInput) (*capitalpayment.Account, error) {
	a := &capitalpayment.Account{ID: fakeAccount + strings.ReplaceAll(uuid.NewString(), "-", ""), Name: in.Name, Country: in.Country, Currency: strings.ToUpper(in.Currency),
		Product: orStr(capitalpayment.ProductTag(in.Product), in.Product)}
	if f.name == "stripe" {
		a.Missing = []string{"external_account"}
	} else {
		if len(in.Number) != 10 {
			return nil, f.refuse("account", capitalpayment.CodeInvalidRequest, "Account number is invalid")
		}
		a.Ready, a.Submitted, a.Bank, a.Last4 = true, true, "Stand-in Bank", in.Number[6:]
	}
	f.mu.Lock()
	f.accounts[a.ID] = a
	f.mu.Unlock()
	out := *a
	return &out, nil
}

func (f *FakeMerchant) UpdateAccount(id string, in capitalpayment.AccountInput) (*capitalpayment.Account, error) {
	if f.name == "stripe" {
		return nil, capitalpayment.ErrNotSupported
	}
	if len(in.Number) != 10 {
		return nil, f.refuse("account", capitalpayment.CodeInvalidRequest, "Account number is invalid")
	}
	a, err := f.ReadAccount(id)
	if err != nil {
		return nil, err
	}
	a.Name, a.Last4 = in.Name, in.Number[6:]
	f.mu.Lock()
	kept := *a
	f.accounts[id] = &kept
	f.mu.Unlock()
	return a, nil
}

// ReadAccount also knows an account made before the process started again: as a ready one.
func (f *FakeMerchant) ReadAccount(id string) (*capitalpayment.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.accounts[id]
	if a == nil && !strings.HasPrefix(id, fakeAccount) {
		return nil, f.refuse("account", capitalpayment.CodeInvalidRequest, "No such account")
	}
	if a == nil {
		a = &capitalpayment.Account{ID: id, Ready: true, Submitted: true}
	}
	out := *a
	return &out, nil
}

// AccountLink answers with returnURL itself, and the account is ready from then on. Paystack's has
// none.
func (f *FakeMerchant) AccountLink(id, returnURL, _ string) (string, error) {
	if f.name != "stripe" {
		return "", capitalpayment.ErrNotSupported
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if a := f.accounts[id]; a != nil {
		a.Ready, a.Submitted, a.Verified, a.Missing, a.Bank, a.Last4 = true, true, true, nil, "Stand-in Bank", "6789"
	}
	return returnURL, nil
}

func (f *FakeMerchant) Banks(string) ([]capitalpayment.Bank, error) {
	if f.name == "stripe" {
		return nil, capitalpayment.ErrNotSupported
	}
	return []capitalpayment.Bank{{Code: "001", Name: "Stand-in Bank"}, {Code: "002", Name: "Another Stand-in Bank"}}, nil
}

func (f *FakeMerchant) ResolveBank(_, number string) (string, error) {
	if f.name == "stripe" {
		return "", capitalpayment.ErrNotSupported
	}
	if len(number) != 10 {
		return "", f.refuse("banks", capitalpayment.CodeInvalidRequest, "Could not resolve account name. Check parameters or try again.")
	}
	return "STAND-IN ACCOUNT " + number[6:], nil
}
