package tests

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"testing"

	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	identitypkg "github.com/thescaffold/gox-apps/libs/identity/pkg"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/invitation"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/mfa"
	"gorm.io/gorm"
)

// A workspace that requires a second factor (pkg/mfa's policy) under the host's rules
// (entry.Rules.SecondFactor): however someone signs in, it opens only once they have passed one.

func policyRig(t *testing.T) (*mfaRig, *ssoWorld) {
	t.Helper()
	m := newMfaRig(t)
	w := entryRig(t)
	rules := *entry.Current()
	rules.SecondFactor = true
	entry.Use(&rules)
	w.r.ctl.MfaForTest().Now = m.clk.now
	m.rig = w.r
	t.Cleanup(func() { w.r.db.Exec(`DELETE FROM "IdentityMfaPolicies" WHERE "workspace_id" = ?`, w.ws) })
	return m, w
}

func (w *ssoWorld) adminUser() *user.User {
	w.r.t.Helper()
	var u user.User
	if err := w.r.db.Where(`"id" = ?`, w.admin).First(&u).Error; err != nil {
		w.r.t.Fatal(err)
	}
	return &u
}

func (w *ssoWorld) setPolicy(by *user.User, require bool, scope string) reply {
	return decode(w.r.t, w.r.ctl.MfaSetPolicy(&auth.MfaPolicyDto{Ctx: ctxOf(by, w.ws), Require: require, Scope: scope}))
}

func TestEntryMfa_AdminsNeedASecondFactorAndMayAlwaysSetOneUp(t *testing.T) {
	r, w := policyRig(t)
	owner := w.adminUser()
	var recorded []mfa.PolicyChange
	mfa.SetPolicyObserver(func(_ context.Context, _ *gorm.DB, c mfa.PolicyChange) error {
		recorded = append(recorded, c)
		return nil
	})
	t.Cleanup(func() { mfa.SetPolicyObserver(nil) })

	// The only owner cannot shut themselves out: they need a factor of their own first.
	if rep := w.setPolicy(owner, true, "admins"); rep.code != 409 {
		t.Fatalf("required by someone with none: %d %v", rep.code, rep.body)
	}
	ownerSecret, _ := r.enroll(owner, w.ws)
	if rep := w.setPolicy(owner, true, "owners"); rep.code != 400 {
		t.Fatalf("an unknown scope: %d", rep.code)
	}
	member, _ := w.worker("mina")
	admin, own := w.worker("ade")
	w.r.db.Exec(`UPDATE "IdentityUserClientWorkspaces" SET "status" = 'admin' WHERE "user_id" = ? AND "workspace_id" = ?`, admin.Id, w.ws)
	set := w.setPolicy(owner, true, "admins")
	if set.code != 200 || set.data()["scope"] != "admins" {
		t.Fatalf("set: %d %v", set.code, set.body)
	}
	if missing, _ := set.data()["missing"].([]any); len(missing) != 1 || missing[0].(map[string]any)["userId"] != admin.Id {
		t.Fatalf("missing = %v", missing)
	}
	if len(recorded) != 1 || recorded[0].Scope != "admins" || !recorded[0].Require || recorded[0].ActorID != owner.Id {
		t.Fatalf("recorded %v", recorded)
	}

	// A member is not asked.
	if got := opens(w.r.login(member, "")); !contains(got, w.ws) {
		t.Fatalf("a member opens %v", got)
	}

	// An admin with no factor is signed in, told why this workspace stays shut, and sets one up.
	in := w.r.login(admin, "")
	if got := opens(in); contains(got, w.ws) || !contains(got, own) {
		t.Fatalf("an admin with no factor opens %v", got)
	}
	if why := gates(in)[w.ws]; why != entry.ReasonSetup {
		t.Fatalf("gated because %q", why)
	}
	ctx := ctxFrom(t, in.data()["accessToken"])
	if sw := decode(t, w.r.ctl.SwitchWorkspace(&auth.SwitchWorkspaceDto{Ctx: ctx, WorkspaceId: w.ws})); sw.code != 403 || sw.body["code"] != entry.ReasonSetup {
		t.Fatalf("switch: %d %v", sw.code, sw.body)
	}
	start := decode(t, w.r.ctl.MfaTotpStart(&auth.MfaProofDto{Ctx: ctx}))
	secret, _ := start.data()["secret"].(string)
	if rep := decode(t, w.r.ctl.MfaTotpConfirm(&auth.MfaTotpConfirmDto{Ctx: ctx, FactorId: start.data()["factorId"].(string), Code: r.code(secret)})); rep.code != 200 {
		t.Fatalf("confirm: %d %v", rep.code, rep.body)
	}
	sw := decode(t, w.r.ctl.SwitchWorkspace(&auth.SwitchWorkspaceDto{Ctx: ctx, WorkspaceId: w.ws}))
	if sw.code != 200 {
		t.Fatalf("after setting one up: %d %v", sw.code, sw.body)
	}
	if amr, _ := tokenClaims(t, sw.data()["accessToken"])["amr"].([]any); len(amr) == 0 {
		t.Fatalf("the session has no second step: %v", tokenClaims(t, sw.data()["accessToken"]))
	}

	// They cannot drop their last factor while it is required, and a member may.
	fid := start.data()["factorId"].(string)
	prove := func(u *user.User, secret string) (string, string) {
		r.clk.step()
		ch := decode(t, w.r.ctl.MfaStepUp(&auth.MfaDto{Ctx: ctxOf(u, w.ws)}))
		return ch.data()["challenge"].(string), r.code(secret)
	}
	ch, code := prove(admin, secret)
	if rep := decode(t, w.r.ctl.MfaRemove(&auth.MfaProofDto{Ctx: ctx, Id: fid, Challenge: ch, Code: code})); rep.code != 409 {
		t.Fatalf("an admin's last factor: %d", rep.code)
	}
	memberSecret, _ := r.enroll(member, w.ws)
	var memberFactor string
	w.r.db.Raw(`SELECT "id" FROM "IdentityMfaFactors" WHERE "user_id" = ?`, member.Id).Scan(&memberFactor)
	ch, code = prove(member, memberSecret)
	if rep := decode(t, w.r.ctl.MfaRemove(&auth.MfaProofDto{Ctx: ctxOf(member, w.ws), Id: memberFactor, Challenge: ch, Code: code})); rep.code != 200 {
		t.Fatalf("a member's last factor: %d %v", rep.code, rep.body)
	}

	// Signing in again asks for it, and then opens the workspace.
	r.clk.step()
	again := decode(t, w.r.ctl.MfaVerify(&auth.MfaVerifyDto{Site: siteFor(w.ws), Challenge: challengeOf(t, w.r.login(owner, "")), Code: r.code(ownerSecret)}))
	if got := opens(again); again.code != 200 || !contains(got, w.ws) {
		t.Fatalf("the owner opens %v (%d)", got, again.code)
	}

	// Turned off, nobody is asked.
	if rep := w.setPolicy(owner, false, "admins"); rep.code != 200 || rep.data()["require"] != false {
		t.Fatalf("off: %d", rep.code)
	}
}

