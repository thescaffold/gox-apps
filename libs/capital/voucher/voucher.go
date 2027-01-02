// Package voucher is the codes a workspace gives its own buyers: percent or fixed, on some of
// what it sells or on all of it, between two days, and so many times in all and for each buyer.
//
// A use of a code is held when the buyer's order is made, used when the order is paid, and given
// back when it is not. Hold locks the code's row, so a limit is kept however many buyers come at
// the same moment. Every function takes the *gorm.DB to work on, so a host holds, uses and
// releases in the transaction of its own order.
//
// Needs migrations.AddCapitalVoucherCodes. Amounts are in the currency's smallest unit.
package voucher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Kinds of a code.
const (
	Percent = "percent" // Amount is hundredths of a percent: 1500 is 15%
	Fixed   = "fixed"   // Amount is in Currency
)

// States of a use.
const (
	Held     = "held"
	Used     = "used"
	Released = "released"
)

// Whole is all of an amount, in hundredths of a percent.
const Whole = 10_000

var (
	ErrNotFound = errors.New("voucher: there is no such code")
	ErrInvalid  = errors.New("voucher: this code can't be saved")
	ErrTaken    = errors.New("voucher: another code is called that")
	// Why a code can't be used. Each is a reason to show the buyer.
	ErrOff      = errors.New("voucher: the code is not in use")
	ErrEarly    = errors.New("voucher: the code can't be used yet")
	ErrExpired  = errors.New("voucher: the code has expired")
	ErrItem     = errors.New("voucher: the code is not for this")
	ErrCurrency = errors.New("voucher: the code is in another currency")
	ErrUsedUp   = errors.New("voucher: the code has been used up")
	ErrUsedEach = errors.New("voucher: the buyer has used the code already")
)

// Code is a code of a workspace.
type Code struct {
	ID          string     `json:"id"`
	WorkspaceID string     `json:"-"`
	Token       string     `json:"code"` // what the buyer types; its case doesn't matter
	Name        string     `json:"name"`
	Kind        string     `json:"kind"`
	Amount      int64      `json:"amount"`
	Currency    string     `json:"currency,omitempty"` // of a fixed code
	Items       []string   `json:"items"`              // the host's ids of what it is for; none: everything
	Uses        int        `json:"uses"`               // at most so many in all, 0 for no limit
	UsesEach    int        `json:"usesEach"`           // at most so many for each buyer, 0 for no limit
	StartsAt    *time.Time `json:"startsAt,omitempty"`
	EndsAt      *time.Time `json:"endsAt,omitempty"`
	Off         bool       `json:"off"`
	CreatedAt   time.Time  `json:"createdAt"`
	// Used and Held are how many uses are spent, and kept for orders under way.
	Used int `json:"used"`
	Held int `json:"held"`
}

