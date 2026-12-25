package org

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Units: a team seen as a place in the organisation. A role can be held over the whole workspace
// or over one unit and everything beneath it. What is held over a unit is never part of For (and
// so never in a token): a host that knows nothing of units cannot mistake it for workspace-wide
// access. Hosts that do know read it with UnitGrants and Below.

var (
	// ErrInUse refuses deleting a unit something still depends on.
	ErrInUse = errors.New("this is still in use")
	// ErrSeeded refuses deleting a role the host gave the workspace, or changing what it grants.
	ErrSeeded = errors.New("this role is built in; it can be renamed, but not deleted or given other permissions")
)

// Rules are a host's own rules for units and roles. The zero value is identity's behaviour.
type Rules struct {
	// Kind refuses a unit kind the workspace does not use. Nil: BuiltInKind.
	Kind func(ctx context.Context, db *gorm.DB, ws, kind string) error
	// NamesPerParent makes a unit's name unique beneath its parent, not in the whole workspace.
	// It governs names written from then on.
	NamesPerParent bool
	// BeforeDelete may refuse deleting a unit (wrap ErrInUse), inside the deleting transaction.
	BeforeDelete func(ctx context.Context, tx *gorm.DB, ws, unitID string) error
	// MayGrant may refuse actorID handing out permissions over unitID ("" for the whole
	// workspace); wrap ErrNotAllowed. It is asked when a known actor assigns a role or adds
	// permissions to one.
	MayGrant func(ctx context.Context, tx *gorm.DB, ws, actorID string, permissions []string, unitID string) error
}

// Change is one change to teams, roles or who holds them.
type Change struct {
	WorkspaceID, ActorID, Action, SubjectType, SubjectID string
	Detail                                               map[string]any
}

// ChangeObserver is the host's record of a change (its audit log, say). It runs inside the
// change's transaction: its error undoes the change. after, when not nil, runs once it is committed.
type ChangeObserver func(ctx context.Context, tx *gorm.DB, c Change) (after func(), err error)

var hooks struct {
	mu       sync.RWMutex
	rules    Rules
	observer ChangeObserver
}

// SetRules installs the host's rules; the zero Rules restores identity's own.
func SetRules(r Rules) {
	hooks.mu.Lock()
	hooks.rules = r
	hooks.mu.Unlock()
}

// SetChangeObserver installs the host's observer; nil removes it.
func SetChangeObserver(fn ChangeObserver) {
	hooks.mu.Lock()
	hooks.observer = fn
	hooks.mu.Unlock()
}

func rules() Rules {
	hooks.mu.RLock()
	defer hooks.mu.RUnlock()
	return hooks.rules
}

// BuiltInKind accepts identity's own kinds: team, group and department.
func BuiltInKind(kind string) error {
	if kind != KindTeam && kind != KindGroup && kind != KindDepartment {
		return fmt.Errorf("%w: kind must be team, group or department", ErrInvalid)
	}
	return nil
}

var kindRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

func (s *Service) checkKind(ctx context.Context, ws, kind string) error {
	if fn := rules().Kind; fn != nil {
		if !kindRE.MatchString(kind) {
			return fmt.Errorf("%w: choose a kind", ErrInvalid)
		}
		return fn(ctx, s.DB, ws, kind)
	}
	return BuiltInKind(kind)
}

func (s *Service) mayGrant(ctx context.Context, ws string, permissions []string, unitID string) error {
	fn, actor := rules().MayGrant, actorOf(ctx)
	if fn == nil || actor == "" || len(permissions) == 0 {
		return nil
	}
	return fn(ctx, s.DB, ws, actor, permissions, unitID)
}

// nameScope is what a unit's name must be unique within.
func nameScope(parent *string) string {
	switch {
	case !rules().NamesPerParent:
		return ""
	case parent == nil:
		return "top"
	}
	return *parent
}

// write makes one change: one at a time per workspace, so a move cannot make a cycle with another
// and a unit is not deleted as a role is given over it. do returns what changed (no Action when
// nothing did).
func (s *Service) write(ctx context.Context, ws string, do func(t *Service) (Change, error)) error {
	var done func()
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) (err error) {
		done, err = s.writeIn(ctx, tx, ws, do)
		return err
	})
	if err == nil && done != nil {
		done()
	}
	return err
}

