package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"time"

	"github.com/awesome-goose/goose/types"
	identitydevicesession "github.com/thescaffold/gox-apps/libs/identity/app/devicesession"
	identityuser "github.com/thescaffold/gox-apps/libs/identity/app/user"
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
//
// Under Rules.Across a person also goes from one workspace to another of theirs. The address they
// want asks for the handover and names the one they are signed in at:
//
//	POST /handoff/start     {clientId, challenge, from}  at the workspace wanted  → {url}  (?request=&to=)
//	POST /handoff/approve   {request, workspaceId}       where they are signed in → {url}  (#code=)
//	POST /handoff/exchange  {code, verifier}             at the workspace wanted  → a session
//
// Approving names the workspace the page showed, so a request made for another is not approved by
// it. The session made there is the person's own, like the one it came from, and every session of
// one sign-in names the first (handed_from): signing out of any ends them all. A second step the
// workspace asks for is asked there, as after a password; one that requires its own single
// sign-on, or a session made by another workspace's, is refused and the person signs in there.
//
// That sign-in belongs with the one they came from: whoever signs out of either on a shared
// computer means both. So the refusal's details carry a url as well, the workspace's page with
// #link=<code>. It opens nothing. Once they have signed in there, that page calls
//
//	POST /handoff/link      {code, verifier}             with the new session → the two end together

const (
	handoffTTL     = 10 * time.Minute // to sign in at Home
	handoffCodeTTL = time.Minute      // for the redirect back
	handoffLinkTTL = 30 * time.Minute // to sign in at the other workspace, its own way
)

// Whole classrooms share an address, and each arrival starts one.
var limitHandoff = abuse.Limit{Max: 300, Window: 10 * time.Minute, PerAddress: true}

// HandoffStartDto carries POST /handoff/start.
type HandoffStartDto struct {
	Ctx       ntxctx.NTXContext `context:"ntx"`
	Site      entry.Site        `context:"site"`
	ClientId  string            `json:"clientId"  binding:"required"`
	Challenge string            `json:"challenge" binding:"required"`
	// From is where the person is signed in already (entry.Rules.Across): a workspace's id, or
	// "host" for the host's own address.
	From string `json:"from"`
}

