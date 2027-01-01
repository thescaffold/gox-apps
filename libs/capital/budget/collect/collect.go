// Package collect charges what the budget engine says is due (budget.charge.due) to the
// workspace's saved card, through capital's payment providers (Stripe, Paystack), and reports
// the outcome back to the engine: a paid charge resumes a workspace in grace (Paid), a declined
// one starts the grace (RenewalFailed, BG-17).
//
//	c := collect.New(db, eng, collect.AccountCards{DB: db}, "envelope", stripe, paystack)
//	budgets.SetPublisher(c.Enqueue)        // charges are queued in the engine's own transaction
//	… every minute: c.Run(ctx, 50)          // charge what is due
//	… after a new card: c.Retry(ctx, ws)    // try the unpaid charges again now
//
// A charge keeps its provider reference until the provider settles it, so a retry after no answer
// charges once; one that may have been taken is read first (payment.ChargeReader), not sent again.
// After a decline the next try has a new reference: Paystack answers a used one with its first
// outcome, whatever card is offered. References name the product (payment.NewReference's form).
//
// Declined charges are tried again 1, 3, 5 and 7 days after the first decline, then every 2 days
// until the engine deletes the workspace (7 days after the grace ends); then the charge is void.
// No tax is added here: Stripe Tax stays off (D-284) until a product turns it on.
package collect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// States of a charge.
const (
	StateDue      = "due"      // not tried yet, or tried with no answer
	StatePending  = "pending"  // the provider has not settled it; asked again later
	StateDeclined = "declined" // refused; tried again on the schedule
	StatePaid     = "paid"
	StateVoid     = "void" // the workspace was deleted, or the charge was for nothing to collect
)

// ErrNoCard: the workspace has no card to charge.
var ErrNoCard = errors.New("collect: no card")

// Cards finds the card to charge for a workspace: capital's saved card row, as the providers'
// Charge takes it. ErrNoCard when there is none.
type Cards interface {
	Card(ctx context.Context, ws string) (*capitalprovider.Provider, error)
}

// Charge is one budget.charge.due and what became of it. Amount is in micro-units.
type Charge struct {
	ID          int64      `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	Key         string     `gorm:"column:key" json:"key"`
	Reference   string     `gorm:"column:reference" json:"reference"`
	WorkspaceID string     `gorm:"column:workspace_id" json:"workspace"`
	Product     string     `gorm:"column:product" json:"product"`
	Budget      string     `gorm:"column:budget" json:"budget,omitempty"`
	Reason      string     `gorm:"column:reason" json:"reason"`
	BandKey     string     `gorm:"column:band_key" json:"band,omitempty"`
	Amount      int64      `gorm:"column:amount" json:"amount"`
	Currency    string     `gorm:"column:currency" json:"currency"`
	State       string     `gorm:"column:state" json:"state"`
	Attempts    int        `gorm:"column:attempts" json:"attempts"`
	Declines    int        `gorm:"column:declines" json:"declines"`
	NextAt      *time.Time `gorm:"column:next_at" json:"nextAt,omitempty"`
	Provider    string     `gorm:"column:provider" json:"provider,omitempty"`
	Code        string     `gorm:"column:code" json:"code,omitempty"`
	Message     string     `gorm:"column:message" json:"message,omitempty"`
	CreatedAt   time.Time  `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt   time.Time  `gorm:"column:updated_at" json:"updatedAt"`
	PaidAt      *time.Time `gorm:"column:paid_at" json:"paidAt,omitempty"`
}

func (Charge) TableName() string { return "CapitalBudgetCharges" }

// Collector charges budget charges.
type Collector struct {
	db        *gorm.DB
	eng       *engine.Engine
	cards     Cards
	providers map[string]payment.Provider
	client    string
	now       func() time.Time
	wallet    Wallet

	// Retries are the gaps between tries after each decline: 1, 2, 2, 2 days (so 1, 3, 5 and 7
	// days after the first), then the last gap again until the workspace is deleted.
	Retries []time.Duration
	// Unknown is how long to wait after no answer that settles a charge; Pending after the
	// provider said it has not settled it; Lease how long a claimed charge is kept from other
	// runners.
	Unknown, Pending, Lease time.Duration
}

