package tests

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	orgapp "github.com/thescaffold/gox-apps/libs/identity/app/org"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
)

// A host can keep a workspace's people from reading each other, or let someone read some teams only.
func TestOrg_ReaderHook(t *testing.T) {
	e := newOrgEnv(t)
	ws := newWS()
	owner := e.seat(t, ws, "Read Owner", "owner")
	head := e.seat(t, ws, "Read Head", "member")
	pupil := e.seat(t, ws, "Read Pupil", "member")
	other := e.seat(t, ws, "Read Other", "member")
	senior := e.unit(t, ws, "Senior", "")
	science := e.unit(t, ws, "Science", senior)
	junior := e.unit(t, ws, "Junior", "")
	for _, in := range [][2]string{{pupil, science}, {pupil, junior}, {other, junior}} {
		if err := e.svc.AddMember(e.ctx, ws, in[1], in[0], ""); err != nil {
			t.Fatal(err)
		}
	}
	role := e.role(t, ws, "Teacher", "read:apps:notes:*:*:workspace")
	for _, unit := range []string{science, junior, ""} {
		if err := e.svc.AssignIn(e.ctx, ws, role, org.SubjectUser, pupil, unit); err != nil {
			t.Fatal(err)
		}
	}
	c := orgapp.NewControllerForTest(e.svc)
	ask := func(u, what string) (int, string) {
		t.Helper()
		switch what {
		case "members":
			return kbody(c.Members(&orgapp.Ctx{Ctx: ntx(u, ws)}))
		case "teams":
			return kbody(c.ListTeams(&orgapp.Ctx{Ctx: ntx(u, ws)}))
		case "roles":
			return kbody(c.ListRoles(&orgapp.Ctx{Ctx: ntx(u, ws)}))
		case "holders":
			return kbody(c.Assignments(&orgapp.IDReq{Ctx: ntx(u, ws), Id: role}))
		}
		return kbody(c.TeamMembers(&orgapp.IDReq{Ctx: ntx(u, ws), Id: what}))
	}
	codes := func(u string, want map[string]int) {
		t.Helper()
		for what, code := range want {
			if got, b := ask(u, what); got != code {
				t.Errorf("%s: %d, want %d: %s", what, got, code, b)
			}
		}
	}

	// Without the hook any member reads the members and the teams, and only those who manage roles the roles.
	codes(pupil, map[string]int{"members": 200, "teams": 200, science: 200, junior: 200, "roles": 403, "holders": 403})
	codes(owner, map[string]int{"members": 200, "roles": 200, "holders": 200})

	org.SetReader(func(ctx context.Context, w, u, what string) (org.Reach, error) {
		switch u {
		case owner:
			return org.Reach{All: true}, nil
		case head:
			in, err := e.svc.Below(ctx, w, []string{senior})
			return org.Reach{Teams: in}, err
		}
		return org.Reach{}, nil
	})
	defer org.SetReader(nil)

	codes(pupil, map[string]int{"members": 403, "teams": 403, science: 403, "roles": 403, "holders": 403})
	codes(owner, map[string]int{"members": 200, "teams": 200, junior: 200, "roles": 200, "holders": 200})
	codes(head, map[string]int{"members": 200, "teams": 200, science: 200, junior: 404, "roles": 200, "holders": 200})
	stranger := e.seat(t, newWS(), "Read Stranger", "owner")
	codes(stranger, map[string]int{"members": 403, "teams": 403, science: 403, "roles": 403})

	var people struct {
		Data []org.Member `json:"data"`
	}
	_, b := ask(head, "members")
	if err := json.Unmarshal([]byte(b), &people); err != nil {
		t.Fatal(err)
	}
	if len(people.Data) != 1 || people.Data[0].UserID != pupil || !same(people.Data[0].Teams, science) || len(people.Data[0].UnitRoles) != 1 || people.Data[0].UnitRoles[0].UnitID != science {
		t.Fatalf("the head of one school sees %+v, want the pupil with what is in that school", people.Data)
	}
	if _, b := ask(head, "teams"); strings.Contains(b, junior) || !strings.Contains(b, science) {
		t.Fatalf("teams outside their reach: %s", b)
	}
	if _, b := ask(head, "holders"); strings.Count(b, `"subjectId"`) != 1 || !strings.Contains(b, science) {
		t.Fatalf("holders outside their reach: %s", b)
	}
	// Someone whose reach is no team at all has none, and "" is not taken for the whole workspace.
	if out, err := e.svc.AssignmentsIn(e.ctx, ws, role, org.Reach{}); err != nil || len(out) != 0 {
		t.Fatalf("holders with no reach: %+v %v", out, err)
	}
	if out, err := e.svc.MembersIn(e.ctx, ws, org.Reach{}); err != nil || len(out) != 0 {
		t.Fatalf("members with no reach: %+v %v", out, err)
	}
}

// Of two owners who take each other's seat away at the same moment, one stays.
func TestOrg_OwnersCannotBothGo(t *testing.T) {
	e := newOrgEnv(t)
	for i := 0; i < 10; i++ {
		ws := newWS()
		a, b := e.seat(t, ws, "Pair One", "owner"), e.seat(t, ws, "Pair Two", "owner")
		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() { defer wg.Done(); errs[0] = e.svc.SetSeat(e.ctx, ws, a, b, "member") }()
		go func() { defer wg.Done(); errs[1] = e.svc.RemoveSeat(e.ctx, ws, b, a) }()
		wg.Wait()
		var n int64
		e.db.Table(`"IdentityUserClientWorkspaces"`).Where(`workspace_id = ? AND status = 'owner' AND deleted_at IS NULL`, ws).Count(&n)
		if n != 1 {
			t.Fatalf("owners left: %d (%v)", n, errs)
		}
	}
	// An owner whose account is gone does not count as the one who stays.
	ws := newWS()
	a, gone := e.seat(t, ws, "Left One", "owner"), e.seat(t, ws, "Gone One", "owner")
	e.db.Exec(`UPDATE "IdentityUsers" SET deleted_at = now() WHERE id = ?`, gone)
	if err := e.svc.SetSeat(e.ctx, ws, a, a, "member"); !errors.Is(err, org.ErrInvalid) {
		t.Fatalf("the last living owner stepping down: %v", err)
	}
	if err := e.svc.RemoveSeat(e.ctx, ws, a, gone); err != nil {
		t.Fatalf("taking a deleted account's seat away: %v", err)
	}
}
