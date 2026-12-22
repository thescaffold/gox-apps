package tests

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/secret"
)

// IDENTITY_PASSWORD_STRICT: 10 to 72 characters and not a breached password, on every path
// that sets one (sign-up, the reset flow, the signed-in change); a password already set, even
// one on the list, still signs in.

const strictGood = "plum horse sideways 42"

func TestStrictPassword_SignUp(t *testing.T) {
	t.Setenv(secret.StrictEnv, "true")
	r := newRig(t)
	for s, code := range map[string]string{
		"ninechars":             secret.CodeLength,
		strings.Repeat("x", 73): secret.CodeLength,
		"1234567890":            secret.CodeBreached,
		"Qwertyuiop":            secret.CodeBreached,
	} {
		id := uuid.NewString()
		token := r.ctl.SeedRegistrationForTest(id, "strict-"+id[:8]+"@example.test", r.client)
		if out := decode(t, r.ctl.Secret(&auth.SecretDto{Token: token, Secret: s, ConfirmSecret: s, FirstName: "A", LastName: "B"})); out.code != 400 || out.body["code"] != code {
			t.Fatalf("sign-up with %q: %d %v, want 400 %s", s, out.code, out.body, code)
		}
	}
	id := uuid.NewString()
	token := r.ctl.SeedRegistrationForTest(id, "strict-"+id[:8]+"@example.test", r.client)
	if out := decode(t, r.ctl.Secret(&auth.SecretDto{Token: token, Secret: strictGood, ConfirmSecret: strictGood, FirstName: "A", LastName: "B"})); out.code != 200 {
		t.Fatalf("sign-up with a good password: %d %v", out.code, out.body)
	}
}

func TestStrictPassword_ResetAndChange(t *testing.T) {
	t.Setenv(secret.StrictEnv, "true")
	r := newMfaRig(t)
	ada, ws := r.person("ada")
	email := *ada.Ref

	// the password set before the rule (on the list as "correcthorsebatterystaple" only) still signs in
	if out := decode(t, r.ctl.Login(&auth.LoginDto{Ref: email, Secret: testPassword, ClientId: r.client})); out.code != 200 {
		t.Fatalf("sign-in with the existing password: %d %v", out.code, out.body)
	}
	if out := decode(t, r.ctl.ResetSecretUpdate(&auth.ResetSecretUpdateDto{Token: r.ctl.SeedResetForTest(ada.Id, email), NewSecret: "password123", ConfirmNewSecret: "password123"})); out.code != 400 || out.body["code"] != secret.CodeBreached {
		t.Fatalf("reset to a breached password: %d %v", out.code, out.body)
	}
	if out := decode(t, r.ctl.ChangeSecret(&auth.ChangeSecretDto{Ctx: ctxOf(ada, ws), Current: testPassword, Secret: "correcthorsebatterystaple"})); out.code != 400 || out.body["code"] != secret.CodeBreached {
		t.Fatalf("change to a breached password: %d %v", out.code, out.body)
	}
	if out := decode(t, r.ctl.ChangeSecret(&auth.ChangeSecretDto{Ctx: ctxOf(ada, ws), Current: testPassword, Secret: "short-pw"})); out.code != 400 || out.body["code"] != secret.CodeLength {
		t.Fatalf("change to 8 characters: %d %v", out.code, out.body)
	}
	if out := decode(t, r.ctl.ChangeSecret(&auth.ChangeSecretDto{Ctx: ctxOf(ada, ws), Current: testPassword, Secret: strictGood})); out.code != 200 {
		t.Fatalf("change to a good password: %d %v", out.code, out.body)
	}
}
