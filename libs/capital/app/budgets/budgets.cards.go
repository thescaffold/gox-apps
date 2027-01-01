package budgets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	capitalaccount "github.com/thescaffold/gox-apps/libs/capital/app/account"
	"github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
	"github.com/thescaffold/gox-apps/libs/capital/app/provider/providers"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/collect"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/utils"
	"gorm.io/gorm"
)

// A workspace's card, saved with a card check that keeps no money (Stripe Checkout in setup
// mode; Paystack's small charge, given back at once). POST /budget/card/start opens the check,
// the browser finishes it with the provider, POST /budget/card/confirm saves the card where the
// collector finds it (collect.AccountCards), converts a trial (Engine.AddCard) and tries unpaid
// charges again. GET /budget/card shows it.

var (
	// ErrCardDeclined: the provider answered and did not save the card.
	ErrCardDeclined = errors.New("budget: the card was not saved")
	// ErrProviderUnavailable: the provider gave no answer that settles it; try again.
	ErrProviderUnavailable = errors.New("budget: the payment provider did not answer")
)

// CardProvider is a provider a workspace can save its card with.
type CardProvider struct {
	Provider payment.Provider
	// PublicKey is the provider's publishable key, for the browser.
	PublicKey string
	// Currencies are the currencies it charges in ("USD"); a workspace's card is saved with the
	// first provider that takes its currency.
	Currencies []string
	// Check is what a card check takes and gives back, in the currency's minor unit, for a
	// provider that has to charge to save a card (Paystack). Stripe takes nothing.
	Check int64
	// Fake: a development provider; the browser confirms without the provider's page.
	Fake bool
}

var (
	cardClient    string
	cardProviders []CardProvider
)

// SetCardProviders sets the providers cards are saved with, and the client name their calls carry
// (the product: "octopus").
func SetCardProviders(client string, ps ...CardProvider) {
	mu.Lock()
	defer mu.Unlock()
	cardClient, cardProviders = client, nil
	for _, p := range ps {
		if p.Provider != nil {
			cardProviders = append(cardProviders, p)
		}
	}
}

// CardProviders are the providers set by SetCardProviders, for the collector (collect.New).
func CardProviders() []payment.Provider {
	mu.Lock()
	defer mu.Unlock()
	out := make([]payment.Provider, 0, len(cardProviders))
	for _, p := range cardProviders {
		out = append(out, p.Provider)
	}
	return out
}

// CardProvidersFromEnv are the providers the environment configures: PAYMENTS_FAKE (fake Stripe
// for USD, fake Paystack for NGN), else Stripe (STR_SECRET_KEY, STR_PUBLIC_KEY) for USD and
// Paystack (PSK_SECRET_KEY, PSK_PUBLIC_KEY) for NGN. None when nothing is set.
func CardProvidersFromEnv() []CardProvider {
	if v := strings.ToLower(os.Getenv("PAYMENTS_FAKE")); v == "1" || v == "true" {
		return []CardProvider{
			{Provider: providers.NewFake("stripe"), Currencies: []string{"USD"}, Fake: true},
			{Provider: refundingFake{providers.NewFake("paystack")}, Currencies: []string{"NGN"}, Check: 100_00, Fake: true},
		}
	}
	var out []CardProvider
	if os.Getenv("STR_SECRET_KEY") != "" {
		out = append(out, CardProvider{Provider: providers.NewStripe(), PublicKey: os.Getenv("STR_PUBLIC_KEY"), Currencies: []string{"USD"}})
	}
	if os.Getenv("PSK_SECRET_KEY") != "" {
		out = append(out, CardProvider{Provider: providers.NewPaystack(), PublicKey: os.Getenv("PSK_PUBLIC_KEY"), Currencies: []string{"NGN"}, Check: 100_00})
	}
	return out
}

// refundingFake is the fake as Paystack's check looks: it takes an amount and gives it back.
type refundingFake struct{ *providers.Fake }

func (f refundingFake) InitCheck(firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error) {
	out, err := f.Fake.InitCheck(firstName, lastName, email, userID, clientID, workspaceID, amount, currency)
	if out != nil {
		out["check"] = payment.CheckRefund
	}
	return out, err
}

