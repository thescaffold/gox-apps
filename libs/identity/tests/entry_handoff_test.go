package tests

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/awesome-goose/goose/types"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/revocation"
	"github.com/thescaffold/gox-packages/libs/core/utils"
)

// Handing a sign-in over to a workspace's own domain (app/auth/handoff.go, entry.Rules.Handoff).

const ownOrigin = "https://learn.school.test"

type handoffWorld struct {
	*ssoWorld
	own  map[string]string // workspace → its own address
	away entry.Site
}

func handoffRig(t *testing.T) *handoffWorld {
	t.Helper()
	w := &handoffWorld{ssoWorld: entryRig(t)}
	w.own = map[string]string{w.ws: ownOrigin}
	w.away = w.awaySite(w.ws, ownOrigin)
	rules := *entry.Current()
	rules.Handoff = func(_ context.Context, ws, origin string) (bool, error) { return w.own[ws] == origin, nil }
	rules.HandoffPath = "/signin/handoff"
	entry.Use(&rules)
	revocation.SetStore(&revocation.Store{DB: w.r.db})
	t.Cleanup(func() { revocation.SetStore(nil) })
	return w
}

func (w *handoffWorld) awaySite(ws, origin string) entry.Site {
	return entry.Site{WorkspaceID: ws, Origin: origin, Home: siteFor(ws).Origin}
}

// memberOf signs a new member of w's workspace in at its address.
func (w *handoffWorld) memberOf(name string) (*user.User, string) {
	w.r.t.Helper()
	u, _ := w.worker(name)
	token, _ := w.signIn(u, siteFor(w.ws)).data()["accessToken"].(string)
	return u, token
}

func (w *handoffWorld) start(site entry.Site, challenge string) (string, reply) {
	w.r.t.Helper()
	rep := decode(w.r.t, w.r.ctl.HandoffStart(&auth.HandoffStartDto{Site: site, ClientId: w.r.client, Challenge: challenge}))
	if rep.code != 200 {
		return "", rep
	}
	to, prefix := rep.data()["url"].(string), siteFor(site.WorkspaceID).Origin+"/signin/handoff?request="
	if !strings.HasPrefix(to, prefix) {
		w.r.t.Fatalf("sent to %q to sign in", to)
	}
	id, _ := url.QueryUnescape(strings.TrimPrefix(to, prefix))
	return id, rep
}

func (w *handoffWorld) approve(token, request string, site entry.Site) (string, reply) {
	w.r.t.Helper()
	rep := decode(w.r.t, w.r.ctl.HandoffApprove(&auth.HandoffApproveDto{Ctx: ctxFrom(w.r.t, token), Site: site, Request: request}))
	if rep.code != 200 {
		return "", rep
	}
	to, prefix := rep.data()["url"].(string), ownOrigin+"/signin/handoff#code="
	if !strings.HasPrefix(to, prefix) || strings.Contains(to, token) {
		w.r.t.Fatalf("handed over to %q", to)
	}
	code, _ := url.QueryUnescape(strings.TrimPrefix(to, prefix))
	return code, rep
}

func (w *handoffWorld) finish(site entry.Site, code, verifier string) reply {
	return decode(w.r.t, w.r.ctl.HandoffExchange(&auth.HandoffExchangeDto{Site: site, Code: code, Verifier: verifier}))
}

// signIn is a password sign-in at site.
func (w *handoffWorld) signIn(u *user.User, site entry.Site) reply {
	w.r.t.Helper()
	rep := decode(w.r.t, w.r.ctl.Login(&auth.LoginDto{Site: site, Ref: *u.Ref, Secret: testPassword, ClientId: w.r.client}))
	if rep.code != 200 {
		w.r.t.Fatalf("sign in: %d %v", rep.code, rep.body)
	}
	return rep
}

func (w *handoffWorld) alive(token any) bool { return !revocation.Check(tokenClaims(w.r.t, token)) }

func TestHandoff_ASignInArrivesAtTheWorkspacesOwnDomain(t *testing.T) {
	w := handoffRig(t)
	u, token := w.memberOf("ada")
	w.r.db.Exec(`UPDATE "IdentityDeviceSessions" SET "amr" = 'otp', "auth_time" = now() WHERE "id" = ?`, sidOf(t, token))

	id, _ := w.start(w.away, challengeFor(testVerifier))
	code, rep := w.approve(token, id, siteFor(w.ws))
	if code == "" {
		t.Fatalf("approve: %d %v", rep.code, rep.body)
	}
	got := w.finish(w.away, code, testVerifier)
	if got.code != 200 {
		t.Fatalf("exchange: %d %v", got.code, got.body)
	}
	c := tokenClaims(t, got.data()["accessToken"])
	if c["sub"] != u.Id || c["workspaceId"] != w.ws || c["bound"] != w.ws || c["sid"] == sidOf(t, token) {
		t.Fatalf("the session: %v", c)
	}
	if amr, _ := c["amr"].([]any); len(amr) != 1 || amr[0] != "otp" {
		t.Fatalf("the second factor passed is not carried: %v", c["amr"])
	}
	if ws := opens(got); len(ws) != 1 || ws[0] != w.ws {
		t.Fatalf("it opens %v", ws)
	}

	// Once: not again, and the request is spent too.
	if rep := w.finish(w.away, code, testVerifier); rep.code != 410 {
		t.Fatalf("a second use: %d %v", rep.code, rep.body)
	}
	if _, rep := w.approve(token, id, siteFor(w.ws)); rep.code != 410 {
		t.Fatalf("a second approval: %d %v", rep.code, rep.body)
	}
}

