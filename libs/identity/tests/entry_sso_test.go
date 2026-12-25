package tests

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/mfa"
	coreauth "github.com/thescaffold/gox-packages/libs/core/auth"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/utils"
)

// Single sign-on where every workspace has its own address (pkg/entry): each connection signs
// people in to its own workspace, at its own address, and proves nothing anywhere else.

const testVerifier = "a-secret-the-page-keeps-0123456789abcdef"

func challengeFor(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func siteFor(ws string) entry.Site {
	return entry.Site{WorkspaceID: ws, Origin: "https://" + ws[:8] + ".app.test"}
}

var apexSite = entry.Site{Origin: "https://app.test"}

func useRules(t *testing.T) {
	t.Helper()
	entry.Use(&entry.Rules{
		Origin:  func(_ context.Context, ws string) string { return siteFor(ws).Origin },
		SSOPath: "/signin/sso",
	})
	t.Cleanup(func() { entry.Use(nil) })
}

func entryRig(t *testing.T) *ssoWorld {
	t.Helper()
	w := ssoRig(t)
	useRules(t)
	return w
}

// worker is someone at the company's domain with their own workspace as well as w's.
func (w *ssoWorld) worker(name string) (u *user.User, other string) {
	w.r.t.Helper()
	u, other = w.r.person(name)
	email := name + "-" + uuid.NewString()[:6] + "@" + w.domain
	if err := w.r.db.Exec(`UPDATE "IdentityUsers" SET "email" = ?, "ref" = ? WHERE "id" = ?`, email, email, u.Id).Error; err != nil {
		w.r.t.Fatal(err)
	}
	u.Email, u.Ref = email, &email
	w.r.join(u, w.ws, "member")
	w.dir.invited[w.ws+"|"+email] = true
	return u, other
}

// begin starts at site and answers the callback's Location.
func (w *ssoWorld) begin(site entry.Site, email, challenge string, claims map[string]any) string {
	w.r.t.Helper()
	w.idp.setClaims(claims)
	start := decode(w.r.t, w.r.ctl.SsoStart(&auth.SsoStartDto{Site: site, Email: email, ClientId: w.r.client, Challenge: challenge}))
	if start.code != 200 {
		w.r.t.Fatalf("start: %d %v", start.code, start.body)
	}
	u, _ := url.Parse(start.data()["url"].(string))
	return w.r.ctl.SsoCallback(&auth.SsoCallbackDto{Code: "code:" + u.Query().Get("nonce"), State: u.Query().Get("state")}).Headers()["Location"]
}

func codeAt(t *testing.T, loc string, site entry.Site) string {
	t.Helper()
	code, ok := strings.CutPrefix(loc, site.Origin+"/signin/sso?code=")
	if !ok {
		t.Fatalf("callback went to %q, want %s", loc, site.Origin)
	}
	return code
}

func (w *ssoWorld) exchange(site entry.Site, code, verifier, cookie string) reply {
	w.r.t.Helper()
	return decode(w.r.t, w.r.ctl.SsoExchange(&auth.SsoExchangeDto{Site: site, Code: code, Verifier: verifier, Cookie: cookie}))
}

func (w *ssoWorld) ssoSession(u *user.User) reply {
	w.r.t.Helper()
	site := siteFor(w.ws)
	loc := w.begin(site, "", challengeFor(testVerifier), map[string]any{"email": u.Email})
	return w.exchange(site, codeAt(w.r.t, loc, site), testVerifier, "")
}

func tokenClaims(t *testing.T, token any) map[string]any {
	t.Helper()
	s, _ := token.(string)
	c, err := coreauth.Verify(s, "changeme")
	if err != nil {
		t.Fatalf("token %q: %v", s, err)
	}
	return c
}

// ctxFrom is what a route sees of a token.
func ctxFrom(t *testing.T, token any) ntxctx.NTXContext {
	t.Helper()
	c := tokenClaims(t, token)
	str := func(k string) string { s, _ := c[k].(string); return s }
	return ntxctx.NTXContext{UserID: str("sub"), ClientID: str("clientId"), WorkspaceID: str("workspaceId"),
		User: utils.KeyValue{"sid": str("sid"), "bound": str("bound")}}
}

func opens(rep reply) []string {
	out := []string{}
	ws, _ := rep.data()["workspaces"].([]any)
	for _, w := range ws {
		out = append(out, w.(map[string]any)["workspaceId"].(string))
	}
	return out
}

func gates(rep reply) map[string]string {
	out := map[string]string{}
	ws, _ := rep.data()["gated"].([]any)
	for _, w := range ws {
		m := w.(map[string]any)
		out[m["workspaceId"].(string)] = m["reason"].(string)
	}
	return out
}

func TestEntry_SSOOpensItsOwnWorkspaceAndNoOther(t *testing.T) {
	w := entryRig(t)
	w.connect(false)
	u, other := w.worker("wale")

	in := w.ssoSession(u)
	if in.code != 200 {
		t.Fatalf("exchange: %d %v", in.code, in.body)
	}
	if c := tokenClaims(t, in.data()["accessToken"]); c["workspaceId"] != w.ws || c["bound"] != w.ws || c["sub"] != u.Id {
		t.Fatalf("claims = %v", c)
	}
	if got := opens(in); len(got) != 1 || got[0] != w.ws {
		t.Fatalf("the session opens %v, want only %s", got, w.ws)
	}
	if _, told := gates(in)[other]; told {
		t.Fatal("a workspace's session is not told about the person's others")
	}
	ctx := ctxFrom(t, in.data()["accessToken"])

	// Not by switching, nor by re-minting from the device, nor in the person's own list.
	sw := decode(t, w.r.ctl.SwitchWorkspace(&auth.SwitchWorkspaceDto{Ctx: ctx, WorkspaceId: other}))
	if sw.code != 403 || sw.body["code"] != entry.ReasonBound {
		t.Fatalf("switch to another workspace: %d %v", sw.code, sw.body)
	}
	cookie := auth.DeviceCookie + "=" + deviceFrom(t, in)
	list := decode(t, w.r.ctl.Sessions(&auth.SessionsDto{Cookie: cookie})).list()
	mine := list[0].(map[string]any)["user"].(map[string]any)["workspaces"].([]any)
	if len(mine) != 1 || mine[0].(map[string]any)["workspaceId"] != w.ws {
		t.Fatalf("sessions hand out %v", mine)
	}
	if ws := decode(t, w.r.ctl.MyWorkspaces(&auth.MyWorkspacesDto{Ctx: ctx})).list(); len(ws) != 1 || ws[0].(map[string]any)["origin"] != siteFor(w.ws).Origin {
		t.Fatalf("my workspaces = %v", ws)
	}
	name := "Taken"
	if rep := decode(t, w.r.ctl.UpdateMyWorkspace(&auth.UpdateMyWorkspaceDto{Ctx: ctx, Id: other, Name: &name})); rep.code != 403 {
		t.Fatalf("renaming another workspace: %d", rep.code)
	}
	// Nor may the workspace's provider choose the account's second factor.
	if rep := decode(t, w.r.ctl.MfaTotpStart(&auth.MfaProofDto{Ctx: ctx})); rep.code != 403 || rep.body["code"] != "own_sign_in_required" {
		t.Fatalf("enrolling from the provider's session: %d %v", rep.code, rep.body)
	}
	// Signing out ends this session and leaves the others.
	own := w.r.login(u, "")
	if rep := decode(t, w.r.ctl.Logout(&auth.LogoutDto{Ctx: ctx})); rep.code != 200 {
		t.Fatalf("logout: %d", rep.code)
	}
	if n := len(decode(t, w.r.ctl.Sessions(&auth.SessionsDto{Cookie: cookie})).list()); n != 0 {
		t.Fatalf("still signed in: %d", n)
	}
	if n := len(decode(t, w.r.ctl.Sessions(&auth.SessionsDto{Cookie: auth.DeviceCookie + "=" + deviceFrom(t, own)})).list()); n != 1 {
		t.Fatal("another session was ended")
	}
}

func TestEntry_SSOFinishesOnlyInTheBrowserAndAtTheAddressItStarted(t *testing.T) {
	w := entryRig(t)
	w.connect(false)
	u, other := w.worker("bisi")
	site := siteFor(w.ws)
	start := func() string {
		return codeAt(t, w.begin(site, u.Email, challengeFor(testVerifier), map[string]any{"email": u.Email}), site)
	}
	if rep := w.exchange(site, start(), "", ""); rep.code != 401 || rep.body["code"] != "sso_other_browser" {
		t.Fatalf("no verifier: %d %v", rep.code, rep.body)
	}
	if rep := w.exchange(site, start(), "someone-elses-secret", ""); rep.code != 401 {
		t.Fatalf("another browser's verifier: %d", rep.code)
	}
	for _, elsewhere := range []entry.Site{apexSite, siteFor(other), {WorkspaceID: w.ws, Origin: "https://evil.test"}} {
		if rep := w.exchange(elsewhere, start(), testVerifier, ""); rep.code != 401 {
			t.Fatalf("exchanged at %s: %d", elsewhere.Origin, rep.code)
		}
	}
	code := start()
	if rep := w.exchange(site, code, testVerifier, ""); rep.code != 200 {
		t.Fatalf("exchange: %d %v", rep.code, rep.body)
	}
	if rep := w.exchange(site, code, testVerifier, ""); rep.code != 401 {
		t.Fatalf("a code used twice: %d", rep.code)
	}
	// Starting needs the challenge, and an address with a connection.
	for name, dto := range map[string]*auth.SsoStartDto{
		"no challenge":        {Site: site, ClientId: w.r.client},
		"a short challenge":   {Site: site, ClientId: w.r.client, Challenge: "abc"},
		"the host's address":  {Site: apexSite, ClientId: w.r.client, Email: u.Email, Challenge: challengeFor("x")},
		"another workspace's": {Site: siteFor(other), ClientId: w.r.client, Email: u.Email, Challenge: challengeFor("x")},
		"another domain":      {Site: site, ClientId: w.r.client, Email: "a@elsewhere.test", Challenge: challengeFor("x")},
	} {
		if rep := decode(t, w.r.ctl.SsoStart(dto)); rep.code != 400 && rep.code != 404 {
			t.Errorf("%s: %d", name, rep.code)
		}
	}
	// An answer from another provider is not this one's.
	s := decode(t, w.r.ctl.SsoStart(&auth.SsoStartDto{Site: site, ClientId: w.r.client, Challenge: challengeFor(testVerifier)}))
	q, _ := url.Parse(s.data()["url"].(string))
	loc := w.r.ctl.SsoCallback(&auth.SsoCallbackDto{Code: "code:" + q.Query().Get("nonce"), State: q.Query().Get("state"), Iss: "https://other-idp.test"}).Headers()["Location"]
	if loc != site.Origin+"/signin/sso?error=invalid_request" {
		t.Fatalf("mixed-up provider: %s", loc)
	}
}

func TestEntry_AProviderSpeaksOnlyForDomainsItsWorkspaceOwns(t *testing.T) {
	w := entryRig(t)
	w.connect(false)
	u, _ := w.worker("ngozi")
	site := siteFor(w.ws)
	try := func(claims map[string]any) string {
		return w.begin(site, "", challengeFor(testVerifier), claims)
	}
	// Somebody else's address, whoever they are to this workspace.
	victim, _ := w.r.person("victim")
	w.r.join(victim, w.ws, "member")
	w.dir.invited[w.ws+"|"+victim.Email] = true
	for want, claims := range map[string]map[string]any{
		"wrong_domain":     {"email": victim.Email},
		"email_unverified": {"email": u.Email, "email_verified": false},
		"not_invited":      {"email": "stranger@" + w.domain},
	} {
		if loc := try(claims); loc != site.Origin+"/signin/sso?error="+want {
			t.Errorf("%s: %s", want, loc)
		}
	}
	// A parent or child of the domain is another domain.
	for _, d := range []string{"sub." + w.domain, w.domain[strings.Index(w.domain, ".")+1:]} {
		if loc := try(map[string]any{"email": "x@" + d}); !strings.Contains(loc, "error=wrong_domain") {
			t.Errorf("%s: %s", d, loc)
		}
	}
	// A domain that lapses stops working at once, and stops nobody else.
	delete(w.dir.domains, w.ws+"|"+w.domain)
	d := decode(t, w.r.ctl.SsoDiscover(&auth.SsoDiscoverDto{Site: site})).data()
	if d["sso"] != false {
		t.Fatalf("a lapsed connection is still offered: %v", d)
	}
	rival, rivalWS := w.r.person("rival")
	w.dir.domains[rivalWS+"|"+w.domain] = true
	put := decode(t, w.r.ctl.SsoPutConnection(&auth.SsoConnectionDto{
		Ctx: ntxctx.NTXContext{UserID: rival.Id, ClientID: w.r.client, WorkspaceID: rivalWS}, Issuer: w.idp.srv.URL, OIDCClientID: "oidc-client", ClientSecret: "s", Domains: []string{w.domain},
	}))
	t.Cleanup(func() { w.r.db.Exec(`DELETE FROM "IdentitySsoConnections" WHERE workspace_id = ?`, rivalWS) })
	if put.code != 200 {
		t.Fatalf("the domain's new owner: %d %v", put.code, put.body)
	}
	at := decode(t, w.r.ctl.SsoDiscover(&auth.SsoDiscoverDto{Site: apexSite, Email: u.Email})).data()
	if at["sso"] != true || at["origin"] != siteFor(rivalWS).Origin {
		t.Fatalf("discovery by email = %v", at)
	}
	// Losing it between the start and the answer is caught at the answer.
	w.dir.domains[w.ws+"|"+w.domain] = true
	w.idp.setClaims(map[string]any{"email": u.Email})
	s := decode(t, w.r.ctl.SsoStart(&auth.SsoStartDto{Site: site, ClientId: w.r.client, Challenge: challengeFor(testVerifier)}))
	delete(w.dir.domains, w.ws+"|"+w.domain)
	q, _ := url.Parse(s.data()["url"].(string))
	if loc := w.r.ctl.SsoCallback(&auth.SsoCallbackDto{Code: "code:" + q.Query().Get("nonce"), State: q.Query().Get("state")}).Headers()["Location"]; loc != site.Origin+"/signin/sso?error=domain_unverified" {
		t.Fatalf("lapsed in between: %s", loc)
	}
}

func TestEntry_RequiredSSOShutsTheWorkspaceNotTheAccount(t *testing.T) {
	w := entryRig(t)
	u, other := w.worker("tunde")
	w.connect(true) // the admin's own address is outside the domain, so they may
	site := siteFor(w.ws)

	at := func(s entry.Site) reply {
		return decode(t, w.r.ctl.Login(&auth.LoginDto{Site: s, Ref: u.Email, Secret: testPassword, ClientId: w.r.client}))
	}
	if rep := at(site); rep.code != 403 || rep.body["code"] != entry.ReasonSSO {
		t.Fatalf("a password at the workspace: %d %v", rep.code, rep.body)
	}
	if rep := decode(t, w.r.ctl.OtpRequest(&auth.OtpRequestDto{Site: site, Ref: u.Email, ClientId: w.r.client})); rep.code != 403 {
		t.Fatalf("a code at the workspace: %d", rep.code)
	}
	// Signed in elsewhere, their own workspace opens and this one does not.
	for _, s := range []entry.Site{apexSite, siteFor(other)} {
		rep := at(s)
		if rep.code != 200 || gates(rep)[w.ws] != entry.ReasonSSO {
			t.Fatalf("at %s: %d gated %v", s.Origin, rep.code, gates(rep))
		}
		if got := opens(rep); len(got) != 1 || got[0] != other {
			t.Fatalf("at %s: opens %v", s.Origin, got)
		}
		if tokenClaims(t, rep.data()["accessToken"])["workspaceId"] != other {
			t.Fatal("the token is for a workspace that is shut")
		}
		sw := decode(t, w.r.ctl.SwitchWorkspace(&auth.SwitchWorkspaceDto{Ctx: ctxFrom(t, rep.data()["accessToken"]), WorkspaceId: w.ws}))
		if sw.code != 403 || sw.body["code"] != entry.ReasonSSO {
			t.Fatalf("switch: %d %v", sw.code, sw.body)
		}
	}
	// A refresh token from before the rule is held to it, and is not spent by being refused.
	before := at(apexSite)
	w.connect(false)
	sw := decode(t, w.r.ctl.SwitchWorkspace(&auth.SwitchWorkspaceDto{Ctx: ctxFrom(t, before.data()["accessToken"]), WorkspaceId: w.ws}))
	w.connect(true)
	refresh := sw.data()["refreshToken"].(string)
	t.Setenv("IDENTITY_REFRESH_ROTATION", "true")
	if rep := decode(t, w.r.ctl.Refresh(&auth.RefreshDto{Token: refresh})); rep.code != 403 || rep.body["code"] != entry.ReasonSSO {
		t.Fatalf("refresh: %d %v", rep.code, rep.body)
	}
	// They cannot leave the rule by changing their address.
	if rep := decode(t, w.r.ctl.EmailChangeStart(&auth.EmailChangeDto{Ctx: ctxFrom(t, before.data()["accessToken"]), Email: "me@elsewhere.test"})); rep.code != 409 {
		t.Fatalf("changing the address: %d %v", rep.code, rep.body)
	}
	// Nor from a session asked for by another app, where they have no organization.
	rogue := decode(t, w.r.ctl.Login(&auth.LoginDto{Site: apexSite, Ref: u.Email, Secret: testPassword, ClientId: "another-app"}))
	if rogue.code != 200 {
		t.Fatalf("a sign-in for another app: %d %v", rogue.code, rogue.body)
	}
	if rep := decode(t, w.r.ctl.EmailChangeStart(&auth.EmailChangeDto{Ctx: ctxFrom(t, rogue.data()["accessToken"]), Email: "me@elsewhere.test"})); rep.code != 409 || rep.body["code"] != "sso_enforced" {
		t.Fatalf("changing the address from another app's session: %d %v", rep.code, rep.body)
	}
	if in := w.ssoSession(u); in.code != 200 || opens(in)[0] != w.ws {
		t.Fatalf("single sign-on: %d", in.code)
	}
	// Someone in the workspace at another domain is not asked for it.
	if rep := decode(t, w.r.ctl.Login(&auth.LoginDto{Site: site, Ref: adminEmail(w), Secret: testPassword, ClientId: w.r.client})); rep.code != 200 || opens(rep)[0] != w.ws {
		t.Fatalf("an outside address: %d", rep.code)
	}
	// A domain that lapses lifts the rule: nobody could meet it.
	delete(w.dir.domains, w.ws+"|"+w.domain)
	if rep := at(site); rep.code != 200 || opens(rep)[0] != w.ws {
		t.Fatalf("after the domain lapsed: %d", rep.code)
	}
}

func adminEmail(w *ssoWorld) (email string) {
	w.r.db.Raw(`SELECT "email" FROM "IdentityUsers" WHERE "id" = ?`, w.admin).Scan(&email)
	return email
}

func TestEntry_RequiringSSOOfYourselfNeedsAWorkingSignIn(t *testing.T) {
	w := entryRig(t)
	u, _ := w.worker("boss")
	w.r.db.Exec(`UPDATE "IdentityUserClientWorkspaces" SET "status" = 'admin' WHERE "user_id" = ? AND "workspace_id" = ?`, u.Id, w.ws)
	put := func(ctx ntxctx.NTXContext, enforce bool) reply {
		return decode(t, w.r.ctl.SsoPutConnection(&auth.SsoConnectionDto{Ctx: ctx, Issuer: w.idp.srv.URL, OIDCClientID: "oidc-client", ClientSecret: "s", Domains: []string{w.domain}, Enforce: enforce}))
	}
	pw := ctxFrom(t, w.r.login(u, "").data()["accessToken"])
	pw.WorkspaceID = w.ws
	if rep := put(pw, true); rep.code != 409 || rep.body["code"] != "sso_try_first" {
		t.Fatalf("requiring it untried: %d %v", rep.code, rep.body)
	}
	if rep := put(pw, false); rep.code != 200 {
		t.Fatalf("saving it: %d %v", rep.code, rep.body)
	}
	if rep := put(ctxFrom(t, w.ssoSession(u).data()["accessToken"]), true); rep.code != 200 || rep.data()["enforce"] != true {
		t.Fatalf("requiring it once tried: %d %v", rep.code, rep.body)
	}
}

// Once it is required, a change to what a sign-in depends on has to be shown to work again: with
// passwords refused, a mistake would shut everyone out, whoever made it included.
func TestEntry_ChangingRequiredSSONeedsAWorkingSignInAgain(t *testing.T) {
	w := entryRig(t)
	u, _ := w.worker("boss")
	w.r.db.Exec(`UPDATE "IdentityUserClientWorkspaces" SET "status" = 'admin' WHERE "user_id" = ? AND "workspace_id" = ?`, u.Id, w.ws)
	put := func(ctx ntxctx.NTXContext, client, secret string, enforce bool) reply {
		return decode(t, w.r.ctl.SsoPutConnection(&auth.SsoConnectionDto{Ctx: ctx, Issuer: w.idp.srv.URL, OIDCClientID: client, ClientSecret: secret, Domains: []string{w.domain}, Enforce: enforce}))
	}
	w.connect(false)
	in := ctxFrom(t, w.ssoSession(u).data()["accessToken"])
	if rep := put(in, "oidc-client", "", true); rep.code != 200 {
		t.Fatalf("requiring it once tried: %d %v", rep.code, rep.body)
	}
	for name, c := range map[string][2]string{"another client": {"typo", ""}, "another secret": {"oidc-client", "typo"}} {
		if rep := put(in, c[0], c[1], true); rep.code != 409 || rep.body["code"] != "sso_try_first" {
			t.Fatalf("%s, still required: %d %v", name, rep.code, rep.body)
		}
	}
	// Nothing was saved, and saving it as it is asks for nothing, from any session.
	if rep := w.ssoSession(u); rep.code != 200 {
		t.Fatalf("after the refusals: %d", rep.code)
	}
	pw := ctxFrom(t, w.r.login(u, "").data()["accessToken"])
	pw.WorkspaceID = w.ws
	for _, secret := range []string{"", "s3cret"} {
		if rep := put(pw, "oidc-client", secret, true); rep.code != 200 {
			t.Fatalf("saved unchanged: %d %v", rep.code, rep.body)
		}
	}
	// Not required, the change is saved; the sign-in made before it does not count for it.
	if rep := put(in, "typo", "", false); rep.code != 200 {
		t.Fatalf("saved without requiring it: %d %v", rep.code, rep.body)
	}
	if rep := put(in, "typo", "", true); rep.code != 409 {
		t.Fatalf("required on the strength of the old settings: %d", rep.code)
	}
	// Back to what worked: a new sign-in shows it, the last one being for the same settings or not.
	put(in, "oidc-client", "", false)
	if rep := put(ctxFrom(t, w.ssoSession(u).data()["accessToken"]), "oidc-client", "", true); rep.code != 200 {
		t.Fatalf("required again: %d %v", rep.code, rep.body)
	}
}

func TestEntry_TheSecondStepKeepsWhatTheSessionIsFor(t *testing.T) {
	r := newMfaRig(t)
	w := ssoRig(t)
	useRules(t)
	w.r.ctl.MfaForTest().Now = r.clk.now
	w.connect(false)
	u, other := w.worker("kemi")
	r.rig = w.r
	secret, _ := r.enroll(u, other)

	ch := challengeOf(t, w.ssoSession(u))
	in := r.verify(ch, auth.MfaVerifyDto{Code: r.code(secret)})
	if in.code != 200 || in.data()["mfaMethod"] != mfa.MethodTOTP {
		t.Fatalf("verify: %d %v", in.code, in.body)
	}
	if got := opens(in); len(got) != 1 || got[0] != w.ws {
		t.Fatalf("after the second step the session opens %v", got)
	}
	if c := tokenClaims(t, in.data()["accessToken"]); c["bound"] != w.ws {
		t.Fatalf("claims = %v", c)
	}
	// The same browser signing in with a password starts over: nothing of the provider's is left.
	r.clk.step()
	cookie := auth.DeviceCookie + "=" + deviceFrom(t, in)
	own := decode(t, w.r.ctl.MfaVerify(&auth.MfaVerifyDto{Challenge: challengeOf(t, w.r.login(u, cookie)), Code: r.code(secret), Cookie: cookie}))
	if got := opens(own); own.code != 200 || len(got) != 2 {
		t.Fatalf("own sign-in opens %v (%d)", got, own.code)
	}
}
