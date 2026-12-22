package auth

import (
	"context"
	"strings"
	"time"

	"github.com/awesome-goose/goose/types"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// Abuse control (pkg/abuse), on with IDENTITY_ABUSE_CONTROL=true.
//
// Per address: sign-in, sign-up, the passwordless and reset code requests, and
// the answers to codes are capped (the limits below). Per sign-in name: failed
// passwords lock the name typed, with back-off; a success, or a password reset,
// clears it. Refusals are 429 with a Retry-After header and the wait in words
// (codes rate_limited and locked).
//
// The address is the client's (ntxctx.RequestInfo: set TRUSTED_PROXIES behind a
// proxy); without one every caller shares a bucket, and IDENTITY_IP_LIMIT_FACTOR
// raises the per-address limits.

var (
	limitLogin  = abuse.Limit{Max: 30, Window: 10 * time.Minute, PerAddress: true}
	limitSignUp = abuse.Limit{Max: 10, Window: time.Hour, PerAddress: true}
	limitSend   = abuse.Limit{Max: 20, Window: time.Hour, PerAddress: true}
	limitAnswer = abuse.Limit{Max: 60, Window: 10 * time.Minute, PerAddress: true}
	limitReset  = abuse.Limit{Max: 20, Window: time.Hour, PerAddress: true}
)

// address is the caller's address as the limits see it.
func address(ctx ntxctx.NTXContext) string {
	if ip := strings.TrimSpace(ctx.IP); ip != "" {
		return ip
	}
	return "direct"
}

// tooMany is a 429 with a Retry-After header and the wait in words.
func tooMany(title, code, message string, wait time.Duration) types.Output {
	out := response.ErrorCode(title, message+"; try again in "+abuse.Wait(wait), 429, code)
	out.Headers()["Retry-After"] = abuse.RetryAfter(wait)
	return out
}

// limitAddress counts one use of action from the caller's address; the output
// is set when it is refused.
func (c *AuthController) limitAddress(ctx context.Context, action string, n ntxctx.NTXContext, l abuse.Limit, title string) types.Output {
	if c.abuse == nil {
		return nil
	}
	ok, wait, err := c.abuse.Hit(ctx, "addr:"+action+":"+address(n), l)
	if err != nil {
		return response.Error(title, "please try again shortly", 503)
	}
	if !ok {
		return tooMany(title, "rate_limited", "too many requests", wait)
	}
	return nil
}

// signInKey is the lockout key of a sign-in name, as typed.
func signInKey(handle string) string { return "signin:" + strings.ToLower(strings.TrimSpace(handle)) }

// lockedOut is set when key is locked.
func (c *AuthController) lockedOut(ctx context.Context, key, title string) types.Output {
	if c.abuse == nil {
		return nil
	}
	wait, err := c.abuse.Locked(ctx, key)
	if err != nil {
		return response.Error(title, "please try again shortly", 503)
	}
	if wait > 0 {
		return tooMany(title, "locked", "too many wrong passwords; if you have forgotten yours, reset it", wait)
	}
	return nil
}

// failed records a failure for key. The output is set when the failure locks
// it; otherwise the caller answers as it would have.
func (c *AuthController) failed(ctx context.Context, key, title string) types.Output {
	if c.abuse == nil {
		return nil
	}
	wait, err := c.abuse.Fail(ctx, key)
	if err != nil || wait <= 0 {
		return nil
	}
	return tooMany(title, "locked", "too many wrong passwords; if you have forgotten yours, reset it", wait)
}

// succeeded clears the failures of every key.
func (c *AuthController) succeeded(ctx context.Context, keys ...string) {
	if c.abuse == nil {
		return
	}
	for _, k := range keys {
		_ = c.abuse.Clear(ctx, k)
	}
}