func (f refundingFake) InitCheckFor(_, firstName, lastName, email, userID, clientID, workspaceID string, amount float64, currency string) (map[string]any, error) {
	return f.InitCheck(firstName, lastName, email, userID, clientID, workspaceID, amount, currency) // Paystack keeps customers by email
}

func cardProviderFor(currency string) (CardProvider, string, bool) {
	mu.Lock()
	defer mu.Unlock()
	for _, p := range cardProviders {
		for _, c := range p.Currencies {
			if strings.EqualFold(c, currency) {
				return p, cardClient, true
			}
		}
	}
	return CardProvider{}, cardClient, false
}

func cardProviderNamed(name string) (CardProvider, string, bool) {
	mu.Lock()
	defer mu.Unlock()
	for _, p := range cardProviders {
		if p.Provider.Name() == name {
			return p, cardClient, true
		}
	}
	return CardProvider{}, cardClient, false
}

// providerCurrency is the code as the provider's API takes it.
func providerCurrency(provider, cur string) string {
	if provider == "stripe" {
		return strings.ToLower(cur)
	}
	return strings.ToUpper(cur)
}

// Card check states.
const (
	CheckOpen          = "open"
	CheckSaved         = "saved"
	CheckRefundPending = "refund_pending" // saved, but giving back what the check took failed
	CheckRefunded      = "refunded"
	CheckExpired       = "expired" // nobody paid it
)

