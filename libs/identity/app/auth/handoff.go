package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"time"

	"github.com/awesome-goose/goose/types"
	identitydevicesession "github.com/thescaffold/gox-apps/libs/identity/app/devicesession"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/sso"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// Handing a sign-in over to another address of a workspace (pkg/entry, Rules.Handoff), where the
// browser does not share the session: a workspace's own domain, say. People sign in at the
// workspace's address on the host (Site.Home) and nowhere else, so passwords, codes and security
// keys are never asked for at the other one.
//
//	POST /handoff/start     {clientId, challenge}  at the other address  → {url}  (Home's page, ?request=)
//	POST /handoff/approve   {request}              at Home, signed in    → {url}  (the other address's page, #code=)
//	POST /handoff/exchange  {code, verifier}       at the other address  → a session, as after a sign-in
//
// The page that starts keeps a secret and sends its hash (challenge); only the browser that has
// the secret can finish, so a link made in one browser signs nobody in on another. The code works
// once, for a minute, at the address it was asked for from. Both addresses in these answers are
// the host's own record of where each request came to: a request names neither. The code travels
// in the fragment, which browsers send to no server, and no token is ever in a URL.
//
// The session made opens that workspace only, keeps what the first one proved (single sign-on,
// second factor), and ends with it: signing out of either signs out of both.

const (
	handoffTTL     = 10 * time.Minute // to sign in at Home
	handoffCodeTTL = time.Minute      // for the redirect back
)

// Whole classrooms share an address, and each arrival starts one.
var limitHandoff = abuse.Limit{Max: 300, Window: 10 * time.Minute, PerAddress: true}

// HandoffStartDto carries POST /handoff/start.
type HandoffStartDto struct {
	Ctx       ntxctx.NTXContext `context:"ntx"`
	Site      entry.Site        `context:"site"`
	ClientId  string            `json:"clientId"  binding:"required"`
	Challenge string            `json:"challenge" binding:"required"`
}

// HandoffApproveDto carries POST /handoff/approve.
type HandoffApproveDto struct {
	Ctx     ntxctx.NTXContext `context:"ntx"`
	Site    entry.Site        `context:"site"`
	Request string            `json:"request" binding:"required"`
}

// HandoffExchangeDto carries POST /handoff/exchange.
type HandoffExchangeDto struct {
	Ctx       ntxctx.NTXContext `context:"ntx"`
	Site      entry.Site        `context:"site"`
	Code      string            `json:"code"     binding:"required"`
	Verifier  string            `json:"verifier" binding:"required"`
	UserAgent string            `json:"userAgent"`
	Cookie    string            `header:"Cookie"`
}

func (c *AuthController) handoffReady() bool {
	r := entry.Current()
	return r != nil && r.Handoff != nil && c.db != nil && c.db.DB != nil && c.deviceSessionEntity != nil
}

// handsTo reports whether origin is, now, an address of the workspace people are handed to.
func handsTo(ctx context.Context, workspaceID, origin string) (bool, error) {
	return entry.Current().Handoff(ctx, workspaceID, origin)
}

func codeHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func handoffGone(title string) types.Output {
	return response.ErrorCode(title, "this sign-in ran out of time; start again", 410, "handoff_gone")
}