// New is a collector on db (capital's database) charging through providers (by Name()), for the
// client name the providers' Charge takes.
func New(db *gorm.DB, eng *engine.Engine, cards Cards, client string, providers ...payment.Provider) *Collector {
	c := &Collector{db: db, eng: eng, cards: cards, client: client, providers: map[string]payment.Provider{}, now: time.Now,
		Retries: []time.Duration{24 * time.Hour, 48 * time.Hour, 48 * time.Hour, 48 * time.Hour},
		Unknown: 15 * time.Minute, Pending: time.Hour, Lease: 10 * time.Minute}
	for _, p := range providers {
		if p != nil {
			c.providers[p.Name()] = p
		}
	}
	return c
}

// Wallet takes a charge from the workspace's wallet when it covers all of it (wallet.Pay): false
// with nothing taken when it doesn't. It runs in tx, which marks the charge paid.
type Wallet func(tx *gorm.DB, ws, product, currency string, amount int64, reference, reason string, at time.Time) (bool, error)

// WithWallet makes charges come out of the workspace's wallet first; the card is charged when the
// wallet doesn't cover the whole charge. A charge is never split between them.
func (c *Collector) WithWallet(w Wallet) *Collector { c.wallet = w; return c }

// ProviderWallet is a charge's Provider when the wallet paid it.
const ProviderWallet = "wallet"

// WithClock sets the collector's clock (tests).
func (c *Collector) WithClock(now func() time.Time) *Collector { c.now = now; return c }

// Reference is the provider reference of a charge key's try (1 and up; each decline begins
// another), for the client whose charge it is: "<product>-bud-<id>-<try>".
func Reference(client, key string, try int) string {
	sum := sha256.Sum256([]byte(key))
	id := hex.EncodeToString(sum[:14])
	if tag := payment.ProductTag(client); tag != "" {
		return fmt.Sprintf("%s-%s-%s-%d", tag, payment.KindBudget, id, try)
	}
	return fmt.Sprintf("%s-%s-%d", payment.KindBudget, id, try)
}

// Enqueue queues a budget.charge.due event as a charge (others are ignored); a repeated key is
// ignored. Its signature is engine.Publisher's, so the charge is queued in the transaction that
// made it; with engine.Relay, pass c.Handler(ctx).
func (c *Collector) Enqueue(tx *gorm.DB, ev budget.Event) error {
	if ev.Type != budget.EvChargeDue {
		return nil
	}
	key, _ := ev.Data["key"].(string)
	if key == "" {
		return fmt.Errorf("collect: %s for %s/%s has no key", ev.Type, ev.Workspace, ev.Product)
	}
	amount, ok := toInt64(ev.Data["amount"])
	if !ok {
		return fmt.Errorf("collect: %s %s: amount is %T", ev.Type, key, ev.Data["amount"])
	}
	cur, _ := ev.Data["currency"].(string)
	reason, _ := ev.Data["reason"].(string)
	band, _ := ev.Data["band"].(string)
	at := ev.At.UTC()
	if at.IsZero() {
		at = c.now().UTC()
	}
	ch := Charge{Key: key, Reference: Reference(c.client, key, 1), WorkspaceID: ev.Workspace, Product: ev.Product, Budget: ev.Budget,
		Reason: reason, BandKey: band, Amount: amount, Currency: strings.ToUpper(cur), State: StateDue, NextAt: &at,
		CreatedAt: at, UpdatedAt: at}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, DoNothing: true}).Create(&ch).Error
}

// Handler is Enqueue for engine.Relay.
func (c *Collector) Handler(ctx context.Context) func(budget.Event) error {
	return func(ev budget.Event) error { return c.Enqueue(c.db.WithContext(ctx), ev) }
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), n == float64(int64(n))
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	}
	return 0, false
}

// Result counts what a Run did.
type Result struct {
	Paid, Declined, Pending, Unknown, Void int
}

// Run tries up to limit charges that are due now, oldest first. Several runners may run at once:
// each charge is claimed for Lease before it is tried.
func (c *Collector) Run(ctx context.Context, limit int) (Result, error) {
	var res Result
	if limit <= 0 {
		limit = 50
	}
	now := c.now().UTC()
	var claimed []Charge
	err := c.db.WithContext(ctx).Raw(`UPDATE "CapitalBudgetCharges" SET "next_at" = ?, "updated_at" = ?
		WHERE "id" IN (SELECT "id" FROM "CapitalBudgetCharges"
			WHERE "state" IN ('due', 'declined', 'pending') AND "next_at" <= ?
			ORDER BY "next_at", "id" LIMIT ? FOR UPDATE SKIP LOCKED)
		RETURNING *`, now.Add(c.Lease), now, now, limit).Scan(&claimed).Error
	if err != nil {
		return res, err
	}
	var errs []error
	for i := range claimed {
		outcome, err := c.attempt(ctx, &claimed[i], now)
		if err != nil {
			errs = append(errs, fmt.Errorf("charge %d (%s): %w", claimed[i].ID, claimed[i].Key, err))
		}
		switch outcome {
		case StatePaid:
			res.Paid++
		case StateDeclined:
			res.Declined++
		case StatePending:
			res.Pending++
		case StateVoid:
			res.Void++
		default:
			res.Unknown++
		}
	}
	return res, errors.Join(errs...)
}

