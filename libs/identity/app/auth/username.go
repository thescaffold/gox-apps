package auth

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/awesome-goose/goose/types"
	identityuser "github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/account"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/phone"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/revocation"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/username"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
	"gorm.io/gorm"
)

// Signing in with a username and a PIN (pkg/username), at the address of the workspace that gave
// them out:
//
//	GET  /username/available                 {available}: anybody here signs in so
//	POST /username/login       {username, pin, clientId, remember, powChallenge, powSolution}
//	POST /username/pin         {changeTicket, pin}   the person's own PIN, then signed in
//	POST /username/pin/change  {pin, newPin}         signed in: another one
//	GET  /username                           the caller's username
//
// A PIN given out issues nothing: the answer is 403 pin_change_required with a change ticket, which
// /username/pin takes. The session made opens that workspace only and lasts 12 hours, or as long as
// any other when the person says the browser is their own (remember). Whoever signs in with a
// username ends the sessions others had in that browser with theirs: on a shared phone the next
// child does not find the last one's account open.
//
// They exist only where the host turned usernames on, gives its workspaces addresses (pkg/entry) and
// has the limits on (IDENTITY_ABUSE_CONTROL); elsewhere they are 404.
//
// Single sign-on that a workspace requires is asked of the addresses at its domains: an account with
// no address is none of those, and only its administrators make one. Two-factor authentication that
// it requires is asked of these accounts like any other.

// CodePINChangeRequired is what a sign-in with a PIN given out answers with.
const CodePINChangeRequired = "pin_change_required"

// UsernameLoginDto carries POST /username/login.
type UsernameLoginDto struct {
	Ctx       ntxctx.NTXContext `context:"ntx"`
	Site      entry.Site        `context:"site"`
	Username  string            `json:"username" binding:"required"`
	PIN       string            `json:"pin"      binding:"required"`
	ClientId  string            `json:"clientId" binding:"required"`
	Remember  bool              `json:"remember"`
	UserAgent string            `json:"userAgent"`
	Cookie    string            `header:"Cookie"`
	// A solved POST /pow/challenge, asked for when IDENTITY_POW_REQUIRED is on.
	PowChallenge string `json:"powChallenge"`
	PowSolution  string `json:"powSolution"`
}

// UsernamePINDto carries POST /username/pin.
type UsernamePINDto struct {
	Ctx       ntxctx.NTXContext `context:"ntx"`
	Site      entry.Site        `context:"site"`
	Ticket    string            `json:"changeTicket" binding:"required"`
	PIN       string            `json:"pin"          binding:"required"`
	Remember  bool              `json:"remember"`
	UserAgent string            `json:"userAgent"`
	Cookie    string            `header:"Cookie"`
}

// UsernameChangeDto carries POST /username/pin/change.
type UsernameChangeDto struct {
	Ctx    ntxctx.NTXContext `context:"ntx"`
	Cookie string            `header:"Cookie"`
	PIN    string            `json:"pin"    binding:"required"`
	NewPIN string            `json:"newPin" binding:"required"`
}

// UsernameDto carries GET /username/available and GET /username.
type UsernameDto struct {
	Ctx  ntxctx.NTXContext `context:"ntx"`
	Site entry.Site        `context:"site"`
}

// life is how long the session this sign-in makes lasts.
func (o signInOrigin) life() time.Duration {
	if o.Username && !o.Keep {
		return username.SessionFor
	}
	return deviceLife
}

// usernamesHere reports whether people sign in with a username at site.
func (c *AuthController) usernamesHere(site entry.Site) bool {
	return username.On() && entry.On() && site.WorkspaceID != "" && c.abuse != nil && c.db != nil && c.db.DB != nil && c.deviceSessionEntity != nil
}

// hasUsername reports whether u signs in with a username.
func (c *AuthController) hasUsername(u *identityuser.User) bool {
	return u != nil && u.Type != nil && *u.Type == username.Type
}

// aloneOn ends the sessions that others who sign in with a username have in the browser.
func (c *AuthController) aloneOn(deviceID, userID string) error {
	_, err := c.deviceSessionEntity.Delete(`"device_id" = ? AND "user_id" <> ? AND "user_id" IN (SELECT "user_id" FROM "IdentityUsernames")`, deviceID, userID)
	return err
}

// usernameOver reports whether the session of someone with a username is at its end: a refresh token
// does not outlive it.
func (c *AuthController) usernameOver(u *identityuser.User, sid string) bool {
	if !c.hasUsername(u) {
		return false
	}
	return sid == "" || c.liveSession(sid, u.Id) == nil
}

func noUsernames(title string) types.Output {
	return response.NotFound(title, "nobody signs in with a username at this address")
}

func wrongPIN(title string) types.Output {
	return response.ErrorCode(title, username.ErrWrong.Error(), 401, "username_wrong")
}

func (c *AuthController) busy(title string) types.Output {
	return response.Error(title, "please try again shortly", 503)
}

