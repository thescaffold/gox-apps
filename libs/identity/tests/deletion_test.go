package tests

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/deletion"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/legal"
)

func (r *rig) closeAccount(u *user.User, ws string) reply {
	r.t.Helper()
	return decode(r.t, r.ctl.CloseAccount(&auth.CloseAccountDto{Ctx: signedIn(u.Id, ws), Confirm: u.Email}))
}

func (r *rig) count(sql string, args ...any) int64 {
	r.t.Helper()
	var n int64
	if err := r.db.Raw(sql, args...).Scan(&n).Error; err != nil {
		r.t.Fatal(err)
	}
	return n
}

func TestDeletion_AClosedAccountIsErasedByPurge(t *testing.T) {
	r := newRig(t)
	u, ws := r.person("erase")
	if rep := r.login(u, ""); rep.code != 200 {
		t.Fatalf("login: %d", rep.code)
	}
	if err := legal.Record(context.Background(), r.db, legal.SubjectUser, u.Id, legal.Terms, legal.Current(legal.Terms), u.Id, legal.AtSignUp, time.Now()); err != nil {
		t.Fatal(err)
	}
	rep := r.closeAccount(u, ws)
	if rep.code != 200 || rep.data()["purgeAt"] == nil {
		t.Fatalf("close: HTTP %d %v", rep.code, rep.body)
	}
	if rep := r.login(u, ""); rep.code != 401 {
		t.Fatalf("signing in to a closed account without a grace period: HTTP %d, want 401", rep.code)
	}
	if _, err := deletion.Purge(context.Background(), r.db, time.Now().Add(time.Second), 1000); err != nil {
		t.Fatal(err)
	}
	var row struct {
		Email     string
		Ref       *string
		Secret    *string
		DeletedAt *time.Time
	}
	r.db.Raw(`SELECT email, ref, secret, deleted_at FROM "IdentityUsers" WHERE id = ?`, u.Id).Scan(&row)
	if row.DeletedAt == nil || row.Email != "deleted:"+u.Id || row.Ref != nil || row.Secret != nil {
		t.Fatalf("after purge the account row is %+v; want an empty, deleted id", row)
	}
	if n := r.count(`SELECT count(*) FROM "IdentityUserClientWorkspaces" WHERE user_id = ?`, u.Id); n != 0 {
		t.Fatalf("%d memberships left", n)
	}
	if n := r.count(`SELECT count(*) FROM "IdentityTokens" WHERE user_id = ?`, u.Id) + r.count(`SELECT count(*) FROM "IdentityAttributes" WHERE user_id = ?`, u.Id); n != 0 {
		t.Fatalf("%d token or attribute rows left", n)
	}
	if n := r.count(`SELECT count(*) FROM "IdentityWorkspaces" WHERE id = ? AND deleted_at IS NULL`, ws); n != 0 {
		t.Fatal("the workspace only they were in is still there")
	}
	if n := r.count(`SELECT count(*) FROM "IdentityLegalAcceptances" WHERE subject_id = ?`, u.Id); n != 1 {
		t.Fatalf("legal acceptances kept = %d, want 1 (evidence)", n)
	}
}

func TestDeletion_SigningInDuringTheGraceKeepsTheAccount(t *testing.T) {
	t.Setenv(deletion.GraceEnv, "30")
	r := newRig(t)
	u, ws := r.person("grace")
	rep := r.closeAccount(u, ws)
	purgeAt, _ := time.Parse(time.RFC3339Nano, rep.data()["purgeAt"].(string))
	if d := time.Until(purgeAt); d < 29*24*time.Hour || d > 31*24*time.Hour {
		t.Fatalf("purgeAt in %v, want about 30 days", d)
	}
	// Purge before the date erases nothing.
	deletion.Purge(context.Background(), r.db, time.Now(), 1000)
	if n := r.count(`SELECT count(*) FROM "IdentityUsers" WHERE id = ? AND deleted_at IS NULL`, u.Id); n != 1 {
		t.Fatal("purged inside the grace period")
	}
	if rep := r.login(u, ""); rep.code != 200 {
		t.Fatalf("signing in during the grace: HTTP %d %v, want 200", rep.code, rep.body)
	}
	if _, closed := r.attr(u.Id, "closed_at"); closed {
		t.Fatal("still closed after signing in")
	}
	if n := r.count(`SELECT count(*) FROM "IdentityUsers" WHERE id = ? AND purge_at IS NOT NULL`, u.Id); n != 0 {
		t.Fatal("still scheduled for purge")
	}
}

