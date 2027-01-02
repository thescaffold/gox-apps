// Package phone keeps the phone numbers people have proven to be theirs: the
// ones a sign-in code sent by SMS may sign them in with. A number belongs to
// one account, and an account has one number.
package phone

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ErrTaken: the number is another account's.
var ErrTaken = errors.New("another account signs in with that number")

// Number is a proven phone number (E.164).
type Number struct {
	Phone      string    `json:"phone"`
	VerifiedAt time.Time `json:"verifiedAt"`
}

// UserFor is the account number signs in to, or "".
func UserFor(ctx context.Context, db *gorm.DB, number string) (string, error) {
	var id string
	err := db.WithContext(ctx).Raw(`SELECT "user_id" FROM "IdentityPhones" WHERE "phone" = ?`, number).Scan(&id).Error
	return id, err
}

// Of is the account's number, or nil.
func Of(ctx context.Context, db *gorm.DB, userID string) (*Number, error) {
	var n Number
	res := db.WithContext(ctx).Raw(`SELECT "phone", "verified_at" FROM "IdentityPhones" WHERE "user_id" = ?`, userID).Scan(&n)
	if res.Error != nil || n.Phone == "" {
		return nil, res.Error
	}
	return &n, nil
}

// Claim makes number the account's, in place of the one it had. The caller has
// checked a code sent to it. A number that is another account's, here or as the
// name it signs in with, stays theirs (ErrTaken).
func Claim(ctx context.Context, db *gorm.DB, userID, number string, now time.Time) error {
	var n int64
	if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM "IdentityUsers" WHERE "ref" = ? AND "id" <> ? AND "deleted_at" IS NULL`, number, userID).Scan(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return ErrTaken
	}
	err := db.WithContext(ctx).Exec(`INSERT INTO "IdentityPhones" ("phone", "user_id", "verified_at") VALUES (?, ?, ?)
		ON CONFLICT ("user_id") DO UPDATE SET "phone" = EXCLUDED."phone", "verified_at" = EXCLUDED."verified_at"`, number, userID, now.UTC()).Error
	if err != nil && (strings.Contains(err.Error(), "23505") || strings.Contains(strings.ToLower(err.Error()), "duplicate")) {
		return ErrTaken
	}
	return err
}

// Remove takes the account's number away and returns it, or "" when it had none.
func Remove(ctx context.Context, db *gorm.DB, userID string) (string, error) {
	var was string
	err := db.WithContext(ctx).Raw(`DELETE FROM "IdentityPhones" WHERE "user_id" = ? RETURNING "phone"`, userID).Scan(&was).Error
	return was, err
}