var tokenLike = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{1,39}$`)

const most = 1<<31 - 1 // the column is an integer

func (c *Code) check() error {
	c.Token, c.Name, c.Currency = strings.ToUpper(strings.TrimSpace(c.Token)), strings.TrimSpace(c.Name), strings.ToUpper(strings.TrimSpace(c.Currency))
	switch {
	case c.WorkspaceID == "":
		return fmt.Errorf("%w: it needs a workspace", ErrInvalid)
	case !tokenLike.MatchString(c.Token):
		return fmt.Errorf("%w: a code is 2 to 40 letters, digits, dashes, dots and underscores", ErrInvalid)
	case len([]rune(c.Name)) > 200:
		return fmt.Errorf("%w: the name is too long", ErrInvalid)
	case c.Kind != Percent && c.Kind != Fixed:
		return fmt.Errorf("%w: it is percent or fixed", ErrInvalid)
	case c.Kind == Percent && (c.Amount <= 0 || c.Amount > Whole):
		return fmt.Errorf("%w: a percentage is above 0 and at most 100", ErrInvalid)
	case c.Kind == Fixed && (c.Amount <= 0 || c.Amount > most):
		return fmt.Errorf("%w: the amount is out of range", ErrInvalid)
	case c.Kind == Fixed && len(c.Currency) != 3:
		return fmt.Errorf("%w: a fixed amount needs a currency", ErrInvalid)
	case c.Uses < 0 || c.UsesEach < 0 || c.Uses > most || c.UsesEach > most:
		return fmt.Errorf("%w: a limit is 0 or more", ErrInvalid)
	case c.StartsAt != nil && c.EndsAt != nil && !c.EndsAt.After(*c.StartsAt):
		return fmt.Errorf("%w: it ends before it starts", ErrInvalid)
	}
	if c.Kind == Percent {
		c.Currency = ""
	}
	if c.Items == nil {
		c.Items = []string{}
	}
	return nil
}

type row struct {
	ID          string
	WorkspaceID string
	Token       string
	Name        string
	Kind        string
	Amount      int64
	Currency    string
	Items       string
	Uses        int
	UsesEach    int
	StartsAt    *time.Time
	EndsAt      *time.Time
	Off         bool
	CreatedAt   time.Time
	Used        int
	Held        int
}

func (r row) code() *Code {
	c := &Code{ID: r.ID, WorkspaceID: r.WorkspaceID, Token: r.Token, Name: r.Name, Kind: r.Kind, Amount: r.Amount, Currency: r.Currency, Items: []string{},
		Uses: r.Uses, UsesEach: r.UsesEach, StartsAt: r.StartsAt, EndsAt: r.EndsAt, Off: r.Off, CreatedAt: r.CreatedAt, Used: r.Used, Held: r.Held}
	_ = json.Unmarshal([]byte(r.Items), &c.Items)
	return c
}

// live is a use that counts against a limit: spent, or held and not run out.
const live = `("status" = 'used' OR ("status" = 'held' AND "expires_at" > @now))`

const fields = `t."id", t."workspace_id", t."token", t."name", t."kind", t."amount", t."currency", t."items"::text AS items, t."uses", t."uses_each",
	t."starts_at", t."ends_at", t."off", t."created_at",
	(SELECT count(*) FROM "CapitalVouchers" v WHERE v."voucher_type_id" = t."id" AND v."status" = 'used') AS used,
	(SELECT count(*) FROM "CapitalVouchers" v WHERE v."voucher_type_id" = t."id" AND v."status" = 'held' AND v."expires_at" > @now) AS held`

func read(ctx context.Context, db *gorm.DB, where string, args map[string]any) ([]Code, error) {
	args["now"] = time.Now().UTC()
	var rows []row
	if err := db.WithContext(ctx).Raw(`SELECT `+fields+` FROM "CapitalVoucherTypes" t WHERE t."deleted_at" IS NULL AND t."workspace_id" <> '' AND `+where+
		` ORDER BY t."created_at" DESC, t."id"`, args).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Code, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r.code())
	}
	return out, nil
}

// List is a workspace's codes, the newest first.
func List(ctx context.Context, db *gorm.DB, workspace string) ([]Code, error) {
	return read(ctx, db, `t."workspace_id" = @ws`, map[string]any{"ws": workspace})
}

// Get is a workspace's code by its id.
func Get(ctx context.Context, db *gorm.DB, workspace, id string) (*Code, error) {
	return one(read(ctx, db, `t."workspace_id" = @ws AND t."id" = @id`, map[string]any{"ws": workspace, "id": id}))
}

// Find is a workspace's code as a buyer typed it.
func Find(ctx context.Context, db *gorm.DB, workspace, token string) (*Code, error) {
	return one(read(ctx, db, `t."workspace_id" = @ws AND lower(t."token") = lower(@token)`, map[string]any{"ws": workspace, "token": strings.TrimSpace(token)}))
}

func one(list []Code, err error) (*Code, error) {
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	return &list[0], nil
}

// Save makes a code (ID "") or changes one. A use already held or spent keeps what it took off.
func Save(ctx context.Context, db *gorm.DB, c Code) (*Code, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	items, _ := json.Marshal(c.Items)
	now := time.Now().UTC()
	args := map[string]any{"id": c.ID, "ws": c.WorkspaceID, "token": c.Token, "name": c.Name, "kind": c.Kind, "amount": c.Amount, "currency": c.Currency,
		"items": string(items), "uses": c.Uses, "each": c.UsesEach, "starts": c.StartsAt, "ends": c.EndsAt, "off": c.Off, "now": now}
	stmt := `UPDATE "CapitalVoucherTypes" SET "token" = @token, "name" = @name, "kind" = @kind, "amount" = @amount, "currency" = @currency, "items" = CAST(@items AS jsonb),
		"uses" = @uses, "uses_each" = @each, "starts_at" = CAST(@starts AS timestamptz), "ends_at" = CAST(@ends AS timestamptz), "off" = @off, "updated_at" = @now
		WHERE "id" = @id AND "workspace_id" = @ws AND "deleted_at" IS NULL`
	if c.ID == "" {
		c.ID = uuid.NewString()
		args["id"] = c.ID
		stmt = `INSERT INTO "CapitalVoucherTypes" ("id", "created_at", "updated_at", "name", "token", "amount", "currency", "workspace_id", "kind", "items", "uses", "uses_each",
			"starts_at", "ends_at", "off") VALUES (@id, @now, @now, @name, @token, @amount, @currency, @ws, @kind, CAST(@items AS jsonb), @uses, @each,
			CAST(@starts AS timestamptz), CAST(@ends AS timestamptz), @off) ON CONFLICT DO NOTHING`
	} else {
		var n int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM "CapitalVoucherTypes" WHERE "workspace_id" = @ws AND lower("token") = lower(@token) AND "id" <> @id AND "deleted_at" IS NULL`,
			args).Scan(&n).Error; err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, ErrTaken
		}
	}
	res := db.WithContext(ctx).Exec(stmt, args)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		if strings.HasPrefix(stmt, "INSERT") {
			return nil, ErrTaken
		}
		return nil, ErrNotFound
	}
	return Get(ctx, db, c.WorkspaceID, c.ID)
}

