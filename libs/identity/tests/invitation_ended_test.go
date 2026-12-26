package tests

import (
	"strings"
	"testing"
	"time"

	appinvitation "github.com/thescaffold/gox-apps/libs/identity/app/invitation"
	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/invitation"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
)

// Invitations nobody answered in time are listed apart, to those who ask for them, until they are
// sent again, withdrawn, no longer matter, or are long past.
func TestEndedInvitations(t *testing.T) {
	r := newRig(t)
	owner, ws := r.person("owner")
	member, _ := r.person("member")
	r.join(member, ws, "member")
	late, _ := r.person("late")
	clk := &clock{t: time.Now().UTC()}
	svc := &invitation.Service{DB: r.db, Now: clk.now}
	c := appinvitation.NewControllerForTest(svc, nil)
	as := func(u *user.User) ntxctx.NTXContext {
		return ntxctx.NTXContext{UserID: u.Id, WorkspaceID: ws, ClientID: r.client}
	}
	invite := func(emails ...string) {
		t.Helper()
		if out := decode(t, c.Invite(&appinvitation.InviteReq{Ctx: as(owner), Emails: emails, Role: "member"})); out.code != 201 {
			t.Fatalf("invite: %d %v", out.code, out.body)
		}
	}
	ended := func() string {
		t.Helper()
		out := decode(t, c.Open(&appinvitation.OpenReq{Ctx: as(owner), Ended: "true"}))
		list, ok := out.data()["ended"].([]any)
		if out.code != 200 || !ok {
			t.Fatalf("list: %d %v", out.code, out.body)
		}
		var emails []string
		for _, x := range list {
			emails = append(emails, x.(map[string]any)["email"].(string))
		}
		return strings.Join(emails, " ")
	}
	invite("one@example.test", "two@example.test", *late.Ref)
	if got := ended(); got != "" {
		t.Fatalf("open ones are listed as ended: %s", got)
	}
	clk.t = clk.t.Add(invitation.TTL + time.Hour)
	r.join(late, ws, "member") // another way than by the invitation
	if got := ended(); !strings.Contains(got, "one@example.test") || !strings.Contains(got, "two@example.test") || strings.Contains(got, "late") {
		t.Fatalf("ended: %s", got)
	}
	if out := decode(t, c.Open(&appinvitation.OpenReq{Ctx: as(owner)})); out.data()["ended"] != nil {
		t.Fatalf("answered without being asked for: %v", out.body)
	}
	if out := decode(t, c.Open(&appinvitation.OpenReq{Ctx: as(member), Ended: "true"})); out.code != 403 {
		t.Fatalf("a member sees them: %d", out.code)
	}
	invite("one@example.test")
	if got := ended(); got != "two@example.test" {
		t.Fatalf("after one was sent again: %s", got)
	}
	clk.t = clk.t.Add(invitation.EndedFor)
	if got := ended(); got != "one@example.test" {
		t.Fatalf("a month later: %s", got)
	}
}
