package tests

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"

	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/events"
)

// Signing in with a phone number and a code sent to it by SMS (pkg/phone, entry.Rules.ProvenPhones).

type phoneWorld struct {
	*ssoWorld
	heard *created
}

func phoneRig(t *testing.T) *phoneWorld {
	t.Helper()
	t.Setenv("NODE_ENV", "development")
	t.Setenv("IDENTITY_MAGIC_OTP", "")
	t.Setenv("IDENTITY_ABUSE_CONTROL", "true")
	w := &phoneWorld{ssoWorld: entryRig(t), heard: &created{}}
	w.r.db.Exec(`TRUNCATE "IdentityRateCounters"`) // every test calls from one address
	rules := *entry.Current()
	rules.ProvenPhones = true
	entry.Use(&rules)
	bus := events.NewBus()
	bus.Subscribe("apps.notification.message.new", w.heard.add)
	w.r.ctl.SetTrackerForTest(events.NewTrackerService(bus))
	w.r.ctl.SetAbuseForTest(&abuse.Store{DB: w.r.db})
	return w
}

func newNumber() string { return fmt.Sprintf("+23480%08d", rand.Intn(100_000_000)) }

// sms is the newest code sent to number with the message key, waiting for it.
func (w *phoneWorld) sms(key, number string, since int) string {
	w.r.t.Helper()
	code := ""
	waitFor(w.r.t, func() bool {
		all := w.heard.all()
		for _, m := range all[min(since, len(all)):] {
			if d, _ := m["data"].(map[string]any); m["key"] == key && d["owner"] == number {
				code, _ = d["code"].(string)
				if ch, _ := m["channels"].([]string); !reflect.DeepEqual(ch, []string{"sms"}) {
					w.r.t.Fatalf("sent by %v", m["channels"])
				}
			}
		}
		return code != ""
	})
	return code
}

// nextCode lets another code be asked for (30 seconds apart).
func (w *phoneWorld) nextCode(number string) {
	w.r.db.Exec(`UPDATE "IdentityOtps" SET created_at = created_at - interval '1 minute' WHERE ref = ?`, number)
}

func (w *phoneWorld) ask(number string) reply {
	return decode(w.r.t, w.r.ctl.OtpRequest(&auth.OtpRequestDto{Site: siteFor(w.ws), Ref: number, ClientId: w.r.client}))
}

func (w *phoneWorld) answer(number, code string) reply {
	return decode(w.r.t, w.r.ctl.OtpVerify(&auth.OtpVerifyDto{Site: siteFor(w.ws), Ref: number, Code: code, ClientId: w.r.client}))
}

func (w *phoneWorld) own(u *user.User) ntxctx.NTXContext {
	return ntxctx.NTXContext{UserID: u.Id, ClientID: w.r.client}
}

// prove makes number u's own.
func (w *phoneWorld) prove(u *user.User, number string) reply {
	w.r.t.Helper()
	since := len(w.heard.all())
	if rep := decode(w.r.t, w.r.ctl.PhoneStart(&auth.PhoneDto{Ctx: w.own(u), Phone: number})); rep.code != 200 {
		w.r.t.Fatalf("start: %d %v", rep.code, rep.body)
	}
	return decode(w.r.t, w.r.ctl.PhoneVerify(&auth.PhoneDto{Ctx: w.own(u), Phone: number, Code: w.sms("phone-verification", number, since)}))
}

func other(code string) string {
	if code == "000000" {
		return "111111"
	}
	return "000000"
}

