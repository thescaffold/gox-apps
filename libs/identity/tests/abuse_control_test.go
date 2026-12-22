package tests

import (
	"testing"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
)

func (r *rig) withAbuse() *rig {
	r.ctl.SetAbuseForTest(&abuse.Store{DB: r.db})
	return r
}

// loginAs signs in as u with password from ip.
func (r *rig) loginAs(u *user.User, password, ip string) reply {
	r.t.Helper()
	return decode(r.t, r.ctl.Login(&auth.LoginDto{Ctx: ntxctx.NTXContext{IP: ip}, Ref: *u.Ref, Secret: password, ClientId: r.client, UserAgent: "test-agent"}))
}

func codeOf(rep reply) string {
	if d, ok := rep.body["data"].(map[string]any); ok {
		if c, ok := d["code"].(string); ok {
			return c
		}
	}
	c, _ := rep.body["code"].(string)
	return c
}

func testIP() string { return "203.0.113." + uuid.NewString()[:6] }

func TestAbuse_FailedPasswordsLockTheNameUntilAReset(t *testing.T) {
	r := newRig(t).withAbuse()
	u, _ := r.person("lock")
	ip := testIP()
	for i := 1; i <= 4; i++ {
		if rep := r.loginAs(u, "wrong password "+uuid.NewString(), ip); rep.code != 401 {
			t.Fatalf("failure %d: HTTP %d, want 401", i, rep.code)
		}
	}
	rep := r.loginAs(u, "wrong password", ip)
	if rep.code != 429 || codeOf(rep) != "locked" || rep.headers["Retry-After"] == "" {
		t.Fatalf("fifth failure: HTTP %d code %q Retry-After %q, want 429 locked with Retry-After", rep.code, codeOf(rep), rep.headers["Retry-After"])
	}
	// The right password does not get past the lock, from anywhere.
	if rep := r.loginAs(u, testPassword, testIP()); rep.code != 429 {
		t.Fatalf("the right password while locked: HTTP %d, want 429", rep.code)
	}
	// A reset lifts it.
	tok := r.ctl.SeedResetForTest(u.Id, *u.Ref)
	np := "a brand new password " + uuid.NewString()[:4]
	if rep := decode(t, r.ctl.ResetSecretUpdate(&auth.ResetSecretUpdateDto{Token: tok, NewSecret: np, ConfirmNewSecret: np})); rep.code != 200 {
		t.Fatalf("reset: HTTP %d %v", rep.code, rep.body)
	}
	if rep := r.loginAs(u, np, ip); rep.code != 200 {
		t.Fatalf("after the reset: HTTP %d %v, want 200", rep.code, rep.body)
	}
}

func TestAbuse_ASuccessForgivesEarlierFailures(t *testing.T) {
	r := newRig(t).withAbuse()
	u, _ := r.person("forgive")
	ip := testIP()
	for i := 0; i < 4; i++ {
		r.loginAs(u, "wrong", ip)
	}
	if rep := r.loginAs(u, testPassword, ip); rep.code != 200 {
		t.Fatalf("right password after four failures: HTTP %d", rep.code)
	}
	for i := 0; i < 4; i++ {
		if rep := r.loginAs(u, "wrong", ip); rep.code != 401 {
			t.Fatalf("failure %d after a success: HTTP %d, want 401 (the count started over)", i+1, rep.code)
		}
	}
}

func TestAbuse_SignInsFromOneAddressAreCapped(t *testing.T) {
	r := newRig(t).withAbuse()
	u, _ := r.person("cap")
	ip := testIP()
	for i := 0; i < 30; i++ {
		if rep := r.loginAs(u, testPassword, ip); rep.code != 200 {
			t.Fatalf("sign-in %d: HTTP %d", i+1, rep.code)
		}
	}
	rep := r.loginAs(u, testPassword, ip)
	if rep.code != 429 || codeOf(rep) != "rate_limited" || rep.headers["Retry-After"] == "" {
		t.Fatalf("31st sign-in from one address: HTTP %d code %q, want 429 rate_limited", rep.code, codeOf(rep))
	}
	if rep := r.loginAs(u, testPassword, testIP()); rep.code != 200 {
		t.Fatalf("another address: HTTP %d, want 200", rep.code)
	}
}

// Without IDENTITY_ABUSE_CONTROL nothing changes: wrong passwords stay 401.
func TestAbuse_OffByDefault(t *testing.T) {
	r := newRig(t)
	u, _ := r.person("off")
	for i := 0; i < 8; i++ {
		if rep := r.loginAs(u, "wrong", "198.51.100.1"); rep.code != 401 {
			t.Fatalf("failure %d with abuse control off: HTTP %d, want 401", i+1, rep.code)
		}
	}
	if rep := r.loginAs(u, testPassword, "198.51.100.1"); rep.code != 200 {
		t.Fatalf("right password: HTTP %d", rep.code)
	}
}
