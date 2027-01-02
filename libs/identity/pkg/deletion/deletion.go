// Package deletion erases closed accounts.
//
// A person closes their account (POST /account/close or DELETE /account): it
// carries the closed_at attribute, every session ends, and its purge_at is set
// IDENTITY_DELETION_GRACE_DAYS on (Grace; at once when unset). During a grace
// period, signing in reopens the account (Reopen). Purge, run by the host on a
// timer, then erases what other parts hold (the host's PurgeElsewhere) and what
// identity holds: identity's rows for the person go, workspaces only they were
// in are deleted, and the account row stays as an empty id so nothing that
// names it breaks. Legal acceptances and the organisation's audit trail are
// kept (they name only the id).
//
// Identity owns none of the other parts, so the host provides, all optional:
//   - SoleOwner: the workspaces only this person owns (closing waits for a
//     transfer: 409 sole_owner);
//   - OnRequested: what to stop at once when someone closes their account;
//   - PurgeElsewhere: what to erase when the grace is over.
//
// A host that never runs Purge keeps closed accounts as before.
package deletion

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
)

// GraceEnv is the number of days a closed account can still be reopened by
// signing in, before Purge may erase it.
const GraceEnv = "IDENTITY_DELETION_GRACE_DAYS"

// Grace is IDENTITY_DELETION_GRACE_DAYS as a duration; zero when unset.
func Grace() time.Duration {
	d, err := strconv.Atoi(strings.TrimSpace(os.Getenv(GraceEnv)))
	if err != nil || d <= 0 {
		return 0
	}
	return time.Duration(d) * 24 * time.Hour
}

// ClosedAttr is the attribute a closed account carries.
const ClosedAttr = "closed_at"

var hooks struct {
	mu        sync.RWMutex
	soleOwner func(ctx context.Context, userID string) ([]string, error)
	requested func(ctx context.Context, userID string)
	elsewhere func(ctx context.Context, userID string) error
}

// SetSoleOwner registers the lookup of workspaces only userID owns, by name.
func SetSoleOwner(fn func(ctx context.Context, userID string) ([]string, error)) {
	hooks.mu.Lock()
	hooks.soleOwner = fn
	hooks.mu.Unlock()
}

// SetOnRequested registers what happens at once when someone closes their account.
func SetOnRequested(fn func(ctx context.Context, userID string)) {
	hooks.mu.Lock()
	hooks.requested = fn
	hooks.mu.Unlock()
}

// SetPurgeElsewhere registers the erasure of what other parts hold. An error
// leaves the account for the next Purge.
func SetPurgeElsewhere(fn func(ctx context.Context, userID string) error) {
	hooks.mu.Lock()
	hooks.elsewhere = fn
	hooks.mu.Unlock()
}

// SoleOwnerOf lists the workspaces only userID owns (none without a hook).
func SoleOwnerOf(ctx context.Context, userID string) ([]string, error) {
	hooks.mu.RLock()
	fn := hooks.soleOwner
	hooks.mu.RUnlock()
	if fn == nil {
		return nil, nil
	}
	return fn(ctx, userID)
}

// Requested tells the other parts at once.
func Requested(ctx context.Context, userID string) {
	hooks.mu.RLock()
	fn := hooks.requested
	hooks.mu.RUnlock()
	if fn != nil {
		fn(ctx, userID)
	}
}

func elsewhere(ctx context.Context, userID string) error {
	hooks.mu.RLock()
	fn := hooks.elsewhere
	hooks.mu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, userID)
}

// Schedule sets when a closed account may be purged: now plus Grace, or the
// date already set (closing twice keeps it). It returns that date.
func Schedule(ctx context.Context, db *gorm.DB, userID string, now time.Time) (time.Time, error) {
	var at []time.Time
	if err := db.WithContext(ctx).Raw(`SELECT "purge_at" FROM "IdentityUsers" WHERE "id" = ? AND "purge_at" IS NOT NULL`, userID).Scan(&at).Error; err != nil {
		return time.Time{}, err
	}
	if len(at) > 0 {
		return at[0].UTC(), nil
	}
	purgeAt := now.UTC().Add(Grace())
	return purgeAt, db.WithContext(ctx).Exec(`UPDATE "IdentityUsers" SET "purge_at" = ? WHERE "id" = ?`, purgeAt, userID).Error
}

// InGrace reports whether a closed account can still be reopened by signing
// in: a grace period is configured and its purge date has not come.
func InGrace(ctx context.Context, db *gorm.DB, userID string, now time.Time) (bool, error) {
	if Grace() <= 0 {
		return false, nil
	}
	var n int64
	err := db.WithContext(ctx).Raw(`SELECT count(*) FROM "IdentityUsers" WHERE "id" = ? AND "purge_at" > ? AND "deleted_at" IS NULL`, userID, now.UTC()).Scan(&n).Error
	return n > 0, err
}

