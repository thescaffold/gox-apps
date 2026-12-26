package tests

import (
	"testing"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/legal"
)

func currentPersonDocs() map[string]string {
	out := map[string]string{}
	for _, id := range legal.For(legal.SubjectUser) {
		out[id] = legal.Current(id)
	}
	return out
}

// signUp finishes a password sign-up with the legal versions given.
func (r *rig) signUp(versions map[string]string) (reply, string) {
	r.t.Helper()
	id := uuid.NewString()
	email := "legal-" + id[:8] + "@example.test"
	token := r.ctl.SeedRegistrationForTest(id, email, r.client)
	return decode(r.t, r.ctl.Secret(&auth.SecretDto{Token: token, Secret: testPassword, ConfirmSecret: testPassword, Legal: versions})), email
}

func userIDOf(t *testing.T, rep reply) string {
	t.Helper()
	u, _ := rep.data()["user"].(map[string]any)
	id, _ := u["id"].(string)
	if id == "" {
		t.Fatalf("no user in %v", rep.body)
	}
	return id
}

func (r *rig) due(userID string) []any {
	r.t.Helper()
	rep := decode(r.t, r.ctl.LegalStatus(&auth.LegalDto{Ctx: signedIn(userID, "")}))
	if rep.code != 200 {
		r.t.Fatalf("legal/status: HTTP %d %v", rep.code, rep.body)
	}
	d, _ := rep.data()["due"].([]any)
	return d
}

func TestLegal_ListsTheDocumentsInForce(t *testing.T) {
	r := newRig(t)
	rep := decode(t, r.ctl.LegalDocuments(&auth.LegalDto{}))
	if rep.code != 200 || len(rep.list()) != 4 {
		t.Fatalf("GET legal: HTTP %d %v", rep.code, rep.body)
	}
}

func TestLegal_SignUpRecordsWhatTheFormShowed(t *testing.T) {
	r := newRig(t)
	rep, _ := r.signUp(currentPersonDocs())
	if rep.code != 200 {
		t.Fatalf("sign-up: HTTP %d %v", rep.code, rep.body)
	}
	if d := r.due(userIDOf(t, rep)); len(d) != 0 {
		t.Fatalf("after accepting at sign-up, due = %v", d)
	}
}

func TestLegal_RequiredRefusesASignUpWithoutTheCurrentVersions(t *testing.T) {
	t.Setenv(legal.RequiredEnv, "true")
	r := newRig(t)
	if rep, _ := r.signUp(nil); rep.code != 400 || codeOf(rep) != "terms_required" {
		t.Fatalf("no acceptance: HTTP %d code %q, want 400 terms_required", rep.code, codeOf(rep))
	}
	stale := currentPersonDocs()
	stale[legal.Terms] = "0"
	if rep, _ := r.signUp(stale); rep.code != 400 || codeOf(rep) != "terms_required" {
		t.Fatalf("an old version: HTTP %d code %q, want 400 terms_required", rep.code, codeOf(rep))
	}
	if rep, _ := r.signUp(currentPersonDocs()); rep.code != 200 {
		t.Fatalf("current versions: HTTP %d %v", rep.code, rep.body)
	}
}

func TestLegal_RequiredAppliesToAPasswordlessSignUpOnly(t *testing.T) {
	t.Setenv(legal.RequiredEnv, "true")
	r := plRig(t)
	addr := uniq("legal")
	if rep := r.otpVerify(addr, "424242"); rep.code != 400 || codeOf(rep) != "terms_required" {
		t.Fatalf("new account without acceptance: HTTP %d code %q", rep.code, codeOf(rep))
	}
	rep := decode(t, r.ctl.OtpVerify(&auth.OtpVerifyDto{Ref: addr, Code: "424242", ClientId: r.client, Legal: currentPersonDocs()}))
	if rep.code != 200 {
		t.Fatalf("new account with acceptance: HTTP %d %v", rep.code, rep.body)
	}
	if d := r.due(userIDOf(t, rep)); len(d) != 0 {
		t.Fatalf("due = %v", d)
	}
	// signing in again needs nothing
	if rep := r.otpVerify(addr, "424242"); rep.code != 200 {
		t.Fatalf("existing account: HTTP %d %v", rep.code, rep.body)
	}
}

func TestLegal_StatusTellsAFirstAcceptanceFromANewVersion(t *testing.T) {
	r := newRig(t)
	first := func(uid string) any {
		return decode(t, r.ctl.LegalStatus(&auth.LegalDto{Ctx: signedIn(uid, "")})).data()["first"]
	}
	rep, _ := r.signUp(nil)
	uid := userIDOf(t, rep)
	if first(uid) != true {
		t.Fatalf("nothing accepted yet: first = %v", first(uid))
	}
	if rep := decode(t, r.ctl.AcceptLegal(&auth.AcceptLegalDto{Ctx: signedIn(uid, ""), Documents: currentPersonDocs()})); rep.code != 200 {
		t.Fatalf("accept: HTTP %d %v", rep.code, rep.body)
	}
	t.Setenv("IDENTITY_LEGAL_TERMS_VERSION", "2099-01-01")
	t.Setenv("IDENTITY_LEGAL_TERMS_MATERIAL", "2099-01-01")
	if len(r.due(uid)) != 1 || first(uid) != false {
		t.Fatalf("a new version: due %v, first = %v", r.due(uid), first(uid))
	}
}

func TestLegal_AMaterialNewVersionIsDueAgainAndAccepted(t *testing.T) {
	r := newRig(t)
	rep, _ := r.signUp(currentPersonDocs())
	uid := userIDOf(t, rep)
	t.Setenv("IDENTITY_LEGAL_TERMS_VERSION", "2099-01-01")
	t.Setenv("IDENTITY_LEGAL_TERMS_MATERIAL", "2099-01-01")
	d := r.due(uid)
	if len(d) != 1 || d[0].(map[string]any)["id"] != legal.Terms {
		t.Fatalf("due after a material terms version = %v", d)
	}
	accept := func(docs map[string]string) reply {
		return decode(t, r.ctl.AcceptLegal(&auth.AcceptLegalDto{Ctx: signedIn(uid, ""), Documents: docs}))
	}
	if rep := accept(map[string]string{legal.Terms: "2026-01-01"}); rep.code != 409 || codeOf(rep) != "terms_changed" {
		t.Fatalf("accepting a stale version: HTTP %d code %q", rep.code, codeOf(rep))
	}
	if rep := accept(map[string]string{legal.DPA: legal.Current(legal.DPA)}); rep.code != 400 {
		t.Fatalf("a person accepting a workspace document: HTTP %d", rep.code)
	}
	if rep := accept(map[string]string{legal.Terms: "2099-01-01"}); rep.code != 200 {
		t.Fatalf("accept: HTTP %d %v", rep.code, rep.body)
	}
	if d := r.due(uid); len(d) != 0 {
		t.Fatalf("due after accepting = %v", d)
	}
}