func TestHandoff_OnlyForTheBrowserAndAddressThatAsked(t *testing.T) {
	w := handoffRig(t)
	_, token := w.memberOf("bola")
	other := newWorkspace(t, w)
	w.own[other] = "https://other.school.test"
	take := func() string {
		id, _ := w.start(w.away, challengeFor(testVerifier))
		code, rep := w.approve(token, id, siteFor(w.ws))
		if code == "" {
			t.Fatalf("approve: %d %v", rep.code, rep.body)
		}
		return code
	}
	for name, c := range map[string]struct {
		site     entry.Site
		verifier string
		code     int
	}{
		"another browser":              {w.away, "somebody-elses-secret-0123456789abcdefghij", 401},
		"another workspace's domain":   {w.awaySite(other, "https://other.school.test"), testVerifier, 410},
		"another domain of this one":   {w.awaySite(w.ws, "https://old.school.test"), testVerifier, 410},
		"the workspace's home address": {siteFor(w.ws), testVerifier, 410},
		"the host's own address":       {apexSite, testVerifier, 410},
	} {
		code := take()
		if rep := w.finish(c.site, code, c.verifier); rep.code != c.code {
			t.Errorf("%s: %d %v, want %d", name, rep.code, rep.body, c.code)
		}
		if name != "the workspace's home address" && name != "the host's own address" {
			if rep := w.finish(w.away, code, testVerifier); rep.code != 410 {
				t.Errorf("%s: the code still worked after: %d", name, rep.code)
			}
		}
	}

	// Late.
	code := take()
	w.r.db.Exec(`UPDATE "IdentityHandoffs" SET "expires_at" = now() - interval '1 second' WHERE "code_hash" IS NOT NULL`)
	if rep := w.finish(w.away, code, testVerifier); rep.code != 410 {
		t.Errorf("a late code: %d", rep.code)
	}
	if rep := w.finish(w.away, "nothing", testVerifier); rep.code != 410 {
		t.Errorf("a made-up code: %d", rep.code)
	}
}

// newWorkspace is another workspace, with w's admin nowhere in it.
func newWorkspace(t *testing.T, w *handoffWorld) string {
	t.Helper()
	_, ws := w.r.person("elsewhere")
	return ws
}

func TestHandoff_ApprovedOnlyByAMemberWhoMayOpenTheWorkspace(t *testing.T) {
	w := handoffRig(t)
	u, token := w.memberOf("chi")
	id, _ := w.start(w.away, challengeFor(testVerifier))

	// Not a member; not the workspace the request is for; not at the address people sign in at.
	stranger, _ := w.r.person("stranger")
	rep := w.signIn(stranger, siteFor(w.ws))
	if _, rep := w.approve(rep.data()["accessToken"].(string), id, siteFor(w.ws)); rep.code != 403 || rep.body["code"] != "not_a_member" {
		t.Fatalf("a stranger: %d %v", rep.code, rep.body)
	}
	other := newWorkspace(t, w)
	w.r.db.Exec(`INSERT INTO "IdentityUserClientWorkspaces" ("id", "user_id", "client_id", "workspace_id", "status") VALUES (?, ?, ?, ?, 'member')`, utils.Reference("T", 20), u.Id, w.r.client, other)
	if _, rep := w.approve(token, id, siteFor(other)); rep.code != 410 {
		t.Fatalf("at another workspace: %d %v", rep.code, rep.body)
	}
	for _, s := range []entry.Site{w.away, apexSite} {
		if _, rep := w.approve(token, id, s); rep.code != 404 {
			t.Fatalf("at %s: %d", s.Origin, rep.code)
		}
	}

	// A workspace that requires single sign-on, or a second factor, is not opened round the back.
	w.connect(true)
	if _, rep := w.approve(token, id, siteFor(w.ws)); rep.code != 403 || rep.body["code"] != entry.ReasonSSO {
		t.Fatalf("under required single sign-on: %d %v", rep.code, rep.body)
	}
	w.connect(false)

	// The domain moved away between the two.
	w.own[w.ws] = "https://new.school.test"
	if _, rep := w.approve(token, id, siteFor(w.ws)); rep.code != 410 {
		t.Fatalf("to a domain that is no longer theirs: %d %v", rep.code, rep.body)
	}
	if _, rep := w.start(w.away, challengeFor(testVerifier)); rep.code != 404 {
		t.Fatalf("from a domain that is no longer theirs: %d", rep.code)
	}
}