// Reopen undoes a closure still inside its grace period: the closed_at
// attribute and the purge date go. It reports whether there was one to undo;
// without a grace period (Grace zero) there never is.
func Reopen(ctx context.Context, db *gorm.DB, userID string, now time.Time) (bool, error) {
	if Grace() <= 0 {
		return false, nil
	}
	var reopened bool
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Exec(`UPDATE "IdentityUsers" SET "purge_at" = NULL WHERE "id" = ? AND "purge_at" > ? AND "deleted_at" IS NULL`, userID, now.UTC())
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		reopened = true
		return tx.Exec(`DELETE FROM "IdentityAttributes" WHERE "user_id" = ? AND "key" = ?`, userID, ClosedAttr).Error
	})
	return reopened, err
}

// personRows are identity's tables keyed by user_id whose rows a purge
// deletes. Every other identity table that names a person is either here, in
// keptRows, or handled on its own (IdentityUsers, IdentityWorkspaces,
// IdentityRoleAssignments); a test holds that to the schema.
var personRows = []string{
	"IdentityApiKeys", "IdentityAttributes", "IdentityDeviceSessions", "IdentityDevices",
	"IdentityInvites", "IdentityMfaChallenges", "IdentityMfaFactors", "IdentityMfaRecoveryCodes", "IdentityMfaResets",
	"IdentityPermissions", "IdentityProviders", "IdentityPushTokens", "IdentityTeamMembers",
	"IdentityTokens", "IdentityUserClientWorkspaces", "IdentityUserKeys", "IdentityExports", "IdentityKnownDevices", "IdentityPhones", "IdentityHandoffs", "IdentityUsernames",
}

// keptRows name a person but are kept: they hold no personal data beyond the
// id, and are evidence (revocations keep old tokens refused; the
// organisation's audit trail; invitations sent, by inviter).
var keptRows = []string{"IdentityUserRevocations", "IdentityOrgEvents", "IdentityInvitations", "IdentityLegalAcceptances"}

// PersonTables is what a purge deletes from and what it keeps, for the test
// that holds them to the schema.
func PersonTables() (deleted, kept []string) {
	return append([]string(nil), personRows...), append([]string(nil), keptRows...)
}

// Purge erases up to limit closed accounts whose purge date has come and
// returns how many. An account whose other parts could not be erased is left
// for the next run.
func Purge(ctx context.Context, db *gorm.DB, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 50
	}
	var due []string
	if err := db.WithContext(ctx).Raw(`SELECT u."id" FROM "IdentityUsers" u
		WHERE u."purge_at" IS NOT NULL AND u."purge_at" <= ? AND u."deleted_at" IS NULL
		AND EXISTS (SELECT 1 FROM "IdentityAttributes" a WHERE a."user_id" = u."id" AND a."key" = ? AND a."deleted_at" IS NULL)
		ORDER BY u."purge_at" LIMIT ?`, now.UTC(), ClosedAttr, limit).Scan(&due).Error; err != nil {
		return 0, err
	}
	done := 0
	for _, id := range due {
		if err := elsewhere(ctx, id); err != nil {
			continue
		}
		if Erase(ctx, db, now, id) == nil {
			done++
		}
	}
	return done, nil
}

// Erase removes what identity holds for userID at once (Purge's last step, or
// a host's own erasure of an account it made): the person's rows, the
// workspaces no one else is in, and everything personal on the account row,
// which stays as an empty id.
func Erase(ctx context.Context, db *gorm.DB, now time.Time, userID string) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, t := range personRows {
			if err := tx.Exec(`DELETE FROM "`+t+`" WHERE "user_id" = ?`, userID).Error; err != nil {
				return err
			}
		}
		if err := tx.Exec(`DELETE FROM "IdentityRoleAssignments" WHERE "subject_type" = 'user' AND "subject_id" = ?`, userID).Error; err != nil {
			return err
		}
		if err := tx.Exec(`UPDATE "IdentityWorkspaces" w SET "deleted_at" = ? WHERE w."user_id" = ? AND w."deleted_at" IS NULL
				AND NOT EXISTS (SELECT 1 FROM "IdentityUserClientWorkspaces" m WHERE m."workspace_id" = w."id" AND m."deleted_at" IS NULL)`, now.UTC(), userID).Error; err != nil {
			return err
		}
		// email is unique and not null: the erased row keeps a placeholder that is no address
		return tx.Exec(`UPDATE "IdentityUsers" SET "name" = '', "email" = 'deleted:' || "id", "phone" = NULL, "ref" = NULL,
				"secret" = NULL, "status" = 'deleted', "purge_at" = NULL, "deleted_at" = ? WHERE "id" = ?`, now.UTC(), userID).Error
	})
}
