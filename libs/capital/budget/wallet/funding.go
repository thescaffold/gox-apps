package wallet

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/app/payment"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// States of a funding.
const (
	FundingOpen     = "open"     // the browser has it; nothing is known to be paid
	FundingPending  = "pending"  // the provider has it on its way (a transfer)
	FundingCredited = "credited" // paid, and in the wallet
	FundingExpired  = "expired"  // nothing came in GiveUp; it is still credited if it ever does
	FundingHeld     = "held"     // paid in another currency, or tagged for another product: staff look at it
)

var (
	// ErrNoRail: no provider here takes the budget's currency into a wallet.
	ErrNoRail = errors.New("wallet: no payment provider takes this currency here")
	// ErrNoFunding: no funding has the reference (for that workspace).
	ErrNoFunding = errors.New("wallet: no such payment")
	// ErrAmount: the amount asked for is below the provider's least, or not one it can take.
	ErrAmount = errors.New("wallet: this amount can't be paid")
	// ErrUnavailable: the provider gave no answer; ask again.
	ErrUnavailable = errors.New("wallet: the payment provider did not answer")
)

// Rail is a provider that takes money into wallets.
type Rail struct {
	Provider payment.PaymentReader
	// PublicKey is the provider's publishable key, for the browser.
	PublicKey  string
	Currencies []string
	// Min is the least it takes, in the currency's minor unit.
	Min int64
	// Fake marks a stand-in: the browser skips the provider and confirms at once.
	Fake bool
}

