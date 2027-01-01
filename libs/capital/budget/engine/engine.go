// Package engine keeps budgets in Postgres: it loads a workspace's Subscription and Accounts,
// applies the budget package's rules under a row lock, and saves them with the ledger, closed
// months and events in one transaction. Tables: migrations.CreateCapitalBudgets.
//
// Every change to a workspace's product locks its subscription row (SELECT … FOR UPDATE), so
// usage recorded at the same time from several places adds up exactly.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrUnknownProduct = errors.New("budget: unknown product")
	ErrUnknownItem    = errors.New("budget: unknown item")
	ErrUnknownBand    = errors.New("budget: unknown band")
	ErrNotOffered     = errors.New("budget: band not offered")
	ErrExists         = errors.New("budget: already subscribed")
	ErrNoSubscription = errors.New("budget: no subscription")
	ErrDeleted        = errors.New("budget: subscription deleted")
	// ErrCancelled: the host deleted the workspace and may restore it (StateCancelled). It is an
	// ErrDeleted, so hosts and the collector that skip or void on ErrDeleted do the same here.
	ErrCancelled    = fmt.Errorf("%w: cancelled with its workspace", ErrDeleted)
	ErrCardRequired = errors.New("budget: a card is required")
	// ErrBandTooSmall: the band is less than a month of what the workspace holds (Floor).
	ErrBandTooSmall = errors.New("budget: band too small for what is held")
	// ErrSeatsTooFew: a seat limit below the members the workspace has or the seats it holds.
	ErrSeatsTooFew = errors.New("budget: fewer seats than members")
	// ErrNoSeats: the product sells no seats, so it has no seat limit.
	ErrNoSeats = errors.New("budget: the product sells no seats")
	// ErrCurrency: a composed budget in a currency other than the account's ("o-any:NGN:…" on a
	// USD account). Its amount would otherwise be read at the band's rate in another currency.
	ErrCurrency = errors.New("budget: the budget is in another currency than the account")
	// ErrFundsShort: the workspace pays from its wallet, which doesn't cover the change (ShortError).
	ErrFundsShort = errors.New("budget: the wallet is short")
)

// Members counts a workspace's members for product: a seat limit is never set below it. The host
// sets it (WithMembers); without one, the seats held are the only floor.
type Members func(ctx context.Context, ws, product string) (int, error)

// Publisher is called for each event inside the transaction that made it (an outbox).
type Publisher func(tx *gorm.DB, ev budget.Event) error

// Engine keeps budgets for the products whose catalogues it holds.
type Engine struct {
	db       *gorm.DB
	catalogs map[string]*budget.Catalog
	now      func() time.Time
	publish  Publisher
	members  Members
	funds    Funds
}

// Funds is what ws's wallet can still pay for product, in micro-units of currency: what it holds
// less what the workspace owes (wallet.Available). It reads in the caller's transaction.
type Funds func(tx *gorm.DB, ws, product, currency string) (int64, error)

// ShortError: a change costs more now than the wallet can pay, and there is no card. It is an
// ErrFundsShort.
type ShortError struct {
	Need, Have int64
	Currency   string
}

func (e *ShortError) Error() string {
	return fmt.Sprintf("budget: this costs %s %.2f now and the wallet can pay %.2f; fund the wallet first",
		e.Currency, float64(e.Need)/float64(budget.Micro), float64(max(e.Have, 0))/float64(budget.Micro))
}

func (e *ShortError) Unwrap() error { return ErrFundsShort }

// New validates the catalogues and returns an engine on db.
func New(db *gorm.DB, catalogs ...*budget.Catalog) (*Engine, error) {
	e := &Engine{db: db, catalogs: map[string]*budget.Catalog{}, now: time.Now}
	for _, c := range catalogs {
		if err := c.Validate(); err != nil {
			return nil, err
		}
		e.catalogs[c.Product] = c
	}
	return e, nil
}

// WithClock sets the engine's clock (tests).
func (e *Engine) WithClock(now func() time.Time) *Engine { e.now = now; return e }

// WithDB is a copy of the engine on db, for a change that must commit or roll back with the
// caller's transaction (Origine records usage inside its own): the engine's work runs in a
// savepoint of it, and the workspace's subscription row stays locked until it ends.
func (e *Engine) WithDB(db *gorm.DB) *Engine {
	c := *e
	c.db = db
	return &c
}

// WithPublisher sets a publisher called with every event in its transaction. Events are
// stored in CapitalBudgetEvents either way (Unpublished, MarkPublished).
func (e *Engine) WithPublisher(p Publisher) *Engine { e.publish = p; return e }

// WithMembers sets how the engine counts a workspace's members (the floor of its seat limit).
func (e *Engine) WithMembers(m Members) *Engine { e.members = m; return e }

// WithFunds lets workspaces without a card pay from a wallet (budget/wallet): one that holds the
// budget converts a trial (AddFunds, and at the trial's end), a bigger band or a budget going past
// 100% is refused without the money or a card for it, and Tick reminds a wallet short of the next
// month. Without it nothing changes.
func (e *Engine) WithFunds(f Funds) *Engine { e.funds = f; return e }

// Catalog is product's catalogue.
func (e *Engine) Catalog(product string) (*budget.Catalog, error) {
	c, ok := e.catalogs[product]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownProduct, product)
	}
	return c, nil
}

// ---- rows

type subRow struct {
	WorkspaceID string          `gorm:"column:workspace_id;primaryKey"`
	Product     string          `gorm:"column:product;primaryKey"`
	State       string          `gorm:"column:state"`
	BandKey     string          `gorm:"column:band_key"`
	Data        json.RawMessage `gorm:"column:data;type:jsonb"`
	UpdatedAt   time.Time       `gorm:"column:updated_at"`
}

func (subRow) TableName() string { return "CapitalBudgetSubscriptions" }

type accountRow struct {
	WorkspaceID string          `gorm:"column:workspace_id;primaryKey"`
	Product     string          `gorm:"column:product;primaryKey"`
	Budget      string          `gorm:"column:budget;primaryKey"`
	Period      string          `gorm:"column:period;primaryKey"`
	BandKey     string          `gorm:"column:band_key"`
	Amount      int64           `gorm:"column:amount"`
	Spent       int64           `gorm:"column:spent"`
	Halted      bool            `gorm:"column:halted"`
	Data        json.RawMessage `gorm:"column:data;type:jsonb"`
	UpdatedAt   time.Time       `gorm:"column:updated_at"`
}

func (accountRow) TableName() string { return "CapitalBudgetAccounts" }

type ledgerRow struct {
	ID          int64     `gorm:"column:id;primaryKey;autoIncrement"`
	WorkspaceID string    `gorm:"column:workspace_id"`
	Product     string    `gorm:"column:product"`
	Budget      string    `gorm:"column:budget"`
	Period      string    `gorm:"column:period"`
	Op          string    `gorm:"column:op"`
	SKU         string    `gorm:"column:sku"`
	Entity      string    `gorm:"column:entity"`
	Qty         int64     `gorm:"column:qty"`
	Cost        int64     `gorm:"column:cost"`
	Key         *string   `gorm:"column:key"`
	At          time.Time `gorm:"column:at"`
}

func (ledgerRow) TableName() string { return "CapitalBudgetLedger" }