// HandoffStart is POST /handoff/start, at the address that needs a session.
func (c *AuthController) HandoffStart(dto *HandoffStartDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if !c.handoffReady() || dto.Site.WorkspaceID == "" || !dto.Site.Away() {
		return response.NotFound(title, "sign in at this address")
	}
	if out, bad := needClient(title, dto.ClientId); bad {
		return out
	}
	if !challengeRE.MatchString(dto.Challenge) {
		return response.ErrorCode(title, "a challenge is required: the base64url SHA-256 of a secret this page keeps", 400, "invalid")
	}
	ctx := context.Background()
	if out := c.limitAddress(ctx, "handoff", dto.Ctx, limitHandoff, title); out != nil {
		return out
	}
	if ok, err := handsTo(ctx, dto.Site.WorkspaceID, dto.Site.Origin); err != nil {
		return response.InternalServerError(title, "could not start sign-in")
	} else if !ok {
		return response.NotFound(title, "sign in at this address")
	}
	id, err := sso.Random(24)
	if err != nil {
		return response.InternalServerError(title, "could not start sign-in")
	}
	now := time.Now().UTC()
	_ = c.db.DB.Exec(`DELETE FROM "IdentityHandoffs" WHERE "expires_at" < ?`, now).Error
	if err := c.db.DB.Exec(`INSERT INTO "IdentityHandoffs" ("id", "workspace_id", "origin", "client_id", "challenge", "expires_at") VALUES (?, ?, ?, ?, ?, ?)`,
		id, dto.Site.WorkspaceID, dto.Site.Origin, dto.ClientId, dto.Challenge, now.Add(handoffTTL)).Error; err != nil {
		return response.InternalServerError(title, "could not start sign-in")
	}
	return response.Success(map[string]any{"url": dto.Site.Home + entry.HandoffPage() + "?request=" + url.QueryEscape(id)}, title, "ok", nil)
}

// HandoffApprove is POST /handoff/approve: the signed-in person goes on to the other address.
func (c *AuthController) HandoffApprove(dto *HandoffApproveDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if !c.handoffReady() || dto.Site.WorkspaceID == "" || dto.Site.Away() {
		return response.NotFound(title, "nothing to approve here")
	}
	sid := sessionOf(dto.Ctx)
	u, _ := c.userEntity.First(`"id" = ?`, dto.Ctx.UserID)
	if u == nil || sid == "" {
		return response.Unauthorized(title, "sign in first")
	}
	ctx := context.Background()
	ws := dto.Site.WorkspaceID
	if link, _ := c.ucwEntity.First(`"user_id" = ? AND "client_id" = ? AND "workspace_id" = ?`, u.Id, dto.Ctx.ClientID, ws); link == nil {
		return response.ErrorCode(title, "you are not in this organization", 403, "not_a_member")
	}
	if err := c.auth.MayOpen(ctx, u, ws, sid); err != nil {
		if out, ok := refused(title, err); ok {
			return out
		}
		return response.InternalServerError(title, "could not check this sign-in")
	}
	code, err := sso.Random(32)
	if err != nil {
		return response.InternalServerError(title, "could not finish the sign-in")
	}
	now := time.Now().UTC()
	// Asked for from this workspace, waiting still, and approved once.
	var origin string
	if err := c.db.DB.Raw(`UPDATE "IdentityHandoffs" SET "user_id" = ?, "session_id" = ?, "code_hash" = ?, "expires_at" = ?
		WHERE "id" = ? AND "workspace_id" = ? AND "client_id" = ? AND "code_hash" IS NULL AND "expires_at" > ? RETURNING "origin"`,
		u.Id, sid, codeHash(code), now.Add(handoffCodeTTL), dto.Request, ws, dto.Ctx.ClientID, now).Scan(&origin).Error; err != nil {
		return response.InternalServerError(title, "could not finish the sign-in")
	}
	if origin == "" {
		return handoffGone(title)
	}
	// The address may have stopped being the workspace's since: send nobody there.
	if ok, err := handsTo(ctx, ws, origin); err != nil || !ok {
		return handoffGone(title)
	}
	return response.Success(map[string]any{"url": origin + entry.HandoffPage() + "#code=" + url.QueryEscape(code)}, title, "ok", nil)
}