// Funding is one payment into a wallet. Asked and Paid are in micro-units.
type Funding struct {
	Reference   string    `gorm:"column:reference;primaryKey" json:"reference"`
	WorkspaceID string    `gorm:"column:workspace_id" json:"-"`
	Product     string    `gorm:"column:product" json:"-"`
	UserID      string    `gorm:"column:user_id" json:"-"`
	Provider    string    `gorm:"column:provider" json:"provider"`
	Currency    string    `gorm:"column:currency" json:"currency"`
	Asked       int64     `gorm:"column:asked" json:"asked"`
	Paid        int64     `gorm:"column:paid" json:"paid"`
	Channel     string    `gorm:"column:channel" json:"channel,omitempty"`
	State       string    `gorm:"column:state" json:"state"`
	Message     string    `gorm:"column:message" json:"message,omitempty"`
	CreatedAt   time.Time `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt   time.Time `gorm:"column:updated_at" json:"updatedAt"`
}

func (Funding) TableName() string { return "CapitalBudgetWalletFundings" }

// Setup is what the browser needs to pay. Amount is in the currency's minor unit.
type Setup struct {
	Provider  string `json:"provider"`
	Reference string `json:"reference"`
	PublicKey string `json:"publicKey,omitempty"`
	Amount    int64  `json:"amount"`
	Currency  string `json:"currency"`
	Email     string `json:"email"`
	// AccessCode is a payment the server opened (Open): the browser goes on with it, and sends the
	// provider no amount of its own.
	AccessCode string `json:"accessCode,omitempty"`
	Fake       bool   `json:"fake,omitempty"`
}

// Service takes payments into wallets.
type Service struct {
	db     *gorm.DB
	eng    *engine.Engine
	client string
	rails  []Rail
	now    func() time.Time

	// Credited is called after a payment is in the wallet, outside its transaction: the host has
	// the collector try the workspace's unpaid charges again.
	Credited func(ctx context.Context, ws string)
	// GiveUp is how long Sweep goes on asking about a payment nobody finished.
	GiveUp time.Duration
}

// New is a service on db for the client name providers take.
func New(db *gorm.DB, eng *engine.Engine, client string, rails ...Rail) *Service {
	return &Service{db: db, eng: eng, client: client, rails: rails, now: time.Now, GiveUp: 7 * 24 * time.Hour}
}

// WithClock sets the service's clock (tests).
func (s *Service) WithClock(now func() time.Time) *Service { s.now = now; return s }

func (s *Service) rail(match func(Rail) bool) (Rail, bool) {
	for _, r := range s.rails {
		if r.Provider != nil && match(r) {
			return r, true
		}
	}
	return Rail{}, false
}

// Takes says whether a wallet in currency can be funded here, and the least it takes (micro-units).
func (s *Service) Takes(currency string) (min int64, ok bool) {
	r, ok := s.rail(func(r Rail) bool { return takes(r, currency) })
	return r.Min * minor, ok
}

func takes(r Rail, currency string) bool {
	for _, c := range r.Currencies {
		if strings.EqualFold(c, currency) {
			return true
		}
	}
	return false
}

// minor is one minor unit (a cent, a kobo) in micro-units.
const minor = budget.Micro / 100

// Start opens a payment of amount (micro-units, whole minor units) into ws's wallet, in the
// currency of its budget: it needs a subscription.
func (s *Service) Start(ctx context.Context, ws, product, user, email string, amount int64) (*Setup, error) {
	need, err := s.eng.WalletNeed(ctx, ws, product)
	if err != nil {
		return nil, err
	}
	r, ok := s.rail(func(r Rail) bool { return takes(r, need.Currency) })
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoRail, need.Currency)
	}
	if amount < max(r.Min*minor, minor) || amount%minor != 0 {
		return nil, fmt.Errorf("%w: the least is %s %.2f", ErrAmount, need.Currency, float64(r.Min)/100)
	}
	first, _, _ := strings.Cut(email, "@")
	out, err := r.Provider.Init(first, "", email, user, s.client, ws, float64(amount/minor), need.Currency)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	ref, _ := out["reference"].(string)
	if ref == "" {
		return nil, fmt.Errorf("%w: %s opened no payment", ErrUnavailable, r.Provider.Name())
	}
	now := s.now().UTC()
	f := Funding{Reference: ref, WorkspaceID: ws, Product: product, UserID: user, Provider: r.Provider.Name(), Currency: need.Currency,
		Asked: amount, State: FundingOpen, CreatedAt: now, UpdatedAt: now}
	if err := s.db.WithContext(ctx).Create(&f).Error; err != nil {
		return nil, err
	}
	return &Setup{Provider: f.Provider, Reference: ref, PublicKey: r.PublicKey, Amount: amount / minor, Currency: f.Currency, Email: email, Fake: r.Fake}, nil
}

// Open opens the payment of set (Start's answer) with the provider from the server, when the
// provider can: its amount and the product's tag are then the server's. set gets the access code.
func (s *Service) Open(ctx context.Context, ws, user string, set *Setup) error {
	r, ok := s.rail(func(r Rail) bool { return r.Provider.Name() == set.Provider })
	o, can := r.Provider.(payment.Opener)
	if !ok || !can {
		return nil
	}
	code, err := o.Open(payment.OpenInput{Reference: set.Reference, Product: s.client, WorkspaceID: ws, UserID: user, Email: set.Email,
		Amount: set.Amount, Currency: set.Currency})
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	set.AccessCode = code
	return nil
}

// Confirm asks the provider about the payment of reference and credits what was paid, once: the
// amount is the provider's, never the browser's or a webhook's. ws, when given, must be the
// funding's. A payment that isn't there yet is answered with its state, not an error.
func (s *Service) Confirm(ctx context.Context, ws, reference string) (*Funding, error) {
	var f Funding
	err := s.db.WithContext(ctx).Where(`"reference" = ?`, reference).Take(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && ws != "" && f.WorkspaceID != ws) {
		return nil, ErrNoFunding
	}
	if err != nil {
		return nil, err
	}
	if f.State == FundingCredited || f.State == FundingHeld {
		return &f, nil
	}
	r, ok := s.rail(func(r Rail) bool { return r.Provider.Name() == f.Provider })
	if !ok {
		return nil, fmt.Errorf("%w: %s is not set up here", ErrNoRail, f.Provider)
	}
	got, err := r.Provider.Paid(reference)
	if err == nil && got == nil {
		err = errors.New("no answer")
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	now := s.now().UTC()
	credited := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f = Funding{}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(`"reference" = ?`, reference).Take(&f).Error; err != nil {
			return err
		}
		if f.State == FundingCredited || f.State == FundingHeld {
			return nil // reported twice at once
		}
		f.Channel, f.Message, f.UpdatedAt = got.Channel, got.Message, now
		switch {
		case got.Paid && !strings.EqualFold(got.Currency, f.Currency):
			f.State, f.Paid = FundingHeld, got.Amount*minor
			f.Message = fmt.Sprintf("paid in %s, not %s", strings.ToUpper(got.Currency), f.Currency)
		case got.Paid && got.Product != "" && !strings.EqualFold(got.Product, s.client):
			f.State, f.Paid = FundingHeld, got.Amount*minor
			f.Message = fmt.Sprintf("the payment is tagged for %s, not %s", got.Product, s.client)
		case got.Paid:
			f.State, f.Paid, f.Message = FundingCredited, got.Amount*minor, ""
			if err := s.credit(ctx, tx, f, now); err != nil {
				return err
			}
			credited = true
		case got.Pending:
			f.State = FundingPending
		case now.Sub(f.CreatedAt) >= s.GiveUp:
			f.State = FundingExpired
		default:
			f.State = FundingOpen
		}
		return tx.Model(&Funding{}).Where(`"reference" = ?`, reference).Updates(map[string]any{"state": f.State, "paid": f.Paid,
			"channel": f.Channel, "message": f.Message, "updated_at": now}).Error
	})
	if err != nil {
		return nil, err
	}
	if credited && s.Credited != nil {
		s.Credited(ctx, f.WorkspaceID)
	}
	return &f, nil
}

func (s *Service) credit(ctx context.Context, tx *gorm.DB, f Funding, now time.Time) error {
	if _, _, err := Post(tx, Entry{WorkspaceID: f.WorkspaceID, Product: f.Product, Kind: KindFund, Amount: f.Paid, Currency: f.Currency,
		Reference: "fund:" + f.Reference, By: f.UserID, CreatedAt: now}); err != nil {
		return err
	}
	return s.funded(ctx, tx, f.WorkspaceID, f.Product, f.Paid, f.Currency, f.Reference)
}

// funded tells the engine; the money stays in the wallet of a workspace that is gone meanwhile.
func (s *Service) funded(ctx context.Context, tx *gorm.DB, ws, product string, amount int64, currency, reference string) error {
	_, err := s.eng.WithDB(tx).AddFunds(ctx, ws, product, amount, currency, reference)
	if errors.Is(err, engine.ErrNoSubscription) || errors.Is(err, engine.ErrDeleted) {
		return nil
	}
	return err
}

// Correct adds (amount above zero) or takes money by hand, for reason, as the staff member by:
// a payment made outside the console, or one given back. A repeated reference changes nothing.
func (s *Service) Correct(ctx context.Context, ws, product string, amount int64, currency, reference, reason, by string) (Entry, error) {
	if strings.TrimSpace(reason) == "" || by == "" {
		return Entry{}, errors.New("wallet: a correction needs a reason and who made it")
	}
	var en Entry
	made := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		if en, made, err = Post(tx, Entry{WorkspaceID: ws, Product: product, Kind: KindCorrection, Amount: amount, Currency: currency,
			Reference: "staff:" + reference, Reason: reason, By: by, CreatedAt: s.now().UTC()}); err != nil || !made || amount < 0 {
			return err
		}
		return s.funded(ctx, tx, ws, product, amount, currency, "staff:"+reference)
	})
	if err == nil && made && amount > 0 && s.Credited != nil {
		s.Credited(ctx, ws)
	}
	return en, err
}

// Fundings are ws's payments that are on their way or held, newest first.
func (s *Service) Fundings(ctx context.Context, ws, product string) ([]Funding, error) {
	out := []Funding{}
	err := s.db.WithContext(ctx).Where(`"workspace_id" = ? AND "product" = ? AND "state" IN ?`, ws, product, []string{FundingPending, FundingHeld}).
		Order(`"created_at" DESC`).Limit(20).Find(&out).Error
	return out, err
}

// Sweep asks the provider about up to limit payments nobody finished: a browser closed before it
// confirmed, a webhook that never came. Each is asked less often the longer it is quiet, at
// least 10 minutes apart, and at most half an hour on its first day and 6 hours after. It returns
// how many were credited.
func (s *Service) Sweep(ctx context.Context, limit int) (int, error) {
	now := s.now().UTC()
	var refs []string
	err := s.db.WithContext(ctx).Raw(`UPDATE "CapitalBudgetWalletFundings" SET "updated_at" = @now WHERE "reference" IN (
		SELECT "reference" FROM "CapitalBudgetWalletFundings" WHERE "state" IN ('open', 'pending')
			AND "updated_at" + LEAST(GREATEST(interval '10 minutes', "updated_at" - "created_at"), CASE WHEN "updated_at" - "created_at" < interval '1 day' THEN interval '30 minutes' ELSE interval '6 hours' END) <= @now
		ORDER BY "updated_at" LIMIT @limit FOR UPDATE SKIP LOCKED) RETURNING "reference"`,
		map[string]any{"now": now, "limit": limit}).Scan(&refs).Error
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, ref := range refs {
		f, err := s.Confirm(ctx, "", ref)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", ref, err))
		} else if f.State == FundingCredited {
			n++
		}
	}
	return n, errors.Join(errs...)
}
