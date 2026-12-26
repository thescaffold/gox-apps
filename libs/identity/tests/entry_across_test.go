package tests

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/mfa"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/rbac"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/revocation"
	"github.com/thescaffold/gox-packages/libs/core/events"
	"github.com/thescaffold/gox-packages/libs/core/utils"
	"gorm.io/gorm"
)

// One sign-in for all of a person's workspaces, each at its own address (entry.Rules.Across).

type acrossWorld struct {
	*handoffWorld
	other string // a second workspace, and a third
	third string
	shut  map[string]bool
}

func acrossRig(t *testing.T) *acrossWorld {
	t.Helper()
	w := &acrossWorld{handoffWorld: handoffRig(t), shut: map[string]bool{}}
	w.other, w.third = newWorkspace(t, w.handoffWorld), newWorkspace(t, w.handoffWorld)
	rules := *entry.Current()
	rules.Across, rules.Own, rules.SecondFactor = true, apexSite.Origin, true
	rules.Handoff = func(_ context.Context, ws, origin string) (bool, error) {
		return !w.shut[ws] && (w.own[ws] == origin || siteFor(ws).Origin == origin), nil
	}
	entry.Use(&rules)
	t.Cleanup(func() { w.r.db.Exec(`DELETE FROM "IdentityMfaPolicies" WHERE "workspace_id" IN ?`, []string{w.ws, w.other, w.third}) })
	return w
}

// both is someone in all three workspaces, signed in at the first.
func (w *acrossWorld) both(name string) (*user.User, string) {
	w.r.t.Helper()
	u, _ := w.worker(name)
	for _, ws := range []string{w.other, w.third} {
		w.belongs(u, ws)
	}
	token, _ := w.signIn(u, siteFor(w.ws)).data()["accessToken"].(string)
	return u, token
}

func (w *acrossWorld) belongs(u *user.User, ws string) {
	w.r.db.Exec(`INSERT INTO "IdentityUserClientWorkspaces" ("id", "user_id", "client_id", "workspace_id", "status") VALUES (?, ?, ?, ?, 'member')`, utils.Reference("T", 20), u.Id, w.r.client, ws)
}

func (w *acrossWorld) ask(to, from string) (request string, rep reply) {
	w.r.t.Helper()
	rep = decode(w.r.t, w.r.ctl.HandoffStart(&auth.HandoffStartDto{Site: siteFor(to), ClientId: w.r.client, Challenge: challengeFor(testVerifier), From: from}))
	if rep.code != 200 {
		return "", rep
	}
	at, _ := url.Parse(rep.data()["url"].(string))
	source := entry.SourceOf(context.Background(), from)
	if !strings.HasPrefix(at.String(), source+"/signin/handoff?request=") || at.Query().Get("to") != to {
		w.r.t.Fatalf("sent to %s", at)
	}
	return at.Query().Get("request"), rep
}

func (w *acrossWorld) allow(token, request, to string, at entry.Site) (code string, rep reply) {
	w.r.t.Helper()
	rep = decode(w.r.t, w.r.ctl.HandoffApprove(&auth.HandoffApproveDto{Ctx: ctxFrom(w.r.t, token), Site: at, Request: request, WorkspaceId: to}))
	if rep.code != 200 {
		return "", rep
	}
	back, prefix := rep.data()["url"].(string), siteFor(to).Origin+"/signin/handoff#code="
	if !strings.HasPrefix(back, prefix) {
		w.r.t.Fatalf("sent back to %s", back)
	}
	code, _ = url.QueryUnescape(strings.TrimPrefix(back, prefix))
	return code, rep
}

