package tests

import (
	"testing"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/pow"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
)

func (r *rig) powChallenge() string {
	r.t.Helper()
	rep := decode(r.t, r.ctl.PowChallenge(&auth.PowChallengeDto{Ctx: ntxctx.NTXContext{IP: testIP()}}))
	ch, _ := rep.data()["challenge"].(string)
	if rep.code != 200 || ch == "" {
		r.t.Fatalf("pow/challenge: HTTP %d %v", rep.code, rep.body)
	}
	return ch
}

func (r *rig) initiate(email, challenge, solution string) reply {
	r.t.Helper()
	return decode(r.t, r.ctl.Initiate(&auth.InitiateDto{Ref: email, Type: "email", ClientId: r.client, PowChallenge: challenge, PowSolution: solution}))
}

func newEmail() string { return "pow-" + uuid.NewString()[:8] + "@example.test" }

func TestPow_SignUpNeedsASolvedChallengeWhenRequired(t *testing.T) {
	t.Setenv(pow.RequiredEnv, "true")
	t.Setenv(pow.BitsEnv, "8")
	r := newRig(t)
	if rep := r.initiate(newEmail(), "", ""); rep.code != 400 || codeOf(rep) != "proof_of_work_required" {
		t.Fatalf("no proof: HTTP %d code %q, want 400 proof_of_work_required", rep.code, codeOf(rep))
	}
	ch := r.powChallenge()
	if rep := r.initiate(newEmail(), ch, "not-a-solution"); rep.code != 400 || codeOf(rep) != "proof_of_work" {
		t.Fatalf("wrong solution: HTTP %d code %q, want 400 proof_of_work", rep.code, codeOf(rep))
	}
	sol := pow.Solve(ch)
	if rep := r.initiate(newEmail(), ch, sol); rep.code != 200 {
		t.Fatalf("solved: HTTP %d %v, want 200", rep.code, rep.body)
	}
	if rep := r.initiate(newEmail(), ch, sol); rep.code != 400 || codeOf(rep) != "proof_of_work" {
		t.Fatalf("the same solution again: HTTP %d code %q, want 400 proof_of_work", rep.code, codeOf(rep))
	}
}

func TestPow_APasswordlessCodeNeedsOneWhenRequired(t *testing.T) {
	t.Setenv(pow.RequiredEnv, "true")
	t.Setenv(pow.BitsEnv, "8")
	r := newRig(t)
	if rep := decode(t, r.ctl.OtpRequest(&auth.OtpRequestDto{Ref: newEmail(), ClientId: r.client})); rep.code != 400 || codeOf(rep) != "proof_of_work_required" {
		t.Fatalf("no proof: HTTP %d code %q", rep.code, codeOf(rep))
	}
	ch := r.powChallenge()
	if rep := decode(t, r.ctl.OtpRequest(&auth.OtpRequestDto{Ref: newEmail(), ClientId: r.client, PowChallenge: ch, PowSolution: pow.Solve(ch)})); rep.code != 200 {
		t.Fatalf("solved: HTTP %d %v", rep.code, rep.body)
	}
}

func TestPow_NotAskedForByDefault(t *testing.T) {
	r := newRig(t)
	if rep := r.initiate(newEmail(), "", ""); rep.code != 200 {
		t.Fatalf("sign-up without a proof, IDENTITY_POW_REQUIRED unset: HTTP %d %v", rep.code, rep.body)
	}
}