func TestHandoff_BothSessionsEndTogether(t *testing.T) {
	w := handoffRig(t)
	arrive := func(name string) (home string, away reply) {
		_, home = w.memberOf(name)
		id, _ := w.start(w.away, challengeFor(testVerifier))
		code, _ := w.approve(home, id, siteFor(w.ws))
		away = w.finish(w.away, code, testVerifier)
		if away.code != 200 {
			t.Fatalf("%s: %d %v", name, away.code, away.body)
		}
		return home, away
	}

	// Signing out at the domain signs out at the address too.
	home, away := arrive("dayo")
	there := away.data()["accessToken"]
	if !w.alive(home) || !w.alive(there) {
		t.Fatal("signed out already")
	}
	if rep := decode(t, w.r.ctl.Logout(&auth.LogoutDto{Ctx: ctxFrom(t, there)})); rep.code != 200 {
		t.Fatalf("sign out: %d %v", rep.code, rep.body)
	}
	if w.alive(home) || w.alive(there) {
		t.Fatalf("after signing out there: home %v, there %v", w.alive(home), w.alive(there))
	}

	// And the other way round, also with the domain's cookie.
	home, away = arrive("efe")
	var device string
	w.r.db.Raw(`SELECT "device_id" FROM "IdentityDeviceSessions" WHERE "id" = ?`, sidOf(t, away.data()["accessToken"].(string))).Scan(&device)
	cookie := auth.DeviceCookie + "=" + device
	sessions := func() int {
		rep := decode(t, w.r.ctl.Sessions(&auth.SessionsDto{Site: w.away, Cookie: cookie}))
		list, _ := rep.body["data"].([]any)
		return len(list)
	}
	if n := sessions(); n != 1 {
		t.Fatalf("%d sessions at the domain", n)
	}
	w.r.db.Exec(`DELETE FROM "IdentityDeviceSessions" WHERE "id" = ?`, sidOf(t, home))
	if w.alive(away.data()["accessToken"]) || sessions() != 0 {
		t.Fatal("the session at the domain outlived the one it came from")
	}

	// Signing the others out from the address keeps that one.
	home, away = arrive("funmi")
	if rep := decode(t, w.r.ctl.AccountSessionsRevokeOthers(&auth.AccountSessionsDto{Ctx: ctxFrom(t, home)})); rep.code != 200 {
		t.Fatalf("revoke others: %d %v", rep.code, rep.body)
	}
	if !w.alive(home) || w.alive(away.data()["accessToken"]) {
		t.Fatal("signing the others out ended the wrong session")
	}

	// Signed out between approval and exchange: nothing to hand over.
	_, token := w.memberOf("gbenga")
	id, _ := w.start(w.away, challengeFor(testVerifier))
	code, _ := w.approve(token, id, siteFor(w.ws))
	w.r.db.Exec(`DELETE FROM "IdentityDeviceSessions" WHERE "id" = ?`, sidOf(t, token))
	if rep := w.finish(w.away, code, testVerifier); rep.code != 410 {
		t.Fatalf("after signing out: %d %v", rep.code, rep.body)
	}
}

func TestHandoff_IsOffUntilTheHostSaysSo(t *testing.T) {
	w := handoffRig(t)
	if _, rep := w.start(siteFor(w.ws), challengeFor(testVerifier)); rep.code != 404 {
		t.Fatalf("at the sign-in address itself: %d", rep.code)
	}
	if _, rep := w.start(w.away, "short"); rep.code != 400 {
		t.Fatalf("without a challenge: %d", rep.code)
	}
	rules := *entry.Current()
	rules.Handoff = nil
	entry.Use(&rules)
	if _, rep := w.start(w.away, challengeFor(testVerifier)); rep.code != 404 {
		t.Fatalf("without the rule: %d", rep.code)
	}
}

// Every route that takes a password or a code, or starts a sign-in, is for the sign-in address.
func TestHandoff_NothingSignsInAwayFromHome(t *testing.T) {
	routes, err := auth.ROUTES.(interface{ Routes() (types.Routes, error) }).Routes()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"login": true, "initiate": true, "verify": true, "secret": true, "secret/initial": true, "otp": true, "otp/verify": true,
		"username/login": true, "username/pin": true, "username/pin/change": true, "sso/start": true, "invitations/register": true, "reset-secret/initiate": true, "reset-secret/verify": true, "reset-secret/update": true}
	for _, r := range routes {
		path := strings.Trim(r.Path, "/")
		home := false
		for _, m := range r.Middlewares {
			_, is := m.(*entry.AtHome)
			home = home || is
		}
		if home != want[path] {
			t.Errorf("%s: at home only is %v", path, home)
		}
		delete(want, path)
	}
	if len(want) > 0 {
		t.Errorf("no such routes: %v", want)
	}
}
