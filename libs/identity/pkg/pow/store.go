package pow

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// Spend records challenge as used until it expires and reports ErrSpent when
// it was used already, so one solution buys one request. Expired rows are
// dropped on the way.
func Spend(ctx context.Context, db *gorm.DB, challenge string, expires, now time.Time) error {
	db = db.WithContext(ctx)
	_ = db.Exec(`DELETE FROM "IdentityPowSpent" WHERE "expires_at" < ?`, now.UTC()).Error
	res := db.Exec(`INSERT INTO "IdentityPowSpent" ("challenge_hash", "expires_at") VALUES (?, ?)
		ON CONFLICT ("challenge_hash") DO NOTHING`, Hash(challenge), expires.UTC())
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrSpent
	}
	return nil
}