// UsernameAvailable is GET /username/available: whether the sign-in page offers it.
func (c *AuthController) UsernameAvailable(dto *UsernameDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	ok := false
	if c.usernamesHere(dto.Site) {
		var err error
		if ok, err = username.New(c.db.DB).Any(context.Background(), dto.Site.WorkspaceID); err != nil {
			return c.busy(title)
		}
	}
	return response.Success(map[string]any{"available": ok}, title, "ok", nil)
}

// UsernameShow is GET /username: the caller's own, "" for someone who has none.
func (c *AuthController) UsernameShow(dto *UsernameDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	name := ""
	if username.On() && c.db != nil && c.db.DB != nil {
		a, err := username.New(c.db.DB).Of(context.Background(), c.db.DB, dto.Ctx.UserID)
		if err != nil && !errors.Is(err, username.ErrNotFound) {
			return c.busy(title)
		}
		if a != nil {
			name = a.Username
		}
	}
	return response.Success(map[string]any{"username": name}, title, "ok", nil)
}

// device is the browser's own id when it names one that exists.
func (c *AuthController) device(cookie string) string {
	id := cookieValue(cookie, DeviceCookie)
	if id == "" || c.deviceEntity == nil {
		return ""
	}
	if d, _ := c.deviceEntity.First(`"id" = ?`, id); d == nil {
		return ""
	}
	return id
}

// tryPIN is the account a name and PIN are for, within the limits; the output is set when it is refused.
func (c *AuthController) tryPIN(ctx context.Context, t *username.Try, pin, title string) (*username.Account, types.Output) {
	limits := &username.Limits{DB: c.db.DB}
	ok, wait, err := limits.Allow(ctx, t)
	if err != nil {
		return nil, c.busy(title)
	}
	if !ok {
		return nil, tooMany(title, "locked", "too many wrong tries", wait)
	}
	a, err := username.New(c.db.DB).Verify(ctx, t.WorkspaceID, t.Username, pin)
	if errors.Is(err, username.ErrWrong) {
		return nil, wrongPIN(title)
	}
	if err != nil {
		return nil, c.busy(title)
	}
	if err := limits.Good(ctx, t); err != nil {
		return nil, c.busy(title)
	}
	return a, nil
}

// UsernameLogin is POST /username/login.
func (c *AuthController) UsernameLogin(dto *UsernameLoginDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if out, bad := needClient(title, dto.ClientId); bad {
		return out
	}
	if !c.usernamesHere(dto.Site) {
		return noUsernames(title)
	}
	ctx := context.Background()
	if out := c.requirePow(dto.PowChallenge, dto.PowSolution, title); out != nil {
		return out
	}
	t := &username.Try{WorkspaceID: dto.Site.WorkspaceID, Username: dto.Username, DeviceID: c.device(dto.Cookie), Address: address(dto.Ctx)}
	a, out := c.tryPIN(ctx, t, dto.PIN, title)
	if out != nil {
		return out
	}
	if a.Given {
		ticket := account.Ticket(jwtSecret(), a.UserID, dto.ClientId, a.PINHash, accountNow())
		return response.ErrorDetails(title, "choose your own PIN to finish signing in", 403, CodePINChangeRequired,
			map[string]any{"changeTicket": ticket, "expiresIn": int(account.TicketTTL.Seconds())})
	}
	return c.usernameIn(ctx, a, dto.Ctx, dto.Site, dto.ClientId, dto.UserAgent, dto.Cookie, dto.Remember, title)
}

func pinRefused(title string, err error) types.Output {
	if errors.Is(err, username.ErrPIN) {
		return response.ErrorCode(title, err.Error(), 400, "pin_weak")
	}
	return response.InternalServerError(title, "the PIN could not be changed")
}

// UsernameFirstPIN is POST /username/pin: the person's own PIN in place of the one they were given.
func (c *AuthController) UsernameFirstPIN(dto *UsernamePINDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if !c.usernamesHere(dto.Site) {
		return noUsernames(title)
	}
	gone := response.ErrorCode(title, "this took too long; sign in again with the PIN you were given", 400, "ticket_invalid")
	userID, clientID, fp, err := account.ParseTicket(jwtSecret(), dto.Ticket, accountNow())
	if err != nil {
		return gone
	}
	ctx, svc := context.Background(), username.New(c.db.DB)
	a, err := svc.Of(ctx, c.db.DB, userID)
	if errors.Is(err, username.ErrNotFound) || (err == nil && (a.WorkspaceID != dto.Site.WorkspaceID || a.PIN != username.PINGiven || account.Fingerprint(a.PINHash) != fp)) {
		return gone
	}
	if err != nil {
		return c.busy(title)
	}
	switch err := svc.SetOwn(ctx, c.db.DB, a, dto.PIN); {
	case errors.Is(err, username.ErrNotFound):
		return gone
	case err != nil:
		return pinRefused(title, err)
	}
	return c.usernameIn(ctx, a, dto.Ctx, dto.Site, clientID, dto.UserAgent, dto.Cookie, dto.Remember, title)
}