// goTo takes the session of token at one address to workspace to; cookie is that browser's there.
func (w *acrossWorld) goTo(token string, at entry.Site, to, cookie string) reply {
	w.r.t.Helper()
	from := at.WorkspaceID
	if from == "" {
		from = entry.FromHost
	}
	id, rep := w.ask(to, from)
	if id == "" {
		w.r.t.Fatalf("start: %d %v", rep.code, rep.body)
	}
	code, rep := w.allow(token, id, to, at)
	if code == "" {
		return rep
	}
	return decode(w.r.t, w.r.ctl.HandoffExchange(&auth.HandoffExchangeDto{Site: siteFor(to), Code: code, Verifier: testVerifier, Cookie: cookie}))
}

func access(r reply) string { s, _ := r.data()["accessToken"].(string); return s }

func (w *acrossWorld) cookieOf(token string) string {
	var device string
	w.r.db.Raw(`SELECT "device_id" FROM "IdentityDeviceSessions" WHERE "id" = ?`, sidOf(w.r.t, token)).Scan(&device)
	return auth.DeviceCookie + "=" + device
}

func TestAcross_OneSignInOpensThePersonsOtherWorkspaces(t *testing.T) {
	w := acrossRig(t)
	u, home := w.both("ada")

	got := w.goTo(home, siteFor(w.ws), w.other, "")
	if got.code != 200 {
		t.Fatalf("to the other: %d %v", got.code, got.body)
	}
	there := access(got)
	c := tokenClaims(t, there)
	if c["sub"] != u.Id || c["workspaceId"] != w.other || c["sid"] == sidOf(t, home) {
		t.Fatalf("the session there: %v", c)
	}
	if b, _ := c["bound"].(string); b != "" {
		t.Fatalf("the person's own sign-in became one workspace's: %v", b)
	}
	if ck := got.headers["Set-Cookie"]; !strings.HasPrefix(ck, auth.DeviceCookie+"=") || strings.Contains(ck, "Domain") {
		t.Fatalf("each address keeps a cookie of its own: %q", ck)
	}

	// On from there, and from the host's own address.
	third := access(w.goTo(there, siteFor(w.other), w.third, ""))
	if third == "" || tokenClaims(t, third)["workspaceId"] != w.third {
		t.Fatal("from the second to the third")
	}
	apex, _ := w.signIn(u, apexSite).data()["accessToken"].(string)
	if rep := w.goTo(apex, apexSite, w.other, w.cookieOf(there)); rep.code != 200 {
		t.Fatalf("from the host's own address: %d %v", rep.code, rep.body)
	}
}

func TestAcross_SigningOutOfAnyEndsThemAll(t *testing.T) {
	w := acrossRig(t)
	open := func(name string) (string, string, string) {
		_, home := w.both(name)
		there := access(w.goTo(home, siteFor(w.ws), w.other, ""))
		third := access(w.goTo(there, siteFor(w.other), w.third, ""))
		if !w.alive(home) || !w.alive(there) || !w.alive(third) {
			t.Fatal("signed out already")
		}
		return home, there, third
	}
	for i, name := range []string{"first", "second", "third"} {
		a, b, c := open(name)
		at := []string{a, b, c}[i]
		if rep := decode(t, w.r.ctl.Logout(&auth.LogoutDto{Device: "yes", Cookie: w.cookieOf(at)})); rep.code != 200 {
			t.Fatalf("%d %v", rep.code, rep.body)
		}
		if w.alive(a) || w.alive(b) || w.alive(c) {
			t.Errorf("signed out at the %s: %v %v %v", name, w.alive(a), w.alive(b), w.alive(c))
		}
	}

	// The list shows one sign-in, whichever address it is read at; ending it ends all of it.
	a, b, c := open("listed")
	for _, tok := range []string{a, c} {
		rep := decode(t, w.r.ctl.AccountSessions(&auth.AccountSessionsDto{Ctx: ctxFrom(t, tok)}))
		list := rep.body["data"].([]any)
		if len(list) != 1 || list[0].(map[string]any)["current"] != true || list[0].(map[string]any)["id"] != sidOf(t, a) {
			t.Fatalf("listed %v", list)
		}
	}
	// Signing the others out from one opened by handover keeps it.
	if rep := decode(t, w.r.ctl.AccountSessionsRevokeOthers(&auth.AccountSessionsDto{Ctx: ctxFrom(t, b)})); rep.code != 200 || !w.alive(b) || w.alive(c) {
		t.Fatalf("others: %d, this %v, other %v", rep.code, w.alive(b), w.alive(c))
	}
	if rep := decode(t, w.r.ctl.AccountSessionRevoke(&auth.AccountSessionDto{Ctx: ctxFrom(t, b), Id: sidOf(t, b)})); rep.code != 200 || rep.data()["current"] != true || w.alive(a) || w.alive(b) {
		t.Fatalf("one of them: %d %v, %v %v", rep.code, rep.body, w.alive(a), w.alive(b))
	}
}

