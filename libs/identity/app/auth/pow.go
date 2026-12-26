package auth

import (
	"context"
	"errors"
	"time"

	"github.com/awesome-goose/goose/types"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/pow"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/username"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// Proof of work (pkg/pow). POST /pow/challenge hands out a challenge; with
// IDENTITY_POW_REQUIRED=true, POST /initiate (sign-up) and POST /otp (a
// passwordless code) need it solved: powChallenge and powSolution in the body,
// 400 proof_of_work_required without them, proof_of_work when they do not
// hold. A solved challenge is spent by one request.

var limitPow = abuse.Limit{Max: 30, Window: 10 * time.Minute, PerAddress: true}

// PowChallengeDto carries POST /pow/challenge.
type PowChallengeDto struct {
	Ctx  ntxctx.NTXContext `context:"ntx"`
	Site entry.Site        `context:"site"`
}

// PowChallenge hands out a proof-of-work challenge. They are counted by address, but not where people
// sign in with a username: a class signs in there at once from one address, and one of them asking
// for challenges would keep the others out. What a challenge costs is its solution.
func (c *AuthController) PowChallenge(dto *PowChallengeDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	named := false
	if c.usernamesHere(dto.Site) {
		var err error
		if named, err = username.New(c.db.DB).Any(context.Background(), dto.Site.WorkspaceID); err != nil {
			return c.busy(title)
		}
	}
	if !named {
		if out := c.limitAddress(context.Background(), "pow", dto.Ctx, limitPow, title); out != nil {
			return out
		}
	}
	challenge, bits, exp, err := pow.Issue(c.auth.DerivedKey("pow"), time.Now())
	if err != nil {
		return response.InternalServerError(title, "the check could not be made")
	}
	return response.Success(map[string]any{
		"challenge": challenge, "bits": bits, "expiresAt": exp, "required": pow.Required(),
		"algorithm": "sha256", "rule": "find a solution s such that SHA-256(challenge + \":\" + s) starts with `bits` zero bits",
	}, title, "", nil)
}

// requirePow checks and spends a solved challenge when IDENTITY_POW_REQUIRED
// is on; the output is set when the request must stop.
func (c *AuthController) requirePow(challenge, solution, title string) types.Output {
	if !pow.Required() {
		return nil
	}
	now := time.Now()
	exp, err := pow.Verify(c.auth.DerivedKey("pow"), challenge, solution, now)
	if err != nil {
		code := "proof_of_work"
		if errors.Is(err, pow.ErrMissing) {
			code = "proof_of_work_required"
		}
		return response.ErrorCode(title, err.Error(), 400, code)
	}
	if c.db == nil {
		return response.Error(title, "please try again shortly", 503)
	}
	switch err := pow.Spend(context.Background(), c.db.DB, challenge, exp, now); {
	case errors.Is(err, pow.ErrSpent):
		return response.ErrorCode(title, err.Error(), 400, "proof_of_work")
	case err != nil:
		return response.Error(title, "please try again shortly", 503)
	}
	return nil
}