type invoiceRow struct {
	WorkspaceID string          `gorm:"column:workspace_id;primaryKey"`
	Product     string          `gorm:"column:product;primaryKey"`
	Budget      string          `gorm:"column:budget;primaryKey"`
	Period      string          `gorm:"column:period;primaryKey"`
	Due         int64           `gorm:"column:due"`
	Data        json.RawMessage `gorm:"column:data;type:jsonb"`
}

func (invoiceRow) TableName() string { return "CapitalBudgetInvoices" }

// EventRow is a stored event.
type EventRow struct {
	ID          int64           `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	Type        string          `gorm:"column:type" json:"type"`
	WorkspaceID string          `gorm:"column:workspace_id" json:"workspace"`
	Product     string          `gorm:"column:product" json:"product"`
	Budget      string          `gorm:"column:budget" json:"budget,omitempty"`
	Payload     json.RawMessage `gorm:"column:payload;type:jsonb" json:"payload"`
	At          time.Time       `gorm:"column:at" json:"at"`
	PublishedAt *time.Time      `gorm:"column:published_at" json:"publishedAt,omitempty"`
}

func (EventRow) TableName() string { return "CapitalBudgetEvents" }

// ---- the unit of work

// state is one workspace's product, loaded and locked.
type state struct {
	e        *Engine
	tx       *gorm.DB
	cat      *budget.Catalog
	sub      *budget.Subscription
	accounts map[string]*budget.Account // current month, by budget name
	dirty    map[string]bool
	events   []budget.Event
	now      time.Time
	currency string // the band account's, kept when its month is over and none follows
}

func (e *Engine) load(tx *gorm.DB, ws, product string, now time.Time) (*state, error) {
	cat, err := e.Catalog(product)
	if err != nil {
		return nil, err
	}
	var row subRow
	err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("workspace_id = ? AND product = ?", ws, product).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNoSubscription
	} else if err != nil {
		return nil, err
	}
	s := &state{e: e, tx: tx, cat: cat, sub: &budget.Subscription{}, accounts: map[string]*budget.Account{}, dirty: map[string]bool{}, now: now}
	if err := json.Unmarshal(row.Data, s.sub); err != nil {
		return nil, err
	}
	// each budget's latest month, rolled over to now
	var rows []accountRow
	if err := tx.Raw(`SELECT DISTINCT ON ("budget") * FROM "CapitalBudgetAccounts" WHERE "workspace_id" = ? AND "product" = ? ORDER BY "budget", "period" DESC`, ws, product).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		a := &budget.Account{}
		if err := json.Unmarshal(r.Data, a); err != nil {
			return nil, err
		}
		if err := s.rollover(a); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// rollover closes a's months up to now and renews it while the subscription runs.
func (s *state) rollover(a *budget.Account) error {
	if a != nil && a.Budget == budget.BandBudget {
		s.currency = a.Currency
	}
	for a != nil && a.Period < budget.Period(s.now) {
		inv := a.Close(s.cat)
		if err := s.saveAccount(a); err != nil {
			return err
		}
		data, _ := json.Marshal(inv)
		if err := s.tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&invoiceRow{WorkspaceID: a.Workspace, Product: a.Product, Budget: a.Budget, Period: a.Period, Due: inv.Due, Data: data}).Error; err != nil {
			return err
		}
		next := budget.PeriodEnd(budget.PeriodStartOf(a.Period))
		s.emit(budget.Event{Type: budget.EvInvoice, Workspace: a.Workspace, Product: a.Product, Budget: a.Budget, At: next, Data: map[string]any{"invoice": inv}})
		if inv.Due > 0 {
			s.charge(a, inv.Due, budget.ChargeOverageClose, a.Period, next)
		}
		renewed, err := s.renew(a, next)
		if err != nil {
			return err
		}
		a = renewed
	}
	if a != nil {
		s.accounts[a.Budget], s.dirty[a.Budget] = a, true
		s.emit(a.Accrue(s.cat, s.now)...)
	}
	return nil
}

// renew opens the month starting at next for a's budget, or nil when it doesn't go on.
func (s *state) renew(a *budget.Account, next time.Time) (*budget.Account, error) {
	sub := s.sub
	switch sub.State {
	case budget.StateTrial, budget.StateActive, budget.StateGrace:
	default:
		return nil, nil
	}
	key := ""
	if a.Budget == budget.BandBudget {
		key = sub.Renewed()
	} else if key = sub.Addons[a.Budget]; key == "" {
		return nil, nil // the add-on was turned off
	}
	band, ok := s.cat.Band(key)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownBand, key)
	}
	n, ev, err := a.Renew(s.cat, band, next)
	if err != nil {
		return nil, err
	}
	if sub.State == budget.StateTrial && a.Budget == budget.BandBudget {
		// a trial running into a new month keeps what is left of its capped budget (a staff
		// override still in force carries over, D-422)
		n.Trial, n.GraceHours = true, s.cat.TrialGraceHours
		n.Reprice(max(a.Base()-a.Spent(), 0))
		n.GroupCaps = map[string]int64{}
		for g, c := range a.GroupCaps {
			n.GroupCaps[g] = max(c-a.GroupUsed[g], 0)
		}
	} else if n.Amount > 0 {
		s.charge(n, n.Amount, budget.ChargeRenewal, n.Period, next)
	}
	s.emit(ev...)
	return n, nil
}

func (s *state) emit(evs ...budget.Event) {
	for _, ev := range evs {
		s.events = append(s.events, ev)
		if ev.Type == budget.EvOverageStep {
			a := s.accounts[ev.Budget]
			if a != nil {
				s.charge(a, ev.Data["amount"].(int64), budget.ChargeOverage, fmt.Sprintf("%s-step-%d", a.Period, ev.Data["step"]), ev.At)
			}
		}
	}
}

func (s *state) charge(a *budget.Account, amount int64, reason, key string, at time.Time) {
	s.events = append(s.events, budget.Event{Type: budget.EvChargeDue, Workspace: a.Workspace, Product: a.Product, Budget: a.Budget, At: at.UTC(),
		Data: map[string]any{"amount": amount, "currency": a.Currency, "reason": reason, "band": a.BandKey,
			"key": fmt.Sprintf("%s/%s/%s/%s/%s", a.Workspace, a.Product, a.Budget, reason, key)}})
}

func (s *state) saveAccount(a *budget.Account) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return s.tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&accountRow{WorkspaceID: a.Workspace, Product: a.Product, Budget: a.Budget, Period: a.Period, BandKey: a.BandKey,
		Amount: a.Amount, Spent: a.Spent(), Halted: a.Halted, Data: data, UpdatedAt: s.now}).Error
}

func (s *state) save() error {
	data, err := json.Marshal(s.sub)
	if err != nil {
		return err
	}
	if err := s.tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&subRow{WorkspaceID: s.sub.Workspace, Product: s.sub.Product, State: string(s.sub.State), BandKey: s.sub.BandKey, Data: data, UpdatedAt: s.now}).Error; err != nil {
		return err
	}
	names := make([]string, 0, len(s.dirty))
	for n := range s.dirty {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if a := s.accounts[n]; a != nil {
			if err := s.saveAccount(a); err != nil {
				return err
			}
		}
	}
	for _, ev := range s.events {
		payload, _ := json.Marshal(ev.Data)
		if payload == nil || string(payload) == "null" {
			payload = json.RawMessage(`{}`)
		}
		if err := s.tx.Create(&EventRow{Type: ev.Type, WorkspaceID: ev.Workspace, Product: ev.Product, Budget: ev.Budget, Payload: payload, At: ev.At}).Error; err != nil {
			return err
		}
		if s.e.publish != nil {
			if err := s.e.publish(s.tx, ev); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *state) ledger(a *budget.Account, op, sku, entity string, qty, cost int64, key string) (bool, error) {
	row := &ledgerRow{WorkspaceID: s.sub.Workspace, Product: s.sub.Product, Period: budget.Period(s.now), Op: op, SKU: sku, Entity: entity, Qty: qty, Cost: cost, At: s.now}
	if a != nil {
		row.Budget, row.Period = a.Budget, a.Period
	}
	if key != "" {
		row.Key = &key
		res := s.tx.Clauses(clause.OnConflict{DoNothing: true}).Create(row)
		return res.RowsAffected == 1, res.Error
	}
	return true, s.tx.Create(row).Error
}

// do runs fn on ws's product in a transaction and saves what it changed.
func (e *Engine) do(ctx context.Context, ws, product string, fn func(s *state) error) error {
	return e.doIn(ctx, ws, product, false, fn)
}

// doIn is do; with cancelled, fn also runs on a cancelled subscription (Cancel, Reinstate).
func (e *Engine) doIn(ctx context.Context, ws, product string, cancelled bool, fn func(s *state) error) error {
	err := e.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		s, err := e.load(tx, ws, product, e.now().UTC())
		if err != nil {
			return err
		}
		if s.sub.State == budget.StateDeleted {
			return ErrDeleted
		}
		if s.sub.State == budget.StateCancelled && !cancelled {
			return ErrCancelled
		}
		if err := fn(s); err != nil {
			return err
		}
		return s.save()
	})
	if errors.Is(err, errDuplicate) {
		return nil // a repeated idempotency key: already counted, nothing changes
	}
	return err
}

// account is the month's account for it's budget, or nil when that add-on is off.
func (s *state) account(it budget.Item) *budget.Account { return s.accounts[it.Budget] }

func (s *state) item(sku string) (budget.Item, error) {
	it, ok := s.cat.Item(sku, s.now)
	if !ok {
		return budget.Item{}, fmt.Errorf("%w: %s", ErrUnknownItem, sku)
	}
	return it, nil
}

// ---- operations

// Options for Subscribe.
type Options struct {
	Currency string        // "" is the catalogue's
	Policy   budget.Policy // "" is halt
	// AllowHidden lets a hidden band be used (Origine's Free for organizations already on it).
	AllowHidden bool
	// Seats is the seat limit picked (Subscription.Seats); 0 is none.
	Seats int
}

// Subscribe starts ws on band: a 14-day trial without a card, or a free band at once.
func (e *Engine) Subscribe(ctx context.Context, ws, product, bandKey string, o Options) (*budget.Subscription, error) {
	cat, err := e.Catalog(product)
	if err != nil {
		return nil, err
	}
	band, ok := cat.Band(bandKey)
	if !ok || band.Budget != budget.BandBudget {
		return nil, fmt.Errorf("%w: %s", ErrUnknownBand, bandKey)
	}
	if (band.Hidden && !o.AllowHidden) || band.Custom || band.Composable { // a composable band is subscribed by a composed key
		return nil, fmt.Errorf("%w: %s", ErrNotOffered, bandKey)
	}
	if err := sameCurrency(band, o.Currency, cat.Currency); err != nil {
		return nil, err
	}
	now := e.now().UTC()
	sub := budget.StartTrial(ws, product, band, now)
	a, err := budget.Open(cat, ws, band, o.Currency, o.Policy, sub.State == budget.StateTrial, now)
	if err != nil {
		return nil, err
	}
	if o.Seats != 0 {
		sku, ok := cat.SeatSKU(now)
		if !ok {
			return nil, ErrNoSeats
		}
		if o.Seats < 1 {
			return nil, fmt.Errorf("%w: at least one seat", budget.ErrInvalid)
		}
		if err := e.seatsFit(ctx, ws, product, cat, band, a, sku, o.Seats, now); err != nil {
			return nil, err
		}
		sub.Seats = o.Seats
	}
	err = e.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		data, _ := json.Marshal(sub)
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&subRow{WorkspaceID: ws, Product: product, State: string(sub.State), BandKey: sub.BandKey, Data: data, UpdatedAt: now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrExists
		}
		s := &state{e: e, tx: tx, cat: cat, sub: sub, accounts: map[string]*budget.Account{budget.BandBudget: a}, dirty: map[string]bool{budget.BandBudget: true}, now: now}
		return s.save()
	})
	if err != nil {
		return nil, err
	}
	return sub, nil
}

// Record charges counted usage (an email, a minute, a lookup). A repeated key is ignored.
func (e *Engine) Record(ctx context.Context, ws, product, sku string, qty int64, key string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		it, err := s.item(sku)
		if err != nil {
			return err
		}
		a := s.account(it)
		if a == nil {
			return nil // an add-on that is off counts nothing; Check refuses its use
		}
		before := a.Spent()
		ev, err := a.Record(s.cat, it, qty, s.now)
		if err != nil {
			return err
		}
		ok, err := s.ledger(a, "record", sku, "", qty, a.Spent()-before, key)
		if err != nil || !ok {
			if !ok {
				return errDuplicate
			}
			return err
		}
		s.emit(ev...)
		return nil
	})
}

var errDuplicate = errors.New("duplicate")

// Reserve holds qty of a reserved item (seats, packs, storage on hand) from now.
func (e *Engine) Reserve(ctx context.Context, ws, product, sku string, qty int64, key string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		it, err := s.item(sku)
		if err != nil {
			return err
		}
		a := s.account(it)
		if a == nil {
			return nil
		}
		before := a.Spent()
		ev, err := a.Reserve(s.cat, it, qty, s.now)
		if err != nil {
			return err
		}
		if ok, err := s.ledger(a, "reserve", sku, "", qty, a.Spent()-before, key); err != nil || !ok {
			if !ok {
				return errDuplicate
			}
			return err
		}
		s.emit(ev...)
		return nil
	})
}

// Release lowers what is held of sku from the next month on.
func (e *Engine) Release(ctx context.Context, ws, product, sku string, qty int64) error {
	return e.do(ctx, ws, product, func(s *state) error {
		it, err := s.item(sku)
		if err != nil {
			return err
		}
		if a := s.account(it); a != nil {
			a.Release(sku, qty)
			_, err = s.ledger(a, "release", sku, "", qty, 0, "")
		}
		return err
	})
}

// Hold sets what ws holds of a reserved item to qty (a pack turned on or off, BG-27): more is
// reserved from now, prorated; less is released from the next month on (this month's is not
// refunded). An item with a lowest band (MinBand) is refused on a smaller band.
func (e *Engine) Hold(ctx context.Context, ws, product, sku string, qty int64, key string) error {
	if qty < 0 {
		return fmt.Errorf("%w: a negative quantity", budget.ErrInvalid)
	}
	return e.do(ctx, ws, product, func(s *state) error {
		it, err := s.item(sku)
		if err != nil {
			return err
		}
		if !it.Reserve {
			return fmt.Errorf("%w: %s is not held", budget.ErrInvalid, sku)
		}
		a := s.account(it)
		if a == nil {
			return fmt.Errorf("%w: %s's budget is off", budget.ErrInvalid, sku)
		}
		h := a.Held[sku]
		switch {
		case qty > h:
			if d := a.Check(s.cat, it, qty-h, s.now); !d.Allow {
				more := ""
				if d.Suggest != "" {
					more = "; it needs " + d.Suggest + " or larger"
				}
				return fmt.Errorf("%w: %s is not available on this band (%s)%s", budget.ErrInvalid, sku, d.Reason, more)
			}
			before := a.Spent()
			ev, err := a.Reserve(s.cat, it, qty-h, s.now)
			if err != nil {
				return err
			}
			if ok, err := s.ledger(a, "reserve", sku, "", qty-h, a.Spent()-before, key); err != nil || !ok {
				if !ok {
					return errDuplicate
				}
				return err
			}
			s.emit(ev...)
		case qty < h:
			a.Release(sku, h-qty)
			_, err = s.ledger(a, "release", sku, "", h-qty, 0, "")
			return err
		}
		return nil
	})
}

// Start begins accruing an hourly item for entity.
func (e *Engine) Start(ctx context.Context, ws, product, entity, sku string, qty int64) error {
	return e.do(ctx, ws, product, func(s *state) error {
		it, err := s.item(sku)
		if err != nil {
			return err
		}
		a := s.account(it)
		if a == nil {
			return nil
		}
		ev, err := a.Start(s.cat, entity, it, qty, s.now)
		if err != nil {
			return err
		}
		s.emit(ev...)
		_, err = s.ledger(a, "start", sku, entity, qty, 0, "")
		return err
	})
}

// Stop accrues entity to now and stops it, in whichever budget runs it.
func (e *Engine) Stop(ctx context.Context, ws, product, entity string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		for _, a := range s.accounts {
			if r, ok := a.Running[entity]; ok {
				before := a.Spent()
				s.emit(a.Stop(s.cat, entity, s.now)...)
				_, err := s.ledger(a, "stop", r.SKU, entity, r.Qty, a.Spent()-before, "")
				return err
			}
		}
		return nil
	})
}

// Check says whether qty of sku may start or be used now (BG-10). An item of an add-on that is
// off is refused with reason "addon_off"; anything on an ending account with "account_halted".
func (e *Engine) Check(ctx context.Context, ws, product, sku string, qty int64) (budget.Decision, error) {
	var d budget.Decision
	err := e.do(ctx, ws, product, func(s *state) error {
		it, err := s.item(sku)
		if err != nil {
			return err
		}
		if s.sub.State == budget.StateHalted {
			d = budget.Decision{Reason: "account_halted"}
			return nil
		}
		a := s.account(it)
		if a == nil {
			d = budget.Decision{Reason: "addon_off"}
			return nil
		}
		d = a.Check(s.cat, it, qty, s.now)
		return nil
	})
	return d, err
}

// AddCard records a card. A trial converts: its account becomes the band prorated for the
// rest of the month, charged now (EvChargeDue, reason conversion).
func (e *Engine) AddCard(ctx context.Context, ws, product string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		wasTrial := s.sub.Convertible()
		ev, err := s.sub.AddCard(s.now)
		if err != nil {
			return err
		}
		s.emit(ev...)
		if !wasTrial {
			return nil
		}
		return s.convert()
	})
}

// convert makes a trial's account the paid one for the rest of the month and charges it.
func (s *state) convert() error {
	band, ok := s.cat.Band(s.sub.BandKey)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownBand, s.sub.BandKey)
	}
	old, err := s.trialAccount(band)
	if err != nil {
		return err
	}
	a, ev, err := old.Convert(s.cat, band, s.now)
	if err != nil {
		return err
	}
	s.accounts[budget.BandBudget], s.dirty[budget.BandBudget] = a, true
	s.emit(ev...)
	s.charge(a, a.Amount, budget.ChargeConversion, a.Period, s.now)
	return nil
}

// trialAccount is the trial's account this month, started when it halted in an earlier one: in
// the currency it was in, not the catalogue's.
func (s *state) trialAccount(band budget.Band) (*budget.Account, error) {
	if a := s.accounts[budget.BandBudget]; a != nil {
		return a, nil
	}
	return budget.Open(s.cat, s.sub.Workspace, band, s.currency, budget.PolicyHalt, true, s.now)
}

// monthly is what a month of the band key costs, in the account's currency.
func (s *state) monthly(key string) (int64, string, error) {
	cur := s.currency
	if cur == "" {
		cur = s.cat.Currency
	}
	band, ok := s.cat.Band(key)
	if !ok {
		return 0, "", fmt.Errorf("%w: %s", ErrUnknownBand, key)
	}
	n, ok := band.AmountIn(cur, s.cat.Currency)
	if !ok {
		return 0, "", fmt.Errorf("%w: %s in %s", budget.ErrNoPrice, key, cur)
	}
	return n, strings.ToUpper(cur), nil
}

// fromWallet says whether ws pays from its wallet: it is past its trial, and there is no card.
func (s *state) fromWallet() bool {
	return s.e.funds != nil && !s.sub.Card && (s.sub.State == budget.StateActive || s.sub.State == budget.StateGrace)
}

// affords refuses (ShortError) a charge the wallet can't pay when there is no card for it.
func (s *state) affords(amount int64, currency string) error {
	if amount <= 0 || !s.fromWallet() {
		return nil
	}
	have, err := s.e.funds(s.tx, s.sub.Workspace, s.sub.Product, currency)
	if err != nil {
		return err
	}
	if have < amount {
		return &ShortError{Need: amount, Have: have, Currency: strings.ToUpper(currency)}
	}
	return nil
}

// fund converts a trial whose wallet can pay a month of its band.
func (s *state) fund() (bool, error) {
	if s.e.funds == nil || !s.sub.Convertible() {
		return false, nil
	}
	need, cur, err := s.monthly(s.sub.BandKey)
	if err != nil {
		return false, err
	}
	have, err := s.e.funds(s.tx, s.sub.Workspace, s.sub.Product, cur)
	if err != nil || need <= 0 || have < need {
		return false, err
	}
	if a := s.accounts[budget.BandBudget]; a != nil {
		a.Policy = budget.PolicyHalt // going past the budget needs a card
	}
	s.emit(s.sub.AddFunds(s.now)...)
	return true, s.convert()
}

// AddFunds records a payment of amount that came into ws's wallet under reference, in the
// transaction that credited it (WithDB). A wallet that now holds a month of the band counts as a
// card: a trial converts, as AddCard does.
func (e *Engine) AddFunds(ctx context.Context, ws, product string, amount int64, currency, reference string) (converted bool, err error) {
	err = e.do(ctx, ws, product, func(s *state) error {
		have := amount
		if e.funds != nil {
			var err error
			if have, err = e.funds(s.tx, ws, product, currency); err != nil {
				return err
			}
		}
		var err error
		if converted, err = s.fund(); err != nil {
			return err
		}
		s.emit(budget.Event{Type: budget.EvWalletFunded, Workspace: ws, Product: product, At: s.now, Data: map[string]any{
			"amount": amount, "currency": strings.ToUpper(currency), "available": have, "reference": reference, "converted": converted}})
		return nil
	})
	return converted, err
}

// WalletNeed is what ws's wallet is asked to hold: Month is what the next month costs (a smaller
// band waiting for renewal counted), Available what the wallet can still pay.
type WalletNeed struct {
	State     budget.State `json:"state"`
	Card      bool         `json:"card"`
	Currency  string       `json:"currency"`
	Month     int64        `json:"month"`
	Available int64        `json:"available"`
	// Minimum is the least to put in now: a month's budget for a trial (it then converts), or
	// what the next month is short of. Suggested also covers what is left of this month when a
	// trial converts in its second half, so the money lasts through the next renewal.
	Minimum   int64 `json:"minimum"`
	Suggested int64 `json:"suggested"`
	// Owed is what a failed payment left owing: once the wallet holds it, usage goes on.
	Owed int64 `json:"owed,omitempty"`
}

// WalletNeed is what ws's wallet needs for product.
func (e *Engine) WalletNeed(ctx context.Context, ws, product string) (*WalletNeed, error) {
	n := &WalletNeed{}
	err := e.do(ctx, ws, product, func(s *state) error {
		key := s.sub.BandKey
		if s.sub.NextBandKey != "" && !s.sub.Convertible() {
			key = s.sub.NextBandKey
		}
		month, cur, err := s.monthly(key)
		if err != nil {
			return err
		}
		var have int64
		if e.funds != nil {
			if have, err = e.funds(s.tx, ws, product, cur); err != nil {
				return err
			}
		}
		*n = WalletNeed{State: s.sub.State, Card: s.sub.Card, Currency: cur, Month: month, Available: have, Minimum: max(month-have, 0)}
		n.Suggested = n.Minimum
		if s.sub.Convertible() && !s.now.Before(budget.WalletRemindersAt(s.now)[0]) {
			n.Suggested = max(month+budget.Prorate(month, s.now)-have, 0)
		}
		if s.failed() {
			n.Owed, err = s.unpaid()
		}
		return err
	})
	return n, err
}

// ExtendTrial moves ws's trial's end to until (staff, by, for reason). One halted at its end runs
// again on what was left of its trial budget.
func (e *Engine) ExtendTrial(ctx context.Context, ws, product string, until time.Time, by, reason string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		ev, err := s.sub.ExtendTrial(until, s.now, by, reason)
		if err != nil {
			return err
		}
		if s.accounts[budget.BandBudget] == nil {
			band, ok := s.cat.Band(s.sub.BandKey)
			if !ok {
				return fmt.Errorf("%w: %s", ErrUnknownBand, s.sub.BandKey)
			}
			a, err := s.trialAccount(band)
			if err != nil {
				return err
			}
			s.accounts[budget.BandBudget], s.dirty[budget.BandBudget] = a, true
		}
		s.emit(ev...)
		return nil
	})
}

// tickWallet converts a trial that ends with its wallet full, and reminds a wallet short of the
// next month.
func (s *state) tickWallet() error {
	if s.e.funds == nil {
		return nil
	}
	if s.sub.State == budget.StateTrial && !s.now.Before(s.sub.TrialEnds) {
		_, err := s.fund()
		return err
	}
	if s.sub.State != budget.StateActive || s.sub.Card {
		return nil
	}
	key := s.sub.BandKey
	if s.sub.NextBandKey != "" {
		key = s.sub.NextBandKey
	}
	need, cur, err := s.monthly(key)
	if err != nil {
		return err
	}
	have, err := s.e.funds(s.tx, s.sub.Workspace, s.sub.Product, cur)
	if err != nil {
		return err
	}
	s.emit(s.sub.RemindWallet(s.now, need, have, cur)...)
	return nil
}

// Override sets a staff override on a budget of ws (budgetName "" is the band's), or clears it
// (o nil): the budget is never below o.Amount until o.Until, whatever re-prices it, and a
// budget halted below that runs again (budget.Override; Origine D-422). by is the staff member.
func (e *Engine) Override(ctx context.Context, ws, product, budgetName string, o *budget.Override, by string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		a := s.accounts[budgetName]
		if a == nil {
			return ErrNoSubscription
		}
		if o != nil && o.Amount <= 0 {
			return fmt.Errorf("%w: an override's amount must be positive", budget.ErrInvalid)
		}
		s.emit(a.SetOverride(o, by, s.now)...)
		s.dirty[budgetName] = true
		return nil
	})
}

// Upgrade moves to a bigger band now (BG-13). In a trial it changes the band only (the trial
// cap stays); otherwise it charges the difference for the rest of the month.
func (e *Engine) Upgrade(ctx context.Context, ws, product, bandKey string) error {
	return e.do(ctx, ws, product, func(s *state) error { return s.upgrade(bandKey) })
}

func (s *state) upgrade(bandKey string) error {
	band, ok := s.cat.Band(bandKey)
	if !ok || band.Budget != budget.BandBudget || band.Hidden || band.Composable {
		return fmt.Errorf("%w: %s", ErrUnknownBand, bandKey)
	}
	a := s.accounts[budget.BandBudget]
	if a == nil {
		return ErrNoSubscription
	}
	if err := sameCurrency(band, a.Currency, s.cat.Currency); err != nil {
		return err
	}
	if err := fitsHeld(s.cat, band, s.heldWithSeats(a, s.sub.Seats), a.Currency, s.now); err != nil {
		return err
	}
	if s.sub.State == budget.StateTrial {
		amount, ok := band.AmountIn(a.Currency, s.cat.Currency)
		if !ok || amount <= a.BandAmount {
			return fmt.Errorf("%w: %s is not bigger than %s", budget.ErrInvalid, bandKey, a.BandKey)
		}
		s.sub.BandKey = band.Key
		s.emit(a.TrialUpgrade(s.cat, band, amount, s.now)...)
		return nil
	}
	charge, ev, err := a.Upgrade(s.cat, band, s.now)
	if err != nil {
		return err
	}
	if err := s.affords(charge, a.Currency); err != nil {
		return err
	}
	s.sub.BandKey, s.sub.NextBandKey = band.Key, ""
	s.emit(ev...)
	s.charge(a, charge, budget.ChargeUpgrade, band.Key+"@"+s.now.Format(time.RFC3339), s.now)
	return nil
}

// Downgrade sets a smaller band from the next month (BG-13).
func (e *Engine) Downgrade(ctx context.Context, ws, product, bandKey string) error {
	return e.do(ctx, ws, product, func(s *state) error { return s.downgrade(bandKey) })
}

func (s *state) downgrade(bandKey string) error {
	band, ok := s.cat.Band(bandKey)
	cur, _ := s.cat.Band(s.sub.BandKey)
	if !ok || band.Budget != budget.BandBudget || band.Hidden || band.Composable {
		return fmt.Errorf("%w: %s", ErrUnknownBand, bandKey)
	}
	if a := s.accounts[budget.BandBudget]; a != nil {
		if err := sameCurrency(band, a.Currency, s.cat.Currency); err != nil {
			return err
		}
	}
	smaller, err := s.smaller(band, cur)
	if err != nil {
		return err
	}
	if !smaller {
		return fmt.Errorf("%w: %s is not smaller than %s", budget.ErrInvalid, bandKey, cur.Key)
	}
	if a := s.accounts[budget.BandBudget]; a != nil {
		// against what the next month holds: a smaller seat limit waiting for renewal counts
		if err := fitsHeld(s.cat, band, s.heldWithSeats(a, s.sub.SeatsAtRenewal()), a.Currency, s.now); err != nil {
			return err
		}
	}
	s.sub.Downgrade(band)
	return nil
}

// smaller is whether band is smaller than cur, compared in the account's currency where both
// have a price in it (a composed budget is priced in one currency only), else in the catalogue's.
func (s *state) smaller(band, cur budget.Band) (bool, error) {
	smaller := band.Amount < cur.Amount
	if a := s.accounts[budget.BandBudget]; a != nil {
		to, ok1 := band.AmountIn(a.Currency, s.cat.Currency)
		from, ok2 := cur.AmountIn(a.Currency, s.cat.Currency)
		if !ok1 {
			return false, fmt.Errorf("%w: %s in %s", budget.ErrNoPrice, band.Key, a.Currency)
		}
		if ok2 {
			smaller = to < from
		}
	}
	return smaller, nil
}

// SetSeats sets ws's seat limit (Subscription.Seats): more seats at once, fewer from the next
// renewal. It is never below the workspace's members or the seats it holds, and more seats must
// fit the band (a month of each seat beyond what the band includes).
func (e *Engine) SetSeats(ctx context.Context, ws, product string, seats int) error {
	return e.do(ctx, ws, product, func(s *state) error { return s.setSeats(ctx, seats) })
}

func (s *state) setSeats(ctx context.Context, seats int) error {
	sku, ok := s.cat.SeatSKU(s.now)
	if !ok {
		return ErrNoSeats
	}
	if seats < 1 {
		return fmt.Errorf("%w: at least one seat", budget.ErrInvalid)
	}
	a := s.accounts[budget.BandBudget]
	if a == nil {
		return ErrNoSubscription
	}
	cur := s.sub.Seats
	if cur == 0 || seats >= cur {
		band, _ := s.cat.Band(s.sub.BandKey)
		if err := s.e.seatsFit(ctx, s.sub.Workspace, s.sub.Product, s.cat, band, a, sku, seats, s.now); err != nil {
			return err
		}
		s.sub.Seats, s.sub.NextSeats = seats, 0
		return nil
	}
	if err := s.e.notBelowMembers(ctx, s.sub.Workspace, s.sub.Product, a, sku, seats); err != nil {
		return err
	}
	s.sub.NextSeats = seats
	return nil
}

// Change moves ws to bandKey and seats together, in the order that lets both fit: a bigger band
// before more seats, fewer seats before a smaller band. bandKey "" or the current band keeps the
// band; seats 0 keeps the seat limit.
func (e *Engine) Change(ctx context.Context, ws, product, bandKey string, seats int) error {
	return e.do(ctx, ws, product, func(s *state) error {
		if bandKey == "" || bandKey == s.sub.BandKey {
			if bandKey == s.sub.BandKey && s.sub.NextBandKey != "" {
				s.sub.NextBandKey = "" // staying: a waiting downgrade is dropped
			}
			if seats == 0 {
				return nil
			}
			return s.setSeats(ctx, seats)
		}
		band, ok := s.cat.Band(bandKey)
		cur, _ := s.cat.Band(s.sub.BandKey)
		if !ok || band.Budget != budget.BandBudget {
			return fmt.Errorf("%w: %s", ErrUnknownBand, bandKey)
		}
		smaller, err := s.smaller(band, cur)
		if err != nil {
			return err
		}
		if smaller {
			if seats != 0 {
				if err := s.setSeats(ctx, seats); err != nil {
					return err
				}
			}
			return s.downgrade(bandKey)
		}
		if err := s.upgrade(bandKey); err != nil {
			return err
		}
		if seats == 0 {
			return nil
		}
		return s.setSeats(ctx, seats)
	})
}

// seatsFit checks a seat limit of seats against ws's members and band: the band must cover a
// month of the seats (beyond what it includes) with everything else held.
func (e *Engine) seatsFit(ctx context.Context, ws, product string, cat *budget.Catalog, band budget.Band, a *budget.Account, sku string, seats int, now time.Time) error {
	if err := e.notBelowMembers(ctx, ws, product, a, sku, seats); err != nil {
		return err
	}
	held := make(map[string]int64, len(a.Held)+1)
	for k, v := range a.Held {
		held[k] = v
	}
	held[sku] = max(held[sku], int64(seats)*budget.Micro)
	return fitsHeld(cat, band, held, a.Currency, now)
}

// notBelowMembers refuses a seat limit below the members (as the host counts them) or the seats held.
func (e *Engine) notBelowMembers(ctx context.Context, ws, product string, a *budget.Account, sku string, seats int) error {
	least := int((a.Held[sku] + budget.Micro - 1) / budget.Micro)
	if e.members != nil {
		n, err := e.members(ctx, ws, product)
		if err != nil {
			return err
		}
		least = max(least, n)
	}
	if seats < least {
		return fmt.Errorf("%w: %d seats, %d members", ErrSeatsTooFew, seats, least)
	}
	return nil
}

// heldWithSeats is what a holds, with a seat limit of seats held in full: the seats picked are
// paid for whether or not each is taken (0 is no limit: what is held).
func (s *state) heldWithSeats(a *budget.Account, seats int) map[string]int64 {
	sku, ok := s.cat.SeatSKU(s.now)
	if !ok || seats == 0 {
		return a.Held
	}
	held := make(map[string]int64, len(a.Held)+1)
	for k, v := range a.Held {
		held[k] = v
	}
	held[sku] = int64(seats) * budget.Micro
	return held
}

// SetPolicy sets what happens at 100% and the alert thresholds (nil keeps them) for a budget.
func (e *Engine) SetPolicy(ctx context.Context, ws, product, budgetName string, policy budget.Policy, thresholds []int) error {
	return e.do(ctx, ws, product, func(s *state) error {
		a := s.accounts[budgetName]
		if a == nil {
			return ErrNoSubscription
		}
		if policy != budget.PolicyHalt && policy != budget.PolicyContinue {
			return fmt.Errorf("%w: unknown policy %q", budget.ErrInvalid, policy)
		}
		if policy == budget.PolicyContinue && s.fromWallet() {
			return ErrCardRequired // what goes past the budget is charged as it happens
		}
		a.Policy = policy
		if thresholds != nil {
			a.Thresholds = thresholds
		}
		return nil
	})
}

// AddonOn turns on an add-on budget (the Envelope Assistant, BG-28): it needs a card, and its
// band prorated for the rest of the month is charged now.
func (e *Engine) AddonOn(ctx context.Context, ws, product, bandKey string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		band, ok := s.cat.Band(bandKey)
		if !ok || band.Budget == budget.BandBudget {
			return fmt.Errorf("%w: %s", ErrUnknownBand, bandKey)
		}
		if !s.sub.Card || s.sub.State != budget.StateActive {
			return ErrCardRequired
		}
		main := s.accounts[budget.BandBudget]
		if main == nil {
			return ErrNoSubscription
		}
		if err := sameCurrency(band, main.Currency, s.cat.Currency); err != nil {
			return err
		}
		if s.sub.Addons == nil {
			s.sub.Addons = map[string]string{}
		}
		s.sub.Addons[band.Budget] = band.Key
		if cur := s.accounts[band.Budget]; cur != nil {
			if cur.BandKey == band.Key {
				return nil
			}
			charge, ev, err := cur.Upgrade(s.cat, band, s.now)
			if err != nil { // smaller: from next month
				return nil
			}
			s.emit(ev...)
			s.charge(cur, charge, budget.ChargeAddon, band.Key+"@"+s.now.Format(time.RFC3339), s.now)
			return nil
		}
		a, err := budget.Open(s.cat, ws, band, main.Currency, budget.PolicyHalt, false, s.now)
		if err != nil {
			return err
		}
		a.Amount = budget.Prorate(a.BandAmount, s.now)
		s.accounts[band.Budget], s.dirty[band.Budget] = a, true
		s.charge(a, a.Amount, budget.ChargeAddon, a.Period, s.now)
		return nil
	})
}

// AddonOff turns an add-on off from the next month; this month's budget stays usable.
func (e *Engine) AddonOff(ctx context.Context, ws, product, budgetName string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		delete(s.sub.Addons, budgetName)
		return nil
	})
}

// RenewalFailed records a failed renewal charge: 7 days of grace (BG-17).
func (e *Engine) RenewalFailed(ctx context.Context, ws, product string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		ev, err := s.sub.RenewalFailed(s.now)
		s.emit(ev...)
		return err
	})
}

// Paid records a charge that settled: grace, or a halt for a failed payment, ends.
func (e *Engine) Paid(ctx context.Context, ws, product string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		ev, err := s.sub.Paid(s.now)
		s.emit(ev...)
		return err
	})
}

// Summary is a workspace's product as its billing screen shows it.
type Summary struct {
	Subscription *budget.Subscription       `json:"subscription"`
	Accounts     map[string]*budget.Account `json:"accounts"`
	Forecast     map[string]int64           `json:"forecast"`
	// Floors is, for each band on the ladder, the least it must be for what is held (Floor),
	// in the account's currency; a band below its floor is greyed out in the picker.
	Floors map[string]int64 `json:"floors,omitempty"`
	// CurrencyOpen: nobody has paid yet, so the budget can still move to another currency (SetCurrency).
	CurrencyOpen bool `json:"currencyOpen"`
}

// fits refuses band when it is below a month of what a holds.
func fits(cat *budget.Catalog, band budget.Band, a *budget.Account, now time.Time) error {
	return fitsHeld(cat, band, a.Held, a.Currency, now)
}

// fitsHeld is fits for held in currency.
// sameCurrency refuses a composed budget in a currency other than currency ("" is the catalogue's).
func sameCurrency(band budget.Band, currency, catCurrency string) error {
	cur, ok := band.ComposedCurrency()
	if !ok {
		return nil
	}
	if currency == "" {
		currency = catCurrency
	}
	if !strings.EqualFold(cur, currency) {
		return fmt.Errorf("%w: %s on a %s account", ErrCurrency, band.Key, strings.ToUpper(currency))
	}
	return nil
}

func fitsHeld(cat *budget.Catalog, band budget.Band, held map[string]int64, currency string, now time.Time) error {
	floor, err := budget.Floor(cat, band, held, currency, now)
	if err != nil {
		return err
	}
	amount, ok := band.AmountIn(currency, cat.Currency)
	if !ok {
		return fmt.Errorf("%w: %s in %s", budget.ErrNoPrice, band.Key, currency)
	}
	if !band.Custom && amount < floor {
		return fmt.Errorf("%w: %s is %d a month, what is held costs %d", ErrBandTooSmall, band.Key, amount, floor)
	}
	return nil
}

// Get is ws's product, rolled over and accrued to now.
func (e *Engine) Get(ctx context.Context, ws, product string) (*Summary, error) {
	var out *Summary
	err := e.do(ctx, ws, product, func(s *state) error {
		out = &Summary{Subscription: s.sub, Accounts: s.accounts, Forecast: map[string]int64{}}
		for n, a := range s.accounts {
			out.Forecast[n] = a.Forecast(s.now)
		}
		if a := s.accounts[budget.BandBudget]; a != nil && len(a.Held) > 0 {
			out.Floors = map[string]int64{}
			for _, b := range s.cat.Bands {
				if b.Budget != budget.BandBudget || b.Custom || b.Hidden || b.Composable {
					continue
				}
				if f, err := budget.Floor(s.cat, b, a.Held, a.Currency, s.now); err == nil {
					out.Floors[b.Key] = f
				}
			}
		}
		_, err := s.movable()
		if out.CurrencyOpen = err == nil; err != nil && !errors.Is(err, budget.ErrState) && !errors.Is(err, ErrUnknownBand) {
			return err
		}
		return nil
	})
	return out, err
}

// Tick moves every subscription along (trial reminders and ends, grace, notices, deletion)
// and rolls every account over and accrues it to now. The host runs it often (every few
// minutes); each workspace is its own transaction.
func (e *Engine) Tick(ctx context.Context) error {
	var keys []struct{ WorkspaceID, Product string }
	if err := e.db.WithContext(ctx).Model(&subRow{}).Where("state NOT IN ?", []string{string(budget.StateDeleted), string(budget.StateCancelled)}).Select("workspace_id, product").Scan(&keys).Error; err != nil {
		return err
	}
	var errs []error
	for _, k := range keys {
		if _, ok := e.catalogs[k.Product]; !ok {
			continue
		}
		err := e.do(ctx, k.WorkspaceID, k.Product, func(s *state) error {
			if err := s.tickWallet(); err != nil {
				return err
			}
			s.emit(s.sub.Tick(s.now)...)
			return nil
		})
		if err != nil && !errors.Is(err, ErrDeleted) {
			errs = append(errs, fmt.Errorf("%s/%s: %w", k.WorkspaceID, k.Product, err))
		}
	}
	return errors.Join(errs...)
}

// Unpublished is up to limit events not yet marked published, oldest first.
func (e *Engine) Unpublished(ctx context.Context, limit int) ([]EventRow, error) {
	var rows []EventRow
	err := e.db.WithContext(ctx).Where("published_at IS NULL").Order("id").Limit(limit).Find(&rows).Error
	return rows, err
}

// MarkPublished marks events published.
func (e *Engine) MarkPublished(ctx context.Context, ids ...int64) error {
	if len(ids) == 0 {
		return nil
	}
	return e.db.WithContext(ctx).Model(&EventRow{}).Where("id IN ?", ids).Update("published_at", e.now().UTC()).Error
}

// Invoices are ws's closed months for product, newest first, at most limit (0 is 24).
func (e *Engine) Invoices(ctx context.Context, ws, product string, limit int) ([]budget.Invoice, error) {
	if _, err := e.Catalog(product); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 24
	}
	var rows []invoiceRow
	if err := e.db.WithContext(ctx).Where("workspace_id = ? AND product = ?", ws, product).Order("period DESC, budget").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]budget.Invoice, 0, len(rows))
	for _, r := range rows {
		var inv budget.Invoice
		if err := json.Unmarshal(r.Data, &inv); err != nil {
			return nil, fmt.Errorf("invoice %s/%s/%s: %w", r.Product, r.Budget, r.Period, err)
		}
		out = append(out, inv)
	}
	return out, nil
}

// Event is the stored event as the budget package describes it.
func (r EventRow) Event() budget.Event {
	ev := budget.Event{Type: r.Type, Workspace: r.WorkspaceID, Product: r.Product, Budget: r.Budget, At: r.At}
	if len(r.Payload) > 0 {
		dec := json.NewDecoder(bytes.NewReader(r.Payload))
		dec.UseNumber()
		if dec.Decode(&ev.Data) == nil {
			for k, v := range ev.Data {
				ev.Data[k] = number(v)
			}
		}
	}
	return ev
}

// number turns a stored whole number back into the int64 the event was made with (amounts,
// steps); other numbers become float64.
func number(v any) any {
	n, ok := v.(json.Number)
	if !ok {
		return v
	}
	if i, err := n.Int64(); err == nil {
		return i
	}
	f, _ := n.Float64()
	return f
}

// Relay hands up to limit unpublished events to fn, oldest first, and marks each one published
// once fn returns nil. It stops at the first error, so an event is never skipped; fn may see an
// event again after a crash and must be idempotent (charges carry a "key" for that). It returns
// how many events were published. Hosts that set no Publisher run it on a timer.
func (e *Engine) Relay(ctx context.Context, limit int, fn func(budget.Event) error) (int, error) {
	rows, err := e.Unpublished(ctx, limit)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		if err := fn(r.Event()); err != nil {
			return n, fmt.Errorf("event %d (%s): %w", r.ID, r.Type, err)
		}
		if err := e.MarkPublished(ctx, r.ID); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

var _ budget.Meter = (*Engine)(nil)

// Cancel stops ws's subscription to product because the host deleted the workspace, and may
// still restore it (Origine's A6, D-392). Nothing more is charged, ticked or used; the collector
// voids its open charges (the engine answers ErrCancelled, an ErrDeleted) instead of declining
// them, so no failed-payment notices go to a deleted workspace. A cancelled subscription stays
// cancelled; a deleted one answers ErrDeleted.
func (e *Engine) Cancel(ctx context.Context, ws, product string) error {
	return e.doIn(ctx, ws, product, true, func(s *state) error {
		if s.sub.State == budget.StateCancelled {
			return nil
		}
		evs, err := s.sub.Cancel(s.now)
		if err != nil {
			return err
		}
		s.emit(evs...)
		return nil
	})
}

// voidedRow is a charge the collector voided (budget/collect's table, read here to raise it
// again; collect imports the engine, not the other way round).
type voidedRow struct {
	Key      string `gorm:"column:key"`
	Budget   string `gorm:"column:budget"`
	Reason   string `gorm:"column:reason"`
	BandKey  string `gorm:"column:band_key"`
	Amount   int64  `gorm:"column:amount"`
	Currency string `gorm:"column:currency"`
}

// Reinstate takes a cancelled subscription back to the state it was cancelled in, when the
// host restores the workspace, and raises again the charges voided while it was cancelled
// (with new keys): what the workspace owed is owed again. One that isn't cancelled is left
// alone.
func (e *Engine) Reinstate(ctx context.Context, ws, product string) error {
	return e.doIn(ctx, ws, product, true, func(s *state) error {
		if s.sub.State != budget.StateCancelled {
			return nil
		}
		since := s.sub.CancelledAt
		evs, err := s.sub.Reinstate(s.now)
		if err != nil {
			return err
		}
		s.emit(evs...)
		var voided []voidedRow
		if err := s.tx.Table("CapitalBudgetCharges").Select("key, budget, reason, band_key, amount, currency").
			Where(`"workspace_id" = ? AND "product" = ? AND "state" = ? AND "code" = ? AND "updated_at" >= ?`, ws, product, "void", "deleted", since).
			Order("id").Scan(&voided).Error; err != nil {
			return err
		}
		for _, v := range voided {
			if v.Amount <= 0 {
				continue
			}
			s.events = append(s.events, budget.Event{Type: budget.EvChargeDue, Workspace: ws, Product: product, Budget: v.Budget, At: s.now,
				Data: map[string]any{"amount": v.Amount, "currency": v.Currency, "reason": v.Reason, "band": v.BandKey,
					"key": v.Key + "#reinstated@" + s.now.Format(time.RFC3339)}})
		}
		return nil
	})
}

// lastAccount is the newest month's account of ws's band budget, running or not; nil when there
// is none.
func (s *state) lastAccount() (*budget.Account, error) {
	if a := s.accounts[budget.BandBudget]; a != nil {
		return a, nil
	}
	var rows []accountRow
	if err := s.tx.Where("workspace_id = ? AND product = ? AND budget = ?", s.sub.Workspace, s.sub.Product, budget.BandBudget).Order("period DESC").Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
		return nil, err
	}
	a := &budget.Account{}
	return a, json.Unmarshal(rows[0].Data, a)
}

// Postpone gives ws until at least until to pay (budget.Subscription.Postpone). It also takes
// back a subscription marked deleted, so the host must not call it for a workspace whose data it
// has deleted.
func (e *Engine) Postpone(ctx context.Context, ws, product string, until time.Time) error {
	return e.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		s, err := e.load(tx, ws, product, e.now().UTC())
		if err != nil {
			return err
		}
		if s.sub.State == budget.StateCancelled {
			return ErrCancelled
		}
		evs, changed := s.sub.Postpone(until, s.now)
		if !changed {
			return nil
		}
		s.emit(evs...)
		if s.accounts[budget.BandBudget] == nil { // it halted in an earlier month: open this one
			band, ok := s.cat.Band(s.sub.BandKey)
			if !ok {
				return fmt.Errorf("%w: %s", ErrUnknownBand, s.sub.BandKey)
			}
			last, err := s.lastAccount()
			if err != nil {
				return err
			}
			currency, policy := "", budget.PolicyHalt
			if last != nil {
				currency, policy = last.Currency, last.Policy
			}
			a, err := budget.Open(s.cat, ws, band, currency, policy, s.sub.State == budget.StateTrial, s.now)
			if err != nil {
				return err
			}
			s.accounts[budget.BandBudget], s.dirty[budget.BandBudget] = a, true
		}
		return s.save()
	})
}

// MoveToFree puts a halted ws on a free band at once, for a host that has one and keeps the
// workspace instead of deleting it: a fresh month on the free band, no add-ons and no seat limit.
// Charges that were declined, or never tried, are voided. One the provider may still settle is
// left to the collector.
func (e *Engine) MoveToFree(ctx context.Context, ws, product, bandKey string) error {
	return e.do(ctx, ws, product, func(s *state) error {
		if s.sub.State != budget.StateHalted {
			return fmt.Errorf("%w: moving to a free band in %s", budget.ErrState, s.sub.State)
		}
		band, ok := s.cat.Band(bandKey)
		if !ok || band.Budget != budget.BandBudget || band.Amount != 0 || band.Custom || band.Composable {
			return fmt.Errorf("%w: %s", ErrUnknownBand, bandKey)
		}
		last, err := s.lastAccount()
		if err != nil {
			return err
		}
		currency := ""
		if last != nil {
			currency = last.Currency
		}
		a, err := budget.Open(s.cat, ws, band, currency, budget.PolicyHalt, false, s.now)
		if err != nil {
			return err
		}
		if err := s.tx.Where("workspace_id = ? AND product = ? AND budget <> ? AND period = ?", ws, product, budget.BandBudget, a.Period).Delete(&accountRow{}).Error; err != nil {
			return err
		}
		if err := s.tx.Exec(`UPDATE "CapitalBudgetCharges" SET "state" = 'void', "code" = 'moved_to_free', "message" = 'the workspace moved to a free band', "next_at" = NULL, "updated_at" = ?
			WHERE "workspace_id" = ? AND "product" = ? AND ("state" = 'declined' OR ("state" = 'due' AND "attempts" = 0))`, s.now, ws, product).Error; err != nil {
			return err
		}
		from, cause, card := s.sub.BandKey, s.sub.Cause, s.sub.Card
		s.sub = budget.StartTrial(ws, product, band, s.now) // a free band starts active
		s.sub.Card = card
		s.accounts = map[string]*budget.Account{budget.BandBudget: a}
		s.dirty = map[string]bool{budget.BandBudget: true}
		s.emit(budget.Event{Type: budget.EvMovedToFree, Workspace: ws, Product: product, At: s.now, Data: map[string]any{"from": from, "band": band.Key, "cause": cause}})
		return nil
	})
}