// writeIn is write inside the caller's transaction. done, when not nil, is for the caller to run
// once that is committed.
func (s *Service) writeIn(ctx context.Context, tx *gorm.DB, ws string, do func(t *Service) (Change, error)) (done func(), err error) {
	if err := tx.WithContext(ctx).Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?, 7))`, ws).Error; err != nil {
		return nil, err
	}
	c, err := do(&Service{DB: tx})
	if err != nil || c.Action == "" {
		return nil, err
	}
	c.WorkspaceID, c.ActorID = ws, actorOf(ctx)
	hooks.mu.RLock()
	observer := hooks.observer
	hooks.mu.RUnlock()
	var after func()
	if observer != nil {
		if after, err = observer(ctx, tx, c); err != nil {
			return nil, err
		}
	}
	return func() {
		s.log(ctx, ws, c.Action, c.SubjectType, c.SubjectID, c.Detail)
		if after != nil {
			after()
		}
	}, nil
}

// CheckAssign refuses a role the actor (WithActor) could not give over unitID ("" for the whole
// workspace) right now: it does not exist, the actor does not manage roles, or the host's MayGrant
// says no. An invitation that carries the role asks when it is sent and again when it is accepted.
func (s *Service) CheckAssign(ctx context.Context, ws, roleID, unitID string) error {
	ok, err := s.Allowed(ctx, ws, actorOf(ctx), ManageRoles)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: only an owner or admin can give out roles", ErrNotAllowed)
	}
	role, err := s.role(ctx, ws, roleID)
	if err != nil {
		return err
	}
	if unitID != "" {
		if _, err := s.team(ctx, ws, unitID); err != nil {
			return err
		}
	}
	return s.mayGrant(ctx, ws, role.Permissions, unitID)
}

// AssignInTx is AssignIn inside the caller's transaction, for something that gives roles as part of
// a larger change. done, when not nil, records and announces it: run it once tx is committed.
func (s *Service) AssignInTx(ctx context.Context, tx *gorm.DB, ws, roleID, subjectType, subjectID, unitID string) (done func(), err error) {
	var role *Role
	logged, err := s.writeIn(ctx, tx, ws, func(t *Service) (c Change, err error) {
		c, role, err = t.assign(ctx, ws, roleID, subjectType, subjectID, unitID)
		return c, err
	})
	if err != nil || logged == nil {
		return nil, err
	}
	return func() { logged(); s.tellAssigned(ctx, ws, role, subjectType, subjectID) }, nil
}

// SetKind changes what kind of unit a team is.
func (s *Service) SetKind(ctx context.Context, ws, id, kind string) error {
	return s.write(ctx, ws, func(t *Service) (Change, error) {
		team, err := t.team(ctx, ws, id)
		if err != nil || team.Kind == kind {
			return Change{}, err
		}
		if err := t.checkKind(ctx, ws, kind); err != nil {
			return Change{}, err
		}
		if err := t.DB.Exec(`UPDATE "IdentityTeams" SET kind = ? WHERE id = ? AND workspace_id = ?`, kind, id, ws).Error; err != nil {
			return Change{}, err
		}
		return Change{Action: "team.updated", SubjectType: "team", SubjectID: id, Detail: map[string]any{"name": team.Name, "kind": kind}}, nil
	})
}

// KindsInUse counts the workspace's units of each kind.
func (s *Service) KindsInUse(ctx context.Context, ws string) (map[string]int64, error) {
	var rows []struct {
		Kind string
		N    int64
	}
	if err := s.DB.WithContext(ctx).Raw(`SELECT kind, count(*) AS n FROM "IdentityTeams" WHERE workspace_id = ? GROUP BY kind`, ws).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, r := range rows {
		out[r.Kind] = r.N
	}
	return out, nil
}

// SeedRole gives the workspace a built-in role, known to the host by key. Repeating it sets what
// the role grants and leaves the name the workspace may have given it.
func (s *Service) SeedRole(ctx context.Context, ws, key, name, description string, permissions []string) error {
	raw, err := seedPermissions(permissions)
	if err != nil {
		return err
	}
	if !kindRE.MatchString(key) {
		return fmt.Errorf("%w: a role's key is lowercase letters, digits and hyphens", ErrInvalid)
	}
	err = s.DB.WithContext(ctx).Exec(`INSERT INTO "IdentityCustomRoles" (id, workspace_id, "key", name, description, permissions, created_at) VALUES (?, ?, ?, ?, ?, ?::jsonb, ?)
		ON CONFLICT (workspace_id, "key") WHERE "key" IS NOT NULL DO UPDATE SET permissions = EXCLUDED.permissions`,
		uuid.NewString(), ws, key, name, description, raw, time.Now().UTC()).Error
	if isDuplicate(err) {
		return ErrDuplicate
	}
	return err
}

// SyncSeededRole sets what every workspace's built-in role key grants, for a host whose apps now
// contribute more or less to it.
func (s *Service) SyncSeededRole(ctx context.Context, key string, permissions []string) error {
	raw, err := seedPermissions(permissions)
	if err != nil {
		return err
	}
	return s.DB.WithContext(ctx).Exec(`UPDATE "IdentityCustomRoles" SET permissions = ?::jsonb WHERE "key" = ? AND permissions <> ?::jsonb`, raw, key, raw).Error
}

func seedPermissions(in []string) (string, error) {
	out, seen := []string{}, map[string]bool{}
	for _, p := range in {
		n, err := ValidatePermission(p, nil)
		if err != nil {
			return "", err
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	b, err := json.Marshal(out)
	return string(b), err
}

// subjects are the ids a role may be held through: the person's teams and every team above them.
func (s *Service) subjects(ctx context.Context, ws string, teams []string) ([]string, error) {
	set := map[string]bool{}
	for _, t := range teams {
		anc, err := s.ancestors(ctx, ws, t)
		if err != nil {
			return nil, err
		}
		for a := range anc {
			set[a] = true
		}
	}
	return sorted(set), nil
}

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// UnitGrant is what a person may do in one unit and everything beneath it.
type UnitGrant struct {
	UnitID      string   `json:"unitId"`
	Permissions []string `json:"permissions"`
}

// UnitGrants resolves the roles a person holds over units, directly or through a team. Someone
// with no seat in the workspace has none.
func (s *Service) UnitGrants(ctx context.Context, ws, userID string) ([]UnitGrant, error) {
	out := []UnitGrant{}
	if ok, err := s.IsMember(ctx, ws, userID); err != nil || !ok {
		return out, err
	}
	teams, err := s.TeamIDsOf(ctx, ws, userID)
	if err != nil {
		return nil, err
	}
	ids, err := s.subjects(ctx, ws, teams)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		UnitID      string
		Permissions []byte
	}
	if err := s.DB.WithContext(ctx).Raw(`SELECT a.scope_unit_id AS unit_id, r.permissions
		FROM "IdentityRoleAssignments" a
		JOIN "IdentityCustomRoles" r ON r.id = a.role_id AND r.workspace_id = a.workspace_id
		JOIN "IdentityTeams" t ON t.id = a.scope_unit_id AND t.workspace_id = a.workspace_id
		WHERE a.workspace_id = ? AND ((a.subject_type = 'user' AND a.subject_id = ?) OR (a.subject_type = 'team' AND a.subject_id IN ?))`,
		ws, userID, append(ids, "")).Scan(&rows).Error; err != nil {
		return nil, err
	}
	by := map[string]map[string]bool{}
	for _, r := range rows {
		var perms []string
		_ = json.Unmarshal(r.Permissions, &perms)
		if by[r.UnitID] == nil {
			by[r.UnitID] = map[string]bool{}
		}
		for _, p := range perms {
			by[r.UnitID][p] = true
		}
	}
	for id, perms := range by {
		out = append(out, UnitGrant{UnitID: id, Permissions: sorted(perms)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UnitID < out[j].UnitID })
	return out, nil
}

// Below returns units and every unit beneath them, without repeats. Ids of another workspace are
// left out.
func (s *Service) Below(ctx context.Context, ws string, units []string) ([]string, error) {
	out := []string{}
	if len(units) == 0 {
		return out, nil
	}
	err := s.DB.WithContext(ctx).Raw(`WITH RECURSIVE below AS (
			SELECT id FROM "IdentityTeams" WHERE workspace_id = ? AND id IN ?
			UNION
			SELECT t.id FROM "IdentityTeams" t JOIN below b ON t.parent_id = b.id WHERE t.workspace_id = ?
		) SELECT id FROM below ORDER BY id`, ws, units, ws).Scan(&out).Error
	return out, err
}

// Access is a person gaining or losing a role by a move: over the moved unit (Over is ""), or a
// role they hold through their place beneath it (Over is the unit it covers, "*" for the workspace).
type Access struct {
	UserID string `json:"userId"`
	Name   string `json:"name"`
	RoleID string `json:"roleId"`
	Role   string `json:"role"`
	Over   string `json:"over,omitempty"`
}

// MovePreview is what moving a unit would change.
type MovePreview struct {
	Gain []Access `json:"gain"`
	Lose []Access `json:"lose"`
}

// PreviewMove answers who would gain and lose access if unit id were moved beneath parentID ("" for
// the top level). It changes nothing.
func (s *Service) PreviewMove(ctx context.Context, ws, id, parentID string) (*MovePreview, error) {
	if _, err := s.team(ctx, ws, id); err != nil {
		return nil, err
	}
	if parentID != "" {
		if _, err := s.team(ctx, ws, parentID); err != nil {
			return nil, fmt.Errorf("%w: the parent is not in this workspace", ErrInvalid)
		}
	}
	var teams []Team
	if err := s.DB.WithContext(ctx).Where("workspace_id = ?", ws).Find(&teams).Error; err != nil {
		return nil, err
	}
	parent := map[string]string{}
	for _, t := range teams {
		if t.ParentID != nil {
			parent[t.ID] = *t.ParentID
		}
	}
	above := func(unit string) map[string]bool {
		out := map[string]bool{}
		for cur := unit; cur != "" && !out[cur]; cur = parent[cur] {
			out[cur] = true
		}
		return out
	}
	if above(parentID)[id] {
		return nil, ErrCycle
	}
	var in []struct{ UserID, TeamID string }
	if err := s.DB.WithContext(ctx).Raw(`SELECT m.user_id, m.team_id FROM "IdentityTeamMembers" m WHERE m.workspace_id = ?`, ws).Scan(&in).Error; err != nil {
		return nil, err
	}
	var held []struct{ RoleID, SubjectType, SubjectID, ScopeUnitID string }
	if err := s.DB.WithContext(ctx).Raw(`SELECT role_id, subject_type, subject_id, scope_unit_id FROM "IdentityRoleAssignments" WHERE workspace_id = ?`, ws).Scan(&held).Error; err != nil {
		return nil, err
	}
	type key struct{ user, role, over string }
	resolve := func() map[key]bool {
		out := map[key]bool{}
		over := above(id)
		add := func(user, role, unit string) {
			switch {
			case unit == "":
				out[key{user, role, "*"}] = true
				out[key{user, role, ""}] = true
			default:
				out[key{user, role, unit}] = true
				if over[unit] {
					out[key{user, role, ""}] = true
				}
			}
		}
		throughTeam := map[string][]int{}
		for i, a := range held {
			if a.SubjectType == SubjectUser {
				add(a.SubjectID, a.RoleID, a.ScopeUnitID)
			} else {
				throughTeam[a.SubjectID] = append(throughTeam[a.SubjectID], i)
			}
		}
		for _, m := range in {
			for t := range above(m.TeamID) {
				for _, i := range throughTeam[t] {
					add(m.UserID, held[i].RoleID, held[i].ScopeUnitID)
				}
			}
		}
		return out
	}
	before := resolve()
	parent[id] = parentID
	after := resolve()

	names := map[string]string{}
	people, err := s.Members(ctx, ws)
	if err != nil {
		return nil, err
	}
	for _, p := range people {
		names[p.UserID] = p.Name
	}
	roles, err := s.ListRoles(ctx, ws)
	if err != nil {
		return nil, err
	}
	roleNames := map[string]string{}
	for _, r := range roles {
		roleNames[r.ID] = r.Name
	}
	diff := func(a, b map[key]bool) []Access {
		out := []Access{}
		for k := range a {
			// Someone with no seat has no access to lose or gain.
			// A role over the whole workspace says it all; the unit need not be listed too.
			wide := key{k.user, k.role, "*"}
			if k.over == "" && a[wide] && !b[wide] {
				continue
			}
			if name, ok := names[k.user]; ok && !b[k] {
				out = append(out, Access{UserID: k.user, Name: name, RoleID: k.role, Role: roleNames[k.role], Over: k.over})
			}
		}
		sort.Slice(out, func(i, j int) bool {
			x, y := out[i], out[j]
			return fmt.Sprint(x.Name, "\x00", x.UserID, "\x00", x.Role, "\x00", x.Over) < fmt.Sprint(y.Name, "\x00", y.UserID, "\x00", y.Role, "\x00", y.Over)
		})
		return out
	}
	return &MovePreview{Gain: diff(after, before), Lose: diff(before, after)}, nil
}
