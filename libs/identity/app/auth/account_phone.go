package auth

import (
	"context"
	"errors"
	"time"

	"github.com/awesome-goose/goose/types"
	"github.com/google/uuid"
	identityuser "github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	identityotp "github.com/thescaffold/gox-apps/libs/identity/pkg/otp"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/phone"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// The phone number a person signs in with (pkg/phone): theirs once a code sent to it by SMS is
// entered. It is a way in, never a second factor, so an account with one still asks for its own.
//
//	GET    /account/phone                  {phone, verifiedAt}, or an empty phone
//	POST   /account/phone         {phone}  a code goes to the number
//	POST   /account/phone/verify  {phone, code}
//	DELETE /account/phone
//
// Only where the host turned it on (entry.Rules.ProvenPhones); elsewhere these are 404, and a
// phone number signs in to the account named by it, as it always did.

// PhoneDto carries the routes above.
type PhoneDto struct {
	Ctx   ntxctx.NTXContext `context:"ntx"`
	Phone string            `json:"phone"`
	Code  string            `json:"code"`
}

// limitPhone caps the codes one person has sent, whatever the numbers: each is a paid message.
var limitPhone = abuse.Limit{Max: 5, Window: time.Hour}

// phoneClient keeps the codes that prove a number apart from sign-in codes for it.
func phoneClient(userID string) string { return "phone:" + userID }

// phoneSignIn is the client sign-in codes for a phone number are kept under when only proven
// numbers sign in: one for every app, so naming another app gives no more tries.
const phoneSignIn = "phone-sign-in"

// phoneKey is the lockout key of a phone number's codes.
func phoneKey(number string) string { return "otp:" + number }

// provenPhones reports whether only a proven number signs in (entry.Rules.ProvenPhones).
func provenPhones() bool {
	r := entry.Current()
	return r != nil && r.ProvenPhones
}

// personAt is the account ref signs in to, or nil.
func (c *AuthController) personAt(ref, typ string) *identityuser.User {
	if typ == identityotp.Phone && provenPhones() && c.db != nil && c.db.DB != nil {
		if id, err := phone.UserFor(context.Background(), c.db.DB, ref); err == nil && id != "" {
			if u, _ := c.userEntity.First(`"id" = ?`, id); u != nil {
				return u
			}
		}
	}
	u, _ := c.userEntity.First(`"ref" = ? OR "email" = ?`, ref, ref)
	return u
}

func codeLocked(title string, wait time.Duration) types.Output {
	return tooMany(title, "locked", "too many wrong codes for this number", wait)
}

// phoneShut is set while wrong codes for the number keep it shut.
func (c *AuthController) phoneShut(ctx context.Context, number, title string) types.Output {
	if c.abuse == nil {
		return nil
	}
	wait, err := c.abuse.Locked(ctx, phoneKey(number))
	if err != nil {
		return response.Error(title, "please try again shortly", 503)
	}
	if wait > 0 {
		return codeLocked(title, wait)
	}
	return nil
}

// phoneFailed counts a wrong code for the number; the output is set when it shuts it.
func (c *AuthController) phoneFailed(ctx context.Context, number, title string) types.Output {
	if c.abuse == nil {
		return nil
	}
	if wait, err := c.abuse.Fail(ctx, phoneKey(number)); err == nil && wait > 0 {
		return codeLocked(title, wait)
	}
	return nil
}

// phoneCaller is the signed-in person, or the answer when there is none.
func (c *AuthController) phoneCaller(dto *PhoneDto, title string) (*identityuser.User, types.Output) {
	if !provenPhones() {
		return nil, response.NotFound(title, "signing in with a phone number is not available")
	}
	if dto.Ctx.UserID == "" || c.signin == nil || c.db == nil || c.db.DB == nil {
		return nil, response.Unauthorized(title, "sign in first")
	}
	u, _ := c.userEntity.First(`"id" = ?`, dto.Ctx.UserID)
	if u == nil {
		return nil, response.Unauthorized(title, "sign in first")
	}
	return u, nil
}

// PhoneShow is GET /account/phone.
func (c *AuthController) PhoneShow(dto *PhoneDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	u, out := c.phoneCaller(dto, title)
	if out != nil {
		return out
	}
	n, err := phone.Of(context.Background(), c.db.DB, u.Id)
	if err != nil {
		return response.InternalServerError(title, "the phone number could not be read")
	}
	if n == nil {
		return response.Success(map[string]any{"phone": ""}, title, "ok", nil)
	}
	return response.Success(n, title, "ok", nil)
}

// PhoneStart is POST /account/phone {phone}: a code goes to the number. Nothing changes until it
// is entered, and nothing here says whether the number is somebody else's.
func (c *AuthController) PhoneStart(dto *PhoneDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	u, out := c.phoneCaller(dto, title)
	if out != nil {
		return out
	}
	ctx := context.Background()
	number, typ, err := identityotp.Normalize(dto.Phone)
	if err != nil || typ != identityotp.Phone {
		return response.ErrorCode(title, "enter a phone number", 400, "invalid")
	}
	if had, err := phone.Of(ctx, c.db.DB, u.Id); err == nil && had != nil && had.Phone == number {
		return response.ErrorCode(title, "that is already your phone number", 400, "invalid")
	}
	if out := c.limitAddress(ctx, "otp-send", dto.Ctx, limitSend, title); out != nil {
		return out
	}
	if c.abuse != nil {
		ok, wait, err := c.abuse.Hit(ctx, "phone-code:"+u.Id, limitPhone)
		if err != nil {
			return response.Error(title, "please try again shortly", 503)
		}
		if !ok {
			return tooMany(title, "rate_limited", "too many codes requested", wait)
		}
	}
	code, err := c.signin.Issue(ctx, number, phoneClient(u.Id))
	switch {
	case errors.Is(err, identityotp.ErrThrottled), errors.Is(err, identityotp.ErrTooMany):
		return response.Error(title, err.Error(), 429)
	case err != nil:
		return response.InternalServerError(title, "the code could not be sent")
	}
	c.tellPhone(u.Id, dto.Ctx.ClientID, "phone-verification", "sms", "Confirm your phone number", map[string]any{"code": code, "ref": number, "owner": number})
	return response.Success(map[string]any{"sent": true, "phone": number}, title, "a code is on its way to the number", nil)
}

// PhoneVerify is POST /account/phone/verify {phone, code}: the number is the person's, in place of
// the one they had, and their email is told. A number that is another account's stays theirs; only
// someone who holds it learns that.
func (c *AuthController) PhoneVerify(dto *PhoneDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	u, out := c.phoneCaller(dto, title)
	if out != nil {
		return out
	}
	ctx := context.Background()
	number, typ, err := identityotp.Normalize(dto.Phone)
	if err != nil || typ != identityotp.Phone {
		return response.ErrorCode(title, "enter a phone number", 400, "invalid")
	}
	if err := c.signin.Check(ctx, number, phoneClient(u.Id), dto.Code); err != nil {
		if errors.Is(err, identityotp.ErrLocked) {
			return response.Error(title, err.Error(), 429)
		}
		return response.ErrorCode(title, "the code is invalid or has expired", 400, "code_invalid")
	}
	switch err := phone.Claim(ctx, c.db.DB, u.Id, number, time.Now()); {
	case errors.Is(err, phone.ErrTaken):
		return response.ErrorCode(title, err.Error(), 409, "phone_taken")
	case err != nil:
		return response.InternalServerError(title, "the phone number could not be saved")
	}
	c.phoneChanged(u, dto.Ctx.ClientID, number)
	n, _ := phone.Of(ctx, c.db.DB, u.Id)
	return response.Success(n, title, "phone number confirmed", nil)
}

// PhoneRemove is DELETE /account/phone: the number signs nobody in any more.
func (c *AuthController) PhoneRemove(dto *PhoneDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	u, out := c.phoneCaller(dto, title)
	if out != nil {
		return out
	}
	was, err := phone.Remove(context.Background(), c.db.DB, u.Id)
	if err != nil {
		return response.InternalServerError(title, "the phone number could not be removed")
	}
	if was != "" {
		c.phoneChanged(u, dto.Ctx.ClientID, "")
	}
	return response.Success(map[string]any{"phone": ""}, title, "phone number removed", nil)
}

// phoneChanged tells the person's email that the number they sign in with changed ("" removed).
func (c *AuthController) phoneChanged(u *identityuser.User, clientID, number string) {
	if u.Email == "" {
		return
	}
	ending := ""
	if len(number) > 4 {
		ending = number[len(number)-4:]
	}
	c.tellPhone(u.Id, clientID, "phone-changed", "email", "The phone number you sign in with changed", map[string]any{"ending": ending, "owner": u.Email})
}

func (c *AuthController) tellPhone(userID, clientID, key, channel, subject string, data map[string]any) {
	if c.tracker == nil {
		return
	}
	c.tracker.Message("apps.notification.message.new", map[string]any{
		"reference": key + "-" + uuid.NewString(),
		"userId":    userID,
		"clientId":  clientID,
		"key":       key,
		"channels":  []string{channel},
		"data":      data,
		"subject":   subject,
		"type":      "security",
		"priority":  "high",
		"scope":     "user",
	})
}
