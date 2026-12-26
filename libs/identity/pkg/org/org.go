// Package org is a workspace's organisation: teams (a team, a group or a
// department, optionally nested), who is in them, company-defined roles holding
// permission strings, and who or which team holds each role.
//
// Everything is scoped to one workspace: every method takes the workspace id and
// refuses ids that belong to another, so a caller holding a team id from another
// workspace changes nothing and learns nothing. A person can only be added to a
// team (or given a role) if they hold a seat in the workspace.
//
// A custom role grants permission strings (see ValidatePermission). A person's
// effective custom-role permissions are those of roles given to them directly,
// to any team they are in, or to an ancestor of such a team (a role on a
// department reaches the teams beneath it).
package org

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Team kinds.
const (
	KindTeam       = "team"
	KindGroup      = "group"
	KindDepartment = "department"
)

// Team member roles.
const (
	TeamLead   = "lead"
	TeamMember = "member"
)

// Who holds a custom role.
const (
	SubjectUser = "user"
	SubjectTeam = "team"
)

// Errors a caller can match.
var (
	ErrNotFound   = errors.New("not found")
	ErrInvalid    = errors.New("invalid")
	ErrNotMember  = errors.New("that person is not in this workspace")
	ErrDuplicate  = errors.New("that name is already used in this workspace")
	ErrHasChild   = errors.New("this team has teams beneath it; move or delete them first")
	ErrCycle      = errors.New("a team cannot sit beneath itself")
	ErrPermission = errors.New("invalid permission")
)

type actorKey struct{}

// WithActor records who is making the changes in ctx, so they are written to the
// audit trail. Calls without an actor change things and leave no event.
func WithActor(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, actorKey{}, userID)
}

func actorOf(ctx context.Context) string { s, _ := ctx.Value(actorKey{}).(string); return s }

// Notifier tells a person something happened to their place in the organisation
// (added to a team, given a role). The host connects it to its notification centre.
type Notifier func(ctx context.Context, workspaceID, userID, title, body, link string)

var notifier struct {
	mu sync.RWMutex
	fn Notifier
}

// SetNotifier installs the host's notifier; with none, nobody is notified.
func SetNotifier(fn Notifier) {
	notifier.mu.Lock()
	notifier.fn = fn
	notifier.mu.Unlock()
}

func (s *Service) tell(ctx context.Context, ws, user, title, body string) {
	notifier.mu.RLock()
	fn := notifier.fn
	notifier.mu.RUnlock()
	if fn != nil && user != "" && user != actorOf(ctx) { // you are not told about what you did yourself
		fn(context.WithoutCancel(ctx), ws, user, title, body, "/personal")
	}
}

// Event is one entry of the audit trail.
type Event struct {
	ID          string          `json:"id"`
	ActorID     string          `json:"actorId" gorm:"column:actor_id"`
	ActorName   string          `json:"actorName" gorm:"column:actor_name"`
	Action      string          `json:"action"`
	SubjectType string          `json:"subjectType" gorm:"column:subject_type"`
	SubjectID   string          `json:"subjectId" gorm:"column:subject_id"`
	Detail      json.RawMessage `json:"detail"`
	CreatedAt   time.Time       `json:"createdAt" gorm:"column:created_at"`
}

// log appends to the audit trail when an actor is known. It never fails the change.
func (s *Service) log(ctx context.Context, ws, action, subjectType, subjectID string, detail map[string]any) {
	actor := actorOf(ctx)
	if actor == "" {
		return
	}
	raw, _ := json.Marshal(detail)
	_ = s.DB.WithContext(ctx).Exec(`INSERT INTO "IdentityOrgEvents" (id, workspace_id, actor_id, action, subject_type, subject_id, detail) VALUES (?, ?, ?, ?, ?, ?, ?::jsonb)`,
		uuid.NewString(), ws, actor, action, subjectType, subjectID, string(raw)).Error
}

// Activity returns the workspace's most recent organisation changes, newest first.
func (s *Service) Activity(ctx context.Context, ws string, limit int) ([]Event, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []Event{}
	err := s.DB.WithContext(ctx).Raw(`SELECT e.id, e.actor_id, COALESCE(u.name, '') AS actor_name, e.action, e.subject_type, e.subject_id, e.detail, e.created_at
		FROM "IdentityOrgEvents" e LEFT JOIN "IdentityUsers" u ON u.id = e.actor_id
		WHERE e.workspace_id = ? ORDER BY e.created_at DESC, e.id DESC LIMIT ?`, ws, limit).Scan(&out).Error
	return out, err
}

// PurgeActivity deletes at most limit entries of the audit trail, of any workspace, from before
// cutoff, and returns how many: a host that keeps it for a limited time repeats it until it answers
// fewer than limit.
func (s *Service) PurgeActivity(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	if limit < 1 {
		return 0, fmt.Errorf("%w: a batch has at least one entry", ErrInvalid)
	}
	res := s.DB.WithContext(ctx).Exec(`DELETE FROM "IdentityOrgEvents" WHERE id IN (SELECT id FROM "IdentityOrgEvents" WHERE created_at < ? ORDER BY created_at LIMIT ?)`, cutoff, limit)
	return res.RowsAffected, res.Error
}

// Service is the organisation store.
type Service struct{ DB *gorm.DB }

// New returns a Service over db.
func New(db *gorm.DB) *Service { return &Service{DB: db} }

// --- teams ----------------------------------------------------------------