// attempt tries one claimed charge and saves what happened. It returns the new state (StateDue
// for no answer).
func (c *Collector) attempt(ctx context.Context, ch *Charge, now time.Time) (string, error) {
	if ch.Amount <= 0 {
		return c.settle(ctx, ch, now, StatePaid, "", "nothing to charge", "")
	}
	if _, err := c.eng.Get(ctx, ch.WorkspaceID, ch.Product); errors.Is(err, engine.ErrDeleted) || errors.Is(err, engine.ErrNoSubscription) {
		return c.settle(ctx, ch, now, StateVoid, "deleted", "the workspace's subscription is gone", "")
	} else if err != nil {
		return c.unknown(ctx, ch, now, "", err)
	}
	if out, settled, err := c.read(ctx, ch, now); settled || err != nil {
		return out, err
	}
	if paid, err := c.fromWallet(ctx, ch, now); err != nil {
		return c.unknown(ctx, ch, now, "", err)
	} else if paid {
		return StatePaid, c.resume(ctx, ch)
	}
	card, err := c.cards.Card(ctx, ch.WorkspaceID)
	if errors.Is(err, ErrNoCard) || (err == nil && card == nil) {
		if c.wallet != nil {
			return c.decline(ctx, ch, now, "", "wallet_short", "there is no card, and the wallet does not cover this charge")
		}
		return c.decline(ctx, ch, now, "", "no_card", "there is no card to charge")
	}
	if err != nil {
		return c.unknown(ctx, ch, now, "", err)
	}
	pr := c.providers[card.Name]
	if pr == nil {
		return c.unknown(ctx, ch, now, card.Name, fmt.Errorf("provider %q is not set up on this server", card.Name))
	}
	if !strings.EqualFold(card.Currency, ch.Currency) {
		return c.decline(ctx, ch, now, card.Name, "currency", fmt.Sprintf("the card pays in %s, the charge is in %s", strings.ToUpper(card.Currency), ch.Currency))
	}
	cur := strings.ToUpper(ch.Currency)
	if card.Name == "stripe" {
		cur = strings.ToLower(cur)
	}
	ch.Attempts++
	// said before asking: a server that stops before the answer is saved must not have the wallet,
	// or another card, pay what this card may have paid
	if err := c.save(ctx, ch, map[string]any{"attempts": ch.Attempts, "code": codeUnavailable, "provider": card.Name, "updated_at": now}, nil); err != nil {
		return StateDue, err
	}
	resp, err := pr.Charge(card, "", c.client, ch.WorkspaceID, ch.Reference, float64(Minor(ch.Amount)), cur)
	if err == nil && resp == nil {
		err = errors.New("the provider gave no answer")
	}
	if err != nil {
		return c.unknown(ctx, ch, now, card.Name, err)
	}
	return c.answered(ctx, ch, now, card.Name, resp)
}

// unsettled says a provider may have taken ch: it is pending, or its last try got no answer.
func (ch *Charge) unsettled() bool {
	return ch.State == StatePending || (ch.Attempts > 0 && ch.Code == codeUnavailable)
}

// read asks the provider of an unsettled charge what became of it. settled is false when there is
// nothing to read: the provider never got the charge, or can't say (it is then sent again under
// its reference, as before).
func (c *Collector) read(ctx context.Context, ch *Charge, now time.Time) (out string, settled bool, err error) {
	if !ch.unsettled() {
		return "", false, nil
	}
	pr, ok := c.providers[ch.Provider].(payment.ChargeReader)
	if !ok {
		return "", false, nil
	}
	card, err := c.cards.Card(ctx, ch.WorkspaceID)
	if err != nil && !errors.Is(err, ErrNoCard) {
		out, err = c.unknown(ctx, ch, now, "", err)
		return out, true, err
	}
	resp, err := pr.Settled(card, ch.Reference, float64(Minor(ch.Amount)), strings.ToUpper(ch.Currency))
	switch {
	case err != nil:
		out, err = c.unknown(ctx, ch, now, ch.Provider, err)
	case resp == nil:
		ch.State, ch.Code = StateDue, ""
		return "", false, nil
	default:
		out, err = c.answered(ctx, ch, now, ch.Provider, resp)
	}
	return out, true, err
}

