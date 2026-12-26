package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	orgapp "github.com/thescaffold/gox-apps/libs/identity/app/org"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/mfa"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/phone"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/username"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"gorm.io/gorm"
)

// Signing in with a username and a PIN (pkg/username, app/auth/username.go).

type usernameWorld struct {
	*handoffWorld
	svc *username.Service
	by  string
}

func usernameRig(t *testing.T) *usernameWorld {
	t.Helper()
	w := &usernameWorld{handoffWorld: handoffRig(t)}
	w.svc = username.New(w.r.db)
	w.r.ctl.SetAbuseForTest(&abuse.Store{DB: w.r.db})
	username.Use(&username.Rules{})
	t.Cleanup(func() { username.Use(nil) })
	admin, _ := w.worker("admin")
	w.r.db.Exec(`UPDATE "IdentityUserClientWorkspaces" SET status = 'admin' WHERE user_id = ? AND workspace_id = ?`, admin.Id, w.ws)
	w.by = admin.Id
	return w
}

func (w *usernameWorld) make(name, un string) *username.Account {
	w.r.t.Helper()
	var a *username.Account
	err := w.r.db.Transaction(func(tx *gorm.DB) (err error) {
		a, err = w.svc.Create(context.Background(), tx, username.NewAccount{WorkspaceID: w.ws, ClientID: w.r.client, By: w.by, Name: name, Username: un, Seat: "member"})
		return err
	})
	if err != nil {
		w.r.t.Fatal(err)
	}
	return a
}

func (w *usernameWorld) give(a *username.Account) string {
	w.r.t.Helper()
	r, err := username.Prepare(*a)
	if err == nil {
		err = w.r.db.Transaction(func(tx *gorm.DB) error { return w.svc.GivePIN(context.Background(), tx, w.ws, r) })
	}
	if err != nil {
		w.r.t.Fatal(err)
	}
	return r.PIN
}

// from is a browser (its cookie) at a network address.
type from struct{ cookie, ip string }

func (w *usernameWorld) login(site entry.Site, un, pin string, f from) reply {
	return decode(w.r.t, w.r.ctl.UsernameLogin(&auth.UsernameLoginDto{Ctx: ntxctx.NTXContext{IP: f.ip}, Site: site, Username: un, PIN: pin, ClientId: w.r.client, Cookie: f.cookie}))
}

func cookieOf(rep reply) string { c, _, _ := strings.Cut(rep.headers["Set-Cookie"], ";"); return c }

// own signs a in for the first time and chooses pin.
func (w *usernameWorld) own(a *username.Account, pin string, f from) reply {
	w.r.t.Helper()
	first := w.login(siteFor(w.ws), a.Username, w.give(a), f)
	if first.code != 403 || codeOf(first) != auth.CodePINChangeRequired {
		w.r.t.Fatalf("the first sign-in: %d %v", first.code, first.body)
	}
	if first.headers["Set-Cookie"] != "" || first.data()["accessToken"] != nil {
		w.r.t.Fatalf("something was issued: %v %v", first.headers, first.body)
	}
	d, _ := first.body["details"].(map[string]any)
	ticket, _ := d["changeTicket"].(string)
	rep := decode(w.r.t, w.r.ctl.UsernameFirstPIN(&auth.UsernamePINDto{Ctx: ntxctx.NTXContext{IP: f.ip}, Site: siteFor(w.ws), Ticket: ticket, PIN: pin, Cookie: f.cookie}))
	if rep.code != 200 {
		w.r.t.Fatalf("their own PIN: %d %v", rep.code, rep.body)
	}
	return rep
}

const ownPIN = "739205"

func ip() string { b := uuid.New(); return fmt.Sprintf("10.%d.%d.%d", b[0], b[1], b[2]) }

