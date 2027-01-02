package invitation

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"gorm.io/gorm"

	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
)

// MaxRoles caps how many roles one invitation carries.
const MaxRoles = 20

var (
	// ErrHasAccount: the invited address has an account; its owner signs in and accepts.
	ErrHasAccount = errors.New("this address already has an account; sign in to accept")
	// ErrNeedsAccount: a shareable link proves no address, so it cannot make an account.
	ErrNeedsAccount = errors.New("create an account first, then open this link again")
)

// RoleGrant is a role an invitation gives, over the whole workspace or one unit (UnitID).
type RoleGrant struct {
	RoleID string `json:"roleId"`
	UnitID string `json:"unitId,omitempty"`
	// Role and Unit are their names when read; they are not kept with the invitation.
	Role string `json:"role,omitempty"`
	Unit string `json:"unit,omitempty"`
}

var (
	address func(ctx context.Context, db *gorm.DB, inv Invitation, token string) string
	signUp  atomic.Bool
)

// SetURL registers where the host's invitations open (a workspace's own address, say). An empty
// answer, or nil, means URL's.
func SetURL(f func(ctx context.Context, db *gorm.DB, inv Invitation, token string) string) {
	mu.Lock()
	address = f
	mu.Unlock()
}

// AllowSignUp lets someone with no account make one from an email invitation, without a code to the
// address as well (POST /invitations/register). Off unless the host turns it on.
func AllowSignUp(on bool) { signUp.Store(on) }

// SignUpAllowed reports AllowSignUp.
func SignUpAllowed() bool { return signUp.Load() }

// Address is where token opens for inv: the host's (SetURL), else URL's.
func (s *Service) Address(ctx context.Context, inv Invitation, token string) string {
	mu.RLock()
	f := address
	mu.RUnlock()
	if f != nil {
		if u := f(ctx, s.DB, inv, token); u != "" {
			return u
		}
	}
	return URL(token)
}

func hasAccount(db *gorm.DB, email string) (bool, error) {
	var n int64
	err := db.Raw(`SELECT count(*) FROM "IdentityUsers" WHERE (lower("email") = lower(?) OR lower("ref") = lower(?)) AND "deleted_at" IS NULL`, email, email).Scan(&n).Error
	return n > 0, err
}

// checkRoles refuses roles actorID could not give, and drops repeats and names.
func (s *Service) checkRoles(ctx context.Context, ws, actorID string, in []RoleGrant) ([]RoleGrant, error) {
	out, seen := []RoleGrant{}, map[RoleGrant]bool{}
	for _, g := range in {
		g = RoleGrant{RoleID: g.RoleID, UnitID: g.UnitID}
		if seen[g] {
			continue
		}
		seen[g] = true
		if len(out) == MaxRoles {
			return nil, fmt.Errorf("%w: at most %d roles", org.ErrInvalid, MaxRoles)
		}
		if err := org.New(s.DB).CheckAssign(org.WithActor(ctx, actorID), ws, g.RoleID, g.UnitID); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// Named fills in the names of roles and units, leaving out those that no longer exist.
func (s *Service) Named(ctx context.Context, ws string, in []RoleGrant) ([]RoleGrant, error) {
	out := []RoleGrant{}
	if len(in) == 0 {
		return out, nil
	}
	names := func(table string) (map[string]string, error) {
		var rows []struct{ ID, Name string }
		err := s.DB.WithContext(ctx).Table(table).Select("id, name").Where("workspace_id = ?", ws).Scan(&rows).Error
		m := map[string]string{}
		for _, r := range rows {
			m[r.ID] = r.Name
		}
		return m, err
	}
	roles, err := names(`"IdentityCustomRoles"`)
	if err != nil {
		return nil, err
	}
	units, err := names(`"IdentityTeams"`)
	if err != nil {
		return nil, err
	}
	for _, g := range in {
		g.Role, g.Unit = roles[g.RoleID], units[g.UnitID]
		if g.Role != "" && (g.UnitID == "" || g.Unit != "") {
			out = append(out, g)
		}
	}
	return out, nil
}

// giveRoles gives userID the invitation's roles on its sender's authority as it is now. A role or
// unit deleted since, or one the sender may no longer give (or has left), is skipped: the person
// still joins, and the accept event says what they did not get.
func (s *Service) giveRoles(ctx context.Context, tx *gorm.DB, inv Invitation, userID string) (done []func(), skipped []RoleGrant, err error) {
	ctx = org.WithActor(ctx, inv.InvitedBy)
	svc := org.New(tx)
	for _, g := range inv.Roles {
		err := svc.CheckAssign(ctx, inv.WorkspaceID, g.RoleID, g.UnitID)
		if errors.Is(err, org.ErrNotFound) || errors.Is(err, org.ErrNotAllowed) || errors.Is(err, org.ErrNotMember) {
			skipped = append(skipped, g)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		// done runs after tx is committed, so it must not use tx.
		f, err := org.New(s.DB).AssignInTx(ctx, tx, inv.WorkspaceID, g.RoleID, org.SubjectUser, userID, g.UnitID)
		if err != nil {
			return nil, nil, err
		}
		if f != nil {
			done = append(done, f)
		}
	}
	return done, skipped, nil
}