// Team is a team, group or department.
type Team struct {
	ID          string    `json:"id" gorm:"column:id;primaryKey"`
	WorkspaceID string    `json:"workspaceId" gorm:"column:workspace_id"`
	ParentID    *string   `json:"parentId" gorm:"column:parent_id"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"createdAt" gorm:"column:created_at"`
	// Members is filled by ListTeams.
	Members int `json:"members" gorm:"->;column:members"`
	// NameScope is what Name is unique within (Rules.NamesPerParent).
	NameScope string `json:"-" gorm:"column:name_scope"`
}

func (Team) TableName() string { return "IdentityTeams" }

func cleanName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if n := len([]rune(s)); n < 1 || n > 80 {
		return "", fmt.Errorf("%w: a name is 1-80 characters", ErrInvalid)
	}
	return s, nil
}

func cleanDesc(s string) (string, error) {
	s = strings.TrimSpace(s)
	if len([]rune(s)) > 500 {
		return "", fmt.Errorf("%w: a description is at most 500 characters", ErrInvalid)
	}
	return s, nil
}

func isDuplicate(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "23505") || strings.Contains(strings.ToLower(err.Error()), "duplicate key"))
}

func (s *Service) team(ctx context.Context, ws, id string) (*Team, error) {
	var t Team
	if err := s.DB.WithContext(ctx).Where("id = ? AND workspace_id = ?", id, ws).First(&t).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &t, nil
}

// CreateTeam adds a team under parentID (empty for top level).
func (s *Service) CreateTeam(ctx context.Context, ws, name, kind, description, parentID string) (*Team, error) {
	name, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	if description, err = cleanDesc(description); err != nil {
		return nil, err
	}
	if kind == "" {
		kind = KindTeam
	}
	t := &Team{ID: uuid.NewString(), WorkspaceID: ws, Name: name, Kind: kind, Description: description, CreatedAt: time.Now().UTC()}
	err = s.write(ctx, ws, func(s *Service) (Change, error) {
		if err := s.checkKind(ctx, ws, kind); err != nil {
			return Change{}, err
		}
		if parentID != "" {
			if _, err := s.team(ctx, ws, parentID); err != nil {
				return Change{}, fmt.Errorf("%w: the parent is not in this workspace", ErrInvalid)
			}
			t.ParentID = &parentID
		}
		t.NameScope = nameScope(t.ParentID)
		if err := s.DB.WithContext(ctx).Create(t).Error; err != nil {
			if isDuplicate(err) {
				return Change{}, ErrDuplicate
			}
			return Change{}, err
		}
		return Change{Action: "team.created", SubjectType: "team", SubjectID: t.ID, Detail: map[string]any{"name": t.Name, "kind": t.Kind, "parentId": parentID}}, nil
	})
	if err != nil {
		return nil, err
	}
	return t, nil
}

// ListTeams returns the workspace's teams with member counts, by name.
func (s *Service) ListTeams(ctx context.Context, ws string) ([]Team, error) {
	return s.ListTeamsIn(ctx, ws, Reach{All: true})
}

// ListTeamsIn is ListTeams as far as r reaches.
func (s *Service) ListTeamsIn(ctx context.Context, ws string, r Reach) ([]Team, error) {
	var out []Team
	err := s.DB.WithContext(ctx).Raw(`SELECT t.*, (SELECT count(*) FROM "IdentityTeamMembers" m WHERE m.team_id = t.id) AS members
		FROM "IdentityTeams" t WHERE t.workspace_id = ? AND (? OR t.id IN ?) ORDER BY lower(t.name), t.id`, ws, r.All, orNone(r.Teams)).Scan(&out).Error
	if out == nil {
		out = []Team{}
	}
	return out, err
}

// UpdateTeam renames, re-describes or moves a team. parentID nil leaves the
// parent alone; a pointer to "" makes it top level.
func (s *Service) UpdateTeam(ctx context.Context, ws, id string, name, description *string, parentID *string) (*Team, error) {
	var t *Team
	err := s.write(ctx, ws, func(s *Service) (Change, error) {
		var err error
		if t, err = s.team(ctx, ws, id); err != nil {
			return Change{}, err
		}
		if name != nil {
			if t.Name, err = cleanName(*name); err != nil {
				return Change{}, err
			}
		}
		if description != nil {
			if t.Description, err = cleanDesc(*description); err != nil {
				return Change{}, err
			}
		}
		detail := map[string]any{"name": t.Name}
		if parentID != nil {
			from := ""
			if t.ParentID != nil {
				from = *t.ParentID
			}
			if *parentID == "" {
				t.ParentID = nil
			} else {
				if _, err := s.team(ctx, ws, *parentID); err != nil {
					return Change{}, fmt.Errorf("%w: the parent is not in this workspace", ErrInvalid)
				}
				ancestors, err := s.ancestors(ctx, ws, *parentID)
				if err != nil {
					return Change{}, err
				}
				if *parentID == id || ancestors[id] {
					return Change{}, ErrCycle
				}
				t.ParentID = parentID
			}
			if from != *parentID {
				detail["movedFrom"], detail["movedTo"] = from, *parentID
				t.NameScope = nameScope(t.ParentID)
			}
		}
		if err := s.DB.WithContext(ctx).Model(&Team{}).Where("id = ? AND workspace_id = ?", id, ws).
			Updates(map[string]any{"name": t.Name, "description": t.Description, "parent_id": t.ParentID, "name_scope": t.NameScope}).Error; err != nil {
			if isDuplicate(err) {
				return Change{}, ErrDuplicate
			}
			return Change{}, err
		}
		return Change{Action: "team.updated", SubjectType: "team", SubjectID: id, Detail: detail}, nil
	})
	if err != nil {
		return nil, err
	}
	return t, nil
}