func TestUsername_TheFirstSignInChoosesAPINAndOpensOneWorkspace(t *testing.T) {
	w := usernameRig(t)
	a := w.make("Ada Okafor", "")
	if a.Username != "ada.okafor" || a.PIN != username.PINNone {
		t.Fatalf("made %+v", a)
	}
	if b := w.make("Ada Okafor", ""); b.Username != "ada.okafor2" {
		t.Fatalf("a second of the name: %q", b.Username)
	}
	rep := w.own(a, ownPIN, from{ip: ip()})
	c := tokenClaims(t, rep.data()["accessToken"])
	if c["sub"] != a.UserID || c["workspaceId"] != w.ws || c["bound"] != w.ws {
		t.Fatalf("claims: %v", c)
	}
	if got := opens(rep); !reflect.DeepEqual(got, []string{w.ws}) {
		t.Fatalf("it opens %v", got)
	}
	// Twelve hours, not a month.
	var hours float64
	w.r.db.Raw(`SELECT extract(epoch FROM expires_at - timezone('UTC', now())) / 3600 FROM "IdentityDeviceSessions" WHERE id = ?`, c["sid"]).Scan(&hours)
	if hours < 11 || hours > 13 {
		t.Fatalf("the session lasts %v hours", hours)
	}
	// The PIN they chose is theirs; the workspace's record says so and has no PIN to read.
	got, err := w.svc.Of(context.Background(), w.r.db, a.UserID)
	if err != nil || got.PIN != username.PINOwn || strings.Contains(got.PINHash, ownPIN) {
		t.Fatalf("%+v %v", got, err)
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "hash") || strings.Contains(strings.ToLower(string(raw)), got.PINHash) {
		t.Fatalf("shown: %s", raw)
	}
	if rep := w.login(siteFor(w.ws), "ADA.Okafor ", ownPIN, from{ip: ip()}); rep.code != 200 {
		t.Fatalf("again: %d %v", rep.code, rep.body)
	}
}

func TestUsername_AWeakOrRepeatedPINAndASpentTicketAreRefused(t *testing.T) {
	w := usernameRig(t)
	a := w.make("Bola Ade", "")
	given := w.give(a)
	first := w.login(siteFor(w.ws), a.Username, given, from{ip: ip()})
	ticket := first.body["details"].(map[string]any)["changeTicket"].(string)
	set := func(site entry.Site, pin string) reply {
		return decode(t, w.r.ctl.UsernameFirstPIN(&auth.UsernamePINDto{Site: site, Ticket: ticket, PIN: pin}))
	}
	for _, pin := range []string{"123456", "12", given} {
		if rep := set(siteFor(w.ws), pin); rep.code != 400 || codeOf(rep) != "pin_weak" {
			t.Fatalf("%q: %d %v", pin, rep.code, rep.body)
		}
	}
	if rep := set(siteFor(uuid.NewString()), ownPIN); rep.code != 400 {
		t.Fatalf("at another workspace: %d", rep.code)
	}
	if rep := set(siteFor(w.ws), ownPIN); rep.code != 200 {
		t.Fatalf("a good one: %d %v", rep.code, rep.body)
	}
	if rep := set(siteFor(w.ws), "918374"); rep.code != 400 || codeOf(rep) != "ticket_invalid" {
		t.Fatalf("the ticket again: %d %v", rep.code, rep.body)
	}
	if rep := w.login(siteFor(w.ws), a.Username, given, from{ip: ip()}); rep.code != 401 {
		t.Fatalf("the PIN given out, once it is replaced: %d", rep.code)
	}
}

func TestUsername_WorksAtItsOwnWorkspaceOnlyAndNeverSaysWhoExists(t *testing.T) {
	w := usernameRig(t)
	a := w.make("Chi Obi", "chi."+uuid.NewString()[:8]) // the password form counts tries by name, also those of the last run
	w.own(a, ownPIN, from{ip: ip()})
	_, other := w.r.person("elsewhere")

	want := w.login(siteFor(w.ws), "nobody.here", ownPIN, from{ip: ip()})
	if want.code != 401 {
		t.Fatalf("an unknown username: %d %v", want.code, want.body)
	}
	for what, rep := range map[string]reply{
		"a wrong PIN":            w.login(siteFor(w.ws), a.Username, "918374", from{ip: ip()}),
		"another workspace":      w.login(siteFor(other), a.Username, ownPIN, from{ip: ip()}),
		"not a username":         w.login(siteFor(w.ws), "a b@c", ownPIN, from{ip: ip()}),
		"one with no PIN yet":    w.login(siteFor(w.ws), w.make("Dayo Eze", "").Username, ownPIN, from{ip: ip()}),
		"an address as username": w.login(siteFor(w.ws), "admin@example.test", testPassword, from{ip: ip()}),
	} {
		if !reflect.DeepEqual(rep.body, want.body) || rep.code != want.code || len(rep.headers) != len(want.headers) {
			t.Errorf("%s: %d %v, want %v", what, rep.code, rep.body, want.body)
		}
	}
	// Nowhere else: not at the host's own address, nor at the workspace's own domain, which hands over.
	if rep := w.login(apexSite, a.Username, ownPIN, from{ip: ip()}); rep.code != 404 {
		t.Fatalf("at the host's address: %d", rep.code)
	}
	// A password form takes neither.
	if rep := decode(t, w.r.ctl.Login(&auth.LoginDto{Site: siteFor(w.ws), Ref: a.Username, Secret: ownPIN, ClientId: w.r.client})); rep.code != 401 {
		t.Fatalf("as a password: %d", rep.code)
	}
	username.Use(nil)
	if rep := w.login(siteFor(w.ws), a.Username, ownPIN, from{ip: ip()}); rep.code != 404 {
		t.Fatalf("where the host has none: %d", rep.code)
	}
}