func TestEntryMfa_NoWayInSkipsIt(t *testing.T) {
	t.Setenv("IDENTITY_SELF_SERVICE_WORKSPACES", "false")
	r, w := policyRig(t)
	owner := w.adminUser()
	r.enroll(owner, w.ws)
	if rep := w.setPolicy(owner, true, ""); rep.code != 200 || rep.data()["scope"] != "all" {
		t.Fatalf("set: %d %v", rep.code, rep.body)
	}
	w.connect(false)

	// Single sign-on, for someone who belongs nowhere else: signed in, not let in, and able to
	// set a factor up from that session, since they may have no other way to sign in.
	email := "solo@" + w.domain
	w.dir.invited[w.ws+"|"+email] = true
	site := siteFor(w.ws)
	in := w.exchange(site, codeAt(t, w.begin(site, "", challengeFor(testVerifier), map[string]any{"email": email}), site), testVerifier, "")
	if in.code != 200 {
		t.Fatalf("sso: %d %v", in.code, in.body)
	}
	u, _ := in.data()["user"].(map[string]any)
	var solo user.User
	w.r.db.Where(`"id" = ?`, u["id"]).First(&solo)
	w.r.join(&solo, w.ws, "member")
	ctx := ctxFrom(t, in.data()["accessToken"])
	for i, want := range []int{403, 200} {
		if sw := decode(t, w.r.ctl.SwitchWorkspace(&auth.SwitchWorkspaceDto{Ctx: ctx, WorkspaceId: w.ws})); sw.code != want {
			t.Fatalf("sso session, try %d: %d %v", i, sw.code, sw.body)
		}
		if i == 0 {
			start := decode(t, w.r.ctl.MfaTotpStart(&auth.MfaProofDto{Ctx: ctx}))
			if start.code != 200 {
				t.Fatalf("set up: %d %v", start.code, start.body)
			}
			decode(t, w.r.ctl.MfaTotpConfirm(&auth.MfaTotpConfirmDto{Ctx: ctx, FactorId: start.data()["factorId"].(string), Code: r.code(start.data()["secret"].(string))}))
		}
	}

	// A session from before the person had a factor, or before the rule, does not carry on.
	u2, _ := w.worker("bode")
	before := w.r.login(u2, "")
	r.enroll(u2, w.ws) // on another device
	old := ctxFrom(t, before.data()["accessToken"])
	if sw := decode(t, w.r.ctl.SwitchWorkspace(&auth.SwitchWorkspaceDto{Ctx: old, WorkspaceId: w.ws})); sw.code != 403 || sw.body["code"] != entry.ReasonSecond {
		t.Fatalf("an older session: %d %v", sw.code, sw.body)
	}
	// Nor does a token asked for with no session at all.
	if _, _, err := identitypkg.NewAuthServiceForTest(w.r.db).IssueTokens(u2, w.r.client, w.ws); err == nil {
		t.Fatal("a token without a session")
	} else if ref := (*entry.Refusal)(nil); !errors.As(err, &ref) || ref.Reason != entry.ReasonSecond {
		t.Fatalf("refused with %v", err)
	}

	// Without the rule, the policy is only told, as before.
	rules := *entry.Current()
	rules.SecondFactor = false
	entry.Use(&rules)
	if sw := decode(t, w.r.ctl.SwitchWorkspace(&auth.SwitchWorkspaceDto{Ctx: old, WorkspaceId: w.ws})); sw.code != 200 {
		t.Fatalf("without the rule: %d", sw.code)
	}
}