// HandoffApproveDto carries POST /handoff/approve.
type HandoffApproveDto struct {
	Ctx     ntxctx.NTXContext `context:"ntx"`
	Site    entry.Site        `context:"site"`
	Request string            `json:"request" binding:"required"`
	// WorkspaceId is the workspace to go on to when it is not this address's (entry.Rules.Across).
	WorkspaceId string `json:"workspaceId"`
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

// HandoffLinkDto carries POST /handoff/link.
type HandoffLinkDto struct {
	Ctx      ntxctx.NTXContext `context:"ntx"`
	Site     entry.Site        `context:"site"`
	Code     string            `json:"code"     binding:"required"`
	Verifier string            `json:"verifier" binding:"required"`
}

func (c *AuthController) handoffReady() bool {
	r := entry.Current()
	return r != nil && r.Handoff != nil && c.db != nil && c.db.DB != nil && c.deviceSessionEntity != nil
}

// handsTo reports whether origin is, now, an address of the workspace people are handed to.
func handsTo(ctx context.Context, workspaceID, origin string) (bool, error) {
	return entry.Current().Handoff(ctx, workspaceID, origin)
}

// mayArrive is MayOpen for a session about to be made at the workspace's own sign-in address: a
// second step it asks for is asked there, so only the other reasons stand in the way.
func (c *AuthController) mayArrive(ctx context.Context, u *identityuser.User, workspaceID, sid string) error {
	err := c.auth.MayOpen(ctx, u, workspaceID, sid)
	var r *entry.Refusal
	if errors.As(err, &r) && (r.Reason == entry.ReasonSetup || r.Reason == entry.ReasonSecond) {
		return nil
	}
	return err
}

func codeHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// linkHash is codeHash for a code that only joins two sign-ins (HandoffLink). No codeHash looks
// like it, so it is never taken for one that makes a session.
func linkHash(code string) string { return "l" + codeHash(code)[1:] }

// allow records that u's session sid answers request, asked for by workspaceID, and gives the
// address that asked; "" when there is no such request waiting. It is answered once.
func (c *AuthController) allow(request, workspaceID, clientID, userID, sid, hash string, ttl time.Duration) (origin string, err error) {
	now := time.Now().UTC()
	err = c.db.DB.Raw(`UPDATE "IdentityHandoffs" SET "user_id" = ?, "session_id" = ?, "code_hash" = ?, "expires_at" = ?
		WHERE "id" = ? AND "workspace_id" = ? AND "client_id" = ? AND "code_hash" IS NULL AND "expires_at" > ? RETURNING "origin"`,
		userID, sid, hash, now.Add(ttl), request, workspaceID, clientID, now).Scan(&origin).Error
	return origin, err
}

// signInThere answers a refusal to go on to a workspace that asks for a sign-in of its own, with
// the page that joins that sign-in to this one (HandoffLink). Without one it is the refusal alone.
func (c *AuthController) signInThere(ctx context.Context, title string, dto *HandoffApproveDto, r *entry.Refusal, userID, sid string) types.Output {
	plain, _ := refused(title, r)
	code, err := sso.Random(32)
	if err != nil {
		return plain
	}
	origin, err := c.allow(dto.Request, r.WorkspaceID, dto.Ctx.ClientID, userID, sid, linkHash(code), handoffLinkTTL)
	if err != nil || origin == "" || origin != entry.OriginOf(ctx, r.WorkspaceID) {
		return plain
	}
	if ok, err := handsTo(ctx, r.WorkspaceID, origin); err != nil || !ok {
		return plain
	}
	return response.ErrorDetails(title, r.Error(), 403, r.Reason, map[string]any{
		"workspaceId": r.WorkspaceID, "url": origin + entry.HandoffPage() + "#link=" + url.QueryEscape(code)})
}

func handoffGone(title string) types.Output {
	return response.ErrorCode(title, "this sign-in ran out of time; start again", 410, "handoff_gone")
}

// HandoffStart is POST /handoff/start, at the address that needs a session.
func (c *AuthController) HandoffStart(dto *HandoffStartDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	// At an address of the workspace's own people sign in at its Home; anywhere else, only
	// someone signed in at another address has something to hand over.
	across := entry.Across() && !dto.Site.Away() && dto.From != "" && dto.From != dto.Site.WorkspaceID
	if !c.handoffReady() || dto.Site.WorkspaceID == "" || !(dto.Site.Away() || across) {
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
	source, to := dto.Site.Home, ""
	if across {
		if source, to = entry.SourceOf(ctx, dto.From), "&to="+url.QueryEscape(dto.Site.WorkspaceID); source == "" || source == dto.Site.Origin {
			return response.NotFound(title, "sign in at this address")
		}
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
	return response.Success(map[string]any{"url": source + entry.HandoffPage() + "?request=" + url.QueryEscape(id) + to}, title, "ok", nil)
}

// HandoffApprove is POST /handoff/approve: the signed-in person goes on to the other address.
func (c *AuthController) HandoffApprove(dto *HandoffApproveDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	ws := dto.Site.WorkspaceID
	across := entry.Across() && dto.WorkspaceId != "" && dto.WorkspaceId != ws
	if across {
		ws = dto.WorkspaceId
	}
	if !c.handoffReady() || ws == "" || dto.Site.Away() {
		return response.NotFound(title, "nothing to approve here")
	}
	sid := sessionOf(dto.Ctx)
	u, _ := c.userEntity.First(`"id" = ?`, dto.Ctx.UserID)
	if u == nil || sid == "" {
		return response.Unauthorized(title, "sign in first")
	}
	ctx := context.Background()
	if link, _ := c.ucwEntity.First(`"user_id" = ? AND "client_id" = ? AND "workspace_id" = ?`, u.Id, dto.Ctx.ClientID, ws); link == nil {
		return response.ErrorCode(title, "you are not in this organization", 403, "not_a_member")
	}
	may := c.auth.MayOpen
	if across {
		may = c.mayArrive
	}
	if err := may(ctx, u, ws, sid); err != nil {
		var r *entry.Refusal
		if across && errors.As(err, &r) {
			return c.signInThere(ctx, title, dto, r, u.Id, sid)
		}
		if out, ok := refused(title, err); ok {
			return out
		}
		return response.InternalServerError(title, "could not check this sign-in")
	}
	code, err := sso.Random(32)
	if err != nil {
		return response.InternalServerError(title, "could not finish the sign-in")
	}
	// Asked for from this workspace, waiting still, and approved once.
	origin, err := c.allow(dto.Request, ws, dto.Ctx.ClientID, u.Id, sid, codeHash(code), handoffCodeTTL)
	if err != nil {
		return response.InternalServerError(title, "could not finish the sign-in")
	}
	if origin == "" {
		return handoffGone(title)
	}
	// From another workspace, only to the address people sign in at: its own domain asks there.
	if across && origin != entry.OriginOf(ctx, ws) {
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
	across := !dto.Site.Away() // from another workspace, to the address people sign in at
	if !c.handoffReady() || dto.Site.WorkspaceID == "" || (across && !entry.Across()) {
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
	from := c.liveSession(h.SessionID, h.UserID)
	u, _ := c.userEntity.First(`"id" = ?`, h.UserID)
	if from == nil || u == nil || !c.usable(u.Id) {
		return handoffGone(title)
	}
	if link, _ := c.ucwEntity.First(`"user_id" = ? AND "client_id" = ? AND "workspace_id" = ?`, u.Id, h.ClientID, h.WorkspaceID); link == nil {
		return response.ErrorCode(title, "you are not in this organization", 403, "not_a_member")
	}
	may := c.auth.MayOpen
	if across {
		may = c.mayArrive
	}
	if err := may(ctx, u, h.WorkspaceID, from.Id); err != nil {
		if out, ok := refused(title, err); ok {
			return out
		}
		return response.InternalServerError(title, "could not check this sign-in")
	}
	// Every session of one sign-in names the first one, so that ending it ends them all.
	first := firstOf(from)
	origin := signInOrigin{Bound: h.WorkspaceID, SSO: from.SsoWorkspaceId, Proof: from.SsoProof, Handed: first,
		Username: c.hasUsername(u), Keep: true} // no longer than the one it comes from, below
	if across {
		origin.Bound = from.BoundWorkspaceId
	}
	if from.SsoConnectionId != "" {
		origin.SAML = &ssoSession{ConnectionID: from.SsoConnectionId, NameID: from.SsoNameId, SessionIndex: from.SsoSessionIndex}
	}
	deviceID, sessionID := c.bootstrapDevice(u.Id, h.ClientID, dto.UserAgent, cookieValue(dto.Cookie, DeviceCookie), origin)
	if sessionID == "" {
		return response.InternalServerError(title, "the sign-in could not be completed")
	}
	// The second step passed there counts here, from when it was passed; and no longer life.
	// (Back where the sign-in began, that session is the first one still, and names none.)
	if err := c.db.DB.Exec(`UPDATE "IdentityDeviceSessions" s SET "amr" = p."amr", "auth_time" = p."auth_time", "expires_at" = LEAST(s."expires_at", p."expires_at"),
		"handed_from" = CASE WHEN s."handed_from" = s."id" THEN '' ELSE s."handed_from" END
		FROM "IdentityDeviceSessions" p WHERE s."id" = ? AND p."id" = ?`, sessionID, from.Id).Error; err != nil {
		return response.InternalServerError(title, "the sign-in could not be completed")
	}
	if sessionID != first {
		// This browser's session here was the first of a sign-in of its own: those go with it.
		if err := c.db.DB.Exec(`UPDATE "IdentityDeviceSessions" SET "handed_from" = ? WHERE "handed_from" = ? AND "user_id" = ? AND "id" <> ?`, first, sessionID, u.Id, first).Error; err != nil {
			return response.InternalServerError(title, "the sign-in could not be completed")
		}
	}
	workspaceID := h.WorkspaceID
	if across {
		workspaceID = c.startWorkspace(u, h.ClientID, sessionID, dto.Site) // another when a second step is still asked for
	}
	access, refresh, err := c.auth.IssueTokens(u, h.ClientID, workspaceID, sessionID)
	if err != nil {
		return response.Unauthorized(title, "the sign-in could not be completed")
	}
	// The sign-in it came from was told of; the same person going on to another address is not news.
	c.knowDevice(u.Id, deviceID)
	c.logDeviceLogin(deviceID, sessionID, dto.Ctx)
	return withDeviceCookie(response.Success(c.sessionPayload(u, h.ClientID, sessionID, dto.Site, map[string]any{
		"user":         maskUser(u),
		"accessToken":  access,
		"refreshToken": refresh,
	}), title, "signed in", nil), deviceID)
}

// liveSession is the user's session id while it is signed in, or nil.
func (c *AuthController) liveSession(id, userID string) *identitydevicesession.DeviceSession {
	row, _ := c.deviceSessionEntity.First(`"id" = ? AND "user_id" = ? AND ("expires_at" IS NULL OR "expires_at" > timezone('UTC', now()))
		AND ("handed_from" = '' OR EXISTS (SELECT 1 FROM "IdentityDeviceSessions" p WHERE p."id" = "IdentityDeviceSessions"."handed_from" AND p."deleted_at" IS NULL))`, id, userID)
	return row
}

// firstOf is the id of the first session of s's sign-in.
func firstOf(s *identitydevicesession.DeviceSession) string {
	if s.HandedFrom != "" {
		return s.HandedFrom
	}
	return s.Id
}

// HandoffLink is POST /handoff/link: the caller has signed in here the workspace's own way, coming
// from where they were signed in already, and the two sign-ins become one. It gives the session
// nothing it did not have; signing out of any of them ends them all.
func (c *AuthController) HandoffLink(dto *HandoffLinkDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	sid := sessionOf(dto.Ctx)
	if dto.Ctx.UserID == "" || sid == "" {
		return response.Unauthorized(title, "sign in first")
	}
	if !c.handoffReady() || !entry.Across() || dto.Site.WorkspaceID == "" {
		return handoffGone(title)
	}
	var h struct {
		Origin, Challenge, UserID, SessionID string
		ExpiresAt                            time.Time
	}
	if err := c.db.DB.Raw(`DELETE FROM "IdentityHandoffs" WHERE "code_hash" = ? RETURNING "origin", "challenge", "user_id", "session_id", "expires_at"`,
		linkHash(dto.Code)).Scan(&h).Error; err != nil {
		return response.InternalServerError(title, "could not finish the sign-in")
	}
	// Another person who signs in there is not the one who came.
	if h.UserID == "" || h.UserID != dto.Ctx.UserID || !h.ExpiresAt.After(time.Now()) || h.Origin != dto.Site.Origin {
		return handoffGone(title)
	}
	if !provesChallenge(h.Challenge, dto.Verifier) {
		return response.ErrorCode(title, "this sign-in was started in another browser; start again here", 401, "handoff_other_browser")
	}
	from, here := c.liveSession(h.SessionID, h.UserID), c.liveSession(sid, h.UserID)
	if from == nil || here == nil {
		return handoffGone(title)
	}
	if first, mine := firstOf(from), firstOf(here); first != mine {
		if err := c.db.DB.Exec(`UPDATE "IdentityDeviceSessions" SET "handed_from" = ? WHERE "user_id" = ? AND ("id" = ? OR "handed_from" = ?)`, first, h.UserID, mine, mine).Error; err != nil {
			return response.InternalServerError(title, "could not finish the sign-in")
		}
	}
	return response.Success(map[string]any{"linked": true}, title, "ok", nil)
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