func TestUsername_WrongTriesShutOutOnlyWhoMadeThem(t *testing.T) {
	w := usernameRig(t)
	site := siteFor(w.ws)
	class := ip()
	mine := map[string]string{}
	accounts := []*username.Account{}
	for i := range 6 {
		a := w.make(fmt.Sprintf("Pupil Number%c", 'a'+i), "")
		mine[a.Username] = cookieOf(w.own(a, ownPIN, from{ip: class}))
		accounts = append(accounts, a)
	}
	victim := accounts[0]

	// Someone in the room, on a browser of their own, tries everyone's.
	for _, a := range accounts {
		for range 12 {
			w.login(site, a.Username, "918374", from{ip: class})
		}
	}
	rep := w.login(site, victim.Username, "918374", from{ip: class})
	if rep.code != 429 || codeOf(rep) != "locked" || rep.headers["Retry-After"] == "" {
		t.Fatalf("a guesser goes on: %d %v", rep.code, rep.body)
	}
	if rep := w.login(site, victim.Username, ownPIN, from{ip: class}); rep.code != 429 {
		t.Fatalf("a guesser out of tries who gets it right: %d", rep.code)
	}
	// The class goes on, each on their own browser, at the same address.
	for _, a := range accounts {
		if rep := w.login(site, a.Username, ownPIN, from{cookie: mine[a.Username], ip: class}); rep.code != 200 {
			t.Fatalf("%s is shut out by someone else: %d %v", a.Username, rep.code, rep.body)
		}
	}
	// A browser has its own tries, for its own person too.
	for range 5 {
		w.login(site, victim.Username, "918374", from{cookie: mine[victim.Username], ip: class})
	}
	if rep := w.login(site, victim.Username, ownPIN, from{cookie: mine[victim.Username], ip: class}); rep.code != 429 {
		t.Fatalf("a lost phone guesses on: %d", rep.code)
	}
	if rep := w.login(site, accounts[1].Username, ownPIN, from{cookie: mine[accounts[1].Username], ip: class}); rep.code != 200 {
		t.Fatalf("someone else after that: %d", rep.code)
	}
	// A new PIN starts it again, from anywhere.
	pin := w.give(victim)
	if rep := w.login(site, victim.Username, pin, from{ip: class}); rep.code != 403 {
		t.Fatalf("with a new PIN: %d %v", rep.code, rep.body)
	}
}

func TestUsername_OnePersonIsGuessedAtFiftyTimesADayAtMost(t *testing.T) {
	w := usernameRig(t)
	a := w.make("Efe Oke", "")
	mine := cookieOf(w.own(a, ownPIN, from{ip: ip()}))
	tried := 0
	for range 80 { // each from another network
		if rep := w.login(siteFor(w.ws), a.Username, "918374", from{ip: ip()}); rep.code == 401 {
			tried++
		}
	}
	if tried != 50 {
		t.Fatalf("%d guesses were taken", tried)
	}
	// Written another way (full-width letters) it is still the same name.
	for _, un := range []string{"ｅfe.oke", "efe.ｏke", " EFE.oke "} {
		if rep := w.login(siteFor(w.ws), un, "918374", from{ip: ip()}); rep.code != 429 {
			t.Fatalf("written %q: %d", un, rep.code)
		}
	}
	// An unknown name runs out in the same way.
	for range 51 {
		w.login(siteFor(w.ws), "nobody.here", "918374", from{ip: ip()})
	}
	if rep := w.login(siteFor(w.ws), "nobody.here", "918374", from{ip: ip()}); rep.code != 429 {
		t.Fatalf("an unknown name: %d", rep.code)
	}
	if rep := w.login(siteFor(w.ws), a.Username, ownPIN, from{cookie: mine, ip: ip()}); rep.code != 200 {
		t.Fatalf("they are shut out of their own browser: %d", rep.code)
	}
}

