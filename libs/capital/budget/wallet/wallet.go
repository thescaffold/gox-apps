// Package wallet lets a workspace pay its budget from money it put in beforehand, where no card
// can be saved (Origine D-431: Paystack takes transfers but no reusable card). The wallet is the
// workspace's, one per product, in the budget's currency.
//
//	w := wallet.New(db, eng, wallet.Rail{Provider: paystack, PublicKey: pk, Currencies: []string{"NGN"}, Min: 100_00})
//	eng.WithFunds(wallet.Available)   // the engine's say on conversion, bigger bands and reminders
//	col.WithWallet(wallet.Pay)        // the collector takes charges from the wallet first
//	w.Start(…) → the browser pays → w.Confirm(…); the provider's webhook calls w.Confirm too, and
//	w.Sweep(ctx, 50) on a timer finds what neither reported.
//
// Every movement locks the wallet's row and has a unique reference: a payment is credited once
// and a charge taken once, however often either is reported. The balance is never below zero.
package wallet

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Kinds of movement.
const (
	KindFund       = "fund"       // a payment came in
	KindCharge     = "charge"     // a budget charge was taken
	KindCorrection = "correction" // staff added or took, with a reason
)

var (
	// ErrShort: the wallet holds less than the movement takes; nothing was taken.
	ErrShort = errors.New("wallet: not enough in the wallet")
	// ErrCurrency: the wallet holds another currency.
	ErrCurrency = errors.New("wallet: the wallet is in another currency")
	// ErrReference: the reference was used for a different movement.
	ErrReference = errors.New("wallet: the reference was used for another movement")
)

// Wallet is what a workspace holds for a product. Balance is in micro-units.
type Wallet struct {
	WorkspaceID string    `gorm:"column:workspace_id;primaryKey" json:"workspace"`
	Product     string    `gorm:"column:product;primaryKey" json:"product"`
	Currency    string    `gorm:"column:currency" json:"currency"`
	Balance     int64     `gorm:"column:balance" json:"balance"`
	CreatedAt   time.Time `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt   time.Time `gorm:"column:updated_at" json:"updatedAt"`
}

func (Wallet) TableName() string { return "CapitalBudgetWallets" }

// Entry is one movement: Amount is positive in, negative out; Balance is what it left.
type Entry struct {
	ID          int64     `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	WorkspaceID string    `gorm:"column:workspace_id" json:"-"`
	Product     string    `gorm:"column:product" json:"-"`
	Kind        string    `gorm:"column:kind" json:"kind"`
	Amount      int64     `gorm:"column:amount" json:"amount"`
	Balance     int64     `gorm:"column:balance" json:"balance"`
	Currency    string    `gorm:"column:currency" json:"currency"`
	Reference   string    `gorm:"column:reference" json:"reference"`
	Reason      string    `gorm:"column:reason" json:"reason,omitempty"`
	By          string    `gorm:"column:by" json:"-"`
	CreatedAt   time.Time `gorm:"column:created_at" json:"at"`
}

func (Entry) TableName() string { return "CapitalBudgetWalletEntries" }

