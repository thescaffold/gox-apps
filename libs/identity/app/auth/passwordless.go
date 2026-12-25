package auth

import (
	"context"
	"errors"

	"github.com/awesome-goose/goose/types"
	"github.com/google/uuid"
	identityuser "github.com/thescaffold/gox-apps/libs/identity/app/user"
	identityworkspace "github.com/thescaffold/gox-apps/libs/identity/app/workspace"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	identityotp "github.com/thescaffold/gox-apps/libs/identity/pkg/otp"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// Passwordless sign-in (PRD "Flexible onboarding"): one step asks for a code by
// email or SMS, the next verifies it and returns tokens, creating the account
// on first use. There is no password and no separate registration.

// OtpRequestDto carries POST /otp.
type OtpRequestDto struct {
	Ctx      ntxctx.NTXContext `context:"ntx"`
	Site     entry.Site        `context:"site"`
	Ref      string            `json:"ref"      binding:"required"` // email or phone
	ClientId string            `json:"clientId" binding:"required"`
	// A solved POST /pow/challenge, asked for when IDENTITY_POW_REQUIRED is on.
	PowChallenge string `json:"powChallenge"`
	PowSolution  string `json:"powSolution"`
}

// OtpVerifyDto carries POST /otp/verify.
type OtpVerifyDto struct {
	Ctx       ntxctx.NTXContext `context:"ntx"`
	Site      entry.Site        `context:"site"`
	Ref       string            `json:"ref"       binding:"required"`
	Code      string            `json:"code"      binding:"required"`
	ClientId  string            `json:"clientId"  binding:"required"`
	UserAgent string            `json:"userAgent"`
	Cookie    string            `header:"Cookie"`
	Country   string            `json:"country"`
	Currency  string            `json:"currency"`
	Timezone  string            `json:"timezone"`
	Language  string            `json:"language"`
	// Legal is what SecretDto's is, for an account this code creates.
	Legal map[string]string `json:"legal"`
}

// OtpRequest sends a one-time code. The answer is the same whether or not the
// account exists, so the endpoint cannot be used to find out who has one.
func (c *AuthController) OtpRequest(dto *OtpRequestDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if out, bad := needClient(title, dto.ClientId); bad {
		return out
	}
	ref, typ, err := identityotp.Normalize(dto.Ref)
	if err != nil {
		return response.BadRequest(title, err.Error())
	}
	if c.ssoRequired(ref, dto.Site) {
		return c.ssoEnforcedResponse(dto.Ctx.Preference)
	}
	if out := c.limitAddress(context.Background(), "otp-send", dto.Ctx, limitSend, title); out != nil {
		return out
	}
	if out := c.requirePow(dto.PowChallenge, dto.PowSolution, title); out != nil {
		return out
	}
	proven := typ == identityotp.Phone && provenPhones()
	codeClient := dto.ClientId
	if proven {
		codeClient = phoneSignIn
		if out := c.phoneShut(context.Background(), ref, title); out != nil {
			return out
		}
	}
	code, err := c.signin.Issue(context.Background(), ref, codeClient)
	switch {
	case errors.Is(err, identityotp.ErrThrottled), errors.Is(err, identityotp.ErrTooMany):
		return response.Error(title, err.Error(), 429)
	case err != nil:
		return response.InternalServerError(title, "the code could not be sent")
	}
	userID := uuid.NewString() // notifications need an owner id; the real one is unknown until verify
	u := c.personAt(ref, typ)
	if u != nil {
		userID = u.Id
	}
	channel := "email"
	if typ == identityotp.Phone {
		channel = "sms"
	}
	if c.tracker != nil && (u != nil || !proven) { // no message to a number that is nobody's
		msg := map[string]any{
			"reference": "otp-" + uuid.NewString(),
			"userId":    userID,
			"clientId":  dto.ClientId,
			"key":       "otp-login",
			"channels":  []string{channel},
			"data":      map[string]any{"code": code, "ref": ref, "owner": ref},
			"subject":   "Your sign-in code",
			"type":      "security",
			"priority":  "high",
			"scope":     "user",
		}
		if proven {
			go c.tracker.Message("apps.notification.message.new", msg) // the answer takes no longer than for an unknown number
		} else {
			c.tracker.Message("apps.notification.message.new", msg)
		}
	}
	return response.Success(map[string]any{"sent": true, "type": typ}, title, "if the address is valid, a code is on its way", nil)
}

// OtpVerify checks the code and signs the user in, creating the account when
// this is the first time the reference is seen.
func (c *AuthController) OtpVerify(dto *OtpVerifyDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)
	if out, bad := needClient(title, dto.ClientId); bad {
		return out
	}
	ref, typ, nerr := identityotp.Normalize(dto.Ref)
	if nerr != nil {
		return response.BadRequest(title, nerr.Error())
	}
	if c.ssoRequired(ref, dto.Site) {
		return c.ssoEnforcedResponse(pref)
	}
	if out := c.limitAddress(context.Background(), "otp-answer", dto.Ctx, limitAnswer, title); out != nil {
		return out
	}
	proven := typ == identityotp.Phone && provenPhones()
	codeClient := dto.ClientId
	if proven {
		codeClient = phoneSignIn
		if out := c.phoneShut(context.Background(), ref, title); out != nil {
			return out
		}
	} else if c.personAt(ref, typ) == nil {
		if out := legalAtSignUp(dto.Legal, title); out != nil {
			return out
		}
	}
	if err := c.signin.Check(context.Background(), ref, codeClient, dto.Code); err != nil {
		if proven && errors.Is(err, identityotp.ErrInvalid) {
			if out := c.phoneFailed(context.Background(), ref, title); out != nil {
				return out
			}
		}
		if errors.Is(err, identityotp.ErrLocked) {
			return response.Error(title, err.Error(), 429)
		}
		if errors.Is(err, identityotp.ErrInvalid) || errors.Is(err, identityotp.ErrExpired) {
			return response.Unauthorized(title, "the code is invalid or has expired")
		}
		return response.InternalServerError(title, "the code could not be checked")
	}

	u := c.personAt(ref, typ)
	isNew := u == nil
	if proven {
		c.succeeded(context.Background(), phoneKey(ref))
		if u == nil {
			return response.Unauthorized(title, "the code is invalid or has expired")
		}
	}
	// The person's organization may ask for its own sign-in, by their email address. Said only now
	// that they have proven the number.
	if typ == identityotp.Phone && u != nil && c.ssoRequired(u.Email, dto.Site) {
		return c.ssoEnforcedResponse(pref)
	}
	var ws *identityworkspace.Workspace
	if isNew {
		r, t := ref, typ
		u = &identityuser.User{Ref: &r, Type: &t, Name: ref, Email: ref}
		if typ == identityotp.Phone {
			p := ref
			u.Phone = &p
		}
		if err := c.userEntity.Insert(u); err != nil {
			return response.InternalServerError(title, err.Error())
		}
		ws = c.bootstrapWorkspace(u, dto.ClientId)
		c.recordSignUpLegal(u.Id, dto.Legal)
		c.upsertAttributes(u.Id, "user", map[string]string{typ: ref})
		c.upsertAttributes(u.Id, "preference", map[string]string{
			"country": dto.Country, "currency": dto.Currency, "timezone": dto.Timezone, "language": dto.Language,
		})
		c.seedDefaultRoles()
		identityuser.Created(c.tracker, u, dto.ClientId, wsID(ws), "passwordless")
	} else {
		if c.closedForGood(u.Id) {
			return response.Unauthorized(title, "the code is invalid or has expired")
		}
		if suspended, _ := c.attributeEntity.First(`"user_id" = ? AND "key" = ?`, u.Id, "suspended_at"); suspended != nil {
			return response.Unauthorized(title, c.lang.Translate("apps.identity.app.post.login.error.suspended", nil, pref))
		}
		if out, stop := c.secondStep(u, dto.ClientId, dto.UserAgent, pref); stop {
			return out
		}
		c.reopen(u.Id) // signing in during a deletion grace period keeps the account
	}

	deviceID, sessionID := c.bootstrapDevice(u.Id, dto.ClientId, dto.UserAgent, cookieValue(dto.Cookie, DeviceCookie))
	workspaceID := c.startWorkspace(u, dto.ClientId, sessionID, dto.Site)
	access, refresh, err := c.auth.IssueTokens(u, dto.ClientId, workspaceID, sessionID)
	if err != nil {
		return response.Unauthorized(title, err.Error())
	}
	// A device session for everyone signed in, with or without a workspace: it is
	// what the browser re-mints its token from (GET sessions), and it hands out the
	// workspace's token once the person creates or joins one.
	c.logDeviceLogin(deviceID, sessionID, dto.Ctx)
	return withDeviceCookie(response.Success(c.sessionPayload(u, dto.ClientId, sessionID, dto.Site, map[string]any{
		"user":         maskUser(u),
		"accessToken":  access,
		"refreshToken": refresh,
		"isNew":        isNew,
	}), title, "signed in", nil), deviceID)
}