// Someone new who joins from an invitation is asked for the second factor too: they have joined and
// are signed in, and the answer says what is left to do.
func TestEntryMfa_ANewAdminJoinsAndIsToldToSetOneUp(t *testing.T) {
	t.Setenv("IDENTITY_SELF_SERVICE_WORKSPACES", "false")
	r, w := policyRig(t)
	owner := w.adminUser()
	r.enroll(owner, w.ws)
	if rep := w.setPolicy(owner, true, "admins"); rep.code != 200 {
		t.Fatalf("set: %d %v", rep.code, rep.body)
	}
	invitation.AllowSignUp(true)
	t.Cleanup(func() { invitation.AllowSignUp(false) })
	email := "new-" + uuid.NewString()[:8] + "@outside.test"
	sent, _, err := (&invitation.Service{DB: w.r.db}).Invite(context.Background(), w.ws, w.r.client, owner.Id, []string{email}, "admin")
	if err != nil || len(sent) != 1 {
		t.Fatalf("invite: %v %v", sent, err)
	}
	in := decode(t, w.r.ctl.InvitationRegister(&auth.InvitationRegisterDto{Site: siteFor(w.ws), Token: sent[0].Token, ClientId: w.r.client,
		FirstName: "Ngozi", LastName: "Eze", Secret: testPassword, ConfirmSecret: testPassword}))
	if in.code != 200 || in.data()["workspaceId"] != w.ws {
		t.Fatalf("register: %d %v", in.code, in.body)
	}
	if got := opens(in); len(got) != 0 || gates(in)[w.ws] != entry.ReasonSetup {
		t.Fatalf("opens %v, gated %v", got, gates(in))
	}
	if ws := tokenClaims(t, in.data()["accessToken"])["workspaceId"]; ws != "" && ws != nil {
		t.Fatalf("a token for %v, which is shut", ws)
	}
	ctx := ctxFrom(t, in.data()["accessToken"])
	start := decode(t, w.r.ctl.MfaTotpStart(&auth.MfaProofDto{Ctx: ctx}))
	if start.code != 200 {
		t.Fatalf("set up: %d %v", start.code, start.body)
	}
	decode(t, w.r.ctl.MfaTotpConfirm(&auth.MfaTotpConfirmDto{Ctx: ctx, FactorId: start.data()["factorId"].(string), Code: r.code(start.data()["secret"].(string))}))
	if sw := decode(t, w.r.ctl.SwitchWorkspace(&auth.SwitchWorkspaceDto{Ctx: ctx, WorkspaceId: w.ws})); sw.code != 200 {
		t.Fatalf("after setting one up: %d %v", sw.code, sw.body)
	}
}

