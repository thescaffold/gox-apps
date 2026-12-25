package auth

import (
	"os"
	"strings"

	"github.com/awesome-goose/goose/types"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/revocation"
	coreauth "github.com/thescaffold/gox-packages/libs/core/auth"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/utils"
)

// jwtSecret mirrors identity/pkg's AuthService.jwtSecret() exactly (same env
// var, same "changeme" fallback) — duplicated rather than exported from pkg
// because pkg's copy is a private method on AuthService, and tokens signed
// by AuthService.Login/IssueTokensByHandle must be verified with the same
// secret this middleware checks them against.
func jwtSecret() string {
	if v := os.Getenv("JWT_SECRET"); v != "" {
		return v
	}
	return "changeme"
}

// claimsToContext runs after coreauth.AuthMiddleware has verified the Bearer
// JWT and stored its claims; it derives a trusted NTXContext from those
// verified claims and stores it the way the `context:"ntx"` DTO tag expects
// (ntxctx.Get/Set, gox-packages/core/context). This is the safe half of
// wiring authenticated identity into a handler: gox-packages/core/context's
// own Middleware parses x-ntx-* headers directly off the incoming request
// with no verification at all — fine for trusted service-to-service calls,
// but never safe to mount on a public-facing route, since any client could
// set x-ntx-user-id themselves and impersonate another user. Deriving
// NTXContext.UserID/ClientID from AuthMiddleware's already-verified JWT
// claims instead removes that hole for the one route pair (GET/PATCH
// /attributes) that needs a real authenticated user.
type claimsToContext struct{}

func (m *claimsToContext) Handle(ctx types.Context) error {
	claims := coreauth.GetClaims(ctx)
	ntx := ntxctx.NTXContext{}
	if claims != nil {
		if v, ok := claims["sub"].(string); ok {
			ntx.UserID = v
		}
		if v, ok := claims["clientId"].(string); ok {
			ntx.ClientID = v
		}
		if v, ok := claims["workspaceId"].(string); ok {
			ntx.WorkspaceID = v
		}
		// The device session the token belongs to (V0-15): "this session" in Account › Sessions.
		if v, ok := claims["sid"].(string); ok && v != "" {
			ntx.User = utils.KeyValue{"sid": v}
			// The one workspace the session opens (pkg/entry).
			if b, _ := claims["bound"].(string); b != "" {
				ntx.User["bound"] = b
			}
		}
	}
	ntx.IP = ntxctx.ClientIP(ctx)
	ntxctx.Set(ctx, ntx)
	return nil
}

// sessionOf is the device session id a verified token named ("" for none).
func sessionOf(ntx ntxctx.NTXContext) string {
	s, _ := ntx.User["sid"].(string)
	return s
}

// requestInfo gives a public route the request's own facts (the client's address) in its
// NTXContext, nothing from headers a client could forge (ntxctx.RequestInfo): sign-ins record
// where a session was opened.
//
// It also finds the workspace whose address the request came to (entry.Site), for hosts that
// have such addresses.
func requestInfo() []types.Middleware {
	return []types.Middleware{&ntxctx.RequestInfo{}, &entry.FindSite{}}
}

// signIn is requestInfo for a route that signs someone in or takes what does: only at the address
// people sign in at (entry.AtHome).
func signIn() []types.Middleware { return append(requestInfo(), &entry.AtHome{}) }

// RequireUser is requireUser for routes outside this package (the keys routes).
func RequireUser() []types.Middleware { return requireUser() }

// requireUser is the middleware pair every authenticated route in this
// package applies: verify the Bearer JWT, then translate its claims into
// the NTXContext handlers read via dto.Ctx.
func requireUser() []types.Middleware {
	return []types.Middleware{
		&coreauth.AuthMiddleware{SecretFn: jwtSecret, Revoked: revocation.Check},
		&claimsToContext{},
	}
}

// optionalClaimsToContext fills the NTXContext from a Bearer token when one is
// sent and valid, and otherwise leaves it empty rather than refusing the
// request. Sign-out needs this: it is asked from the sign-in screens, by a
// browser that may hold nothing but its device cookie.
type optionalClaimsToContext struct{}

func (m *optionalClaimsToContext) Handle(ctx types.Context) error {
	ntx := ntxctx.NTXContext{}
	if vs := ctx.Request().Headers()["Authorization"]; len(vs) > 0 {
		// The scheme is case-insensitive (RFC 7235); browsers' interceptors
		// commonly send "bearer".
		if h := vs[0]; len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
			token := strings.TrimSpace(h[7:])
			if claims, err := coreauth.Verify(token, jwtSecret()); err == nil && !revocation.Check(claims) {
				if v, ok := claims["sub"].(string); ok {
					ntx.UserID = v
				}
				if v, ok := claims["clientId"].(string); ok {
					ntx.ClientID = v
				}
				if v, ok := claims["workspaceId"].(string); ok {
					ntx.WorkspaceID = v
				}
				if v, ok := claims["sid"].(string); ok && v != "" {
					ntx.User = utils.KeyValue{"sid": v}
					if b, _ := claims["bound"].(string); b != "" {
						ntx.User["bound"] = b
					}
				}
			}
		}
	}
	ntxctx.Set(ctx, ntx)
	return nil
}

// optionalUser is requireUser's lenient sibling (see optionalClaimsToContext).
func optionalUser() []types.Middleware {
	return []types.Middleware{&optionalClaimsToContext{}, &entry.FindSite{}}
}