// OffOf is what the code takes off amount for item at now, never more than amount; an error says why
// it takes nothing. Limits are not looked at: Hold does that.
func (c *Code) OffOf(amount int64, currency, item string, now time.Time) (int64, error) {
	switch {
	case c.Off:
		return 0, ErrOff
	case c.StartsAt != nil && now.Before(*c.StartsAt):
		return 0, ErrEarly
	case c.EndsAt != nil && !now.Before(*c.EndsAt):
		return 0, ErrExpired
	case !c.isFor(item):
		return 0, ErrItem
	case c.Kind == Fixed && !strings.EqualFold(c.Currency, currency):
		return 0, ErrCurrency
	}
	if c.Kind == Fixed {
		return min(c.Amount, amount), nil
	}
	return PartOf(amount, c.Amount), nil
}

func (c *Code) isFor(item string) bool {
	for _, i := range c.Items {
		if i == item {
			return true
		}
	}
	return len(c.Items) == 0
}

// PartOf is part (hundredths of a percent) of amount, exactly, and half a unit rounded up.
func PartOf(amount, part int64) int64 {
	n := new(big.Int).Mul(big.NewInt(amount), big.NewInt(part))
	n.Add(n, big.NewInt(Whole/2))
	return n.Quo(n, big.NewInt(Whole)).Int64()
}

// HoldInput is a use to keep for an order. Reference is the order's: holding twice for one is one
// use.
type HoldInput struct {
	Workspace, Token, User, Client string
	Reference, Item, Currency      string
	Amount                         int64
	Until                          time.Time
}

// Hold keeps a use of the code for an order under way and says what it takes off. Call it in the
// order's transaction: the code's row stays locked until that ends.
func Hold(ctx context.Context, tx *gorm.DB, in HoldInput) (*Code, int64, error) {
	now := time.Now().UTC()
	var id string
	if err := tx.WithContext(ctx).Raw(`SELECT "id" FROM "CapitalVoucherTypes" WHERE "workspace_id" = ? AND "workspace_id" <> '' AND lower("token") = lower(?) AND "deleted_at" IS NULL FOR UPDATE`,
		in.Workspace, strings.TrimSpace(in.Token)).Scan(&id).Error; err != nil {
		return nil, 0, err
	}
	if id == "" {
		return nil, 0, ErrNotFound
	}
	c, err := Get(ctx, tx, in.Workspace, id)
	if err != nil {
		return nil, 0, err
	}
	off, err := c.OffOf(in.Amount, in.Currency, in.Item, now)
	if err != nil {
		return nil, 0, err
	}
	var n struct{ All, Mine int }
	if err := tx.WithContext(ctx).Raw(`SELECT count(*) AS all, count(*) FILTER (WHERE "user_id" = @user) AS mine FROM "CapitalVouchers"
		WHERE "voucher_type_id" = @id AND "reference" IS DISTINCT FROM @ref AND `+live, map[string]any{"user": in.User, "id": id, "ref": in.Reference, "now": now}).Scan(&n).Error; err != nil {
		return nil, 0, err
	}
	switch {
	case c.Uses > 0 && n.All >= c.Uses:
		return nil, 0, ErrUsedUp
	case c.UsesEach > 0 && n.Mine >= c.UsesEach:
		return nil, 0, ErrUsedEach
	}
	err = tx.WithContext(ctx).Exec(`INSERT INTO "CapitalVouchers" ("id", "created_at", "updated_at", "user_id", "client_id", "workspace_id", "voucher_type_id", "status", "reference", "item", "value", "expires_at")
		VALUES (@uid, @now, @now, @user, @client, @ws, @id, 'held', @ref, @item, @value, @until)
		ON CONFLICT ("workspace_id", "reference") WHERE "reference" IS NOT NULL DO UPDATE SET "voucher_type_id" = EXCLUDED."voucher_type_id", "status" = 'held', "value" = EXCLUDED."value",
			"item" = EXCLUDED."item", "expires_at" = EXCLUDED."expires_at", "updated_at" = EXCLUDED."updated_at" WHERE "CapitalVouchers"."status" <> 'used'`,
		map[string]any{"uid": uuid.NewString(), "now": now, "user": in.User, "client": in.Client, "ws": in.Workspace, "id": id, "ref": in.Reference, "item": in.Item,
			"value": off, "until": in.Until.UTC()}).Error
	return c, off, err
}

