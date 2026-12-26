package pkg

import (
	"context"
	"errors"

	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/mfa"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/sso"
)

func first(sid []string) string {
	if len(sid) == 0 {
		return ""
	}
	return sid[0]
}

// MayOpen checks that device session sid ("" for none) may open workspaceID for u, under the
// host's rules (pkg/entry): *entry.Refusal says why it may not, any other error that it could not
// be checked, which refuses it too. Without rules, or with no workspace, it is always nil.
func (s *AuthService) MayOpen(ctx context.Context, u *user.User, workspaceID, sid string) error {
	if workspaceID == "" || !entry.On() {
		return nil
	}
	var row struct{ Bound, SSO, Amr string }
	if sid != "" && s.db != nil && s.db.DB != nil {
		if err := s.db.DB.WithContext(ctx).Raw(`SELECT "bound_workspace_id" AS "bound", "sso_workspace_id" AS "sso", "amr"
			FROM "IdentityDeviceSessions" WHERE "id" = ? AND "user_id" = ? AND "deleted_at" IS NULL`, sid, u.Id).Scan(&row).Error; err != nil {
			return err
		}
	}
	refuse := func(reason string) error { return &entry.Refusal{WorkspaceID: workspaceID, Reason: reason} }
	if row.Bound != "" && row.Bound != workspaceID {
		return refuse(entry.ReasonBound)
	}
	if row.SSO != workspaceID {
		must, err := sso.EnforcedIn(ctx, workspaceID, u.Email)
		if err != nil {
			return err
		}
		if must {
			return refuse(entry.ReasonSSO)
		}
	}
	if row.Amr == "" && entry.Current().SecondFactor {
		if s.db == nil || s.db.DB == nil {
			return errors.New("identity: the second-factor requirement could not be read")
		}
		m := &mfa.Service{DB: s.db.DB}
		must, err := m.RequiredOf(ctx, workspaceID, u.Id)
		if err == nil && !must {
			must, err = m.MustEnrol(ctx, u.Id) // theirs was reset
		}
		if err != nil || !must {
			return err
		}
		on, err := m.Enrolled(ctx, u.Id)
		if err != nil {
			return err
		}
		if !on {
			return refuse(entry.ReasonSetup)
		}
		return refuse(entry.ReasonSecond)
	}
	return nil
}