func TestPhone_AProvenNumberSignsItsOwnerIn(t *testing.T) {
	w := phoneRig(t)
	u, _ := w.worker("tola")
	number := newNumber()
	local := "0" + number[4:7] + " " + number[7:10] + "-" + number[10:]

	// Typed the local way, and nobody's until the code is entered.
	if rep := decode(t, w.r.ctl.PhoneStart(&auth.PhoneDto{Ctx: w.own(u), Phone: local})); rep.code != 200 || rep.data()["phone"] != number {
		t.Fatalf("start: %d %v", rep.code, rep.body)
	}
	code := w.sms("phone-verification", number, 0)
	if rep := decode(t, w.r.ctl.PhoneVerify(&auth.PhoneDto{Ctx: w.own(u), Phone: number, Code: other(code)})); rep.code != 400 || rep.body["code"] != "code_invalid" {
		t.Fatalf("a wrong code: %d %v", rep.code, rep.body)
	}
	if rep := decode(t, w.r.ctl.PhoneShow(&auth.PhoneDto{Ctx: w.own(u)})); rep.data()["phone"] != "" {
		t.Fatalf("before the code: %v", rep.body)
	}
	if rep := decode(t, w.r.ctl.PhoneVerify(&auth.PhoneDto{Ctx: w.own(u), Phone: number, Code: code})); rep.code != 200 || rep.data()["phone"] != number {
		t.Fatalf("verify: %d %v", rep.code, rep.body)
	}
	waitFor(t, func() bool {
		for _, m := range w.heard.all() {
			if d, _ := m["data"].(map[string]any); m["key"] == "phone-changed" && d["owner"] == u.Email && d["ending"] == number[len(number)-4:] {
				return true
			}
		}
		return false
	})

	// The code that proves a number does not sign in, and the other way round.
	if rep := w.answer(number, code); rep.code != 401 {
		t.Fatalf("the proving code signed in: %d", rep.code)
	}
	since := len(w.heard.all())
	if rep := w.ask(local); rep.code != 200 {
		t.Fatalf("ask: %d %v", rep.code, rep.body)
	}
	code = w.sms("otp-login", number, since)
	in := w.answer(local, code)
	if in.code != 200 {
		t.Fatalf("sign in: %d %v", in.code, in.body)
	}
	if c := tokenClaims(t, in.data()["accessToken"]); c["sub"] != u.Id || c["workspaceId"] != w.ws || c["bound"] != nil {
		t.Fatalf("claims = %v", c)
	}
	if amr := tokenClaims(t, in.data()["accessToken"])["amr"]; amr != nil {
		t.Fatalf("an SMS code is no second factor: amr = %v", amr)
	}
	if rep := w.answer(number, code); rep.code != 401 {
		t.Fatalf("the code twice: %d", rep.code)
	}

	// Removed, it signs nobody in.
	if rep := decode(t, w.r.ctl.PhoneRemove(&auth.PhoneDto{Ctx: w.own(u)})); rep.code != 200 {
		t.Fatalf("remove: %d", rep.code)
	}
	w.nextCode(number)
	since = len(w.heard.all())
	if rep := w.ask(number); rep.code != 200 {
		t.Fatalf("ask: %d", rep.code)
	}
	for _, m := range w.heard.all()[since:] {
		if m["key"] == "otp-login" {
			t.Fatal("a code was sent to a number that is nobody's")
		}
	}
}

func TestPhone_AnUnknownNumberLooksTheSameAndMakesNoAccount(t *testing.T) {
	t.Setenv("IDENTITY_LEGAL_REQUIRED", "true")
	w := phoneRig(t)
	u, _ := w.worker("dayo")
	known, unknown := newNumber(), newNumber()
	w.prove(u, known)

	a, b := w.ask(known), w.ask(unknown)
	if a.code != b.code || !reflect.DeepEqual(a.body, b.body) {
		t.Fatalf("known %d %v\nunknown %d %v", a.code, a.body, b.code, b.body)
	}
	right := w.sms("otp-login", known, 0)
	for i := 0; i < 6; i++ { // wrong codes until the lock, answer for answer
		a, b = w.answer(known, other(right)), w.answer(unknown, other(right))
		if a.code != b.code || !reflect.DeepEqual(a.body, b.body) {
			t.Fatalf("try %d: known %d %v\nunknown %d %v", i+1, a.code, a.body, b.code, b.body)
		}
	}
	if a.code != 429 || a.body["code"] != "locked" {
		t.Fatalf("after five wrong codes: %d %v", a.code, a.body)
	}
	if rep := w.answer(known, right); rep.code != 429 {
		t.Fatalf("the right code while locked: %d", rep.code)
	}
	if rep := w.ask(known); rep.code != 429 {
		t.Fatalf("another code while locked: %d", rep.code)
	}
	var n int64
	w.r.db.Raw(`SELECT count(*) FROM "IdentityUsers" WHERE "ref" = ? OR "email" = ?`, unknown, unknown).Scan(&n)
	if n != 0 {
		t.Fatal("an account was made from a phone number")
	}
}

func TestPhone_NamingAnotherAppGivesNoMoreTries(t *testing.T) {
	w := phoneRig(t)
	u, _ := w.worker("uche")
	number := newNumber()
	w.prove(u, number)
	if rep := w.ask(number); rep.code != 200 {
		t.Fatalf("ask: %d", rep.code)
	}
	rep := decode(t, w.r.ctl.OtpRequest(&auth.OtpRequestDto{Site: siteFor(w.ws), Ref: number, ClientId: "another-app"}))
	if rep.code != 429 {
		t.Fatalf("a second code at once for another app: %d", rep.code)
	}
}