// Extend keeps a held use until a later time.
func Extend(ctx context.Context, tx *gorm.DB, workspace, reference string, until time.Time) error {
	return tx.WithContext(ctx).Exec(`UPDATE "CapitalVouchers" SET "expires_at" = GREATEST("expires_at", ?), "updated_at" = ? WHERE "workspace_id" = ? AND "reference" = ? AND "status" = 'held'`,
		until.UTC(), time.Now().UTC(), workspace, reference).Error
}

// Take makes the use of an order that was paid final, within the code's limits. One that is still
// held is the order's. One that ran out or was given back before the money came is taken again only
// if there is one left: ErrUsedUp or ErrUsedEach says that there is none, and then nothing changes
// and the host decides (Spend, or the money goes back). Call it in the order's transaction.
func Take(ctx context.Context, tx *gorm.DB, workspace, reference string) error {
	db, now := tx.WithContext(ctx), time.Now().UTC()
	var id string
	if err := db.Raw(`SELECT "voucher_type_id" FROM "CapitalVouchers" WHERE "workspace_id" = ? AND "reference" = ?`, workspace, reference).Scan(&id).Error; err != nil || id == "" {
		return err // no code was used
	}
	var uses, each int
	if err := db.Raw(`SELECT "uses", "uses_each" FROM "CapitalVoucherTypes" WHERE "id" = ? FOR UPDATE`, id).Row().Scan(&uses, &each); err != nil {
		return err
	}
	args := map[string]any{"id": id, "ws": workspace, "ref": reference, "now": now}
	var n struct {
		Mine, All, Each int
	}
	if err := db.Raw(`SELECT count(*) FILTER (WHERE "reference" = @ref) AS mine, count(*) AS all,
		count(*) FILTER (WHERE "user_id" <> '' AND "user_id" = (SELECT "user_id" FROM "CapitalVouchers" WHERE "workspace_id" = @ws AND "reference" = @ref)) AS each
		FROM "CapitalVouchers" WHERE "voucher_type_id" = @id AND `+live, args).Scan(&n).Error; err != nil {
		return err
	}
	switch {
	case n.Mine > 0:
	case uses > 0 && n.All >= uses:
		return ErrUsedUp
	case each > 0 && n.Each >= each:
		return ErrUsedEach
	}
	return Spend(ctx, tx, workspace, reference)
}

// Spend makes the use of an order that was paid final. One that ran out or was given back before
// the money came is spent too, even above the limit: the buyer paid what the code left. Take keeps
// to the limit.
func Spend(ctx context.Context, tx *gorm.DB, workspace, reference string) error {
	return setState(ctx, tx, workspace, reference, Used)
}

// Release gives a held use back: the order came to nothing.
func Release(ctx context.Context, tx *gorm.DB, workspace, reference string) error {
	return setState(ctx, tx, workspace, reference, Released)
}

func setState(ctx context.Context, tx *gorm.DB, workspace, reference, to string) error {
	from := `"status" <> 'used'`
	if to == Released {
		from = `"status" = 'held'`
	}
	return tx.WithContext(ctx).Exec(`UPDATE "CapitalVouchers" SET "status" = ?, "updated_at" = ? WHERE "workspace_id" = ? AND "reference" = ? AND `+from,
		to, time.Now().UTC(), workspace, reference).Error
}

// Forget takes a buyer's id off the uses of a workspace: the limits still count them.
func Forget(ctx context.Context, tx *gorm.DB, workspace, user string) error {
	return tx.WithContext(ctx).Exec(`UPDATE "CapitalVouchers" SET "user_id" = '' WHERE "workspace_id" = ? AND "user_id" = ? AND "reference" IS NOT NULL`, workspace, user).Error
}