func TestUsername_ManyNetworksRunOutTogetherButTheWorkspacesOwnDoesNot(t *testing.T) {
	w := usernameRig(t)
	a, school := w.make("Femi Ojo", ""), ip()
	if err := (&username.Limits{DB: w.r.db}).KnowNetwork(context.Background(), w.ws, school); err != nil {
		t.Fatal(err)
	}
	pin := w.give(a)
	w.r.db.Exec(`INSERT INTO "IdentityRateCounters" ("key", "count", "window_start") VALUES (?, 500, now())`, "pin:"+w.ws+":strangers")
	if rep := w.login(siteFor(w.ws), a.Username, pin, from{ip: ip()}); rep.code != 429 {
		t.Fatalf("from a network nobody knows: %d %v", rep.code, rep.body)
	}
	if rep := w.login(siteFor(w.ws), a.Username, pin, from{ip: school}); rep.code != 403 {
		t.Fatalf("from the school's: %d %v", rep.code, rep.body)
	}
}

func TestUsername_ASharedBrowserHoldsOnePersonAtATime(t *testing.T) {
	w := usernameRig(t)
	a, b := w.make("Gbemi Ali", ""), w.make("Hana Bello", "")
	first := w.own(a, ownPIN, from{ip: ip()})
	phone := from{cookie: cookieOf(first), ip: ip()}
	second := w.own(b, ownPIN, phone)
	if cookieOf(second) != phone.cookie {
		t.Fatal("another browser")
	}
	list := decode(t, w.r.ctl.Sessions(&auth.SessionsDto{Cookie: phone.cookie, Site: siteFor(w.ws)})).list()
	if len(list) != 1 || list[0].(map[string]any)["userId"] != b.UserID {
		t.Fatalf("the browser holds %v", list)
	}
	if w.alive(first.data()["accessToken"]) {
		t.Fatal("the first child's session goes on")
	}
	// The same at the workspace's own domain, where the sign-in is handed over.
	arrive := func(token any, cookie string) reply {
		id, _ := w.start(w.away, challengeFor(testVerifier))
		code, rep := w.approve(token.(string), id, siteFor(w.ws))
		if code == "" {
			t.Fatalf("approve: %d %v", rep.code, rep.body)
		}
		return decode(t, w.r.ctl.HandoffExchange(&auth.HandoffExchangeDto{Site: w.away, Code: code, Verifier: testVerifier, Cookie: cookie}))
	}
	there := arrive(second.data()["accessToken"], "")
	if there.code != 200 || !w.alive(there.data()["accessToken"]) {
		t.Fatalf("handed over: %d %v", there.code, there.body)
	}
	third := w.login(siteFor(w.ws), a.Username, ownPIN, from{ip: ip()})
	next := arrive(third.data()["accessToken"], cookieOf(there))
	if next.code != 200 || w.alive(there.data()["accessToken"]) {
		t.Fatalf("two people at the workspace's own domain: %d", next.code)
	}
}

func TestUsername_ANewPINEndsSessionsAndASecondFactor(t *testing.T) {
	w := usernameRig(t)
	a := w.make("Ife Musa", "")
	in := w.own(a, ownPIN, from{ip: ip()})
	w.r.db.Exec(`INSERT INTO "IdentityMfaFactors" ("id", "user_id", "kind", "secret_sealed", "confirmed_at") VALUES (?, ?, 'totp', 'x', now())`, uuid.NewString(), a.UserID)
	w.give(a)
	if w.alive(in.data()["accessToken"]) {
		t.Fatal("still signed in")
	}
	if rep := decode(t, w.r.ctl.Refresh(&auth.RefreshDto{Token: in.data()["refreshToken"].(string)})); rep.code != 401 {
		t.Fatalf("the refresh token: %d", rep.code)
	}
	if on, err := (&mfa.Service{DB: w.r.db}).Enrolled(context.Background(), a.UserID); err != nil || on {
		t.Fatalf("the second factor: %v %v", on, err)
	}
	// An unused PIN runs out.
	pin := w.give(a)
	w.r.db.Exec(`UPDATE "IdentityUsernames" SET pin_expires_at = now() - interval '1 minute' WHERE user_id = ?`, a.UserID)
	if rep := w.login(siteFor(w.ws), a.Username, pin, from{ip: ip()}); rep.code != 401 {
		t.Fatalf("after a month: %d", rep.code)
	}
}