func TestPhone_ANumberIsOnePersons(t *testing.T) {
	w := phoneRig(t)
	a, _ := w.worker("amina")
	b, _ := w.worker("bola")
	number := newNumber()
	if rep := w.prove(a, number); rep.code != 200 {
		t.Fatalf("first: %d", rep.code)
	}
	w.nextCode(number)
	if rep := w.prove(b, number); rep.code != 409 || rep.body["code"] != "phone_taken" {
		t.Fatalf("someone else's number: %d %v", rep.code, rep.body)
	}
	// Someone else cannot use the code sent for another person.
	mine := newNumber()
	since := len(w.heard.all())
	decode(t, w.r.ctl.PhoneStart(&auth.PhoneDto{Ctx: w.own(a), Phone: mine}))
	code := w.sms("phone-verification", mine, since)
	if rep := decode(t, w.r.ctl.PhoneVerify(&auth.PhoneDto{Ctx: w.own(b), Phone: mine, Code: code})); rep.code != 400 {
		t.Fatalf("another person's code: %d", rep.code)
	}
	// One person is sent five codes an hour, whatever the numbers.
	sent := 0
	for i := 0; i < 6; i++ {
		if rep := decode(t, w.r.ctl.PhoneStart(&auth.PhoneDto{Ctx: w.own(b), Phone: newNumber()})); rep.code == 200 {
			sent++
		} else if rep.code != 429 {
			t.Fatalf("send %d: %d", i, rep.code)
		}
	}
	if sent != 4 { // and the one above
		t.Fatalf("%d codes sent, want 4 more", sent)
	}
	if rep := decode(t, w.r.ctl.PhoneStart(&auth.PhoneDto{Phone: mine})); rep.code != 401 {
		t.Fatalf("without a session: %d", rep.code)
	}
}

func TestPhone_HonoursRequiredSSOAndTheSecondFactor(t *testing.T) {
	m := newMfaRig(t)
	w := phoneRig(t)
	u, personal := w.worker("kemi")
	number := newNumber()
	w.prove(u, number)

	// A person with an authenticator is asked for it: the SMS code is the first step only.
	w.r.ctl.MfaForTest().Now = m.clk.now
	m.rig = w.r
	m.enroll(u, personal)
	if rep := w.ask(number); rep.code != 200 {
		t.Fatalf("ask: %d %v", rep.code, rep.body)
	}
	in := w.answer(number, w.sms("otp-login", number, 0))
	if in.code != 200 || in.data()["mfaRequired"] != true || in.data()["accessToken"] != nil {
		t.Fatalf("with a second factor: %d %v", in.code, in.body)
	}

	// Required single sign-on is not walked round, and is said only once the number is proven.
	w.connect(true)
	w.nextCode(number)
	since := len(w.heard.all())
	if rep := w.ask(number); rep.code != 200 {
		t.Fatalf("ask: %d %v", rep.code, rep.body)
	}
	code := w.sms("otp-login", number, since)
	if rep := w.answer(number, other(code)); rep.code != 401 {
		t.Fatalf("a wrong code: %d %v", rep.code, rep.body)
	}
	if rep := w.answer(number, code); rep.code != 403 || rep.body["code"] != "sso_required" {
		t.Fatalf("where single sign-on is required: %d %v", rep.code, rep.body)
	}
}

// A host that has not turned them on has no phone numbers to prove, and a code by SMS signs in no
// account by one: a number is a way into its own account only, as it was.
func TestPhone_OffUnlessTheHostTurnsItOn(t *testing.T) {
	w := phoneRig(t)
	u, _ := w.worker("yemi")
	number := newNumber()
	w.prove(u, number)
	entry.Use(nil)
	w.r.db.Exec(`TRUNCATE "IdentityRateCounters"`)

	for name, out := range map[string]reply{
		"show":   decode(t, w.r.ctl.PhoneShow(&auth.PhoneDto{Ctx: w.own(u)})),
		"start":  decode(t, w.r.ctl.PhoneStart(&auth.PhoneDto{Ctx: w.own(u), Phone: newNumber()})),
		"verify": decode(t, w.r.ctl.PhoneVerify(&auth.PhoneDto{Ctx: w.own(u), Phone: number, Code: "000000"})),
		"remove": decode(t, w.r.ctl.PhoneRemove(&auth.PhoneDto{Ctx: w.own(u)})),
	} {
		if out.code != 404 {
			t.Errorf("%s: %d %v", name, out.code, out.body)
		}
	}
	w.nextCode(number)
	since := len(w.heard.all())
	if rep := w.ask(number); rep.code != 200 {
		t.Fatalf("ask: %d %v", rep.code, rep.body)
	}
	in := w.answer(number, w.sms("otp-login", number, since))
	if in.code != 200 || in.data()["isNew"] != true || tokenClaims(t, in.data()["accessToken"])["sub"] == u.Id {
		t.Fatalf("the number signed in to an email account: %d %v", in.code, in.body)
	}
}