// DeleteTeam removes a team, its memberships and the roles it held. A team that still has teams
// beneath it, or that someone holds a role over, is refused.
func (s *Service) DeleteTeam(ctx context.Context, ws, id string) error {
	return s.write(ctx, ws, func(s *Service) (Change, error) {
		team, err := s.team(ctx, ws, id)
		if err != nil {
			return Change{}, err
		}
		var kids, scoped int64
		if err := s.DB.WithContext(ctx).Model(&Team{}).Where("workspace_id = ? AND parent_id = ?", ws, id).Count(&kids).Error; err != nil {
			return Change{}, err
		}
		if kids > 0 {
			return Change{}, ErrHasChild
		}
		if err := s.DB.WithContext(ctx).Table(`"IdentityRoleAssignments"`).Where("workspace_id = ? AND scope_unit_id = ?", ws, id).Count(&scoped).Error; err != nil {
			return Change{}, err
		}
		if scoped > 0 {
			return Change{}, fmt.Errorf("%w: people hold roles over it; take those away first", ErrInUse)
		}
		if fn := rules().BeforeDelete; fn != nil {
			if err := fn(ctx, s.DB, ws, id); err != nil {
				return Change{}, err
			}
		}
		for _, q := range []string{
			`DELETE FROM "IdentityTeamMembers" WHERE team_id = ? AND workspace_id = ?`,
			`DELETE FROM "IdentityRoleAssignments" WHERE subject_type = 'team' AND subject_id = ? AND workspace_id = ?`,
			`DELETE FROM "IdentityTeams" WHERE id = ? AND workspace_id = ?`,
		} {
			if err := s.DB.WithContext(ctx).Exec(q, id, ws).Error; err != nil {
				return Change{}, err
			}
		}
		return Change{Action: "team.deleted", SubjectType: "team", SubjectID: id, Detail: map[string]any{"name": team.Name}}, nil
	})
}

// ancestors returns the ids of id and every team above it.
func (s *Service) ancestors(ctx context.Context, ws, id string) (map[string]bool, error) {
	var all []Team
	if err := s.DB.WithContext(ctx).Where("workspace_id = ?", ws).Find(&all).Error; err != nil {
		return nil, err
	}
	parent := map[string]string{}
	for _, t := range all {
		if t.ParentID != nil {
			parent[t.ID] = *t.ParentID
		}
	}
	out := map[string]bool{}
	for cur := id; cur != "" && !out[cur]; cur = parent[cur] {
		out[cur] = true
	}
	return out, nil
}

// --- members --------------------------------------------------------------