func TestUsername_ThePersonChangesTheirPINAndARefreshTokenEndsWithTheSession(t *testing.T) {
	w := usernameRig(t)
	a := w.make("Jide Cole", "")
	old := w.own(a, ownPIN, from{ip: ip()})
	in := w.login(siteFor(w.ws), a.Username, ownPIN, from{ip: ip()})
	token := in.data()["accessToken"]
	change := func(pin, next string) reply {
		return decode(t, w.r.ctl.UsernameChangePIN(&auth.UsernameChangeDto{Ctx: ctxFrom(t, token), PIN: pin, NewPIN: next}))
	}
	if rep := change("918374", "402957"); rep.code != 401 {
		t.Fatalf("with a wrong one: %d", rep.code)
	}
	if rep := change(ownPIN, "123456"); rep.code != 400 {
		t.Fatalf("a weak one: %d", rep.code)
	}
	if rep := change(ownPIN, "402957"); rep.code != 200 {
		t.Fatalf("%d %v", rep.code, rep.body)
	}
	if w.alive(old.data()["accessToken"]) || !w.alive(token) {
		t.Fatal("the other session should end, and this one go on")
	}
	refresh := func() int {
		return decode(t, w.r.ctl.Refresh(&auth.RefreshDto{Token: in.data()["refreshToken"].(string)})).code
	}
	if c := refresh(); c != 200 {
		t.Fatalf("refresh: %d", c)
	}
	w.r.db.Exec(`UPDATE "IdentityDeviceSessions" SET expires_at = timezone('UTC', now()) - interval '1 minute' WHERE id = ?`, sidOf(t, token.(string)))
	if c := refresh(); c != 401 {
		t.Fatalf("refresh after the session: %d", c)
	}
}

func TestUsername_OnlyForPeopleWhoManageNothing(t *testing.T) {
	w := usernameRig(t)
	ctx := context.Background()
	for _, seat := range []string{"owner", "admin"} {
		err := w.r.db.Transaction(func(tx *gorm.DB) error {
			_, err := w.svc.Create(ctx, tx, username.NewAccount{WorkspaceID: w.ws, ClientID: w.r.client, By: w.by, Name: "Kemi Lawal", Seat: seat})
			return err
		})
		if !errors.Is(err, org.ErrNotAllowed) {
			t.Fatalf("an %s with a username: %v", seat, err)
		}
	}
	a := w.make("Kemi Lawal", "")
	w.own(a, ownPIN, from{ip: ip()})
	username.Use(&username.Rules{May: func(_ context.Context, _ *gorm.DB, ws, id string) error {
		if id == a.UserID {
			return org.ErrNotAllowed
		}
		return nil
	}})
	if rep := w.login(siteFor(w.ws), a.Username, ownPIN, from{ip: ip()}); rep.code != 401 {
		t.Fatalf("someone who manages something: %d", rep.code)
	}
	// Who holds a role, through a team above theirs.
	orgs := org.New(w.r.db)
	top, _ := orgs.CreateTeam(ctx, w.ws, "School "+uuid.NewString()[:6], "team", "", "")
	class, _ := orgs.CreateTeam(ctx, w.ws, "Class "+uuid.NewString()[:6], "team", "", top.ID)
	role, err := orgs.CreateRole(ctx, w.ws, "Registrar "+uuid.NewString()[:6], "", nil)
	if err != nil {
		t.Fatal(err)
	}
	held := func(want string) {
		t.Helper()
		if id, err := w.svc.HeldBy(ctx, w.ws, []string{role.ID}); err != nil || id != want {
			t.Fatalf("held by %q %v, want %q", id, err, want)
		}
	}
	if err := orgs.Assign(ctx, w.ws, role.ID, org.SubjectTeam, top.ID); err != nil {
		t.Fatal(err)
	}
	held("")
	if err := orgs.AddMember(ctx, w.ws, class.ID, a.UserID, org.TeamMember); err != nil {
		t.Fatal(err)
	}
	held(a.UserID)
}

