package tests

import "testing"

// A deleted account's membership rows stay behind (memberships are
// soft-deleted on their own, if at all). IsMember must not count them: the
// realtime hub and every org check would otherwise let a deleted person's
// still-valid token into the workspace.
func TestOrg_IsMember_RefusesADeletedAccount(t *testing.T) {
	e := newOrgEnv(t)
	ws := newWS()
	id := e.seat(t, ws, "Dee Leted", "member")
	if ok, err := e.svc.IsMember(e.ctx, ws, id); err != nil || !ok {
		t.Fatalf("before deletion IsMember = %v, %v; want true", ok, err)
	}
	if err := e.db.Exec(`UPDATE "IdentityUsers" SET deleted_at = now() WHERE id = ?`, id).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := e.svc.IsMember(e.ctx, ws, id); err != nil || ok {
		t.Fatalf("after deletion IsMember = %v, %v; want false", ok, err)
	}
}