// However the person goes round, a session never outlives the sign-in it belongs to.
func TestAcross_GoingRoundLeavesNoSessionBehind(t *testing.T) {
	w := acrossRig(t)
	u, a := w.both("rounder")
	third := access(w.goTo(a, siteFor(w.ws), w.third, "")) // a sign-in at the first, open at the third too
	b, _ := w.signIn(u, siteFor(w.other)).data()["accessToken"].(string)
	// The second's session replaces the first's, in the same browser.
	a = access(w.goTo(b, siteFor(w.other), w.ws, w.cookieOf(a)))
	// And back to where it began: still the first session, naming none.
	b2 := access(w.goTo(a, siteFor(w.ws), w.other, w.cookieOf(b)))
	if sidOf(t, b2) != sidOf(t, b) || !w.alive(a) || !w.alive(b2) || !w.alive(third) {
		t.Fatalf("%v %v %v", w.alive(a), w.alive(b2), w.alive(third))
	}
	var from string
	w.r.db.Raw(`SELECT "handed_from" FROM "IdentityDeviceSessions" WHERE "id" = ?`, sidOf(t, b)).Scan(&from)
	if from != "" {
		t.Fatalf("the first session names %q", from)
	}
	decode(t, w.r.ctl.Logout(&auth.LogoutDto{Device: "yes", Cookie: w.cookieOf(third)}))
	if w.alive(a) || w.alive(b2) || w.alive(third) {
		t.Fatalf("left behind: %v %v %v", w.alive(a), w.alive(b2), w.alive(third))
	}
}

