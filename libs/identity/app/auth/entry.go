package auth

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/awesome-goose/goose/types"
	identityuser "github.com/thescaffold/gox-apps/libs/identity/app/user"
	identityworkspace "github.com/thescaffold/gox-apps/libs/identity/app/workspace"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/sso"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	coreresponse "github.com/thescaffold/gox-packages/libs/core/response"
)

// Which workspace a sign-in opens (pkg/entry). Without the host's rules every function here
// gives what identity always did: the person's first workspace, and nothing refused.

// signInOrigin is how a device session came to be, beyond a password or a code of the person's
// own. It is kept with a sign-in that waits for its second factor.
type signInOrigin struct {
	// Bound is the only workspace the session opens; SSO the one whose single sign-on made it.
	Bound string `json:"b,omitempty"`
	SSO   string `json:"s,omitempty"`
	// Proof is the settings that single sign-on worked with (sso.Connection.Fingerprint).
	Proof string `json:"p,omitempty"`
	// SAML names the session to the identity provider, for single logout.
	SAML *ssoSession `json:"l,omitempty"`
	// Handed is the session it was handed over from (handoff.go).
	Handed string `json:"h,omitempty"`
	// Username: made with a username and PIN (username.go). Keep: the person's own browser.
	Username bool `json:"u,omitempty"`
	Keep     bool `json:"k,omitempty"`
}

func (o signInOrigin) carry() string {
	if o == (signInOrigin{}) {
		return ""
	}
	b, _ := json.Marshal(o)
	return string(b)
}

// originFrom reads carry's record. One that cannot be read is an error: a session must not
// lose what limits it.
func originFrom(carry string) (o signInOrigin, err error) {
	if carry != "" {
		err = json.Unmarshal([]byte(carry), &o)
	}
	return o, err
}

// renewSession makes an existing device session a new sign-in's, in one statement: what the
// last one recorded (its single sign-on, its second step, its workspace) never outlives it. Under
// entry.Rules.Across it stays with the sign-in it was opened from while that one lasts: signing in
// again there, with the workspace's single sign-on say, still ends when the person signs out.
func (c *AuthController) renewSession(id string, clientID *string, expires time.Time, from signInOrigin) error {
	s := from.SAML
	if s == nil {
		s = &ssoSession{}
	}
	return c.db.DB.Exec(`UPDATE "IdentityDeviceSessions" s SET "expires_at" = ?, "client_id" = COALESCE(?, "client_id"), "updated_at" = ?,
		"amr" = '', "auth_time" = NULL, "sso_connection_id" = ?, "sso_name_id" = ?, "sso_session_index" = ?,
		"bound_workspace_id" = ?, "sso_workspace_id" = ?, "sso_proof" = ?,
		"handed_from" = CASE WHEN ? THEN coalesce((SELECT p."id" FROM "IdentityDeviceSessions" p WHERE p."id" = s."handed_from" AND p."deleted_at" IS NULL), '') ELSE ? END
		WHERE s."id" = ?`,
		expires, clientID, time.Now().UTC(), s.ConnectionID, s.NameID, s.SessionIndex, from.Bound, from.SSO, from.Proof, entry.Across() && from.Handed == "", from.Handed, id).Error
}

// mayOpen reports whether session sid may open workspaceID, and why not.
func (c *AuthController) mayOpen(u *identityuser.User, workspaceID, sid string) (reason string, ok bool) {
	err := c.auth.MayOpen(context.Background(), u, workspaceID, sid)
	var r *entry.Refusal
	switch {
	case err == nil:
		return "", true
	case errors.As(err, &r):
		return r.Reason, false
	}
	return "", false
}

// startWorkspace is the workspace a new session's token is for: the one whose address the
// person signs in at when it is theirs, else their first; under the host's rules, only one the
// session may open ("" when there is none).
func (c *AuthController) startWorkspace(u *identityuser.User, clientID, sid string, site entry.Site) string {
	for _, w := range siteFirst(c.workspacesForUser(u.Id, clientID), site) {
		if _, ok := c.mayOpen(u, w.Id, sid); ok {
			return w.Id
		}
	}
	return ""
}

func siteFirst(ws []identityworkspace.Workspace, site entry.Site) []identityworkspace.Workspace {
	for i := range ws {
		if site.WorkspaceID != "" && ws[i].Id == site.WorkspaceID && i > 0 {
			out := append([]identityworkspace.Workspace{ws[i]}, ws[:i]...)
			return append(out, ws[i+1:]...)
		}
	}
	return ws
}

// refused answers an error of the token service: a workspace the session may not open says why.
func refused(title string, err error) (types.Output, bool) {
	var r *entry.Refusal
	if !errors.As(err, &r) {
		return nil, false
	}
	return coreresponse.ErrorDetails(title, r.Error(), 403, r.Reason, map[string]any{"workspaceId": r.WorkspaceID}), true
}

// ssoRequired reports whether a sign-in with ref (a password, a code) is refused because its
// company signs in with single sign-on. Under the host's rules that is the site's workspace's
// choice, for its own site: elsewhere the person signs in, and that workspace stays shut to them.
func (c *AuthController) ssoRequired(ref string, site entry.Site) bool {
	ctx := context.Background()
	if !entry.On() {
		return sso.Enforced(ctx, ref)
	}
	must, err := sso.EnforcedIn(ctx, site.WorkspaceID, ref)
	return err != nil || must
}

// boundTo is the only workspace the caller's session opens, or "".
func boundTo(ntx ntxctx.NTXContext) string {
	s, _ := ntx.User["bound"].(string)
	return s
}

// ownSignIn refuses a session that opens one workspace only (pkg/entry): it proves the person to
// that workspace, not to the account all their workspaces share.
type ownSignIn struct{}

func (m *ownSignIn) Handle(ctx types.Context) error {
	if boundTo(ntxctx.Get(ctx)) == "" {
		return nil
	}
	out := ownSignInNeeded("identity")
	b, err := json.Marshal(out.Data())
	if err != nil {
		return err
	}
	_ = ctx.Response().Write(types.SerialTypeObject, b, out.Code())
	return errOwnSignIn
}

var errOwnSignIn = errors.New("sign in with your own password or code")

func ownSignInNeeded(title string) types.Output {
	return coreresponse.ErrorCode(title, "this sign-in only opens one organization; to change your account, sign in with your own password or an emailed code", 403, "own_sign_in_required")
}

// RequireOwnSignIn is RequireUser for what belongs to the account itself.
func RequireOwnSignIn() []types.Middleware { return append(requireUser(), &ownSignIn{}) }

// mayEnrol reports whether the caller may add a first second factor. A session bound to one
// workspace may only for someone who belongs to no other: the factor guards the account
// everywhere, and that workspace's identity provider must not choose it.
func (c *AuthController) mayEnrol(ntx ntxctx.NTXContext) bool {
	ws := boundTo(ntx)
	if ws == "" {
		return true
	}
	if on, err := c.mfa.Enrolled(context.Background(), ntx.UserID); err != nil || on {
		return on && err == nil // enrolled: they prove a factor they have
	}
	var n int64
	err := c.db.DB.Raw(`SELECT count(*) FROM "IdentityUserClientWorkspaces" WHERE "user_id" = ? AND "workspace_id" <> ? AND "deleted_at" IS NULL`, ntx.UserID, ws).Scan(&n).Error
	return err == nil && n == 0
}

// takeCached reads a single-use entry: of two callers, one gets it.
func (c *AuthController) takeCached(key string) (string, bool) {
	raw := c.cache.Getset(key, "", time.Second)
	c.cache.Del(key)
	return raw, raw != ""
}