// Person is a workspace member as the organisation shows them.
type Person struct {
	UserID string `json:"userId" gorm:"column:user_id"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	// Role is the person's seat in the workspace (owner, admin, member…); in a
	// team listing it is their role in that team (lead or member).
	Role string `json:"role"`
}

// IsMember reports whether userID holds a seat in the workspace. A deleted
// account holds no seat, whatever membership rows it left behind.
func (s *Service) IsMember(ctx context.Context, ws, userID string) (bool, error) {
	var n int64
	err := s.DB.WithContext(ctx).Raw(`SELECT count(*) FROM "IdentityUserClientWorkspaces" m
		JOIN "IdentityUsers" u ON u.id = m.user_id
		WHERE m.workspace_id = ? AND m.user_id = ? AND m.deleted_at IS NULL AND u.deleted_at IS NULL`, ws, userID).Scan(&n).Error
	return n > 0, err
}

// IsAdmin reports whether userID is an owner or admin of the workspace.
func (s *Service) IsAdmin(ctx context.Context, ws, userID string) (bool, error) {
	var n int64
	err := s.DB.WithContext(ctx).Table(`"IdentityUserClientWorkspaces"`).
		Where("workspace_id = ? AND user_id = ? AND deleted_at IS NULL AND lower(status) IN ('owner','admin')", ws, userID).Count(&n).Error
	return n > 0, err
}

// AddMember puts a workspace member in a team (or changes their role in it).
func (s *Service) AddMember(ctx context.Context, ws, teamID, userID, role string) error {
	var done func()
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) (err error) {
		done, err = s.AddMemberInTx(ctx, tx, ws, teamID, userID, role)
		return err
	})
	if err == nil && done != nil {
		done()
	}
	return err
}

// AddMemberInTx is AddMember inside the caller's transaction, for something that puts people in
// teams as part of a larger change. done records and announces it: run it once tx is committed.
func (s *Service) AddMemberInTx(ctx context.Context, tx *gorm.DB, ws, teamID, userID, role string) (done func(), err error) {
	if role == "" {
		role = TeamMember
	}
	if role != TeamLead && role != TeamMember {
		return nil, fmt.Errorf("%w: role must be lead or member", ErrInvalid)
	}
	name, added := "", false
	logged, err := s.writeIn(ctx, tx, ws, func(s *Service) (Change, error) {
		team, err := s.team(ctx, ws, teamID)
		if err != nil {
			return Change{}, err
		}
		name = team.Name
		if ok, err := s.IsMember(ctx, ws, userID); err != nil {
			return Change{}, err
		} else if !ok {
			return Change{}, ErrNotMember
		}
		var had int64
		if err := s.DB.WithContext(ctx).Table(`"IdentityTeamMembers"`).Where("team_id = ? AND user_id = ?", teamID, userID).Count(&had).Error; err != nil {
			return Change{}, err
		}
		added = had == 0
		if err := s.DB.WithContext(ctx).Exec(`INSERT INTO "IdentityTeamMembers" (team_id, user_id, workspace_id, role) VALUES (?, ?, ?, ?)
			ON CONFLICT (team_id, user_id) DO UPDATE SET role = EXCLUDED.role`, teamID, userID, ws, role).Error; err != nil {
			return Change{}, err
		}
		return Change{Action: "team.member.added", SubjectType: "team", SubjectID: teamID, Detail: map[string]any{"userId": userID, "role": role, "team": name}}, nil
	})
	if err != nil {
		return nil, err
	}
	return func() {
		if logged != nil {
			logged()
		}
		if added {
			s.tell(ctx, ws, userID, "You were added to "+name, "You are now part of the "+name+" "+map[string]string{TeamLead: "team as its lead", TeamMember: "team"}[role]+".")
		}
	}, nil
}

// RemoveMember takes a person out of a team; not being in it is not an error.
func (s *Service) RemoveMember(ctx context.Context, ws, teamID, userID string) error {
	return s.write(ctx, ws, func(s *Service) (Change, error) {
		if _, err := s.team(ctx, ws, teamID); err != nil {
			return Change{}, err
		}
		if err := s.DB.WithContext(ctx).Exec(`DELETE FROM "IdentityTeamMembers" WHERE team_id = ? AND user_id = ? AND workspace_id = ?`, teamID, userID, ws).Error; err != nil {
			return Change{}, err
		}
		return Change{Action: "team.member.removed", SubjectType: "team", SubjectID: teamID, Detail: map[string]any{"userId": userID}}, nil
	})
}

// TeamMembers lists a team's people, leads first.
func (s *Service) TeamMembers(ctx context.Context, ws, teamID string) ([]Person, error) {
	if _, err := s.team(ctx, ws, teamID); err != nil {
		return nil, err
	}
	out := []Person{}
	err := s.DB.WithContext(ctx).Raw(`SELECT u.id AS user_id, u.name AS name, u.email AS email, m.role AS role
		FROM "IdentityTeamMembers" m JOIN "IdentityUsers" u ON u.id = m.user_id
		WHERE m.team_id = ? AND m.workspace_id = ? AND u.deleted_at IS NULL
		ORDER BY (m.role = 'lead') DESC, lower(u.name), u.id`, teamID, ws).Scan(&out).Error
	return out, err
}

// Member is a workspace member with where they sit in the organisation.
type Member struct {
	Person
	Teams []string `json:"teams"` // team ids
	Roles []string `json:"roles"` // custom role ids held directly, over the whole workspace
	// UnitRoles are the roles held directly over one unit.
	UnitRoles []UnitRole `json:"unitRoles,omitempty"`
	// Username is what they sign in with instead of an address (pkg/username), for those who manage
	// people; this package leaves it empty.
	Username string `json:"username,omitempty"`
}

// UnitRole is a role held over a unit.
type UnitRole struct {
	RoleID string `json:"roleId"`
	UnitID string `json:"unitId"`
}

// Members lists the workspace's people with their teams and directly-held roles.
func (s *Service) Members(ctx context.Context, ws string) ([]Member, error) {
	return s.MembersIn(ctx, ws, Reach{All: true})
}

// MembersIn is Members as far as r reaches: the people of its teams, each with their teams and their
// roles over teams that are within reach too.
func (s *Service) MembersIn(ctx context.Context, ws string, r Reach) ([]Member, error) {
	var people []Person
	if err := s.DB.WithContext(ctx).Raw(`SELECT u.id AS user_id, u.name AS name, u.email AS email, m.status AS role
		FROM "IdentityUserClientWorkspaces" m JOIN "IdentityUsers" u ON u.id = m.user_id
		WHERE m.workspace_id = ? AND m.deleted_at IS NULL AND u.deleted_at IS NULL
			AND (? OR u.id IN (SELECT user_id FROM "IdentityTeamMembers" WHERE workspace_id = ? AND team_id IN ?))
		ORDER BY lower(u.name), u.id`, ws, r.All, ws, orNone(r.Teams)).Scan(&people).Error; err != nil {
		return nil, err
	}
	teams := map[string][]string{}
	var tm []struct{ UserID, TeamID string }
	if err := s.DB.WithContext(ctx).Raw(`SELECT user_id AS user_id, team_id AS team_id FROM "IdentityTeamMembers" WHERE workspace_id = ? ORDER BY team_id`, ws).Scan(&tm).Error; err != nil {
		return nil, err
	}
	for _, m := range tm {
		if r.Has(m.TeamID) {
			teams[m.UserID] = append(teams[m.UserID], m.TeamID)
		}
	}
	roles := map[string][]string{}
	unitRoles := map[string][]UnitRole{}
	var ra []struct{ SubjectID, RoleID, ScopeUnitID string }
	if err := s.DB.WithContext(ctx).Raw(`SELECT subject_id AS subject_id, role_id AS role_id, scope_unit_id FROM "IdentityRoleAssignments" WHERE workspace_id = ? AND subject_type = 'user' ORDER BY role_id, scope_unit_id`, ws).Scan(&ra).Error; err != nil {
		return nil, err
	}
	for _, a := range ra {
		switch {
		case a.ScopeUnitID == "":
			roles[a.SubjectID] = append(roles[a.SubjectID], a.RoleID)
		case r.Has(a.ScopeUnitID):
			unitRoles[a.SubjectID] = append(unitRoles[a.SubjectID], UnitRole{RoleID: a.RoleID, UnitID: a.ScopeUnitID})
		}
	}
	out := make([]Member, len(people))
	for i, p := range people {
		out[i] = Member{Person: p, Teams: orEmpty(teams[p.UserID]), Roles: orEmpty(roles[p.UserID]), UnitRoles: unitRoles[p.UserID]}
	}
	return out, nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// TeamIDsOf returns the teams a person is in within the workspace.
func (s *Service) TeamIDsOf(ctx context.Context, ws, userID string) ([]string, error) {
	var ids []string
	err := s.DB.WithContext(ctx).Raw(`SELECT team_id FROM "IdentityTeamMembers" WHERE workspace_id = ? AND user_id = ? ORDER BY team_id`, ws, userID).Scan(&ids).Error
	return orEmpty(ids), err
}

// --- custom roles ---------------------------------------------------------

// Role is a company-defined role.
type Role struct {
	ID          string `json:"id" gorm:"column:id;primaryKey"`
	WorkspaceID string `json:"workspaceId" gorm:"column:workspace_id"`
	// Key names a role the host built in (SeedRole); a role the company made has none.
	Key         string    `json:"key,omitempty" gorm:"column:key"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Permissions []string  `json:"permissions" gorm:"-"`
	CreatedAt   time.Time `json:"createdAt" gorm:"column:created_at"`
	// Holders is filled by ListRoles: people and teams holding the role.
	Holders int `json:"holders" gorm:"->;column:holders"`
}

