package invite

import (
	"testing"

	"github.com/thescaffold/gox-packages/libs/core/crud"
)

// Deleting an invite deleted the membership matching its UserId, which the
// create morph sets to the inviter: revoking an invite removed the inviter's
// own seat. Revoking an invite must not touch any membership.
func TestInvite_DeleteHasNoMembershipCascade(t *testing.T) {
	cfg := (&InviteController{}).crudConfig()
	for _, key := range []string{crud.AfterDelete, crud.BeforeDelete} {
		if _, ok := cfg.Hooks[key]; ok {
			t.Fatalf("invite has a %s hook; revoking an invite must not remove a membership", key)
		}
	}
	if _, ok := cfg.Morphs[crud.BeforeCreate]; !ok {
		t.Fatal("the create morph that stamps the inviter and workspace is gone")
	}
	if _, ok := cfg.Hooks[crud.BeforeCreate]; !ok {
		t.Fatal("the invite-limit hook is gone")
	}
}
