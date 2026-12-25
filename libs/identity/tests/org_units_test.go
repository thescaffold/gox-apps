package tests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"gorm.io/gorm"

	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
)

const (
	readCal = "custom:read:apps:calendar:*:*:workspace"
	editCal = "custom:update:apps:calendar:*:*:workspace"
)

func (e *orgEnv) unit(t *testing.T, ws, name, parent string) string {
	t.Helper()
	u, err := e.svc.CreateTeam(e.ctx, ws, name, "", "", parent)
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func (e *orgEnv) role(t *testing.T, ws, name string, perms ...string) string {
	t.Helper()
	r, err := e.svc.CreateRole(e.ctx, ws, name, "", perms)
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func (e *orgEnv) reach(t *testing.T, ws, user string) []string {
	t.Helper()
	grants, err := e.svc.UnitGrants(e.ctx, ws, user)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, g := range grants {
		ids = append(ids, g.UnitID)
	}
	out, err := e.svc.Below(e.ctx, ws, ids)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func same(a []string, b ...string) bool {
	a = slices.Clone(a)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// A role over a unit reaches that unit and everything beneath it, follows moves at once, and is
// never part of what a person holds over the workspace (so never in their token).
func TestOrg_RolesOverUnits(t *testing.T) {
	e := newOrgEnv(t)
	ws := newWS()
	ann, bob := e.seat(t, ws, "Ann Head", "member"), e.seat(t, ws, "Bob Staff", "member")
	senior, junior := e.unit(t, ws, "Senior", ""), e.unit(t, ws, "Junior", "")
	science := e.unit(t, ws, "Science", senior)
	head := e.role(t, ws, "Head", readCal, editCal)

	if err := e.svc.AssignIn(e.ctx, ws, head, org.SubjectUser, ann, senior); err != nil {
		t.Fatal(err)
	}
	g, err := e.svc.For(e.ctx, ws, ann)
	if err != nil || len(g.Permissions)+len(g.Roles)+len(g.RoleIDs) != 0 {
		t.Fatalf("a role over a unit leaked into the workspace-wide grants: %+v %v", g, err)
	}
	if got := e.reach(t, ws, ann); !same(got, senior, science) {
		t.Fatalf("reach: %v", got)
	}
	grants, _ := e.svc.UnitGrants(e.ctx, ws, ann)
	if len(grants) != 1 || !same(grants[0].Permissions, readCal, editCal) {
		t.Fatalf("grants: %+v", grants)
	}

	// Through a unit whose members all hold it. Belonging to a unit alone gives nothing.
	if err := e.svc.AddMember(e.ctx, ws, science, bob, ""); err != nil {
		t.Fatal(err)
	}
	if got := e.reach(t, ws, bob); len(got) != 0 {
		t.Fatalf("belonging gave access: %v", got)
	}
	if err := e.svc.AssignIn(e.ctx, ws, head, org.SubjectTeam, senior, junior); err != nil {
		t.Fatal(err)
	}
	if got := e.reach(t, ws, bob); !same(got, junior) {
		t.Fatalf("through a unit above: %v", got)
	}

	// The preview says what the move then does.
	p, err := e.svc.PreviewMove(e.ctx, ws, science, junior)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Lose) != 2 || p.Lose[0].UserID != ann || p.Lose[0].Over != "" || p.Lose[1].UserID != bob || p.Lose[1].Over != junior || len(p.Gain) != 0 {
		t.Fatalf("preview: %+v", p)
	}
	if _, err := e.svc.UpdateTeam(e.ctx, ws, science, nil, nil, &junior); err != nil {
		t.Fatal(err)
	}
	if got := e.reach(t, ws, ann); !same(got, senior) {
		t.Fatalf("after the move: %v", got)
	}
	if got := e.reach(t, ws, bob); len(got) != 0 {
		t.Fatalf("Bob left Senior with Science: %v", got)
	}
	if _, err := e.svc.PreviewMove(e.ctx, ws, junior, science); !errors.Is(err, org.ErrCycle) {
		t.Fatalf("previewing a cycle: %v", err)
	}

	// The same role over the workspace is separate, and taking one away leaves the other.
	if err := e.svc.Assign(e.ctx, ws, head, org.SubjectUser, ann); err != nil {
		t.Fatal(err)
	}
	roles, _ := e.svc.ListRoles(e.ctx, ws)
	if roles[0].Holders != 2 { // Ann, once, and the Senior unit
		t.Fatalf("holders: %d", roles[0].Holders)
	}
	if err := e.svc.Unassign(e.ctx, ws, head, org.SubjectUser, ann); err != nil {
		t.Fatal(err)
	}
	if got := e.reach(t, ws, ann); !same(got, senior) {
		t.Fatalf("the unit's role went with the workspace's: %v", got)
	}

	if err := e.svc.DeleteTeam(e.ctx, ws, senior); !errors.Is(err, org.ErrInUse) {
		t.Fatalf("deleting a unit with roles over it: %v", err)
	}
	if err := e.svc.UnassignIn(e.ctx, ws, head, org.SubjectUser, ann, senior); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteTeam(e.ctx, ws, senior); err != nil {
		t.Fatal(err)
	}

	// Another workspace's unit is not there, and someone with no seat holds nothing.
	other := newWS()
	foreign := e.unit(t, other, "Foreign", "")
	if err := e.svc.AssignIn(e.ctx, ws, head, org.SubjectUser, ann, foreign); !errors.Is(err, org.ErrNotFound) {
		t.Fatalf("another workspace's unit: %v", err)
	}
	if got, _ := e.svc.Below(e.ctx, ws, []string{foreign, junior}); !same(got, junior, science) {
		t.Fatalf("below: %v", got)
	}
	if err := e.svc.AssignIn(e.ctx, ws, head, org.SubjectUser, bob, junior); err != nil {
		t.Fatal(err)
	}
	e.db.Exec(`UPDATE "IdentityUserClientWorkspaces" SET deleted_at = now() WHERE user_id = ?`, bob)
	if got := e.reach(t, ws, bob); len(got) != 0 {
		t.Fatalf("a removed person: %v", got)
	}
}

// Identity's own rules hold until a host sets others.
func TestOrg_HostRules(t *testing.T) {
	e := newOrgEnv(t)
	ws := newWS()
	t.Cleanup(func() { org.SetRules(org.Rules{}); org.SetChangeObserver(nil) })
	a, b := e.unit(t, ws, "North", ""), e.unit(t, ws, "South", "")
	e.unit(t, ws, "Science", a)
	if _, err := e.svc.CreateTeam(e.ctx, ws, "science", "", "", b); !errors.Is(err, org.ErrDuplicate) {
		t.Fatalf("by default a name is unique in the workspace: %v", err)
	}
	if _, err := e.svc.CreateTeam(e.ctx, ws, "X", "campus", "", ""); !errors.Is(err, org.ErrInvalid) {
		t.Fatalf("by default there are three kinds: %v", err)
	}

	refuse := errors.New("no")
	org.SetRules(org.Rules{
		NamesPerParent: true,
		Kind: func(_ context.Context, _ *gorm.DB, _, kind string) error {
			if kind != "campus" {
				return fmt.Errorf("%w: kind", org.ErrInvalid)
			}
			return nil
		},
		BeforeDelete: func(_ context.Context, _ *gorm.DB, _, id string) error {
			if id == b {
				return refuse
			}
			return nil
		},
		MayGrant: func(_ context.Context, _ *gorm.DB, _, _ string, perms []string, unit string) error {
			if unit == "" && slices.Contains(perms, editCal) {
				return org.ErrNotAllowed
			}
			return nil
		},
	})
	ws2 := newWS()
	mk := func(name, parent string) (string, error) {
		u, err := e.svc.CreateTeam(e.ctx, ws2, name, "campus", "", parent)
		if err != nil {
			return "", err
		}
		return u.ID, nil
	}
	n, _ := mk("North", "")
	s, _ := mk("South", "")
	sci, err := mk("Science", n)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mk("Science", s); err != nil {
		t.Fatalf("the same name under another parent: %v", err)
	}
	if _, err := mk("SCIENCE", n); !errors.Is(err, org.ErrDuplicate) {
		t.Fatalf("the same name under one parent: %v", err)
	}
	if _, err := mk("north", ""); !errors.Is(err, org.ErrDuplicate) {
		t.Fatalf("the same name at the top: %v", err)
	}
	if _, err := e.svc.UpdateTeam(e.ctx, ws2, sci, nil, nil, &s); !errors.Is(err, org.ErrDuplicate) {
		t.Fatalf("moving beside its namesake: %v", err)
	}
	if err := e.svc.SetKind(e.ctx, ws2, sci, "team"); !errors.Is(err, org.ErrInvalid) {
		t.Fatalf("a kind the workspace does not use: %v", err)
	}
	if err := e.svc.DeleteTeam(e.ctx, ws, b); !errors.Is(err, refuse) {
		t.Fatalf("the host's refusal: %v", err)
	}

	// Granting: asked of a known actor only, with where the role would apply.
	actor := org.WithActor(e.ctx, "someone")
	if _, err := e.svc.CreateRole(actor, ws2, "Editor", "", []string{editCal}); !errors.Is(err, org.ErrNotAllowed) {
		t.Fatalf("defining a role beyond the actor: %v", err)
	}
	editor := e.role(t, ws2, "Editor", editCal)
	ann := e.seat(t, ws2, "Ann", "member")
	if err := e.svc.Assign(actor, ws2, editor, org.SubjectUser, ann); !errors.Is(err, org.ErrNotAllowed) {
		t.Fatalf("giving it out: %v", err)
	}
	if err := e.svc.AssignIn(actor, ws2, editor, org.SubjectUser, ann, n); err != nil {
		t.Fatalf("within reach: %v", err)
	}

	// The observer writes with the change or not at all, and after runs only once it is committed.
	afters := 0
	org.SetChangeObserver(func(_ context.Context, _ *gorm.DB, c org.Change) (func(), error) {
		if c.Detail["name"] == "Refused" {
			return func() { afters++ }, refuse
		}
		if c.WorkspaceID != ws2 || c.ActorID != "someone" || c.Action != "team.created" {
			t.Errorf("change: %+v", c)
		}
		return func() { afters++ }, nil
	})
	if _, err := e.svc.CreateTeam(actor, ws2, "Refused", "campus", "", ""); !errors.Is(err, refuse) {
		t.Fatalf("the observer's error: %v", err)
	}
	if _, err := e.svc.CreateTeam(actor, ws2, "Kept", "campus", "", ""); err != nil || afters != 1 {
		t.Fatalf("%v, after ran %d times", err, afters)
	}
	teams, _ := e.svc.ListTeams(e.ctx, ws2)
	for _, x := range teams {
		if x.Name == "Refused" {
			t.Fatal("an unrecorded change was kept")
		}
	}
}

// A built-in role is found by key, keeps the name it is given, and cannot be emptied or deleted.
func TestOrg_SeededRoles(t *testing.T) {
	e := newOrgEnv(t)
	ws := newWS()
	key := "teach-" + ws[:8]
	seed := func(perms ...string) {
		t.Helper()
		if err := e.svc.SeedRole(e.ctx, ws, key, "Instructor", "", perms); err != nil {
			t.Fatal(err)
		}
	}
	seed(readCal)
	roles, _ := e.svc.ListRoles(e.ctx, ws)
	if len(roles) != 1 || roles[0].Key != key {
		t.Fatalf("%+v", roles)
	}
	id := roles[0].ID
	if _, err := e.svc.UpdateRole(e.ctx, ws, id, ptr("Teacher"), nil, &[]string{readCal}); err != nil {
		t.Fatalf("renaming: %v", err)
	}
	if _, err := e.svc.UpdateRole(e.ctx, ws, id, nil, nil, &[]string{}); !errors.Is(err, org.ErrSeeded) {
		t.Fatalf("emptying: %v", err)
	}
	if err := e.svc.DeleteRole(e.ctx, ws, id); !errors.Is(err, org.ErrSeeded) {
		t.Fatalf("deleting: %v", err)
	}
	seed(readCal)
	if err := e.svc.SyncSeededRole(e.ctx, key, []string{readCal, editCal}); err != nil {
		t.Fatal(err)
	}
	roles, _ = e.svc.ListRoles(e.ctx, ws)
	if len(roles) != 1 || roles[0].ID != id || roles[0].Name != "Teacher" || !same(roles[0].Permissions, readCal, editCal) {
		t.Fatalf("after another seeding: %+v", roles)
	}
}

// Two moves at once cannot leave two units beneath each other.
func TestOrg_ConcurrentMovesMakeNoCycle(t *testing.T) {
	e := newOrgEnv(t)
	for i := 0; i < 10; i++ {
		ws := newWS()
		a, b := e.unit(t, ws, "A", ""), e.unit(t, ws, "B", "")
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for j, m := range [][2]string{{a, b}, {b, a}} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[j] = e.svc.UpdateTeam(e.ctx, ws, m[0], nil, nil, &m[1])
			}()
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("one move wins, the other is a cycle: %v, %v", errs[0], errs[1])
		}
	}
}

// Joining a team inside a larger change: undone with it, and announced only when the host says so.
func TestOrg_AddMemberInTx(t *testing.T) {
	e := newOrgEnv(t)
	ws := newWS()
	ann := e.seat(t, ws, "Ann Staff", "member")
	team := e.unit(t, ws, "Science", "")
	ctx := org.WithActor(e.ctx, "someone")
	teams := func() []string {
		t.Helper()
		ids, err := e.svc.TeamIDsOf(e.ctx, ws, ann)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	told := 0
	org.SetNotifier(func(context.Context, string, string, string, string, string) { told++ })
	t.Cleanup(func() { org.SetNotifier(nil) })

	undo := errors.New("undo")
	if err := e.svc.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := e.svc.AddMemberInTx(ctx, tx, ws, team, ann, ""); err != nil {
			t.Fatal(err)
		}
		return undo
	}); !errors.Is(err, undo) || len(teams()) != 0 || told != 0 {
		t.Fatalf("undone: %v, in %v, told %d times", err, teams(), told)
	}
	var done func()
	if err := e.svc.DB.Transaction(func(tx *gorm.DB) (err error) {
		done, err = e.svc.AddMemberInTx(ctx, tx, ws, team, ann, "")
		return err
	}); err != nil || !same(teams(), team) || told != 0 {
		t.Fatalf("kept: %v, in %v, told %d times", err, teams(), told)
	}
	if done(); told != 1 {
		t.Fatalf("told %d times", told)
	}
	if _, err := e.svc.AddMemberInTx(ctx, e.svc.DB, ws, team, "nobody", ""); !errors.Is(err, org.ErrNotMember) {
		t.Fatalf("someone who is not in the workspace: %v", err)
	}
}