func TestAcross_WhatStandsInTheWay(t *testing.T) {
	w := acrossRig(t)
	_, home := w.both("bola")
	id, _ := w.ask(w.other, w.ws)

	// The page names the workspace; a request for another is not approved by it.
	if _, rep := w.allow(home, id, w.third, siteFor(w.ws)); rep.code != 410 {
		t.Fatalf("approved for another: %d %v", rep.code, rep.body)
	}
	if rep := decode(t, w.r.ctl.HandoffApprove(&auth.HandoffApproveDto{Ctx: ctxFrom(t, home), Site: siteFor(w.ws), Request: id})); rep.code != 410 {
		t.Fatalf("approved unnamed: %d %v", rep.code, rep.body)
	}

	// Not a member.
	outsider, _ := w.r.person("outsider")
	w.r.join(outsider, w.ws, "member")
	out := access(w.signIn(outsider, siteFor(w.ws)))
	if _, rep := w.allow(out, id, w.other, siteFor(w.ws)); rep.code != 403 || rep.body["code"] != "not_a_member" {
		t.Fatalf("an outsider: %d %v", rep.code, rep.body)
	}

	// A workspace the host has shut (suspended, say): neither asked for nor sent to.
	w.shut[w.other] = true
	if _, rep := w.allow(home, id, w.other, siteFor(w.ws)); rep.code != 410 {
		t.Fatalf("to a shut workspace: %d", rep.code)
	}
	if _, rep := w.ask(w.other, w.ws); rep.code != 404 {
		t.Fatalf("from a shut workspace's address: %d", rep.code)
	}
	w.shut[w.other] = false

	// Not from itself, from nowhere, or to a workspace's own domain round its sign-in address.
	for _, from := range []string{"", w.other, "11111111-1111-1111-1111-111111111111"} {
		rules := entry.Current()
		origin := rules.Origin
		r2 := *rules
		r2.Origin = func(ctx context.Context, ws string) string {
			if ws == from {
				return ""
			}
			return origin(ctx, ws)
		}
		entry.Use(&r2)
		if _, rep := w.ask(w.other, from); rep.code != 404 {
			t.Errorf("from %q: %d", from, rep.code)
		}
		entry.Use(rules)
	}
	away, _ := w.start(w.away, challengeFor(testVerifier))
	if _, rep := w.allow(home, away, w.ws, siteFor(w.other)); rep.code != 410 {
		t.Errorf("a request of its own domain, approved elsewhere: %d", rep.code)
	}

	// The wrong browser, and the wrong address; each spends the code.
	id, _ = w.ask(w.other, w.ws)
	code, _ := w.allow(home, id, w.other, siteFor(w.ws))
	if rep := w.finish(siteFor(w.other), code, "somebody-elses-secret-0123456789abcdefghij"); rep.code != 401 {
		t.Errorf("another browser: %d", rep.code)
	}
	id, _ = w.ask(w.other, w.ws)
	code, _ = w.allow(home, id, w.other, siteFor(w.ws))
	if rep := w.finish(siteFor(w.third), code, testVerifier); rep.code != 410 {
		t.Errorf("another workspace's address: %d", rep.code)
	}
	if rep := w.finish(siteFor(w.other), code, testVerifier); rep.code != 410 {
		t.Errorf("after it was tried: %d", rep.code)
	}

	// Off: nothing of it works.
	rules := *entry.Current()
	id, _ = w.ask(w.other, w.ws)
	code, _ = w.allow(home, id, w.other, siteFor(w.ws))
	rules.Across = false
	entry.Use(&rules)
	if _, rep := w.ask(w.other, w.ws); rep.code != 404 {
		t.Errorf("start, off: %d", rep.code)
	}
	if rep := w.finish(siteFor(w.other), code, testVerifier); rep.code != 410 {
		t.Errorf("exchange, off: %d", rep.code)
	}
}

// The other workspace's own rules are still met, there.
func TestAcross_EachWorkspacesOwnRules(t *testing.T) {
	w := acrossRig(t)
	u, home := w.both("chi")

	// A second step it asks for: the session is made, does not open it, and is told why.
	w.r.db.Exec(`INSERT INTO "IdentityMfaPolicies" ("workspace_id", "require", "scope", "updated_by", "updated_at") VALUES (?, true, 'all', 'test', now())`, w.other)
	got := w.goTo(home, siteFor(w.ws), w.other, "")
	if got.code != 200 || contains(opens(got), w.other) || tokenClaims(t, access(got))["workspaceId"] == w.other {
		t.Fatalf("without the second step: %d %v", got.code, opens(got))
	}
	if g, _ := got.data()["gated"].([]any); len(g) != 1 || g[0].(map[string]any)["reason"] != entry.ReasonSetup {
		t.Fatalf("gated %v", got.data()["gated"])
	}
	// Passed where they are signed in, it counts there.
	w.r.db.Exec(`UPDATE "IdentityDeviceSessions" SET "amr" = 'otp', "auth_time" = now() WHERE "id" = ?`, sidOf(t, home))
	if got := w.goTo(home, siteFor(w.ws), w.other, ""); tokenClaims(t, access(got))["workspaceId"] != w.other {
		t.Fatalf("with it: %d %v", got.code, got.body)
	}

	// Required single sign-on is signed in with, not handed over to.
	w.connect(true)
	id, _ := w.ask(w.ws, w.other)
	there := access(w.signIn(u, siteFor(w.other)))
	if _, rep := w.allow(there, id, w.ws, siteFor(w.other)); rep.code != 403 || rep.body["code"] != entry.ReasonSSO {
		t.Fatalf("to one that requires single sign-on: %d %v", rep.code, rep.body)
	}

	// And a session one workspace's identity provider made goes nowhere else.
	w.r.db.Exec(`UPDATE "IdentityDeviceSessions" SET "bound_workspace_id" = ?, "sso_workspace_id" = ? WHERE "id" = ?`, w.ws, w.ws, sidOf(t, home))
	id, _ = w.ask(w.third, w.ws)
	if _, rep := w.allow(home, id, w.third, siteFor(w.ws)); rep.code != 403 || rep.body["code"] != entry.ReasonBound {
		t.Fatalf("from single sign-on: %d %v", rep.code, rep.body)
	}
}

