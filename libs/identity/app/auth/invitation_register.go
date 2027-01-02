package auth

import (
	"context"
	"errors"
	"strings"

	"github.com/awesome-goose/goose/types"
	"gorm.io/gorm"

	identityuser "github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/invitation"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/secret"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// InvitationRegisterDto carries POST /invitations/register.
type InvitationRegisterDto struct {
	Ctx           ntxctx.NTXContext `context:"ntx"`
	Site          entry.Site        `context:"site"`
	Token         string            `json:"token"         binding:"required"`
	ClientId      string            `json:"clientId"`
	Secret        string            `json:"secret"        binding:"required"`
	ConfirmSecret string            `json:"confirmSecret" binding:"required"`
	FirstName     string            `json:"firstName"`
	LastName      string            `json:"lastName"`
	Language      string            `json:"language"`
	Timezone      string            `json:"timezone"`
	UserAgent     string            `json:"userAgent"`
	Cookie        string            `header:"Cookie"`
	// Legal is POST /secret's.
	Legal map[string]string `json:"legal"`
}

// InvitationRegister is POST /invitations/register: the invited person makes their account
// and joins, in one step. The token proves the address (invitation.AcceptNew), so no code is sent.
// Only where the host turned it on (invitation.AllowSignUp).
func (c *AuthController) InvitationRegister(dto *InvitationRegisterDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)
	ctx := context.Background()

	if !invitation.SignUpAllowed() || c.db == nil {
		return response.ErrorCode(title, "create an account first, then accept the invitation", 403, "sign_up_off")
	}
	if out, bad := needClient(title, dto.ClientId); bad {
		return out
	}
	if out := c.limitAddress(ctx, "sign-up", dto.Ctx, limitSignUp, title); out != nil {
		return out
	}
	svc := &invitation.Service{DB: c.db.DB}
	p, err := svc.Look(ctx, dto.Token)
	if err != nil {
		return invitationError(title, err)
	}
	if p.Kind != invitation.KindEmail {
		return invitationError(title, invitation.ErrNeedsAccount)
	}
	if p.HasAccount != nil && *p.HasAccount {
		return invitationError(title, invitation.ErrHasAccount)
	}
	// The workspace joined decides, wherever the invitation was opened (pkg/entry).
	if c.ssoRequired(p.Email, entry.Site{WorkspaceID: p.WorkspaceID}) {
		return c.ssoEnforcedResponse(pref)
	}
	name := strings.TrimSpace(strings.TrimSpace(dto.FirstName) + " " + strings.TrimSpace(dto.LastName))
	if name == "" || len([]rune(name)) > 255 {
		return response.ErrorCode(title, "enter your name", 400, "invalid")
	}
	if dto.Secret != dto.ConfirmSecret {
		return response.BadRequest(title, c.lang.Translate("apps.identity.app.post.secret.error.mismatch", nil, pref))
	}
	if code, why := secret.Refusal(dto.Secret); why != "" {
		return response.ErrorCode(title, why, 400, code)
	}
	if out := legalAtSignUp(dto.Legal, title); out != nil {
		return out
	}
	hashed, err := secret.Hash(dto.Secret)
	if err != nil {
		return response.InternalServerError(title, "your account could not be made")
	}
	var u *identityuser.User
	ws, err := svc.AcceptNew(ctx, dto.Token, dto.ClientId, func(tx *gorm.DB, email string) (string, error) {
		ref, typ := email, "email"
		u = &identityuser.User{Ref: &ref, Type: &typ, Name: name, Email: email, Secret: &hashed}
		err := tx.Create(u).Error
		return u.Id, err
	})
	if err != nil {
		return invitationError(title, err)
	}
	c.recordSignUpLegal(u.Id, dto.Legal)
	c.upsertAttributes(u.Id, "user", map[string]string{
		"first_name": strings.TrimSpace(dto.FirstName), "last_name": strings.TrimSpace(dto.LastName),
		"email": u.Email, "username": strings.ToLower(strings.ReplaceAll(name, " ", "-")),
	})
	c.upsertAttributes(u.Id, "preference", map[string]string{"language": dto.Language, "timezone": dto.Timezone})
	c.seedDefaultRoles()
	identityuser.Created(c.tracker, u, dto.ClientId, ws, "invitation")

	deviceID, sessionID := c.bootstrapDevice(u.Id, dto.ClientId, dto.UserAgent, cookieValue(dto.Cookie, DeviceCookie))
	// The workspace may ask for more before it opens (pkg/entry): they have joined and are signed
	// in, and are told what it asks for.
	opened := ws
	if _, ok := c.mayOpen(u, ws, sessionID); !ok {
		opened = c.startWorkspace(u, dto.ClientId, sessionID, dto.Site)
	}
	access, refresh, err := c.auth.IssueTokens(u, dto.ClientId, opened, sessionID)
	if err != nil {
		return response.Unauthorized(title, err.Error())
	}
	c.logDeviceLogin(deviceID, sessionID, dto.Ctx)
	return withDeviceCookie(response.Success(c.sessionPayload(u, dto.ClientId, sessionID, dto.Site, map[string]any{
		"user":         maskUser(u),
		"accessToken":  access,
		"refreshToken": refresh,
		"workspaceId":  ws,
	}), title, "joined", nil), deviceID)
}

func invitationError(title string, err error) types.Output {
	var hs interface {
		HTTPStatus() int
		ErrorCode() string
	}
	switch {
	case errors.As(err, &hs): // the host's join guard
		return response.ErrorCode(title, err.Error(), hs.HTTPStatus(), hs.ErrorCode())
	case errors.Is(err, invitation.ErrNotFound):
		return response.ErrorCode(title, err.Error(), 404, "invitation_invalid")
	case errors.Is(err, invitation.ErrExpired):
		return response.ErrorCode(title, err.Error(), 410, "invitation_expired")
	case errors.Is(err, invitation.ErrUsed):
		return response.ErrorCode(title, err.Error(), 410, "invitation_used")
	case errors.Is(err, invitation.ErrHasAccount):
		return response.ErrorCode(title, err.Error(), 409, "account_exists")
	case errors.Is(err, invitation.ErrNeedsAccount):
		return response.ErrorCode(title, err.Error(), 409, "account_needed")
	}
	return response.InternalServerError(title, "the invitation could not be accepted")
}