// answered saves the provider's answer to a charge.
func (c *Collector) answered(ctx context.Context, ch *Charge, now time.Time, provider string, resp *payment.ProviderResponse) (string, error) {
	switch {
	case resp.Status:
		return c.settle(ctx, ch, now, StatePaid, "", resp.Message, provider)
	case resp.Code == payment.CodePending:
		next := now.Add(c.Pending)
		return StatePending, c.save(ctx, ch, map[string]any{"state": StatePending, "attempts": ch.Attempts, "next_at": next,
			"provider": provider, "code": resp.Code, "message": resp.Message, "updated_at": now}, nil)
	}
	code := resp.Code
	if code == "" {
		code = payment.CodeDeclined
	}
	return c.decline(ctx, ch, now, provider, code, resp.Message)
}

// fromWallet takes ch from the wallet and marks it paid, in one transaction. A charge a provider
// may still have taken (pending, or tried without an answer, codeUnavailable) is left to that
// provider: paying it here too would take it twice.
func (c *Collector) fromWallet(ctx context.Context, ch *Charge, now time.Time) (bool, error) {
	if c.wallet == nil || ch.unsettled() {
		return false, nil
	}
	paid := false
	err := c.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// the charge first: its row says it is still unpaid, whoever else holds it
		res := tx.Model(&Charge{}).Where(`"id" = ? AND "state" IN ('due', 'declined')`, ch.ID).
			Updates(map[string]any{"state": StatePaid, "paid_at": now, "next_at": nil, "provider": ProviderWallet, "code": "",
				"message": "paid from the wallet", "updated_at": now})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		ok, err := c.wallet(tx, ch.WorkspaceID, ch.Product, ch.Currency, ch.Amount, ch.Reference, ch.Reason, now)
		if err != nil {
			return err
		}
		if !ok {
			return errShort
		}
		payload, _ := json.Marshal(c.data(ch))
		paid = true
		return tx.Create(&engine.EventRow{Type: budget.EvChargePaid, WorkspaceID: ch.WorkspaceID, Product: ch.Product, Budget: ch.Budget, Payload: payload, At: now}).Error
	})
	if errors.Is(err, errShort) {
		return false, nil
	}
	return paid && err == nil, err
}

// codeUnavailable is the Code of a charge whose last try got no answer that settles it.
const codeUnavailable = "unavailable"

// errShort rolls fromWallet back: the wallet doesn't cover the charge.
var errShort = errors.New("collect: the wallet is short")

// Minor is micro-units in the currency's minor unit (cents, kobo), to the nearest.
func Minor(micro int64) int64 {
	const per = budget.Micro / 100
	if micro < 0 {
		return -Minor(-micro)
	}
	return (micro + per/2) / per
}

func (c *Collector) data(ch *Charge) map[string]any {
	return map[string]any{"amount": ch.Amount, "currency": ch.Currency, "reason": ch.Reason, "key": ch.Key, "reference": ch.Reference}
}

// settle ends a charge as paid or void.
func (c *Collector) settle(ctx context.Context, ch *Charge, now time.Time, state, code, msg, provider string) (string, error) {
	set := map[string]any{"state": state, "attempts": ch.Attempts, "next_at": nil, "code": code, "message": msg, "updated_at": now}
	if provider != "" {
		set["provider"] = provider
	}
	typ := budget.EvChargeVoid
	if state == StatePaid {
		set["paid_at"] = now
		typ = budget.EvChargePaid
	}
	ev := budget.Event{Type: typ, Workspace: ch.WorkspaceID, Product: ch.Product, Budget: ch.Budget, At: now, Data: c.data(ch)}
	if err := c.save(ctx, ch, set, &ev); err != nil {
		return state, err
	}
	if state != StatePaid {
		return state, nil
	}
	return state, c.resume(ctx, ch)
}

// resume tells the engine ch's workspace paid, once nothing it owes is still declined.
func (c *Collector) resume(ctx context.Context, ch *Charge) error {
	var owed int64
	if err := c.db.WithContext(ctx).Model(&Charge{}).Where(`"workspace_id" = ? AND "product" = ? AND "state" = ?`,
		ch.WorkspaceID, ch.Product, StateDeclined).Count(&owed).Error; err != nil {
		return err
	}
	if owed > 0 {
		return nil
	}
	if err := c.eng.Paid(ctx, ch.WorkspaceID, ch.Product); err != nil && !errors.Is(err, engine.ErrDeleted) {
		return err
	}
	return nil
}