// Post makes one movement in tx and returns it. A movement already made under its reference is
// returned as it was made (made false). One that would leave less than nothing is ErrShort.
func Post(tx *gorm.DB, en Entry) (posted Entry, made bool, err error) {
	en.Currency = strings.ToUpper(en.Currency)
	if en.WorkspaceID == "" || en.Product == "" || en.Reference == "" || en.Currency == "" || en.Amount == 0 {
		return Entry{}, false, errors.New("wallet: a movement needs a workspace, a product, a currency, a reference and an amount")
	}
	if en.CreatedAt.IsZero() {
		en.CreatedAt = time.Now().UTC()
	}
	err = tx.Transaction(func(tx *gorm.DB) error {
		w := Wallet{WorkspaceID: en.WorkspaceID, Product: en.Product, Currency: en.Currency, CreatedAt: en.CreatedAt, UpdatedAt: en.CreatedAt}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&w).Error; err != nil {
			return err
		}
		// a fresh struct: gorm would add w's set fields to the query
		var held Wallet
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where(`"workspace_id" = ? AND "product" = ?`, en.WorkspaceID, en.Product).Take(&held).Error; err != nil {
			return err
		}
		var old []Entry
		if err := tx.Where(`"reference" = ?`, en.Reference).Limit(1).Find(&old).Error; err != nil {
			return err
		}
		if len(old) > 0 {
			o := old[0]
			if o.WorkspaceID != en.WorkspaceID || o.Product != en.Product || o.Kind != en.Kind || o.Amount != en.Amount || o.Currency != en.Currency {
				return fmt.Errorf("%w: %s", ErrReference, en.Reference)
			}
			posted = o
			return nil
		}
		if held.Currency != en.Currency {
			if held.Balance != 0 {
				return fmt.Errorf("%w: it holds %s, not %s", ErrCurrency, held.Currency, en.Currency)
			}
			held.Currency = en.Currency // empty: it follows the budget's currency
		}
		en.Balance = held.Balance + en.Amount
		if en.Balance < 0 {
			return fmt.Errorf("%w: it holds %d of %d", ErrShort, held.Balance, -en.Amount)
		}
		if err := tx.Model(&Wallet{}).Where(`"workspace_id" = ? AND "product" = ?`, en.WorkspaceID, en.Product).
			Updates(map[string]any{"balance": en.Balance, "currency": en.Currency, "updated_at": en.CreatedAt}).Error; err != nil {
			return err
		}
		if err := tx.Create(&en).Error; err != nil {
			return err
		}
		posted, made = en, true
		return nil
	})
	if err != nil {
		return Entry{}, false, err
	}
	return posted, made, nil
}

// Pay takes a budget charge from the wallet when it covers all of it: false, with nothing taken,
// when it doesn't. It is the collector's wallet (collect.WithWallet), called in the transaction
// that marks the charge paid.
func Pay(tx *gorm.DB, ws, product, currency string, amount int64, reference, reason string, at time.Time) (bool, error) {
	if amount <= 0 {
		return false, nil
	}
	_, _, err := Post(tx, Entry{WorkspaceID: ws, Product: product, Kind: KindCharge, Amount: -amount, Currency: currency,
		Reference: reference, Reason: reason, CreatedAt: at})
	if errors.Is(err, ErrShort) || errors.Is(err, ErrCurrency) {
		return false, nil
	}
	return err == nil, err
}

// Available is what the wallet holds less what the workspace still owes: the engine's Funds. A
// charge is queued before it is taken, so the balance alone would count that money twice. One
// statement reads both, so a charge being taken meanwhile is seen before or after, never between.
func Available(tx *gorm.DB, ws, product, currency string) (int64, error) {
	var n int64
	err := tx.Raw(`SELECT COALESCE((SELECT "balance" FROM "CapitalBudgetWallets" WHERE "workspace_id" = @ws AND "product" = @p AND "currency" = @c), 0)
		- COALESCE((SELECT SUM("amount") FROM "CapitalBudgetCharges" WHERE "workspace_id" = @ws AND "product" = @p AND "currency" = @c
			AND "state" IN ('due', 'declined', 'pending')), 0)::bigint`,
		map[string]any{"ws": ws, "p": product, "c": strings.ToUpper(currency)}).Row().Scan(&n)
	return n, err
}

// Get is ws's wallet for product; an empty one when it never held anything.
func Get(ctx context.Context, db *gorm.DB, ws, product string) (Wallet, error) {
	w := Wallet{WorkspaceID: ws, Product: product}
	err := db.WithContext(ctx).Where(`"workspace_id" = ? AND "product" = ?`, ws, product).Limit(1).Find(&w).Error
	return w, err
}

// Entries are ws's movements, newest first, at most limit (0 is 50).
func Entries(ctx context.Context, db *gorm.DB, ws, product string, limit int) ([]Entry, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	out := []Entry{}
	err := db.WithContext(ctx).Where(`"workspace_id" = ? AND "product" = ?`, ws, product).Order(`"id" DESC`).Limit(limit).Find(&out).Error
	return out, err
}