func (Role) TableName() string { return "IdentityCustomRoles" }

// roleRow is the stored shape (permissions as JSON).
type roleRow struct {
	ID          string    `gorm:"column:id;primaryKey"`
	WorkspaceID string    `gorm:"column:workspace_id"`
	Key         *string   `gorm:"column:key"`
	Name        string    `gorm:"column:name"`
	Description string    `gorm:"column:description"`
	Permissions []byte    `gorm:"column:permissions"`
	CreatedAt   time.Time `gorm:"column:created_at"`
	Holders     int       `gorm:"->;column:holders"`
}

func (r roleRow) role() Role {
	var perms []string
	_ = json.Unmarshal(r.Permissions, &perms)
	if perms == nil {
		perms = []string{}
	}
	key := ""
	if r.Key != nil {
		key = *r.Key
	}
	return Role{ID: r.ID, Key: key, WorkspaceID: r.WorkspaceID, Name: r.Name, Description: r.Description, Permissions: perms, CreatedAt: r.CreatedAt, Holders: r.Holders}
}

var (
	segRE   = regexp.MustCompile(`^[a-z0-9*][a-z0-9*._-]*$`)
	actions = regexp.MustCompile(`^(\*|[a-z][a-z-]*)$`)
)

// ValidatePermission checks and normalises one permission string for a custom
// role. It takes "action:apps:<app>:resource:instance:scope" (six parts) or the
// seven-part form with a leading role segment, which is replaced by "custom".
// Only the workspace and self scopes are allowed — never "global", which is not
// a workspace's to grant — and the app must be one of knownApps when that is
// non-empty.
func ValidatePermission(p string, knownApps map[string]bool) (string, error) {
	parts := strings.Split(strings.TrimSpace(p), ":")
	if len(parts) == 7 {
		parts = parts[1:]
	}
	if len(parts) != 6 {
		return "", fmt.Errorf("%w: %q must look like action:apps:<app>:resource:instance:scope", ErrPermission, p)
	}
	action, product, app, resource, instance, scope := parts[0], parts[1], parts[2], parts[3], parts[4], parts[5]
	switch {
	case !actions.MatchString(action):
		return "", fmt.Errorf("%w: %q is not a valid action", ErrPermission, action)
	case product != "apps":
		return "", fmt.Errorf("%w: only apps permissions can be granted", ErrPermission)
	case !segRE.MatchString(app) || app == "*":
		return "", fmt.Errorf("%w: name the app", ErrPermission)
	case len(knownApps) > 0 && !knownApps[app]:
		return "", fmt.Errorf("%w: %q is not an app in this deployment", ErrPermission, app)
	case !segRE.MatchString(resource) || !segRE.MatchString(instance):
		return "", fmt.Errorf("%w: bad resource or instance", ErrPermission)
	case scope != "workspace" && scope != "self":
		return "", fmt.Errorf("%w: the scope must be workspace or self", ErrPermission)
	}
	return "custom:" + strings.Join(parts, ":"), nil
}

// KnownApps returns the apps the deployment has registered permissions for
// (empty when none have been registered, in which case any app name is accepted).
func (s *Service) KnownApps(ctx context.Context) (map[string]bool, error) {
	var keys []string
	if err := s.DB.WithContext(ctx).Raw(`SELECT DISTINCT "key" FROM "IdentityPermissions" WHERE user_id IS NULL AND role_type_id IS NOT NULL AND deleted_at IS NULL`).Scan(&keys).Error; err != nil {
		return nil, err
	}
	apps := map[string]bool{}
	for _, k := range keys {
		if p := strings.Split(k, ":"); len(p) == 7 && p[2] == "apps" && p[6] != "global" {
			apps[p[3]] = true
		}
	}
	return apps, nil
}

// CatalogEntry is one app and the actions its registered permissions use.
type CatalogEntry struct {
	App     string   `json:"app"`
	Actions []string `json:"actions"`
}