func TestDeletion_AfterTheGraceSigningInIsRefusedAndPurgeErases(t *testing.T) {
	t.Setenv(deletion.GraceEnv, "30")
	r := newRig(t)
	u, ws := r.person("late")
	r.closeAccount(u, ws)
	r.db.Exec(`UPDATE "IdentityUsers" SET purge_at = now() - interval '1 minute' WHERE id = ?`, u.Id)
	if rep := r.login(u, ""); rep.code != 401 {
		t.Fatalf("signing in after the grace: HTTP %d, want 401", rep.code)
	}
	deletion.Purge(context.Background(), r.db, time.Now(), 1000)
	if n := r.count(`SELECT count(*) FROM "IdentityUsers" WHERE id = ? AND deleted_at IS NOT NULL`, u.Id); n != 1 {
		t.Fatal("not purged after the grace")
	}
}

func TestDeletion_HostHooks(t *testing.T) {
	r := newRig(t)
	u, ws := r.person("hooks")
	deletion.SetSoleOwner(func(ctx context.Context, id string) ([]string, error) {
		if id == u.Id {
			return []string{"Acme Academy"}, nil
		}
		return nil, nil
	})
	t.Cleanup(func() { deletion.SetSoleOwner(nil); deletion.SetOnRequested(nil); deletion.SetPurgeElsewhere(nil) })
	if rep := r.closeAccount(u, ws); rep.code != 409 || codeOf(rep) != "sole_owner" {
		t.Fatalf("sole owner: HTTP %d code %q, want 409 sole_owner", rep.code, codeOf(rep))
	}
	deletion.SetSoleOwner(nil)
	var told string
	deletion.SetOnRequested(func(ctx context.Context, id string) { told = id })
	if rep := r.closeAccount(u, ws); rep.code != 200 || told != u.Id {
		t.Fatalf("close: HTTP %d, host told %q", rep.code, told)
	}
	deletion.SetPurgeElsewhere(func(ctx context.Context, id string) error {
		if id == u.Id {
			return errors.New("mail store unreachable")
		}
		return nil
	})
	deletion.Purge(context.Background(), r.db, time.Now().Add(time.Second), 1000)
	if n := r.count(`SELECT count(*) FROM "IdentityUsers" WHERE id = ? AND deleted_at IS NULL`, u.Id); n != 1 {
		t.Fatal("purged although the host could not erase its part")
	}
	deletion.SetPurgeElsewhere(nil)
	deletion.Purge(context.Background(), r.db, time.Now().Add(time.Second), 1000)
	if n := r.count(`SELECT count(*) FROM "IdentityUsers" WHERE id = ? AND deleted_at IS NOT NULL`, u.Id); n != 1 {
		t.Fatal("not purged on the next run")
	}
}

// Every identity table keyed by a person's user_id is either erased by a purge
// or kept on purpose; a new table must choose.
func TestDeletion_EveryPersonTableIsAccountedFor(t *testing.T) {
	r := newRig(t)
	var tables []string
	r.db.Raw(`SELECT table_name FROM information_schema.columns WHERE table_schema = current_schema()
		AND table_name LIKE 'Identity%' AND column_name = 'user_id'`).Scan(&tables)
	deleted, kept := deletion.PersonTables()
	known := map[string]bool{"IdentityWorkspaces": true} // the owner; deleted when no one else is in it
	for _, t := range append(deleted, kept...) {
		known[t] = true
	}
	sort.Strings(tables)
	for _, tb := range tables {
		if !known[tb] {
			t.Errorf("%s has a user_id column but pkg/deletion neither erases nor keeps it", tb)
		}
	}
}
