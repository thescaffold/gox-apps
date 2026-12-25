package auth

import (
	"context"
	"time"

	"github.com/awesome-goose/goose/types"
	identityuser "github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/account"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/secret"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// An account made with an initial password (pkg/account, Origine D-372, D-395) changes it at its
// first sign-in: POST /login with that password issues no session but a change ticket, and
// POST /secret/initial takes the ticket and the person's own password and signs them in.

// accountNow is the tickets' clock (tests).
var accountNow = func() time.Time { return time.Now().UTC() }

// initialPasswordStep stops a sign-in whose password is an initial one: 403
// password_change_required with {changeTicket}, and nothing issued.
func (c *AuthController) initialPasswordStep(u *identityuser.User, clientID string) (types.Output, bool) {
	if c.db == nil || u.Secret == nil {
		return nil, false
	}
	required, err := account.New(c.db.DB).ChangeRequired(context.Background(), u.Id)
	if err != nil || !required {
		return nil, false
	}
	ticket := account.Ticket(jwtSecret(), u.Id, clientID, *u.Secret, accountNow())
	return response.ErrorDetails("identity", "choose your own password to finish signing in", 403, account.CodeChangeRequired,
		map[string]any{"changeTicket": ticket, "expiresIn": int(account.TicketTTL.Seconds())}), true
}

// InitialSecretDto carries POST /secret/initial.
type InitialSecretDto struct {
	Ctx       ntxctx.NTXContext `context:"ntx"`
	Site      entry.Site        `context:"site"`
	Ticket    string            `json:"changeTicket" binding:"required"`
	Secret    string            `json:"secret"       binding:"required"`
	UserAgent string            `json:"userAgent"`
	Cookie    string            `header:"Cookie"`
}

// InitialSecret is POST /secret/initial: the person's own password in place of the initial one,
// with the ticket POST /login gave; then signed in as /login would have.
func (c *AuthController) InitialSecret(dto *InitialSecretDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)
	userID, clientID, fp, err := account.ParseTicket(jwtSecret(), dto.Ticket, accountNow())
	if err != nil {
		return response.ErrorCode(title, "this sign-in has expired; sign in again with the initial password", 400, "ticket_invalid")
	}
	u, _ := c.userEntity.First(`"id" = ?`, userID)
	if u == nil || u.Secret == nil || account.Fingerprint(*u.Secret) != fp {
		return response.ErrorCode(title, "this sign-in has expired; sign in again with the initial password", 400, "ticket_invalid")
	}
	if code, p := secret.Refusal(dto.Secret); p != "" {
		return response.ErrorCode(title, p, 400, code)
	}
	if secret.Compare(dto.Secret, *u.Secret) {
		return response.ErrorCode(title, "choose a password other than the initial one", 400, "secret_same")
	}
	if closed, _ := c.attributeEntity.First(`"user_id" = ? AND "key" = ?`, u.Id, "closed_at"); closed != nil {
		return response.Unauthorized(title, c.lang.Translate("apps.identity.app.post.login.error.invalid-request", nil, pref))
	}
	if suspended, _ := c.attributeEntity.First(`"user_id" = ? AND "key" = ?`, u.Id, "suspended_at"); suspended != nil {
		return response.Unauthorized(title, c.lang.Translate("apps.identity.app.post.login.error.suspended", nil, pref))
	}
	if c.db == nil {
		return response.InternalServerError(title, "the password could not be changed")
	}
	if err := account.New(c.db.DB).SetPassword(context.Background(), u.Id, dto.Secret); err != nil {
		return response.InternalServerError(title, "the password could not be changed")
	}
	u, _ = c.userEntity.First(`"id" = ?`, userID)
	if u == nil {
		return response.InternalServerError(title, "the password could not be changed")
	}
	if out, stop := c.secondStep(u, clientID, dto.UserAgent, pref); stop {
		return out
	}
	deviceID, sessionID := c.bootstrapDevice(u.Id, clientID, dto.UserAgent, cookieValue(dto.Cookie, DeviceCookie))
	workspaceID := c.startWorkspace(u, clientID, sessionID, dto.Site)
	access, refresh, err := c.auth.IssueTokens(u, clientID, workspaceID, sessionID)
	if err != nil {
		return response.Unauthorized(title, c.lang.Translate("apps.identity.app.post.login.error.invalid-request", nil, pref))
	}
	c.logDeviceLogin(deviceID, sessionID, dto.Ctx)
	return withDeviceCookie(response.Success(c.sessionPayload(u, clientID, sessionID, dto.Site, map[string]any{
		"user":         maskUser(u),
		"accessToken":  access,
		"refreshToken": refresh,
	}), title, "password changed", nil), deviceID)
}

// SetAccountClockForTest replaces the change tickets' clock; nil is real time.
func SetAccountClockForTest(f func() time.Time) {
	if f == nil {
		f = func() time.Time { return time.Now().UTC() }
	}
	accountNow = f
}
