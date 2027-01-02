package tests

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/invitation"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
)

// An invitation gives its roles on its sender's authority, checked when sent and when accepted.
func TestInvitationRoles(t *testing.T) {
	e := newOrgEnv(t)
	ws := uuid.NewString()
	owner, admin, member := e.seat(t, ws, "Own", "owner"), e.seat(t, ws, "Adm", "admin"), e.seat(t, ws, "Mem", "member")
	senior := e.unit(t, ws, "Senior", "")
	teach, gone := e.role(t, ws, "Teacher", readCal), e.role(t, ws, "Gone", editCal)
	svc := &invitation.Service{DB: e.db}
	var last invitation.Event
	invitation.SetObserver(func(_ context.Context, ev invitation.Event) { last = ev })
	t.Cleanup(func() { invitation.SetObserver(nil); org.SetRules(org.Rules{}) })
	invite := func(by string, roles ...invitation.RoleGrant) (string, string, error) {
		mail := "new-" + uuid.NewString()[:8] + "@org.test"
		sent, _, err := svc.InviteWith(e.ctx, ws, "org-client", by, []string{mail}, "member", roles)
		if err != nil {
			return "", mail, err
		}
		return sent[0].Token, mail, nil
	}
	person := func() string {
		id := uuid.NewString()
		if err := e.db.Exec(`INSERT INTO "IdentityUsers" (id, created_at, updated_at, name, email) VALUES (?, now(), now(), 'P', ?)`, id, id+"@org.test").Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	over := invitation.RoleGrant{RoleID: teach, UnitID: senior}

	if _, _, err := invite(member, over); !errors.Is(err, org.ErrNotAllowed) {
		t.Errorf("a member invites with a role: %v", err)
	}
	if _, _, err := invite(owner, invitation.RoleGrant{RoleID: uuid.NewString()}); !errors.Is(err, org.ErrNotFound) {
		t.Errorf("a role of nowhere: %v", err)
	}
	if _, _, err := invite(owner, invitation.RoleGrant{RoleID: teach, UnitID: uuid.NewString()}); !errors.Is(err, org.ErrNotFound) {
		t.Errorf("a unit of nowhere: %v", err)
	}

	tok, mail, err := invite(admin, over, over, invitation.RoleGrant{RoleID: gone})
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.Look(e.ctx, tok)
	if err != nil || len(p.Roles) != 2 || p.Roles[0].Role != "Teacher" || p.Roles[0].Unit != "Senior" || p.HasAccount == nil || *p.HasAccount {
		t.Fatalf("preview: %+v %v", p, err)
	}
	if err := e.svc.DeleteRole(e.ctx, ws, gone); err != nil {
		t.Fatal(err)
	}
	ann := person()
	if _, err := svc.Accept(e.ctx, tok, ann, mail); err != nil {
		t.Fatal(err)
	}
	if got := e.reach(t, ws, ann); !same(got, senior) {
		t.Errorf("reach: %v", got)
	}
	if len(last.Skipped) != 1 || last.Skipped[0].RoleID != gone {
		t.Errorf("skipped: %+v", last.Skipped)
	}

	// The sender may no longer give it: the person joins without it.
	tok, mail, err = invite(admin, over)
	if err != nil {
		t.Fatal(err)
	}
	org.SetRules(org.Rules{MayGrant: func(context.Context, *gorm.DB, string, string, []string, string) error { return org.ErrNotAllowed }})
	if _, _, err := invite(admin, over); !errors.Is(err, org.ErrNotAllowed) {
		t.Errorf("the host's rule when sending: %v", err)
	}
	bob := person()
	if _, err := svc.Accept(e.ctx, tok, bob, mail); err != nil {
		t.Fatal(err)
	}
	if ok, _ := e.svc.IsMember(e.ctx, ws, bob); !ok || len(e.reach(t, ws, bob)) != 0 {
		t.Error("bob joins, without the role")
	}
}

// Someone with no account joins from the emailed link, where the host allows it.
func TestInvitationRegister(t *testing.T) {
	r := newRig(t)
	t.Setenv("IDENTITY_TOKEN_KEY", "0123456789abcdef0123456789abcdef")
	owner, ws := r.person("owner")
	svc, ctx := &invitation.Service{DB: r.db}, context.Background()
	mail := "new-" + uuid.NewString()[:8] + "@example.test"
	send := func(to string) string {
		t.Helper()
		sent, _, err := svc.Invite(ctx, ws, r.client, owner.Id, []string{to}, "member")
		if err != nil {
			t.Fatal(err)
		}
		return sent[0].Token
	}
	tok := send(mail)
	join := func(token string, edit func(*auth.InvitationRegisterDto)) reply {
		t.Helper()
		d := &auth.InvitationRegisterDto{Token: token, ClientId: r.client, FirstName: "Ngozi", LastName: "Eze", Secret: testPassword, ConfirmSecret: testPassword}
		if edit != nil {
			edit(d)
		}
		return decode(t, r.ctl.InvitationRegister(d))
	}
	if out := join(tok, nil); out.code != 403 || out.body["code"] != "sign_up_off" {
		t.Fatalf("off by default: %d %v", out.code, out.body)
	}
	invitation.AllowSignUp(true)
	t.Cleanup(func() { invitation.AllowSignUp(false); invitation.SetJoinGuard(nil); invitation.SetURL(nil) })

	if out := join("nope", nil); out.code != 404 {
		t.Errorf("an unknown token: %d", out.code)
	}
	if out := join(tok, func(d *auth.InvitationRegisterDto) { d.ConfirmSecret = "other" }); out.code != 400 {
		t.Errorf("different passwords: %d", out.code)
	}
	if out := join(tok, func(d *auth.InvitationRegisterDto) { d.FirstName, d.LastName = "", " " }); out.code != 400 {
		t.Errorf("no name: %d", out.code)
	}
	link, err := svc.Link(ctx, ws, r.client, owner.Id, "member")
	if err != nil {
		t.Fatal(err)
	}
	if out := join(link.Token, nil); out.code != 409 || out.body["code"] != "account_needed" {
		t.Errorf("a shareable link makes no account: %d %v", out.code, out.body)
	}
	if out := join(send(*bob(r).Ref), nil); out.code != 409 || out.body["code"] != "account_exists" {
		t.Errorf("an address with an account: %d %v", out.code, out.body)
	}
	accounts := func() (n int64) {
		r.db.Raw(`SELECT count(*) FROM "IdentityUsers" WHERE email = ?`, mail).Scan(&n)
		return
	}
	// Refused at the door, there is no account either.
	invitation.SetJoinGuard(func(*gorm.DB, string, string) error { return seatLimit{} })
	if out := join(tok, nil); out.code != 402 || accounts() != 0 {
		t.Errorf("no seat left: %d, %d accounts", out.code, accounts())
	}
	invitation.SetJoinGuard(nil)
	out := join(tok, nil)
	if out.code != 200 || out.data()["accessToken"] == nil || out.data()["workspaceId"] != ws || accounts() != 1 {
		t.Fatalf("join: %d %v", out.code, out.body)
	}
	var id, name string
	r.db.Raw(`SELECT id FROM "IdentityUsers" WHERE email = ?`, mail).Scan(&id)
	r.db.Raw(`SELECT name FROM "IdentityUsers" WHERE email = ?`, mail).Scan(&name)
	if seat, _ := org.New(r.db).Seat(ctx, ws, id); seat != "member" || name != "Ngozi Eze" {
		t.Errorf("seat %q, name %q", seat, name)
	}
	if out := join(tok, nil); out.code != 410 {
		t.Errorf("used twice: %d", out.code)
	}

	invitation.SetURL(func(_ context.Context, _ *gorm.DB, inv invitation.Invitation, token string) string {
		if inv.WorkspaceID != ws {
			return ""
		}
		return "https://school.example.test/join/" + token
	})
	if u := svc.Address(ctx, link.Invitation, "t"); u != "https://school.example.test/join/t" {
		t.Errorf("the host's address: %s", u)
	}
	if u := svc.Address(ctx, invitation.Invitation{}, "t"); !strings.HasSuffix(u, "/invite/t") {
		t.Errorf("identity's address: %s", u)
	}
}
