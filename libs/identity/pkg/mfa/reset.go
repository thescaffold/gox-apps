package mfa

import (
	"context"

	"gorm.io/gorm"
)

// Reset takes away a person's second factors and recovery codes, whatever their workspaces
// require, and has them set up a new one: under entry.Rules.SecondFactor no workspace opens to
// them until they have (ReasonSetup). It is for a host's own recovery process, when someone has
// lost both and nobody in their workspace can help; how that process knows the person, and who is
// told, are the host's to decide. End their sessions with it (revocation.EndAll), in the same tx.
func Reset(ctx context.Context, tx *gorm.DB, userID string) error {
	tx = tx.WithContext(ctx)
	for _, table := range []string{"IdentityMfaFactors", "IdentityMfaRecoveryCodes", "IdentityMfaChallenges"} {
		if err := tx.Exec(`DELETE FROM "`+table+`" WHERE "user_id" = ?`, userID).Error; err != nil {
			return err
		}
	}
	return tx.Exec(`INSERT INTO "IdentityMfaResets" ("user_id", "reset_at") VALUES (?, now())
		ON CONFLICT ("user_id") DO UPDATE SET "reset_at" = EXCLUDED."reset_at"`, userID).Error
}

// MustEnrol reports whether the person's second factor was reset and they have set up none since.
func (s *Service) MustEnrol(ctx context.Context, userID string) (bool, error) {
	var n int64
	err := s.DB.WithContext(ctx).Raw(`SELECT COUNT(*) FROM "IdentityMfaResets" WHERE "user_id" = ?`, userID).Scan(&n).Error
	return n > 0, err
}