// Catalog lists the apps a custom role can grant, with their actions, for an editor.
func (s *Service) Catalog(ctx context.Context) ([]CatalogEntry, error) {
	var keys []string
	if err := s.DB.WithContext(ctx).Raw(`SELECT DISTINCT "key" FROM "IdentityPermissions" WHERE user_id IS NULL AND role_type_id IS NOT NULL AND deleted_at IS NULL`).Scan(&keys).Error; err != nil {
		return nil, err
	}
	by := map[string]map[string]bool{}
	for _, k := range keys {
		p := strings.Split(k, ":")
		if len(p) != 7 || p[2] != "apps" || p[6] == "global" {
			continue
		}
		if by[p[3]] == nil {
			by[p[3]] = map[string]bool{}
		}
		if p[1] != "*" {
			by[p[3]][p[1]] = true
		}
	}
	out := []CatalogEntry{}
	for app, set := range by {
		acts := []string{}
		for a := range set {
			acts = append(acts, a)
		}
		sort.Strings(acts)
		out = append(out, CatalogEntry{App: app, Actions: acts})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].App < out[j].App })
	return out, nil
}

func (s *Service) cleanPerms(ctx context.Context, in []string) ([]string, error) {
	known, err := s.KnownApps(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []string{}
	for _, p := range in {
		n, err := ValidatePermission(p, known)
		if err != nil {
			return nil, err
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	if len(out) > 200 {
		return nil, fmt.Errorf("%w: a role holds at most 200 permissions", ErrInvalid)
	}
	sort.Strings(out)
	return out, nil
}

// CreateRole defines a role.
func (s *Service) CreateRole(ctx context.Context, ws, name, description string, permissions []string) (*Role, error) {
	name, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	if description, err = cleanDesc(description); err != nil {
		return nil, err
	}
	perms, err := s.cleanPerms(ctx, permissions)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(perms)
	row := roleRow{ID: uuid.NewString(), WorkspaceID: ws, Name: name, Description: description, Permissions: raw, CreatedAt: time.Now().UTC()}
	r := row.role()
	err = s.write(ctx, ws, func(s *Service) (Change, error) {
		if err := s.mayGrant(ctx, ws, perms, ""); err != nil {
			return Change{}, err
		}
		if err := s.DB.WithContext(ctx).Exec(`INSERT INTO "IdentityCustomRoles" (id, workspace_id, name, description, permissions, created_at) VALUES (?, ?, ?, ?, ?::jsonb, ?)`,
			row.ID, ws, name, description, string(raw), row.CreatedAt).Error; err != nil {
			if isDuplicate(err) {
				return Change{}, ErrDuplicate
			}
			return Change{}, err
		}
		return Change{Action: "role.created", SubjectType: "role", SubjectID: r.ID, Detail: map[string]any{"name": r.Name, "permissions": r.Permissions}}, nil
	})
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Service) role(ctx context.Context, ws, id string) (*Role, error) {
	var row roleRow
	if err := s.DB.WithContext(ctx).Table(`"IdentityCustomRoles"`).Where("id = ? AND workspace_id = ?", id, ws).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r := row.role()
	return &r, nil
}

// ListRoles returns the workspace's custom roles with how many hold each.
func (s *Service) ListRoles(ctx context.Context, ws string) ([]Role, error) {
	return s.ListRolesIn(ctx, ws, Reach{All: true})
}

// ListRolesIn is ListRoles, counting only those who hold a role over a team within r's reach.
func (s *Service) ListRolesIn(ctx context.Context, ws string, r Reach) ([]Role, error) {
	var rows []roleRow
	if err := s.DB.WithContext(ctx).Raw(`SELECT r.*, (SELECT count(DISTINCT (a.subject_type, a.subject_id)) FROM "IdentityRoleAssignments" a WHERE a.role_id = r.id AND (? OR a.scope_unit_id IN ?)) AS holders
		FROM "IdentityCustomRoles" r WHERE r.workspace_id = ? ORDER BY lower(r.name), r.id`, r.All, scopes(r), ws).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Role, len(rows))
	for i, r := range rows {
		out[i] = r.role()
	}
	return out, nil
}

// UpdateRole changes a role's name, description or permissions (nil leaves one alone).
func (s *Service) UpdateRole(ctx context.Context, ws, id string, name, description *string, permissions *[]string) (*Role, error) {
	var r *Role
	err := s.write(ctx, ws, func(s *Service) (Change, error) {
		var err error
		if r, err = s.role(ctx, ws, id); err != nil {
			return Change{}, err
		}
		if name != nil {
			if r.Name, err = cleanName(*name); err != nil {
				return Change{}, err
			}
		}
		if description != nil {
			if r.Description, err = cleanDesc(*description); err != nil {
				return Change{}, err
			}
		}
		if permissions != nil {
			perms, err := s.cleanPerms(ctx, *permissions)
			if err != nil {
				return Change{}, err
			}
			had := map[string]bool{}
			for _, p := range r.Permissions {
				had[p] = true
			}
			added := []string{}
			for _, p := range perms {
				if !had[p] {
					added = append(added, p)
				}
			}
			if r.Key != "" && (len(added) > 0 || len(perms) != len(r.Permissions)) {
				return Change{}, ErrSeeded
			}
			if err := s.mayGrant(ctx, ws, added, ""); err != nil {
				return Change{}, err
			}
			r.Permissions = perms
		}
		raw, _ := json.Marshal(r.Permissions)
		if err := s.DB.WithContext(ctx).Exec(`UPDATE "IdentityCustomRoles" SET name = ?, description = ?, permissions = ?::jsonb WHERE id = ? AND workspace_id = ?`,
			r.Name, r.Description, string(raw), id, ws).Error; err != nil {
			if isDuplicate(err) {
				return Change{}, ErrDuplicate
			}
			return Change{}, err
		}
		return Change{Action: "role.updated", SubjectType: "role", SubjectID: id, Detail: map[string]any{"name": r.Name, "permissions": r.Permissions}}, nil
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

// DeleteRole removes a role and takes it from everyone who held it.
func (s *Service) DeleteRole(ctx context.Context, ws, id string) error {
	return s.write(ctx, ws, func(s *Service) (Change, error) {
		r, err := s.role(ctx, ws, id)
		if err != nil {
			return Change{}, err
		}
		if r.Key != "" {
			return Change{}, ErrSeeded
		}
		if err := s.DB.WithContext(ctx).Exec(`DELETE FROM "IdentityRoleAssignments" WHERE role_id = ? AND workspace_id = ?`, id, ws).Error; err != nil {
			return Change{}, err
		}
		if err := s.DB.WithContext(ctx).Exec(`DELETE FROM "IdentityCustomRoles" WHERE id = ? AND workspace_id = ?`, id, ws).Error; err != nil {
			return Change{}, err
		}
		return Change{Action: "role.deleted", SubjectType: "role", SubjectID: id, Detail: map[string]any{"name": r.Name}}, nil
	})
}

// Assignment is who holds a role.
type Assignment struct {
	SubjectType string `json:"subjectType" gorm:"column:subject_type"`
	SubjectID   string `json:"subjectId" gorm:"column:subject_id"`
	Name        string `json:"name"`
	// UnitID is the unit the role is held over, with everything beneath it; empty is the whole workspace.
	UnitID   string `json:"unitId,omitempty" gorm:"column:unit_id"`
	UnitName string `json:"unitName,omitempty" gorm:"column:unit_name"`
}

// Assign gives a role to a person or a team of the workspace, over the whole workspace.
func (s *Service) Assign(ctx context.Context, ws, roleID, subjectType, subjectID string) error {
	return s.AssignIn(ctx, ws, roleID, subjectType, subjectID, "")
}

// AssignIn is Assign over one unit and everything beneath it; an empty unitID is the whole workspace.
func (s *Service) AssignIn(ctx context.Context, ws, roleID, subjectType, subjectID, unitID string) error {
	var done func()
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) (err error) {
		done, err = s.AssignInTx(ctx, tx, ws, roleID, subjectType, subjectID, unitID)
		return err
	})
	if err == nil && done != nil {
		done()
	}
	return err
}

// assign gives the role. No Action: it was already held.
func (s *Service) assign(ctx context.Context, ws, roleID, subjectType, subjectID, unitID string) (Change, *Role, error) {
	role, err := s.role(ctx, ws, roleID)
	if err != nil {
		return Change{}, nil, err
	}
	switch subjectType {
	case SubjectUser:
		if ok, err := s.IsMember(ctx, ws, subjectID); err != nil {
			return Change{}, nil, err
		} else if !ok {
			return Change{}, nil, ErrNotMember
		}
	case SubjectTeam:
		if _, err := s.team(ctx, ws, subjectID); err != nil {
			return Change{}, nil, err
		}
	default:
		return Change{}, nil, fmt.Errorf("%w: subjectType must be user or team", ErrInvalid)
	}
	detail := map[string]any{"name": role.Name, "subjectType": subjectType, "subjectId": subjectID}
	if unitID != "" {
		unit, err := s.team(ctx, ws, unitID)
		if err != nil {
			return Change{}, nil, err
		}
		detail["unitId"], detail["unit"] = unitID, unit.Name
	}
	if err := s.mayGrant(ctx, ws, role.Permissions, unitID); err != nil {
		return Change{}, nil, err
	}
	res := s.DB.WithContext(ctx).Exec(`INSERT INTO "IdentityRoleAssignments" (role_id, subject_type, subject_id, workspace_id, scope_unit_id) VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		roleID, subjectType, subjectID, ws, unitID)
	if res.Error != nil || res.RowsAffected == 0 {
		return Change{}, role, res.Error
	}
	return Change{Action: "role.assigned", SubjectType: "role", SubjectID: roleID, Detail: detail}, role, nil
}

// tellAssigned tells everyone who now holds the role through this: the person, or the team's people
// and those of the teams beneath it.
func (s *Service) tellAssigned(ctx context.Context, ws string, role *Role, subjectType, subjectID string) {
	for _, u := range s.recipients(ctx, ws, subjectType, subjectID) {
		s.tell(ctx, ws, u, "You were given the role "+role.Name, "A workspace admin gave you the "+role.Name+" role. What it allows is now part of your access.")
	}
}

// recipients returns the people a role given to subject reaches.
func (s *Service) recipients(ctx context.Context, ws, subjectType, subjectID string) []string {
	if subjectType == SubjectUser {
		return []string{subjectID}
	}
	var all []Team
	if err := s.DB.WithContext(ctx).Where("workspace_id = ?", ws).Find(&all).Error; err != nil {
		return nil
	}
	kids := map[string][]string{}
	for _, t := range all {
		if t.ParentID != nil {
			kids[*t.ParentID] = append(kids[*t.ParentID], t.ID)
		}
	}
	ids, queue, seen := []string{}, []string{subjectID}, map[string]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		ids = append(ids, cur)
		queue = append(queue, kids[cur]...)
	}
	var users []string
	s.DB.WithContext(ctx).Raw(`SELECT DISTINCT user_id FROM "IdentityTeamMembers" WHERE workspace_id = ? AND team_id IN ?`, ws, ids).Scan(&users)
	return users
}

// Unassign takes a role held over the whole workspace from a person or team; not holding it is not
// an error.
func (s *Service) Unassign(ctx context.Context, ws, roleID, subjectType, subjectID string) error {
	return s.UnassignIn(ctx, ws, roleID, subjectType, subjectID, "")
}

// UnassignIn is Unassign for a role held over unitID.
func (s *Service) UnassignIn(ctx context.Context, ws, roleID, subjectType, subjectID, unitID string) error {
	return s.write(ctx, ws, func(s *Service) (Change, error) {
		role, err := s.role(ctx, ws, roleID)
		if err != nil {
			return Change{}, err
		}
		res := s.DB.WithContext(ctx).Exec(`DELETE FROM "IdentityRoleAssignments" WHERE role_id = ? AND subject_type = ? AND subject_id = ? AND workspace_id = ? AND scope_unit_id = ?`,
			roleID, subjectType, subjectID, ws, unitID)
		if res.Error != nil || res.RowsAffected == 0 {
			return Change{}, res.Error
		}
		detail := map[string]any{"name": role.Name, "subjectType": subjectType, "subjectId": subjectID}
		if unitID != "" {
			detail["unitId"] = unitID
		}
		return Change{Action: "role.unassigned", SubjectType: "role", SubjectID: roleID, Detail: detail}, nil
	})
}

// Assignments lists who holds a role, with names.
func (s *Service) Assignments(ctx context.Context, ws, roleID string) ([]Assignment, error) {
	return s.AssignmentsIn(ctx, ws, roleID, Reach{All: true})
}

// scopes is r for scope_unit_id, where "" is the whole workspace and so never within a team's reach.
func scopes(r Reach) []string {
	if len(r.Teams) == 0 {
		return []string{"-"}
	}
	return r.Teams
}

// AssignmentsIn is Assignments of the role over a team within r's reach.
func (s *Service) AssignmentsIn(ctx context.Context, ws, roleID string, r Reach) ([]Assignment, error) {
	if _, err := s.role(ctx, ws, roleID); err != nil {
		return nil, err
	}
	out := []Assignment{}
	err := s.DB.WithContext(ctx).Raw(`
		SELECT a.subject_type, a.subject_id, COALESCE(u.name, t.name, '') AS name, a.scope_unit_id AS unit_id, COALESCE(w.name, '') AS unit_name
		FROM "IdentityRoleAssignments" a
		LEFT JOIN "IdentityUsers" u ON a.subject_type = 'user' AND u.id = a.subject_id
		LEFT JOIN "IdentityTeams" t ON a.subject_type = 'team' AND t.id = a.subject_id
		LEFT JOIN "IdentityTeams" w ON a.scope_unit_id <> '' AND w.id = a.scope_unit_id
		WHERE a.role_id = ? AND a.workspace_id = ? AND (? OR a.scope_unit_id IN ?) ORDER BY a.subject_type, lower(COALESCE(u.name, t.name, '')), a.subject_id, a.scope_unit_id`, roleID, ws, r.All, scopes(r)).Scan(&out).Error
	return out, err
}

// --- resolution -----------------------------------------------------------

// Granted is what a person's organisation position gives them in a workspace.
type Granted struct {
	Permissions []string // custom-role permission strings
	Roles       []string // custom role names
	RoleIDs     []string // custom role ids
	Teams       []string // team ids the person is directly in
	// OrgUnits is Teams plus every team above them, so a rule written for a
	// department (an app switched off for it) applies to the teams beneath it.
	OrgUnits []string
}

// For resolves a person's custom roles and teams in the workspace. A person who
// holds no seat in it gets nothing, whatever rows exist. Roles held over one unit are not here: see
// UnitGrants.
func (s *Service) For(ctx context.Context, ws, userID string) (Granted, error) {
	g := Granted{Permissions: []string{}, Roles: []string{}, RoleIDs: []string{}, Teams: []string{}, OrgUnits: []string{}}
	if ws == "" || userID == "" {
		return g, nil
	}
	if ok, err := s.IsMember(ctx, ws, userID); err != nil || !ok {
		return g, err
	}
	teams, err := s.TeamIDsOf(ctx, ws, userID)
	if err != nil {
		return g, err
	}
	g.Teams = teams
	// A role held by a team reaches its members and the teams beneath it, so
	// collect each of the person's teams and every team above them.
	ids, err := s.subjects(ctx, ws, teams)
	if err != nil {
		return g, err
	}
	g.OrgUnits = ids
	var rows []roleRow
	q := s.DB.WithContext(ctx).Table(`"IdentityCustomRoles" r`).Select("r.*").
		Joins(`JOIN "IdentityRoleAssignments" a ON a.role_id = r.id AND a.workspace_id = r.workspace_id AND a.scope_unit_id = ''`).
		Where("r.workspace_id = ?", ws)
	if len(ids) > 0 {
		q = q.Where("(a.subject_type = 'user' AND a.subject_id = ?) OR (a.subject_type = 'team' AND a.subject_id IN ?)", userID, ids)
	} else {
		q = q.Where("a.subject_type = 'user' AND a.subject_id = ?", userID)
	}
	if err := q.Distinct().Scan(&rows).Error; err != nil {
		return g, err
	}
	seen := map[string]bool{}
	for _, r := range rows {
		role := r.role()
		g.Roles = append(g.Roles, role.Name)
		g.RoleIDs = append(g.RoleIDs, role.ID)
		for _, p := range role.Permissions {
			if !seen[p] {
				seen[p] = true
				g.Permissions = append(g.Permissions, p)
			}
		}
	}
	sort.Strings(g.Permissions)
	sort.Strings(g.Roles)
	sort.Strings(g.RoleIDs)
	return g, nil
}
