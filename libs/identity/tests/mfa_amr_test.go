package tests

import (
	"context"
	"testing"

	coreauth "github.com/thescaffold/gox-packages/libs/core/auth"

	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
)

// claimsOf are a token's verified claims.
func claimsOf(t *testing.T, token string) map[string]any {
	t.Helper()
	claims, err := coreauth.Verify(token, "changeme")
	if err != nil {
		t.Fatal(err)
	}
	return claims
}

// amrOf is a token's amr claim, joined ("" for none).
func amrOf(t *testing.T, token string) string {
	t.Helper()
	raw, _ := claimsOf(t, token)["amr"].([]any)
	out := ""
	for i, v := range raw {
		if i > 0 {
			out += ","
		}
		out += v.(string)
	}
	return out
}

func authTimeOf(t *testing.T, token string) int64 {
	t.Helper()
	v, _ := claimsOf(t, token)["auth_time"].(float64)
	return int64(v)
}

// A session's tokens say how its second step was passed and when (amr, auth_time), a re-mint
// keeps them, re-verifying renews them (POST /mfa/reauth), and a sign-in that passes no second
// step on the same device carries none.
func TestMfa_SessionTokensCarryTheSecondStep(t *testing.T) {
	r := newMfaRig(t)
	ada, ws := r.person("ada")
	secret, codes := r.enroll(ada, ws)

	done := r.verify(challengeOf(t, r.login(ada, "")), auth.MfaVerifyDto{Code: r.code(secret)})
	if done.code != 200 {
		t.Fatalf("second step: %d %v", done.code, done.body)
	}
	cookie := "x_ntx_device_id=" + deviceFrom(t, done)
	access, _ := done.data()["accessToken"].(string)
	refresh, _ := done.data()["refreshToken"].(string)
	if got := amrOf(t, access); got != "otp" {
		t.Fatalf("amr after an authenticator code = %q", got)
	}
	signedAt := r.clk.now().Unix()
	if got := authTimeOf(t, access); got != signedAt {
		t.Fatalf("auth_time = %d, want %d", got, signedAt)
	}
	if got := amrOf(t, refresh); got != "otp" {
		t.Errorf("the refresh token's amr = %q", got)
	}

	// Re-verifying later renews the method and the time, in a fresh token for the same session.
	r.clk.step()
	ctx := as(t, access)
	step := decode(t, r.ctl.MfaStepUp(&auth.MfaDto{Ctx: ctx})).data()["challenge"].(string)
	re := decode(t, r.ctl.MfaReauth(&auth.MfaProofDto{Ctx: ctx, Challenge: step, RecoveryCode: codes[0]}))
	if re.code != 200 {
		t.Fatalf("reauth: %d %v", re.code, re.body)
	}
	fresh, _ := re.data()["accessToken"].(string)
	if amrOf(t, fresh) != "recovery" || authTimeOf(t, fresh) != r.clk.now().Unix() || sidOf(t, fresh) != sidOf(t, access) {
		t.Fatalf("after reauth: amr %q auth_time %d sid %s", amrOf(t, fresh), authTimeOf(t, fresh), sidOf(t, fresh))
	}
	if again := decode(t, r.ctl.MfaReauth(&auth.MfaProofDto{Ctx: ctx, Challenge: step, Code: r.code(secret)})); again.code == 200 {
		t.Error("a step-up challenge renewed the session twice")
	}
	if none := decode(t, r.ctl.MfaReauth(&auth.MfaProofDto{Ctx: ctxOf(ada, ws), Challenge: step, Code: r.code(secret)})); none.code != 400 {
		t.Errorf("reauth without a session: %d %v", none.code, none.body)
	}

	// Without a second factor any more, a sign-in on the same device carries no amr.
	st, _ := r.svc.Status(context.Background(), ada.Id)
	r.clk.step()
	rm := decode(t, r.ctl.MfaStepUp(&auth.MfaDto{Ctx: ctx})).data()["challenge"].(string)
	if out := decode(t, r.ctl.MfaRemove(&auth.MfaProofDto{Ctx: ctx, Id: st.TOTPFactorID, Challenge: rm, Code: r.code(secret)})); out.code != 200 {
		t.Fatalf("remove: %d %v", out.code, out.body)
	}
	plain := r.login(ada, cookie)
	tok, _ := plain.data()["accessToken"].(string)
	if tok == "" {
		t.Fatalf("plain sign-in: %v", plain.body)
	}
	if sidOf(t, tok) != sidOf(t, access) {
		t.Fatalf("the same device should reuse its session")
	}
	if got := amrOf(t, tok); got != "" || authTimeOf(t, tok) != 0 {
		t.Errorf("a sign-in with no second step kept amr %q", got)
	}
}
