package mfa

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

// Whom a workspace's requirement covers.
const (
	// ScopeAll: every member.
	ScopeAll = "all"
	// ScopeAdmins: the workspace's owners and admins.
	ScopeAdmins = "admins"
)

// ErrScope: the scope is not one a policy can have.
var ErrScope = errors.New("a two-factor requirement covers all or admins")

// covers is the SQL for "this requirement covers the person with this seat".
const covers = `(p."scope" <> 'admins' OR u."status" IN ('owner', 'admin'))`

// PolicyChange is a change to a workspace's requirement.
type PolicyChange struct {
	WorkspaceID string
	ActorID     string
	Require     bool
	Scope       string
}

var policyObserver func(ctx context.Context, tx *gorm.DB, c PolicyChange) error

// SetPolicyObserver registers what records each change to a requirement, in the change's
// transaction: an error undoes it. Event (SetObserver) still follows.
func SetPolicyObserver(f func(ctx context.Context, tx *gorm.DB, c PolicyChange) error) {
	mu.Lock()
	policyObserver = f
	mu.Unlock()
}

// Requirement is the workspace's policy; the zero scope reads as ScopeAll.
func (s *Service) Requirement(ctx context.Context, workspaceID string) (Policy, error) {
	p := Policy{WorkspaceID: workspaceID, Scope: ScopeAll}
	if workspaceID == "" {
		return p, nil
	}
	var ps []Policy
	if err := s.DB.WithContext(ctx).Where(`"workspace_id" = ?`, workspaceID).Limit(1).Find(&ps).Error; err != nil {
		return p, err
	}
	if len(ps) == 1 {
		p = ps[0]
	}
	if p.Scope == "" {
		p.Scope = ScopeAll
	}
	return p, nil
}

// RequiredSeat reports whether the workspace requires 2FA of someone with this seat.
func (s *Service) RequiredSeat(ctx context.Context, workspaceID, seat string) (bool, error) {
	p, err := s.Requirement(ctx, workspaceID)
	return p.Require && (p.Scope != ScopeAdmins || seat == "owner" || seat == "admin"), err
}

// RequiredOf reports whether the workspace requires 2FA of this member of it.
func (s *Service) RequiredOf(ctx context.Context, workspaceID, userID string) (bool, error) {
	var n int64
	err := s.DB.WithContext(ctx).Raw(`SELECT COUNT(*) FROM "IdentityMfaPolicies" p
		JOIN "IdentityUserClientWorkspaces" u ON u."workspace_id" = p."workspace_id"
		WHERE p."workspace_id" = ? AND p."require" AND u."user_id" = ? AND u."deleted_at" IS NULL AND `+covers, workspaceID, userID).Scan(&n).Error
	return n > 0, err
}

// SetRequirement turns the workspace's requirement on or off, for whom scope says. Whoever turns
// it on must be enrolled themselves, so it never shuts out the only person who could turn it off
// (callers check that they may manage the workspace).
func (s *Service) SetRequirement(ctx context.Context, workspaceID, by string, require bool, scope string) error {
	switch scope {
	case "":
		scope = ScopeAll
	case ScopeAll, ScopeAdmins:
	default:
		return ErrScope
	}
	if require {
		ok, err := s.Enrolled(ctx, by)
		if err != nil {
			return err
		}
		if !ok {
			return ErrEnrollFirst
		}
	}
	mu.RLock()
	observe := policyObserver
	mu.RUnlock()
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO "IdentityMfaPolicies" ("workspace_id","require","scope","updated_by","updated_at")
			VALUES (?,?,?,?,?) ON CONFLICT ("workspace_id") DO UPDATE SET "require" = EXCLUDED."require", "scope" = EXCLUDED."scope",
			"updated_by" = EXCLUDED."updated_by", "updated_at" = EXCLUDED."updated_at"`,
			workspaceID, require, scope, by, s.now()).Error; err != nil {
			return err
		}
		if observe == nil {
			return nil
		}
		return observe(ctx, tx, PolicyChange{WorkspaceID: workspaceID, ActorID: by, Require: require, Scope: scope})
	})
}
