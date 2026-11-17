package tests

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
)

// D-145: a password is 7 to 128 characters wherever one is set (sign-up, the reset flow, the
// signed-in change), and one longer than bcrypt's 72 bytes signs in with every character counting.

// long is a 128-character password whose last character differs from tail's.
var long = strings.Repeat("p", 127) + "1"

func TestSignUpTakesA128CharacterPassword(t *testing.T) {
	r := newRig(t)
	for _, s := range []string{"short", strings.Repeat("x", 129)} {
		id := uuid.NewString()
		token := r.ctl.SeedRegistrationForTest(id, "len-"+id[:8]+"@example.test", r.client)
		if out := decode(t, r.ctl.Secret(&auth.SecretDto{Token: token, Secret: s, ConfirmSecret: s, FirstName: "A", LastName: "B"})); out.code != 400 || out.body["code"] != "secret_length" {
			t.Fatalf("sign-up with %d characters: %d %v", len(s), out.code, out.body)
		}
	}
	id := uuid.NewString()
	email := "long-" + id[:8] + "@example.test"
	token := r.ctl.SeedRegistrationForTest(id, email, r.client)
	if out := decode(t, r.ctl.Secret(&auth.SecretDto{Token: token, Secret: long, ConfirmSecret: long, FirstName: "Long", LastName: "Password"})); out.code != 200 {
		t.Fatalf("sign-up with 128 characters: %d %v", out.code, out.body)
	}
	if out := decode(t, r.ctl.Login(&auth.LoginDto{Ref: email, Secret: long, ClientId: r.client})); out.code != 200 {
		t.Fatalf("sign-in with the 128-character password: %d %v", out.code, out.body)
	}
	if out := decode(t, r.ctl.Login(&auth.LoginDto{Ref: email, Secret: strings.Repeat("p", 127) + "2", ClientId: r.client})); out.code == 200 {
		t.Fatal("a password differing only in its last character signs in")
	}
}

func TestResetAndChangeTakeA128CharacterPassword(t *testing.T) {
	r := newMfaRig(t)
	ada, ws := r.person("ada")
	email := *ada.Ref

	if out := decode(t, r.ctl.ResetSecretUpdate(&auth.ResetSecretUpdateDto{Token: r.ctl.SeedResetForTest(ada.Id, email), NewSecret: "short", ConfirmNewSecret: "short"})); out.code != 400 || out.body["code"] != "secret_length" {
		t.Fatalf("reset to 5 characters: %d %v", out.code, out.body)
	}
	if out := decode(t, r.ctl.ResetSecretUpdate(&auth.ResetSecretUpdateDto{Token: r.ctl.SeedResetForTest(ada.Id, email), NewSecret: long, ConfirmNewSecret: long})); out.code != 200 {
		t.Fatalf("reset to 128 characters: %d %v", out.code, out.body)
	}
	if out := decode(t, r.ctl.Login(&auth.LoginDto{Ref: email, Secret: long, ClientId: r.client})); out.code != 200 {
		t.Fatalf("sign-in after the reset: %d %v", out.code, out.body)
	}

	// the signed-in change, from the long password to another long one
	next := strings.Repeat("q", 100) + "é"
	if out := decode(t, r.ctl.ChangeSecret(&auth.ChangeSecretDto{Ctx: ctxOf(ada, ws), Current: long, Secret: next})); out.code != 200 {
		t.Fatalf("change to 101 characters: %d %v", out.code, out.body)
	}
	if out := decode(t, r.ctl.Login(&auth.LoginDto{Ref: email, Secret: next, ClientId: r.client})); out.code != 200 {
		t.Fatalf("sign-in after the change: %d %v", out.code, out.body)
	}
	if out := decode(t, r.ctl.Login(&auth.LoginDto{Ref: email, Secret: long, ClientId: r.client})); out.code == 200 {
		t.Fatal("the old password still signs in")
	}
}
