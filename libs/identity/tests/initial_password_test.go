package tests

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/account"
)

// An account made on someone's behalf (pkg/account, Origine D-372, D-395): signing in with the
// initial password issues nothing but a change ticket; the ticket and a new password sign in,
// once; a reset sets a new initial password; the flag can't be cleared through /attributes.
func TestInitialPassword(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	svc := account.New(r.db)
	email := "Ada-" + uuid.NewString()[:8] + "@Example.test"
	id, pw, err := svc.CreateWithInitialPassword(ctx, "Ada", email)
	if err != nil || id == "" || len(pw) != 20 {
		t.Fatalf("create: %q %q %v", id, pw, err)
	}
	if _, _, err := svc.CreateWithInitialPassword(ctx, "Ada again", strings.ToUpper(email)); !errors.Is(err, account.ErrEmailTaken) {
		t.Fatalf("the same address: %v", err)
	}
	if _, _, err := svc.CreateWithInitialPassword(ctx, "Nobody", "not-an-address"); !errors.Is(err, account.ErrInvalidMail) {
		t.Fatalf("not an address: %v", err)
	}
	login := func(secret string) reply {
		return decode(t, r.ctl.Login(&auth.LoginDto{Ref: strings.ToLower(email), Secret: secret, ClientId: r.client, UserAgent: "test-agent"}))
	}

	first := login(pw)
	if first.code != 403 || first.body["code"] != "password_change_required" || first.body["data"] != nil {
		t.Fatalf("first sign-in: %d %v", first.code, first.body)
	}
	ticket, _ := first.body["details"].(map[string]any)["changeTicket"].(string)
	if ticket == "" {
		t.Fatalf("no ticket: %v", first.body)
	}
	change := func(ticket, secret string) reply {
		return decode(t, r.ctl.InitialSecret(&auth.InitialSecretDto{Ticket: ticket, Secret: secret, UserAgent: "test-agent"}))
	}
	if rep := change(ticket, pw); rep.code != 400 || rep.body["code"] != "secret_same" {
		t.Fatalf("the initial one again: %d %v", rep.code, rep.body)
	}
	if rep := change(ticket, "short"); rep.code != 400 || rep.body["code"] != "secret_length" {
		t.Fatalf("too short: %d %v", rep.code, rep.body)
	}
	if rep := change(ticket[:len(ticket)-2]+"xx", "my own password"); rep.code != 400 || rep.body["code"] != "ticket_invalid" {
		t.Fatalf("a forged ticket: %d %v", rep.code, rep.body)
	}
	done := change(ticket, "my own password")
	if done.code != 200 || data(done)["accessToken"] == "" || data(done)["refreshToken"] == "" {
		t.Fatalf("changed: %d %v", done.code, done.body)
	}
	if rep := change(ticket, "another password"); rep.code != 400 || rep.body["code"] != "ticket_invalid" {
		t.Fatalf("the ticket twice: %d %v", rep.code, rep.body)
	}
	if rep := login(pw); rep.code != 401 {
		t.Fatalf("the initial password after the change: %d", rep.code)
	}
	if rep := login("my own password"); rep.code != 200 || data(rep)["accessToken"] == "" {
		t.Fatalf("own password: %d %v", rep.code, rep.body)
	}
	if req, _ := svc.ChangeRequired(ctx, id); req {
		t.Fatal("still flagged")
	}

	// a reset: a new initial password, flagged again, the old one gone
	pw2, err := svc.ResetToInitialPassword(ctx, id)
	if err != nil || pw2 == pw {
		t.Fatalf("reset: %v", err)
	}
	if rep := login("my own password"); rep.code != 401 {
		t.Fatalf("the old password after a reset: %d", rep.code)
	}
	if rep := login(pw2); rep.code != 403 || rep.body["code"] != "password_change_required" {
		t.Fatalf("after a reset: %d %v", rep.code, rep.body)
	}
	if _, err := svc.ResetToInitialPassword(ctx, uuid.NewString()); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("no such account: %v", err)
	}

	// an expired ticket
	defer auth.SetAccountClockForTest(nil)
	rep := login(pw2)
	late, _ := rep.body["details"].(map[string]any)["changeTicket"].(string)
	auth.SetAccountClockForTest(func() time.Time { return time.Now().UTC().Add(account.TicketTTL + time.Minute) })
	if rep := change(late, "a later password"); rep.code != 400 || rep.body["code"] != "ticket_invalid" {
		t.Fatalf("expired: %d %v", rep.code, rep.body)
	}
}

// A workspace made for someone server-side, and people added to it.
func TestCreateWorkspaceFor(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	svc := account.New(r.db)
	owner, _, err := svc.CreateWithInitialPassword(ctx, "Owner", "owner-"+uuid.NewString()[:8]+"@example.test")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := svc.CreateWorkspace(ctx, owner, r.client, "Acme Stores", "", "")
	if err != nil || ws.ID == "" || !strings.HasPrefix(ws.Handle, "acme-stores") {
		t.Fatalf("create: %+v %v", ws, err)
	}
	if _, err := svc.CreateWorkspace(ctx, owner, r.client, "Other", ws.Handle, ""); err == nil {
		t.Fatal("a taken handle passed")
	}
	if _, err := svc.CreateWorkspace(ctx, owner, "", "No app", "", ""); err == nil {
		t.Fatal("no app passed")
	}
	member, _, _ := svc.CreateWithInitialPassword(ctx, "Member", "member-"+uuid.NewString()[:8]+"@example.test")
	if err := svc.AddToWorkspace(ctx, ws.ID, member, "owner"); !errors.Is(err, account.ErrRole) {
		t.Fatalf("a second owner: %v", err)
	}
	if err := svc.AddToWorkspace(ctx, ws.ID, member, "member"); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddToWorkspace(ctx, ws.ID, member, "admin"); !errors.Is(err, account.ErrMember) {
		t.Fatalf("twice: %v", err)
	}
	if err := svc.AddToWorkspace(ctx, uuid.NewString(), member, "member"); !errors.Is(err, account.ErrNoWorkspace) {
		t.Fatalf("no such workspace: %v", err)
	}
	var roles []string
	r.db.Table(`"IdentityUserClientWorkspaces"`).Where(`"workspace_id" = ?`, ws.ID).Order(`"status" DESC`).Pluck(`"status"`, &roles)
	if strings.Join(roles, ",") != "owner,member" {
		t.Fatalf("members: %v", roles)
	}
}
