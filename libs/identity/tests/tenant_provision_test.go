package tests

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/account"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/invitation"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
)

// A host provisions a workspace nobody is in, repeats it safely, and brings the first owner in by
// invitation; whoever set it up never holds a seat.
func TestProvisionWithoutOwner(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	acc, inv, orgs := account.New(r.db), &invitation.Service{DB: r.db}, org.New(r.db)
	id, handle := uuid.NewString(), "prov-"+uuid.NewString()[:6]
	first, err := acc.CreateWorkspaceWithoutOwner(ctx, id, r.client, "Harbour School", handle, "")
	if err != nil || first.ID != id || first.Handle != handle {
		t.Fatalf("%+v %v", first, err)
	}
	if again, err := acc.CreateWorkspaceWithoutOwner(ctx, id, r.client, "Harbour School", handle, ""); err != nil || again != first {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	if _, err := acc.CreateWorkspaceWithoutOwner(ctx, uuid.NewString(), r.client, "Other", handle, ""); !errors.Is(err, org.ErrHandleTaken) {
		t.Fatalf("a taken handle: %v", err)
	}
	if ms, _ := orgs.Members(ctx, id); len(ms) != 0 {
		t.Fatalf("someone is in it: %v", ms)
	}

	operator, _ := r.person("operator")
	head, _ := r.person("head")
	// Two at once leave one open invitation.
	var wg sync.WaitGroup
	sent := make([]invitation.Sent, 4)
	for i := range sent {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if sent[i], err = inv.InviteFirstOwner(ctx, id, r.client, operator.Id, strings.ToUpper(head.Email)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	accepted := 0
	for _, s := range sent {
		if _, err := inv.Accept(ctx, s.Token, head.Id, head.Email); err == nil {
			accepted++
		} else if !errors.Is(err, invitation.ErrNotFound) {
			t.Fatal(err)
		}
	}
	if accepted != 1 {
		t.Fatalf("%d invitations worked, want 1", accepted)
	}
	if seat, _ := orgs.Seat(ctx, id, head.Id); seat != "owner" {
		t.Fatalf("seat %q", seat)
	}
	if ok, _ := orgs.IsMember(ctx, id, operator.Id); ok {
		t.Fatal("the operator is a member")
	}
	if _, err := inv.InviteFirstOwner(ctx, id, r.client, operator.Id, "x@example.test"); !errors.Is(err, invitation.ErrHasOwner) {
		t.Fatalf("owned already: %v", err)
	}
	if _, err := inv.InviteFirstOwner(ctx, uuid.NewString(), r.client, operator.Id, "x@example.test"); !errors.Is(err, invitation.ErrNotFound) {
		t.Fatalf("no such workspace: %v", err)
	}
}

func TestSelfServiceOff(t *testing.T) {
	r := newRig(t)
	u, _ := r.person("ada")
	ctx := ntxctx.NTXContext{UserID: u.Id, ClientID: r.client}
	made := decode(t, r.ctl.CreateMyWorkspace(&auth.CreateMyWorkspaceDto{Ctx: ctx, Name: "Mine"}))
	ws, _ := made.data()["id"].(string)
	if made.code != 201 {
		t.Fatalf("on by default: %d %v", made.code, made.body)
	}

	t.Setenv(org.SelfServiceEnv, "false")
	if out := decode(t, r.ctl.CreateMyWorkspace(&auth.CreateMyWorkspaceDto{Ctx: ctx, Name: "Another"})); out.code != 403 {
		t.Fatalf("create: %d", out.code)
	}
	h := "moved-" + uuid.NewString()[:6]
	if out := decode(t, r.ctl.UpdateMyWorkspace(&auth.UpdateMyWorkspaceDto{Ctx: ctx, Id: ws, Handle: &h})); out.code != 403 {
		t.Fatalf("an owner changes the handle: %d", out.code)
	}
	name := "Still renamable"
	if out := decode(t, r.ctl.UpdateMyWorkspace(&auth.UpdateMyWorkspaceDto{Ctx: ctx, Id: ws, Name: &name})); out.code != 200 {
		t.Fatalf("rename: %d %v", out.code, out.body)
	}
	orgs := org.New(r.db)
	if err := orgs.AssignHandle(context.Background(), ws, h); err != nil {
		t.Fatal(err)
	}
	other := decode(t, r.ctl.MyWorkspaces(&auth.MyWorkspacesDto{Ctx: ctx}))
	if !strings.Contains(string(mustJSON(other.body)), h) {
		t.Fatal("the host's handle change did not stick")
	}
	if err := orgs.AssignHandle(context.Background(), uuid.NewString(), "free-"+uuid.NewString()[:6]); !errors.Is(err, org.ErrNotFound) {
		t.Fatalf("unknown workspace: %v", err)
	}
}