func TestUsername_OnlyWhoManagesPeopleSeesUsernames(t *testing.T) {
	w := usernameRig(t)
	a, b := w.make("Kemi Lawal", ""), w.make("Kemi Lawal", "")
	c := orgapp.NewControllerForTest(org.New(w.r.db))
	see := func(user string) string {
		t.Helper()
		code, body := kbody(c.Members(&orgapp.Ctx{Ctx: ntx(user, w.ws)}))
		if code != 200 || !strings.Contains(body, a.UserID) {
			t.Fatalf("%d %s", code, body)
		}
		return body
	}
	if body := see(w.by); !strings.Contains(body, `"username":"`+a.Username+`"`) || !strings.Contains(body, `"username":"`+b.Username+`"`) {
		t.Errorf("an admin cannot tell two people of one name apart: %s", body)
	}
	if body := see(a.UserID); strings.Contains(body, `"username"`) {
		t.Errorf("a member reads usernames: %s", body)
	}
}

func TestUsername_AnAddressMakesItAnOrdinaryAccount(t *testing.T) {
	w := usernameRig(t)
	ctx := context.Background()
	a := w.make("Lola Peters", "")
	in := w.own(a, ownPIN, from{ip: ip()})
	leave := func(email string) error {
		return w.r.db.Transaction(func(tx *gorm.DB) error { return w.svc.Leave(ctx, tx, a.UserID, email) })
	}
	taken, _ := w.r.person("taken")
	if err := leave(taken.Email); !errors.Is(err, username.ErrAddressTaken) {
		t.Fatalf("another account's address: %v", err)
	}
	email := "lola-" + uuid.NewString()[:8] + "@example.test"
	if err := leave(email); err != nil {
		t.Fatal(err)
	}
	if w.alive(in.data()["accessToken"]) {
		t.Fatal("the session the workspace gave goes on")
	}
	if rep := w.login(siteFor(w.ws), a.Username, ownPIN, from{ip: ip()}); rep.code != 401 {
		t.Fatalf("the username still works: %d", rep.code)
	}
	var u struct{ ID, Name, Type, Ref string }
	w.r.db.Raw(`SELECT id, name, type, ref FROM "IdentityUsers" WHERE email = ?`, email).Scan(&u)
	if u.ID != a.UserID || u.Name != "Lola Peters" || u.Type != "email" || u.Ref != email {
		t.Fatalf("the account: %+v", u)
	}
	if in, err := org.New(w.r.db).IsMember(ctx, w.ws, a.UserID); err != nil || !in {
		t.Fatalf("their seat: %v %v", in, err)
	}
}

func TestUsername_BroughtBackWithANewPIN(t *testing.T) {
	w := usernameRig(t)
	ctx := context.Background()
	a := w.make("Musa Idris", "")
	w.own(a, ownPIN, from{ip: ip()})
	if err := org.New(w.r.db).RemoveSeat(ctx, w.ws, w.by, a.UserID); err != nil {
		t.Fatal(err)
	}
	if rep := w.login(siteFor(w.ws), a.Username, ownPIN, from{ip: ip()}); rep.code != 401 {
		t.Fatalf("after a removal: %d", rep.code)
	}
	if err := w.r.db.Transaction(func(tx *gorm.DB) error { return w.svc.Seat(ctx, tx, w.r.client, w.by, a.UserID, "member") }); err != nil {
		t.Fatal(err)
	}
	if rep := w.login(siteFor(w.ws), a.Username, ownPIN, from{ip: ip()}); rep.code != 401 {
		t.Fatalf("with the PIN of before: %d", rep.code)
	}
	if rep := w.login(siteFor(w.ws), a.Username, w.give(a), from{ip: ip()}); rep.code != 403 {
		t.Fatalf("with a new one: %d", rep.code)
	}
}

func TestUsername_APhoneNumberAloneClosesTheAccount(t *testing.T) {
	w := usernameRig(t)
	ctx := context.Background()
	a := w.make("Musa Bello", "")
	number := fmt.Sprintf("+23480%08d", time.Now().UnixNano()%100_000_000)
	if err := w.r.db.Transaction(func(tx *gorm.DB) error {
		if err := phone.Claim(ctx, tx, a.UserID, number, time.Now()); err != nil {
			return err
		}
		return w.svc.Leave(ctx, tx, a.UserID, "")
	}); err != nil {
		t.Fatal(err)
	}
	closing := func(confirm string) reply {
		return decode(t, w.r.ctl.CloseAccount(&auth.CloseAccountDto{Ctx: signedIn(a.UserID, w.ws), Confirm: confirm}))
	}
	for _, wrong := range []string{"", "+2348000000001"} {
		if rep := closing(wrong); rep.code != 400 {
			t.Fatalf("closed by typing %q: %d", wrong, rep.code)
		}
	}
	if rep := closing(number); rep.code != 200 {
		t.Fatalf("their own number does not close it: %d", rep.code)
	}
}