// linkCode is what the refusal of a workspace with a sign-in of its own carries.
func (w *acrossWorld) linkCode(rep reply, to string) string {
	w.r.t.Helper()
	d, _ := rep.body["details"].(map[string]any)
	at, _ := d["url"].(string)
	code, ok := strings.CutPrefix(at, siteFor(to).Origin+"/signin/handoff#link=")
	if rep.code != 403 || !ok {
		w.r.t.Fatalf("no way to join them: %d %v", rep.code, rep.body)
	}
	code, _ = url.QueryUnescape(code)
	return code
}

func (w *acrossWorld) link(token, code, verifier string, at entry.Site) reply {
	return decode(w.r.t, w.r.ctl.HandoffLink(&auth.HandoffLinkDto{Ctx: ctxFrom(w.r.t, token), Site: at, Code: code, Verifier: verifier}))
}

// Someone sent to a workspace's own single sign-on from their list has one sign-in still.
func TestAcross_AWorkspacesOwnSignInEndsWithTheRest(t *testing.T) {
	w := acrossRig(t)
	w.connect(true)
	arrive := func(name string) (u *user.User, home, there, code string) {
		u, _ = w.worker(name)
		w.belongs(u, w.other)
		w.belongs(u, w.third)
		home = access(w.signIn(u, siteFor(w.other)))
		third := access(w.goTo(home, siteFor(w.other), w.third, ""))
		id, _ := w.ask(w.ws, w.third)
		_, rep := w.allow(third, id, w.ws, siteFor(w.third))
		code = w.linkCode(rep, w.ws)
		if rep := w.finish(siteFor(w.ws), code, testVerifier); rep.code != 410 {
			t.Fatalf("the code opened something: %d %v", rep.code, rep.body)
		}
		return u, home, access(w.ssoSession(u)), code
	}

	_, home, there, code := arrive("ada")
	if rep := w.link(there, code, testVerifier, siteFor(w.ws)); rep.code != 200 {
		t.Fatalf("join: %d %v", rep.code, rep.body)
	}
	if rep := w.link(there, code, testVerifier, siteFor(w.ws)); rep.code != 410 {
		t.Fatalf("twice: %d", rep.code)
	}
	if !w.alive(home) || !w.alive(there) || tokenClaims(t, there)["bound"] != w.ws {
		t.Fatal("joining changed what the session is")
	}
	decode(t, w.r.ctl.Logout(&auth.LogoutDto{Device: "yes", Cookie: w.cookieOf(home)}))
	if w.alive(home) || w.alive(there) {
		t.Fatalf("signed out at the first: %v %v", w.alive(home), w.alive(there))
	}
	// And from there.
	_, home, there, code = arrive("bola")
	w.link(there, code, testVerifier, siteFor(w.ws))
	decode(t, w.r.ctl.Logout(&auth.LogoutDto{Device: "yes", Cookie: w.cookieOf(there)}))
	if w.alive(home) || w.alive(there) {
		t.Fatalf("signed out there: %v %v", w.alive(home), w.alive(there))
	}

	// Only by the person who came, at that address, with that browser's secret, while the first lasts.
	_, home, there, code = arrive("chi")
	_, other, _, _ := arrive("dayo")
	if rep := w.link(other, code, testVerifier, siteFor(w.ws)); rep.code != 410 || !w.alive(home) {
		t.Errorf("someone else: %d", rep.code)
	}
	_, _, there, code = arrive("efe")
	if rep := w.link(there, code, "somebody-elses-secret-0123456789abcdefghij", siteFor(w.ws)); rep.code != 401 {
		t.Errorf("another browser: %d", rep.code)
	}
	_, _, there, code = arrive("funmi")
	if rep := w.link(there, code, testVerifier, siteFor(w.other)); rep.code != 410 {
		t.Errorf("another address: %d", rep.code)
	}
	_, home, there, code = arrive("gbenga")
	decode(t, w.r.ctl.Logout(&auth.LogoutDto{Device: "yes", Cookie: w.cookieOf(home)}))
	if rep := w.link(there, code, testVerifier, siteFor(w.ws)); rep.code != 410 || !w.alive(there) {
		t.Errorf("signed out meanwhile: %d, theirs %v", rep.code, w.alive(there))
	}

	// A shut workspace gives no way in to join.
	u, _ := w.worker("hauwa")
	w.belongs(u, w.other)
	home = access(w.signIn(u, siteFor(w.other)))
	id, _ := w.ask(w.ws, w.other)
	w.shut[w.ws] = true
	if _, rep := w.allow(home, id, w.ws, siteFor(w.other)); rep.code != 403 || strings.Contains(fmt.Sprint(rep.body), "#link=") {
		t.Errorf("a shut one: %d %v", rep.code, rep.body)
	}
}