// decline records a refused charge, schedules the next try, and starts the grace.
func (c *Collector) decline(ctx context.Context, ch *Charge, now time.Time, provider, code, msg string) (string, error) {
	ch.Declines++
	gap := c.Retries[len(c.Retries)-1]
	if ch.Declines-1 < len(c.Retries) {
		gap = c.Retries[ch.Declines-1]
	}
	next := now.Add(gap)
	d := c.data(ch)
	d["code"], d["message"], d["retryAt"] = code, msg, next
	ev := budget.Event{Type: budget.EvChargeDeclined, Workspace: ch.WorkspaceID, Product: ch.Product, Budget: ch.Budget, At: now, Data: d}
	set := map[string]any{"state": StateDeclined, "attempts": ch.Attempts, "declines": ch.Declines, "next_at": next,
		"reference": Reference(c.client, ch.Key, ch.Declines+1), // the next try's; the event has this one's
		"code":      code, "message": msg, "updated_at": now}
	if provider != "" {
		set["provider"] = provider
	}
	if err := c.save(ctx, ch, set, &ev); err != nil {
		return StateDeclined, err
	}
	err := c.eng.RenewalFailed(ctx, ch.WorkspaceID, ch.Product)
	if err != nil && !errors.Is(err, budget.ErrState) && !errors.Is(err, engine.ErrDeleted) {
		return StateDeclined, err
	}
	return StateDeclined, nil
}

// unknown records a try with no answer that settles it: the same reference is tried again soon.
func (c *Collector) unknown(ctx context.Context, ch *Charge, now time.Time, provider string, cause error) (string, error) {
	set := map[string]any{"attempts": ch.Attempts, "next_at": now.Add(c.Unknown), "code": codeUnavailable, "message": cause.Error(), "updated_at": now}
	if provider != "" {
		set["provider"] = provider
	}
	return StateDue, c.save(ctx, ch, set, nil)
}

func (c *Collector) save(ctx context.Context, ch *Charge, set map[string]any, ev *budget.Event) error {
	return c.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Charge{}).Where(`"id" = ?`, ch.ID).Updates(set).Error; err != nil {
			return err
		}
		if ev == nil {
			return nil
		}
		payload, _ := json.Marshal(ev.Data)
		return tx.Create(&engine.EventRow{Type: ev.Type, WorkspaceID: ev.Workspace, Product: ev.Product, Budget: ev.Budget, Payload: payload, At: ev.At}).Error
	})
}

// Retry makes ws's unpaid charges due now (a new card was saved); it returns how many.
func (c *Collector) Retry(ctx context.Context, ws string) (int64, error) {
	now := c.now().UTC()
	res := c.db.WithContext(ctx).Model(&Charge{}).
		Where(`"workspace_id" = ? AND "state" IN ('due', 'declined', 'pending')`, ws).
		Updates(map[string]any{"next_at": now, "updated_at": now})
	return res.RowsAffected, res.Error
}

// Charges are ws's charges for product, newest first, at most limit (0 is 50).
func (c *Collector) Charges(ctx context.Context, ws, product string, limit int) ([]Charge, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []Charge
	err := c.db.WithContext(ctx).Where(`"workspace_id" = ? AND "product" = ?`, ws, product).
		Order(`"created_at" DESC, "id" DESC`).Limit(limit).Find(&out).Error
	return out, err
}

// AccountCards finds a workspace's card among capital's saved cards (CapitalProviders, on the
// workspace's wallet accounts): the primary one, else the newest.
type AccountCards struct{ DB *gorm.DB }

func (a AccountCards) Card(ctx context.Context, ws string) (*capitalprovider.Provider, error) {
	var rows []capitalprovider.Provider
	err := a.DB.WithContext(ctx).Table(`"CapitalProviders" AS p`).Select(`p.*`).
		Joins(`JOIN "CapitalAccounts" AS a ON a."id" = p."account_id"`).
		Where(`a."workspace_id" = ? AND p."type" = 'card' AND p."deleted_at" IS NULL AND a."deleted_at" IS NULL`, ws).
		Order(`p."primary" DESC NULLS LAST, p."created_at" DESC`).Limit(1).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNoCard
	}
	return &rows[0], nil
}
