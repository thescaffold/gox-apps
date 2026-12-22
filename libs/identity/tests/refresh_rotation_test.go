package tests

import (
	"testing"

	identitypkg "github.com/thescaffold/gox-apps/libs/identity/pkg"
)

func TestRefreshRotation_EachTokenWorksOnceAndAReuseEndsTheSignIn(t *testing.T) {
	t.Setenv(identitypkg.RotationEnv, "true")
	r := newRig(t)
	ada, _ := r.person("rotate")
	first := refreshTokenOf(t, r.login(ada, ""))

	rep := r.refresh(first)
	second, _ := rep.data()["refreshToken"].(string)
	if rep.code != 200 || second == "" || second == first {
		t.Fatalf("rotate: HTTP %d %v; want a new refresh token", rep.code, rep.body)
	}
	third, _ := r.refresh(second).data()["refreshToken"].(string)
	if third == "" {
		t.Fatal("the rotated token did not rotate again")
	}
	// The first token comes back: someone holds a copy. It is refused, and so
	// is every token of that sign-in, the newest included.
	if rep := r.refresh(first); rep.code != 401 {
		t.Fatalf("a spent token: HTTP %d, want 401", rep.code)
	}
	if rep := r.refresh(third); rep.code != 401 {
		t.Fatalf("the family's newest token after a reuse: HTTP %d, want 401", rep.code)
	}
}

func TestRefreshRotation_AnIdleTokenIsRefused(t *testing.T) {
	t.Setenv(identitypkg.RotationEnv, "true")
	t.Setenv(identitypkg.RefreshIdleEnv, "14")
	r := newRig(t)
	ada, _ := r.person("idle")
	tok := refreshTokenOf(t, r.login(ada, ""))
	r.db.Exec(`UPDATE "IdentityTokens" SET last_used_at = now() - interval '15 days' WHERE user_id = ? AND type = 'refresh'`, ada.Id)
	if rep := r.refresh(tok); rep.code != 401 {
		t.Fatalf("a token unused for 15 days: HTTP %d, want 401", rep.code)
	}
}

// Off by default: the same refresh token keeps working and none is handed out.
func TestRefreshRotation_OffByDefault(t *testing.T) {
	r := newRig(t)
	ada, _ := r.person("norotate")
	tok := refreshTokenOf(t, r.login(ada, ""))
	for i := 0; i < 2; i++ {
		rep := r.refresh(tok)
		if _, has := rep.data()["refreshToken"]; rep.code != 200 || has {
			t.Fatalf("refresh %d: HTTP %d %v", i+1, rep.code, rep.body)
		}
	}
}