// Signing in again where a session was opened from another keeps it in that sign-in.
func TestAcross_SigningInAgainStaysInTheSignIn(t *testing.T) {
	w := acrossRig(t)
	u, _ := w.worker("ada")
	w.belongs(u, w.other)
	home := access(w.signIn(u, siteFor(w.other)))
	there := access(w.goTo(home, siteFor(w.other), w.ws, ""))
	w.connect(true) // it asks for its own sign-in from now on
	site := siteFor(w.ws)
	again := func() string {
		loc := w.begin(site, "", challengeFor(testVerifier), map[string]any{"email": u.Email})
		return access(w.exchange(site, codeAt(t, loc, site), testVerifier, w.cookieOf(there)))
	}
	renewed := again()
	if sidOf(t, renewed) != sidOf(t, there) || tokenClaims(t, renewed)["bound"] != w.ws {
		t.Fatal("not this browser's session there")
	}
	decode(t, w.r.ctl.Logout(&auth.LogoutDto{Device: "yes", Cookie: w.cookieOf(home)}))
	if w.alive(renewed) {
		t.Fatal("left signed in")
	}
}

func TestAcross_GoingOnIsNotANewSignIn(t *testing.T) {
	t.Setenv(auth.NewDeviceNoticeEnv, "true")
	w := acrossRig(t)
	bus, heard := events.NewBus(), &created{}
	bus.Subscribe("apps.notification.message.new", heard.add)
	w.r.ctl.SetTrackerForTest(events.NewTrackerService(bus))
	u, home := w.both("ada")
	there := access(w.goTo(home, siteFor(w.ws), w.other, ""))
	w.goTo(there, siteFor(w.other), w.third, "")
	time.Sleep(200 * time.Millisecond)
	if n := noticesFor(heard, u.Email); n != 0 {
		t.Fatalf("%d notices of one sign-in", n)
	}
	w.signIn(u, siteFor(w.other)) // another browser
	time.Sleep(200 * time.Millisecond)
	if n := noticesFor(heard, u.Email); n != 1 {
		t.Fatalf("%d notices of a second sign-in, want 1", n)
	}
}