// softKey is a security key for one relying party, answering for a page at any origin.
type softKey struct {
	key  *ecdsa.PrivateKey
	id   []byte
	rpID string
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (k *softKey) client(kind, challenge, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": kind, "challenge": challenge, "origin": origin, "crossOrigin": false})
	return b
}

func (k *softKey) data(flags byte, count uint32) []byte {
	h := sha256.Sum256([]byte(k.rpID))
	return binary.BigEndian.AppendUint32(append(h[:], flags), count)
}

func challengeIn(t *testing.T, opts any) string {
	t.Helper()
	b, _ := json.Marshal(opts)
	var o struct {
		PublicKey struct{ Challenge string } `json:"publicKey"`
	}
	if err := json.Unmarshal(b, &o); err != nil || o.PublicKey.Challenge == "" {
		t.Fatalf("options %s", b)
	}
	return o.PublicKey.Challenge
}

func (k *softKey) register(t *testing.T, opts any, origin string) json.RawMessage {
	t.Helper()
	x, y := make([]byte, 32), make([]byte, 32)
	k.key.X.FillBytes(x)
	k.key.Y.FillBytes(y)
	pub, err := webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y})
	if err != nil {
		t.Fatal(err)
	}
	ad := k.data(0x41, 0)
	ad = append(ad, make([]byte, 16)...)
	ad = binary.BigEndian.AppendUint16(ad, uint16(len(k.id)))
	ad = append(append(ad, k.id...), pub...)
	att, err := webauthncbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": ad})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(map[string]any{"id": b64(k.id), "rawId": b64(k.id), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64(k.client("webauthn.create", challengeIn(t, opts), origin)), "attestationObject": b64(att)}})
	return out
}

func (k *softKey) sign(t *testing.T, opts any, origin string, count uint32) json.RawMessage {
	t.Helper()
	cd := k.client("webauthn.get", challengeIn(t, opts), origin)
	ad := k.data(0x01, count)
	h := sha256.Sum256(cd)
	sum := sha256.Sum256(append(append([]byte{}, ad...), h[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, k.key, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(map[string]any{"id": b64(k.id), "rawId": b64(k.id), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64(cd), "authenticatorData": b64(ad), "signature": b64(sig)}})
	return out
}

// A key made at one workspace's address works at another's, and nowhere the host does not allow.
func TestEntryMfa_AKeyWorksAtEveryAllowedAddress(t *testing.T) {
	r, w := policyRig(t)
	keys, err := mfa.NewKeys(mfa.KeysConfig{RPID: "app.test", DisplayName: "Test", Origins: []string{"https://app.test"},
		AllowOrigin: func(o string) bool { return o == "https://acme.app.test" || o == "https://beta.app.test" }})
	if err != nil {
		t.Fatal(err)
	}
	mfa.SetKeys(keys)
	t.Cleanup(func() { mfa.SetKeys(nil) })
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	k := &softKey{key: priv, id: []byte(uuid.NewString()), rpID: "app.test"}
	u, _ := w.worker("zainab")
	ctx := ctxOf(u, w.ws)

	register := func(origin string) reply {
		start := decode(t, w.r.ctl.MfaKeyStart(&auth.MfaProofDto{Ctx: ctx}))
		if start.code != 200 {
			t.Fatalf("start: %d %v", start.code, start.body)
		}
		return decode(t, w.r.ctl.MfaKeyConfirm(&auth.MfaKeyConfirmDto{Ctx: ctx, Token: start.data()["token"].(string), Credential: k.register(t, start.data()["options"], origin)}))
	}
	if rep := register("https://evil.test"); rep.code == 200 {
		t.Fatal("a key was made at an address the host does not serve")
	}
	if rep := register("https://acme.app.test"); rep.code != 200 {
		t.Fatalf("at a workspace's address: %d %v", rep.code, rep.body)
	}
	answer := func(origin string, count uint32) reply {
		ch := challengeOf(t, w.r.login(u, ""))
		opts := decode(t, w.r.ctl.MfaKeyOptions(&auth.MfaChallengeDto{Challenge: ch}))
		return decode(t, w.r.ctl.MfaVerify(&auth.MfaVerifyDto{Challenge: ch, Assertion: k.sign(t, opts.data()["options"], origin, count)}))
	}
	if rep := answer("https://beta.app.test", 1); rep.code != 200 {
		t.Fatalf("at another workspace's: %d %v", rep.code, rep.body)
	}
	if rep := answer("https://app.test", 2); rep.code != 200 {
		t.Fatalf("at the host's own: %d %v", rep.code, rep.body)
	}
	if rep := answer("https://notapp.test", 3); rep.code == 200 {
		t.Fatal("an answer made elsewhere was taken")
	}
	_ = r
}
