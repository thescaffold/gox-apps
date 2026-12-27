package tests

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/account"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
)

// People who name a new workspace alike at the same moment all get one: each handle is looked up
// free and then inserted, so two of them could pick the same one and the second insert failed
// ("could not create the workspace", seen when four people signed in together).
func TestCreateMyWorkspace_ConcurrentSameNameAllSucceed(t *testing.T) {
	r := newRig(t)
	name := "Race " + strings.ReplaceAll(r.client, "client-", "")
	const n = 8
	ctxs := make([]ntxctx.NTXContext, n)
	for i := range ctxs {
		u, _ := r.person(fmt.Sprintf("racer%d", i))
		ctxs[i] = ntxctx.NTXContext{UserID: u.Id, ClientID: r.client}
	}
	var wg sync.WaitGroup
	reps := make([]reply, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			reps[i] = decode(t, r.ctl.CreateMyWorkspace(&auth.CreateMyWorkspaceDto{Ctx: ctxs[i], Name: name}))
		}(i)
	}
	wg.Wait()
	handles := map[string]bool{}
	slugs := map[string]bool{}
	for i, rep := range reps {
		if rep.code != 201 {
			t.Fatalf("creator %d: %d %v", i, rep.code, rep.body)
		}
		h, _ := rep.data()["handle"].(string)
		handles[h] = true
		var slug string
		if err := r.db.Table(`"IdentityWorkspaces"`).Select("slug").Where(`"id" = ?`, rep.data()["id"]).Scan(&slug).Error; err != nil {
			t.Fatal(err)
		}
		slugs[slug] = true
	}
	if len(handles) != n {
		t.Fatalf("handles are not distinct: %v", handles)
	}
	if len(slugs) != n {
		t.Fatalf("slugs are not distinct: %v", slugs)
	}
}

// The same for workspaces made server-side.
func TestCreateWorkspace_ConcurrentSameNameAllSucceed(t *testing.T) {
	r := newRig(t)
	svc := account.New(r.db)
	ctx := context.Background()
	name := "Batch " + strings.ReplaceAll(r.client, "client-", "")
	const n = 8
	owners := make([]string, n)
	for i := range owners {
		u, _ := r.person(fmt.Sprintf("owner%d", i))
		owners[i] = u.Id
	}
	var wg sync.WaitGroup
	errs := make([]error, n)
	got := make([]account.Workspace, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], errs[i] = svc.CreateWorkspace(ctx, owners[i], r.client, name, "", "")
		}(i)
	}
	wg.Wait()
	handles := map[string]bool{}
	for i := range got {
		if errs[i] != nil {
			t.Fatalf("creator %d: %v", i, errs[i])
		}
		handles[got[i].Handle] = true
	}
	if len(handles) != n {
		t.Fatalf("handles are not distinct: %v", handles)
	}
}

// A name many workspaces share (every person's "Personal") still finds a free handle: the
// numbered ones run out after nine, and random ones follow instead of failing at a thousand.
func TestFreeHandle_ManyTakenStillFindsOne(t *testing.T) {
	taken := map[string]bool{"personal": true}
	for i := 2; i < 1000; i++ {
		taken[fmt.Sprintf("personal-%d", i)] = true
	}
	lookups := 0
	h, err := org.FreeHandleWith("personal", func(h string) (bool, error) { lookups++; return taken[h], nil })
	if err != nil {
		t.Fatalf("no handle: %v", err)
	}
	if taken[h] || org.ValidHandle(h) != nil || !strings.HasPrefix(h, "personal-") {
		t.Fatalf("bad handle %q", h)
	}
	if lookups > 12 {
		t.Fatalf("%d lookups for one handle", lookups)
	}
	// the first few stay readable
	h, _ = org.FreeHandleWith("acme", func(h string) (bool, error) { return h == "acme", nil })
	if h != "acme-2" {
		t.Fatalf("second acme is %q", h)
	}
	// a long name keeps room for the random part
	long := strings.Repeat("a", 36)
	numbered := func(h string) (bool, error) {
		return h == long || (strings.HasPrefix(h, long+"-") && len(h) == len(long)+2), nil
	}
	h, err = org.FreeHandleWith(long, numbered)
	if err != nil || org.ValidHandle(h) != nil {
		t.Fatalf("long name: %q %v", h, err)
	}
}