// Whoever holds a workspace's own domain sees the tokens used there: none administers the platform.
func TestHandoff_NoPlatformRoleInASessionForOneWorkspace(t *testing.T) {
	w := handoffRig(t)
	u, _ := w.worker("root")
	w.r.db.Exec(`INSERT INTO "IdentityRoles" ("id", "name", "client_id", "type", "entity_name", "entity_id") VALUES (?, 'global-admin', ?, 'x', 'user', ?)`, utils.Reference("T", 20), w.r.client, u.Id)
	home := access(w.signIn(u, siteFor(w.ws)))
	roles := func(token string) string { return fmt.Sprint(tokenClaims(t, token)["roles"]) }
	if !strings.Contains(roles(home), "global-admin") {
		t.Fatalf("at their own sign-in: %s", roles(home))
	}
	id, _ := w.start(w.away, challengeFor(testVerifier))
	code, _ := w.approve(home, id, siteFor(w.ws))
	away := w.finish(w.away, code, testVerifier)
	if got := roles(access(away)); strings.Contains(got, "global-admin") || !strings.Contains(got, "member") {
		t.Fatalf("at the workspace's own domain: %s", got)
	}
	refresh, _ := away.data()["refreshToken"].(string)
	if got := roles(refresh); strings.Contains(got, "global-admin") {
		t.Fatalf("its refresh token: %s", got)
	}
	ntx := ctxFrom(t, access(away))
	t.Setenv("ROOT_USER_ID", u.Id)
	if rbac.PlatformAdmin(ntx) || !rbac.PlatformAdmin(ctxFrom(t, home)) {
		t.Fatal("the root account in a session for one workspace")
	}
}

func TestMfaReset_ThePersonSetsUpANewSecondFactorNext(t *testing.T) {
	r, w := policyRig(t)
	revocation.SetStore(&revocation.Store{DB: w.r.db})
	t.Cleanup(func() { revocation.SetStore(nil) })
	owner := w.adminUser()
	secret, _ := r.enroll(owner, w.ws)
	before := access(decode(t, w.r.ctl.MfaVerify(&auth.MfaVerifyDto{Site: siteFor(w.ws), Challenge: challengeOf(t, w.r.login(owner, "")), Code: r.code(secret)})))
	if before == "" || revocation.Check(tokenClaims(t, before)) {
		t.Fatal("not signed in")
	}
	err := w.r.db.Transaction(func(tx *gorm.DB) error {
		if err := mfa.Reset(context.Background(), tx, owner.Id); err != nil {
			return err
		}
		return revocation.EndAll(context.Background(), tx, owner.Id, "second_factor_reset")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !revocation.Check(tokenClaims(t, before)) {
		t.Fatal("still signed in")
	}
	st, _ := w.r.ctl.MfaForTest().Status(context.Background(), owner.Id)
	if st.Enabled || st.RecoveryTotal != 0 {
		t.Fatalf("left: %+v", st)
	}
	// The workspace asks for no second factor, and still does not open without a new one.
	rep := w.r.login(owner, "")
	if rep.code != 200 || contains(opens(rep), w.ws) {
		t.Fatalf("after the reset: %d opens %v", rep.code, opens(rep))
	}
	ctx := ctxFrom(t, access(rep))
	start := decode(t, w.r.ctl.MfaTotpStart(&auth.MfaProofDto{Ctx: ctx}))
	if rep := decode(t, w.r.ctl.MfaTotpConfirm(&auth.MfaTotpConfirmDto{Ctx: ctx, FactorId: start.data()["factorId"].(string), Code: r.code(start.data()["secret"].(string))})); rep.code != 200 {
		t.Fatalf("a new one: %d %v", rep.code, rep.body)
	}
	if must, err := w.r.ctl.MfaForTest().MustEnrol(context.Background(), owner.Id); err != nil || must {
		t.Fatalf("still asked for: %v %v", must, err)
	}
}