// HandoffExchange is POST /handoff/exchange: the code and the page's secret, for a session.
func (c *AuthController) HandoffExchange(dto *HandoffExchangeDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)
	if !c.handoffReady() || dto.Site.WorkspaceID == "" || !dto.Site.Away() {
		return handoffGone(title)
	}
	ctx := context.Background()
	// Taken whoever brings it: a code tried at the wrong address, or without the secret, is spent.
	var h struct {
		WorkspaceID, Origin, ClientID, Challenge, UserID, SessionID string
		ExpiresAt                                                   time.Time
	}
	if err := c.db.DB.Raw(`DELETE FROM "IdentityHandoffs" WHERE "code_hash" = ? RETURNING "workspace_id", "origin", "client_id", "challenge", "user_id", "session_id", "expires_at"`,
		codeHash(dto.Code)).Scan(&h).Error; err != nil {
		return response.InternalServerError(title, "could not finish the sign-in")
	}
	if h.UserID == "" || !h.ExpiresAt.After(time.Now()) || h.Origin != dto.Site.Origin || h.WorkspaceID != dto.Site.WorkspaceID {
		return handoffGone(title)
	}
	if !provesChallenge(h.Challenge, dto.Verifier) {
		return response.ErrorCode(title, "this sign-in was started in another browser; start again here", 401, "handoff_other_browser")
	}
	// The session it comes from, as it is now: signed out since, there is nothing to hand over.
	from, _ := c.deviceSessionEntity.First(`"id" = ? AND "user_id" = ? AND ("expires_at" IS NULL OR "expires_at" > timezone('UTC', now()))`, h.SessionID, h.UserID)
	u, _ := c.userEntity.First(`"id" = ?`, h.UserID)
	if from == nil || u == nil || !c.usable(u.Id) {
		return handoffGone(title)
	}
	if link, _ := c.ucwEntity.First(`"user_id" = ? AND "client_id" = ? AND "workspace_id" = ?`, u.Id, h.ClientID, h.WorkspaceID); link == nil {
		return response.ErrorCode(title, "you are not in this organization", 403, "not_a_member")
	}
	if err := c.auth.MayOpen(ctx, u, h.WorkspaceID, from.Id); err != nil {
		if out, ok := refused(title, err); ok {
			return out
		}
		return response.InternalServerError(title, "could not check this sign-in")
	}
	origin := signInOrigin{Bound: h.WorkspaceID, SSO: from.SsoWorkspaceId, Proof: from.SsoProof, Handed: from.Id}
	if from.SsoConnectionId != "" {
		origin.SAML = &ssoSession{ConnectionID: from.SsoConnectionId, NameID: from.SsoNameId, SessionIndex: from.SsoSessionIndex}
	}
	deviceID, sessionID := c.bootstrapDevice(u.Id, h.ClientID, dto.UserAgent, cookieValue(dto.Cookie, DeviceCookie), origin)
	if sessionID == "" {
		return response.InternalServerError(title, "the sign-in could not be completed")
	}
	// The second step passed there counts here, from when it was passed; and no longer life.
	if err := c.db.DB.Exec(`UPDATE "IdentityDeviceSessions" s SET "amr" = p."amr", "auth_time" = p."auth_time", "expires_at" = LEAST(s."expires_at", p."expires_at")
		FROM "IdentityDeviceSessions" p WHERE s."id" = ? AND p."id" = ?`, sessionID, from.Id).Error; err != nil {
		return response.InternalServerError(title, "the sign-in could not be completed")
	}
	access, refresh, err := c.auth.IssueTokens(u, h.ClientID, h.WorkspaceID, sessionID)
	if err != nil {
		return response.Unauthorized(title, "the sign-in could not be completed")
	}
	c.logDeviceLogin(deviceID, sessionID, dto.Ctx)
	return withDeviceCookie(response.Success(c.sessionPayload(u, h.ClientID, sessionID, dto.Site, map[string]any{
		"user":         maskUser(u),
		"accessToken":  access,
		"refreshToken": refresh,
	}), title, "signed in", nil), deviceID)
}

// endSources signs out of the sessions these were handed over from: whoever signs out at one
// address, on a shared computer say, is not a click away from being back in.
func (c *AuthController) endSources(rows []identitydevicesession.DeviceSession) error {
	for _, r := range rows {
		if r.HandedFrom == "" {
			continue
		}
		if _, err := c.deviceSessionEntity.Delete(`"id" = ? AND "user_id" = ?`, r.HandedFrom, r.UserId); err != nil {
			return err
		}
	}
	return nil
}