// CardCheck is a card check a workspace opened.
type CardCheck struct {
	Reference   string    `gorm:"column:reference;primaryKey" json:"reference"`
	WorkspaceID string    `gorm:"column:workspace_id" json:"workspace"`
	Product     string    `gorm:"column:product" json:"product"`
	UserID      string    `gorm:"column:user_id" json:"user"`
	Provider    string    `gorm:"column:provider" json:"provider"`
	Currency    string    `gorm:"column:currency" json:"currency"`
	Amount      int64     `gorm:"column:amount" json:"amount"`
	Customer    string    `gorm:"column:customer" json:"customer,omitempty"`
	State       string    `gorm:"column:state" json:"state"`
	Message     string    `gorm:"column:message" json:"message,omitempty"`
	CreatedAt   time.Time `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt   time.Time `gorm:"column:updated_at" json:"updatedAt"`
}

func (CardCheck) TableName() string { return "CapitalBudgetCardChecks" }

// CardSetup is what the browser needs to finish a card check with the provider.
type CardSetup struct {
	Provider  string `json:"provider"`
	Reference string `json:"reference"`
	Secret    string `json:"secret,omitempty"`
	// AccessCode is a check the server opened with the provider: the browser goes on with it.
	AccessCode string `json:"accessCode,omitempty"`
	PublicKey  string `json:"publicKey,omitempty"`
	// Check is payment.CheckSetup (nothing taken) or payment.CheckRefund (Amount taken and given back).
	Check    string `json:"check,omitempty"`
	Amount   int64  `json:"amount,omitempty"`
	Currency string `json:"currency"`
	Email    string `json:"email"`
	Fake     bool   `json:"fake,omitempty"`
}

// CardView is a saved card as the billing screen shows it.
type CardView struct {
	Provider string `json:"provider"`
	Brand    string `json:"brand,omitempty"`
	Last4    string `json:"last4,omitempty"`
	Expiry   string `json:"expiry,omitempty"`
	Email    string `json:"email,omitempty"`
	Country  string `json:"country,omitempty"`
	Currency string `json:"currency"`
	// RefundPending: what the check took is not given back yet; capital tries again.
	RefundPending bool `json:"refundPending,omitempty"`
}

func viewOf(p *capitalprovider.Provider) *CardView {
	if p == nil {
		return nil
	}
	meta := map[string]any{}
	_ = json.Unmarshal(p.Meta, &meta)
	str := func(k string) string {
		switch v := meta[k].(type) {
		case string:
			return v
		case float64:
			return fmt.Sprint(v)
		}
		return ""
	}
	v := &CardView{Provider: p.Name, Brand: brandOf(meta), Last4: str("last4"), Expiry: str("expiry"), Country: p.Country,
		Currency: strings.ToUpper(p.Currency)}
	if p.Email != nil {
		v.Email = *p.Email
	}
	return v
}

// brandOf is the card's brand: "brand", else "type" or "first6" when they hold a name (capital
// puts Stripe's brand under "first6", Paystack's under "type").
func brandOf(meta map[string]any) string {
	for _, k := range []string{"brand", "type", "first6"} {
		if v, _ := meta[k].(string); v != "" && strings.Trim(v, "0123456789 ") != "" {
			return v
		}
	}
	return ""
}

// currencyOf is the currency ws pays prod in: its band's, else asked, else the catalogue's.
func currencyOf(ctx context.Context, e *engine.Engine, ws, prod, asked string) (string, error) {
	sum, err := e.Get(ctx, ws, prod)
	switch {
	case err == nil:
		if a := sum.Accounts[budget.BandBudget]; a != nil && a.Currency != "" {
			return strings.ToUpper(a.Currency), nil
		}
	case errors.Is(err, engine.ErrNoSubscription):
	default:
		return "", err
	}
	if asked != "" {
		return strings.ToUpper(asked), nil
	}
	cat, err := e.Catalog(prod)
	if err != nil {
		return "", err
	}
	return strings.ToUpper(cat.Currency), nil
}

var billingEmail func(ctx context.Context, caller ntxctx.NTXContext) string

// SetBillingEmail sets where a card's billing email comes from when the request names none and
// the caller's token carries no email (an account made with a username has none): the product
// knows another address it can reach the person at. "" still refuses the card.
func SetBillingEmail(fn func(ctx context.Context, caller ntxctx.NTXContext) string) {
	mu.Lock()
	defer mu.Unlock()
	billingEmail = fn
}

func emailOf(ctx context.Context, ntx ntxctx.NTXContext, asked string) string {
	if asked != "" {
		return asked
	}
	if v, ok := ntx.User["email"].(string); ok && v != "" {
		return v
	}
	mu.Lock()
	fn := billingEmail
	mu.Unlock()
	if fn != nil {
		return strings.TrimSpace(fn(ctx, ntx))
	}
	return ""
}

func unavailable(err error) error {
	if _, ok := payment.IsProviderError(err); ok {
		return fmt.Errorf("%w: %v", ErrProviderUnavailable, err)
	}
	return err
}

// StartCard opens a card check for the caller's workspace.
func StartCard(ctx context.Context, db *gorm.DB, e *engine.Engine, ntx ntxctx.NTXContext, prod string, in CardStartDto) (*CardSetup, error) {
	ws := ntx.WorkspaceID
	cur, err := currencyOf(ctx, e, ws, prod, in.Currency)
	if err != nil {
		return nil, err
	}
	cp, client, ok := cardProviderFor(cur)
	if !ok {
		return nil, fmt.Errorf("%w: no card provider takes %s here (budgets.SetCardProviders)", ErrNotConfigured, cur)
	}
	email := emailOf(ctx, ntx, in.Email)
	if email == "" {
		return nil, fmt.Errorf("%w: a billing email is needed", budget.ErrInvalid)
	}
	first, last := in.Name, ""
	if first == "" {
		first, _, _ = strings.Cut(email, "@")
	}
	// The workspace's own provider customer, kept from its last card, so two workspaces with one
	// billing email never share a customer (or its cards).
	customer := ""
	if old, err := (collect.AccountCards{DB: db}).Card(ctx, ws); err == nil && old != nil && old.Name == cp.Provider.Name() {
		meta := map[string]any{}
		_ = json.Unmarshal(old.Meta, &meta)
		customer, _ = meta["customerId"].(string)
	}
	name := cp.Provider.Name()
	amount, pcur := float64(cp.Check), providerCurrency(name, cur)
	var out map[string]any
	switch c := cp.Provider.(type) {
	case payment.CustomerCardChecker:
		out, err = c.InitCheckFor(customer, first, last, email, ntx.UserID, client, ws, amount, pcur)
	case payment.CardChecker:
		out, err = c.InitCheck(first, last, email, ntx.UserID, client, ws, amount, pcur)
	default:
		out, err = cp.Provider.Init(first, last, email, ntx.UserID, client, ws, amount, pcur)
	}
	if err != nil {
		return nil, unavailable(err)
	}
	str := func(k string) string { v, _ := out[k].(string); return v }
	setup := &CardSetup{Provider: name, Reference: str("reference"), Secret: str("secret"), PublicKey: cp.PublicKey,
		Check: str("check"), Currency: cur, Email: email, Fake: cp.Fake}
	if setup.Reference == "" {
		return nil, fmt.Errorf("%w: %s opened no check", ErrProviderUnavailable, name)
	}
	if setup.Check != payment.CheckSetup {
		setup.Amount = cp.Check
	}
	if c := str("customer"); c != "" {
		customer = c
	}
	now := clock()
	row := CardCheck{Reference: setup.Reference, WorkspaceID: ws, Product: prod, UserID: ntx.UserID, Provider: name,
		Currency: cur, Amount: setup.Amount, Customer: customer, State: CheckOpen, CreatedAt: now, UpdatedAt: now}
	if err := db.WithContext(ctx).Create(&row).Error; err != nil {
		return nil, err
	}
	if o, ok := cp.Provider.(payment.Opener); ok && in.Resume && setup.Amount > 0 {
		code, err := o.Open(payment.OpenInput{Reference: setup.Reference, Product: client, WorkspaceID: ws, UserID: ntx.UserID, Email: email,
			Amount: setup.Amount, Currency: pcur, Channels: []string{"card"}})
		if err != nil {
			return nil, unavailable(err)
		}
		setup.AccessCode = code
	}
	return setup, nil
}

// ConfirmCard finishes the caller's workspace's card check of reference: the card is saved as the
// workspace's primary card, a trial converts, and unpaid charges are tried again. Confirming a
// check twice gives the card again.
func ConfirmCard(ctx context.Context, db *gorm.DB, e *engine.Engine, ntx ntxctx.NTXContext, prod, reference string) (*CardView, error) {
	ws := ntx.WorkspaceID
	var chk CardCheck
	err := db.WithContext(ctx).Where(`"reference" = ? AND "workspace_id" = ?`, reference, ws).Take(&chk).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("%w: no card check %q for this workspace", budget.ErrInvalid, reference)
	}
	if err != nil {
		return nil, err
	}
	if chk.State != CheckOpen {
		v, err := ShowCard(ctx, db, ws)
		if err == nil && v == nil { // confirmed too late: what it took is given back (sweepChecks)
			return nil, fmt.Errorf("%w: this card check has ended and anything it took is given back; start again", ErrCardDeclined)
		}
		return v, err
	}
	cp, client, ok := cardProviderNamed(chk.Provider)
	if !ok {
		return nil, fmt.Errorf("%w: %s is not set up here", ErrNotConfigured, chk.Provider)
	}
	// The budget moved to another currency while the check was open: its card could not be charged
	// in the new one. What a check took is given back by sweepChecks.
	if need, err := e.WalletNeed(ctx, ws, prod); err == nil && !strings.EqualFold(need.Currency, chk.Currency) {
		return nil, fmt.Errorf("%w: the budget is in %s now; start again", ErrCardDeclined, need.Currency)
	}
	amount, pcur := float64(chk.Amount), providerCurrency(chk.Provider, chk.Currency)
	var resp *payment.ProviderResponse
	if c, ok := cp.Provider.(payment.CardChecker); ok {
		resp, err = c.VerifyCheck(chk.UserID, client, ws, reference, amount, pcur)
	} else {
		resp, err = cp.Provider.Verify(chk.UserID, client, ws, reference, amount, pcur)
	}
	if err != nil {
		return nil, unavailable(err)
	}
	if resp == nil || !resp.Status {
		msg := "the card was not confirmed"
		if resp != nil && resp.Message != "" {
			msg = resp.Message
		}
		return nil, fmt.Errorf("%w: %s", ErrCardDeclined, msg)
	}
	cards := cardsOf(resp.Data)
	if len(cards) == 0 {
		return nil, fmt.Errorf("%w: no card came back", ErrCardDeclined)
	}
	card := cards[0] // a check answers with the one card it saved
	state := CheckSaved
	if resp.Code == payment.CodeRefundFailed {
		state = CheckRefundPending
	} else if chk.Amount > 0 {
		state = CheckRefunded
	}
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&CardCheck{}).Where(`"reference" = ? AND "state" = ?`, reference, CheckOpen).
			Updates(map[string]any{"state": state, "updated_at": clock()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil // confirmed meanwhile
		}
		if err := saveCard(tx, chk, client, card); err != nil {
			return err
		}
		// no subscription yet: the card waits for one; a deleted one has nothing to convert
		if err := e.WithDB(tx).AddCard(ctx, ws, prod); err != nil && !errors.Is(err, engine.ErrNoSubscription) && !errors.Is(err, engine.ErrDeleted) {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if col := currentCollector(); col != nil {
		_, _ = col.Retry(ctx, ws) // the next collect run charges them either way
	}
	return ShowCard(ctx, db, ws)
}

func cardsOf(data any) []payment.CardLinkData {
	switch d := data.(type) {
	case payment.CardLinkData:
		return []payment.CardLinkData{d}
	case []payment.CardLinkData:
		return d
	case map[string]any:
		return []payment.CardLinkData{cardFromMap(d)}
	case []map[string]any:
		out := make([]payment.CardLinkData, 0, len(d))
		for _, m := range d {
			out = append(out, cardFromMap(m))
		}
		return out
	}
	return nil
}

func cardFromMap(m map[string]any) payment.CardLinkData {
	c := payment.CardLinkData{}
	c.Type, _ = m["type"].(string)
	c.Signature, _ = m["signature"].(string)
	c.Email, _ = m["email"].(string)
	c.Token, _ = m["token"].(string)
	c.Country, _ = m["country"].(string)
	c.Meta, _ = m["meta"].(map[string]any)
	return c
}

// saveCard saves card as the workspace's primary card, on the confirming user's account for the
// workspace (made if missing), where collect.AccountCards finds it.
func saveCard(tx *gorm.DB, chk CardCheck, client string, card payment.CardLinkData) error {
	var acct capitalaccount.Account
	err := tx.Where(`"user_id" = ? AND "client_id" = ? AND "workspace_id" = ? AND "deleted_at" IS NULL`, chk.UserID, client, chk.WorkspaceID).
		Take(&acct).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		ref := utils.Reference("WLT", 36)
		typ, label := "default", "default"
		acct = capitalaccount.Account{UserId: chk.UserID, ClientId: client, WorkspaceId: chk.WorkspaceID, Currency: chk.Currency,
			Reference: ref, Number: &ref, Type: &typ, Label: &label}
		err = tx.Create(&acct).Error
	}
	if err != nil {
		return err
	}
	meta := map[string]any{}
	for k, v := range card.Meta {
		meta[k] = v
	}
	if b := brandOf(meta); b != "" {
		meta["brand"] = b
	}
	if _, ok := meta["customerId"]; !ok && chk.Customer != "" {
		meta["customerId"] = chk.Customer
	}
	raw, _ := json.Marshal(meta)
	primary := true
	var row capitalprovider.Provider
	err = tx.Where(`"account_id" = ? AND "name" = ? AND "type" = 'card' AND "signature" = ? AND "deleted_at" IS NULL`, acct.Id, chk.Provider, card.Signature).
		Take(&row).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		accID, sig, email, tok := acct.Id, card.Signature, card.Email, card.Token
		row = capitalprovider.Provider{AccountId: &accID, Name: chk.Provider, Type: "card", Signature: &sig, Email: &email, Token: &tok,
			Primary: &primary, Currency: chk.Currency, Country: card.Country, Meta: raw}
		err = tx.Create(&row).Error
	case err == nil:
		err = tx.Model(&capitalprovider.Provider{}).Where(`"id" = ?`, row.Id).Updates(map[string]any{
			"token": card.Token, "email": card.Email, "meta": raw, "primary": true, "currency": chk.Currency, "updated_at": time.Now().UTC()}).Error
	}
	if err != nil {
		return err
	}
	// one primary card for the workspace
	return tx.Exec(`UPDATE "CapitalProviders" SET "primary" = false WHERE "type" = 'card' AND "id" <> ? AND "account_id" IN
		(SELECT "id" FROM "CapitalAccounts" WHERE "workspace_id" = ?)`, row.Id, chk.WorkspaceID).Error
}

// ShowCard is ws's card, or nil when it has none.
func ShowCard(ctx context.Context, db *gorm.DB, ws string) (*CardView, error) {
	p, err := (collect.AccountCards{DB: db}).Card(ctx, ws)
	if errors.Is(err, collect.ErrNoCard) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v := viewOf(p)
	var n int64
	if err := db.WithContext(ctx).Model(&CardCheck{}).Where(`"workspace_id" = ? AND "state" = ?`, ws, CheckRefundPending).Count(&n).Error; err != nil {
		return nil, err
	}
	v.RefundPending = n > 0
	return v, nil
}

// How long a check that takes money waits for its owner to confirm it before the provider is asked
// about it, and how long until one nobody paid is let go.
const (
	checkWait   = time.Hour
	checkGiveUp = 7 * 24 * time.Hour
)

// sweepChecks finds checks that took money and were never confirmed (the page was closed): the
// money is then owed back. Each is asked about less often the longer it is quiet.
func sweepChecks(ctx context.Context, db *gorm.DB, limit int) error {
	now := clock().UTC()
	var rows []CardCheck
	err := db.WithContext(ctx).Raw(`UPDATE "CapitalBudgetCardChecks" SET "updated_at" = @now WHERE "reference" IN (
		SELECT "reference" FROM "CapitalBudgetCardChecks" WHERE "state" = @open AND "amount" > 0 AND "created_at" <= @due
			AND ("updated_at" = "created_at" OR "updated_at" + LEAST("updated_at" - "created_at", interval '6 hours') <= @now)
		ORDER BY "updated_at" LIMIT @limit FOR UPDATE SKIP LOCKED) RETURNING *`,
		map[string]any{"now": now, "open": CheckOpen, "due": now.Add(-checkWait), "limit": limit}).Scan(&rows).Error
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range rows {
		cp, _, ok := cardProviderNamed(r.Provider)
		if !ok {
			continue
		}
		p, ok := cp.Provider.(payment.PaymentReader)
		if !ok {
			continue
		}
		got, err := p.Paid(r.Reference)
		set := map[string]any{}
		switch {
		case err != nil || got == nil:
			errs = append(errs, fmt.Errorf("card check %s: %w", r.Reference, errors.Join(err, ErrProviderUnavailable)))
			continue
		case got.Paid:
			set["state"], set["message"] = CheckRefundPending, "paid, but never confirmed"
		case !got.Pending && now.Sub(r.CreatedAt) >= checkGiveUp:
			set["state"] = CheckExpired
		default:
			continue
		}
		// still open: its owner may have confirmed it meanwhile, which gives it back too
		if err := db.WithContext(ctx).Model(&CardCheck{}).Where(`"reference" = ? AND "state" = ?`, r.Reference, CheckOpen).Updates(set).Error; err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// RetryRefunds gives back what card checks took: when giving it back failed at the time, and when
// the check was paid but never confirmed. The collect run calls it; it returns how many were given
// back.
func RetryRefunds(ctx context.Context, db *gorm.DB, limit int) (int, error) {
	swept := sweepChecks(ctx, db, limit)
	done, err := giveBack(ctx, db, limit)
	return done, errors.Join(swept, err)
}

func giveBack(ctx context.Context, db *gorm.DB, limit int) (int, error) {
	var rows []CardCheck
	if err := db.WithContext(ctx).Where(`"state" = ?`, CheckRefundPending).Order(`"updated_at"`).Limit(limit).Find(&rows).Error; err != nil {
		return 0, err
	}
	done := 0
	var errs []error
	for _, r := range rows {
		cp, _, ok := cardProviderNamed(r.Provider)
		if !ok {
			continue
		}
		rf, ok := cp.Provider.(payment.Refunder)
		if !ok {
			continue
		}
		resp, err := rf.Refund(r.Reference, 0, providerCurrency(r.Provider, r.Currency))
		msg := ""
		switch {
		case err != nil:
			msg = err.Error()
		case resp == nil || !resp.Status:
			msg = "the refund was refused"
			if resp != nil && resp.Message != "" {
				msg = resp.Message
			}
		}
		set := map[string]any{"updated_at": clock(), "message": msg}
		if msg == "" {
			set["state"] = CheckRefunded
			done++
		}
		if err := db.WithContext(ctx).Model(&CardCheck{}).Where(`"reference" = ?`, r.Reference).Updates(set).Error; err != nil {
			errs = append(errs, err)
		}
	}
	return done, errors.Join(errs...)
}