// usernameIn signs a in: its PIN was right.
func (c *AuthController) usernameIn(ctx context.Context, a *username.Account, ntx ntxctx.NTXContext, site entry.Site, clientID, userAgent, cookie string, remember bool, title string) types.Output {
	u, _ := c.userEntity.First(`"id" = ?`, a.UserID)
	in, err := org.New(c.db.DB).IsMember(ctx, a.WorkspaceID, a.UserID)
	if err != nil {
		return c.busy(title)
	}
	if u == nil || !in || !c.usable(a.UserID) {
		return wrongPIN(title)
	}
	from := signInOrigin{Bound: a.WorkspaceID, Username: true, Keep: remember}
	if out, stop := c.secondStep(u, clientID, userAgent, ntx.Preference, from); stop {
		return out
	}
	deviceID, sessionID := c.bootstrapDevice(u.Id, clientID, userAgent, cookieValue(cookie, DeviceCookie), from)
	if sessionID == "" {
		return response.InternalServerError(title, "the sign-in could not be completed")
	}
	if err := c.usernameWasIn(ctx, a, ntx, deviceID); err != nil {
		return c.busy(title)
	}
	workspaceID := c.startWorkspace(u, clientID, sessionID, site)
	access, refresh, err := c.auth.IssueTokens(u, clientID, workspaceID, sessionID)
	if err != nil {
		return response.Unauthorized(title, "the sign-in could not be completed")
	}
	c.knowDevice(u.Id, deviceID) // there is no address to tell of a new one
	c.logDeviceLogin(deviceID, sessionID, ntx)
	return withDeviceCookie(response.Success(c.sessionPayload(u, clientID, sessionID, site, map[string]any{
		"user":         maskUser(u),
		"accessToken":  access,
		"refreshToken": refresh,
	}), title, "signed in", nil), deviceID)
}

// usernameWasIn remembers a finished sign-in: the browser and network, which have tries of their own
// from now on, and when it was.
func (c *AuthController) usernameWasIn(ctx context.Context, a *username.Account, ntx ntxctx.NTXContext, deviceID string) error {
	t := &username.Try{WorkspaceID: a.WorkspaceID, Username: a.Username, Address: address(ntx)}
	return errors.Join((&username.Limits{DB: c.db.DB}).SignedIn(ctx, t, deviceID), username.New(c.db.DB).SignedIn(ctx, a.UserID))
}

// accountName is what an authenticator app or a passkey calls the account: its address, or what its
// person signs in with instead.
func (c *AuthController) accountName(ctx context.Context, u *identityuser.User) string {
	if u.Email != "" || c.db == nil {
		return u.Email
	}
	if a, err := username.New(c.db.DB).Of(ctx, c.db.DB, u.Id); err == nil {
		return a.Username
	}
	if n, err := phone.Of(ctx, c.db.DB, u.Id); err == nil && n != nil {
		return n.Phone
	}
	return cmp.Or(strings.TrimSpace(u.Name), "account")
}

// UsernameChangePIN is POST /username/pin/change: another PIN, for someone who knows the one they
// have. Their other sessions end; this one goes on.
func (c *AuthController) UsernameChangePIN(dto *UsernameChangeDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if !username.On() || c.db == nil || c.db.DB == nil || c.abuse == nil {
		return noUsernames(title)
	}
	ctx, svc, sid := context.Background(), username.New(c.db.DB), sessionOf(dto.Ctx)
	a, err := svc.Of(ctx, c.db.DB, dto.Ctx.UserID)
	if errors.Is(err, username.ErrNotFound) {
		return noUsernames(title)
	}
	if err != nil {
		return c.busy(title)
	}
	row, _ := c.deviceSessionEntity.First(`"id" = ? AND "user_id" = ?`, sid, a.UserID)
	if row == nil {
		return response.Unauthorized(title, "sign in first")
	}
	t := &username.Try{WorkspaceID: a.WorkspaceID, Username: a.Username, DeviceID: row.DeviceId, Address: address(dto.Ctx)}
	if a, out := c.tryPIN(ctx, t, dto.PIN, title); out != nil {
		return out
	} else if a.UserID != dto.Ctx.UserID {
		return wrongPIN(title)
	}
	err = c.db.DB.Transaction(func(tx *gorm.DB) error {
		if err := svc.SetOwn(ctx, tx, a, dto.NewPIN); err != nil {
			return err
		}
		return revocation.EndOthers(ctx, tx, a.UserID, sid)
	})
	if errors.Is(err, username.ErrNotFound) {
		return wrongPIN(title)
	}
	if err != nil {
		return pinRefused(title, err)
	}
	return response.Success(map[string]any{"changed": true}, title, "PIN changed", nil)
}
