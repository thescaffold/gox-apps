package auth

import (
	"context"
	"strings"
	"time"

	"github.com/awesome-goose/goose/types"
	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/deletion"
	identityotp "github.com/thescaffold/gox-apps/libs/identity/pkg/otp"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/phone"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/revocation"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// CloseAccountDto carries POST /account/close and DELETE /account.
type CloseAccountDto struct {
	Ctx ntxctx.NTXContext `context:"ntx"`
	// Confirm is the account's email address, typed, or the phone number it proved when it has none.
	Confirm string `json:"confirm" binding:"required"`
}

// CloseAccount closes the caller's account: it can no longer sign in, its
// devices and refresh tokens are dropped, and every access token already
// issued stops working. A person who is the only owner of a workspace must
// hand it over first, when the host says who that is (409 sole_owner,
// deletion.SetSoleOwner). The account is then due for erasure
// (pkg/deletion): at once, or after IDENTITY_DELETION_GRACE_DAYS, during
// which signing in reopens it and a notice (template account-deletion) says
// so. Nothing is erased until the host runs deletion.Purge.
func (c *AuthController) CloseAccount(dto *CloseAccountDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	u, _ := c.userEntity.First(`"id" = ?`, dto.Ctx.UserID)
	if u == nil {
		return response.Unauthorized(title, "sign in first")
	}
	ctx := context.Background()
	if u.Email == "" && c.db != nil {
		n, err := phone.Of(ctx, c.db.DB, u.Id)
		if err != nil {
			return response.InternalServerError(title, "could not check your phone number")
		}
		typed, typ, err := identityotp.Normalize(dto.Confirm)
		if n == nil || err != nil || typ != identityotp.Phone || typed != n.Phone {
			return response.BadRequest(title, "type your phone number to confirm")
		}
	} else if !strings.EqualFold(strings.TrimSpace(dto.Confirm), u.Email) {
		return response.BadRequest(title, "type your email address to confirm")
	}
	owned, err := deletion.SoleOwnerOf(ctx, u.Id)
	if err != nil {
		return response.InternalServerError(title, "could not check the workspaces you own")
	}
	if len(owned) > 0 {
		return response.ErrorCode(title, "you are the only owner of "+strings.Join(owned, ", ")+"; make someone else an owner first, or delete it", 409, "sole_owner")
	}
	c.upsertAttribute(u.Id, "account", deletion.ClosedAttr, time.Now().UTC().Format(time.RFC3339))
	if c.deviceSessionEntity != nil {
		_, _ = c.deviceSessionEntity.Delete(`"user_id" = ?`, u.Id)
	}
	answer := map[string]any{"closed": true}
	if c.db != nil {
		_ = c.db.DB.Exec(`DELETE FROM "IdentityTokens" WHERE "user_id" = ?`, u.Id).Error
		purgeAt, err := deletion.Schedule(ctx, c.db.DB, u.Id, time.Now())
		if err != nil {
			return response.InternalServerError(title, "could not record that")
		}
		answer["purgeAt"] = purgeAt
		if deletion.Grace() > 0 {
			c.deletionNotice(u.Id, u.Email, dto.Ctx.ClientID, purgeAt)
		}
	}
	if _, err := revocation.RevokeUser(ctx, u.Id, "closed"); err != nil {
		return response.InternalServerError(title, "could not end your sessions")
	}
	deletion.Requested(ctx, u.Id)
	return response.Success(answer, title, "account closed", nil)
}

// deletionNotice tells the person when their account will be erased and that
// signing in before then keeps it.
func (c *AuthController) deletionNotice(userID, email, clientID string, purgeAt time.Time) {
	if c.tracker == nil || email == "" {
		return
	}
	c.tracker.Message("apps.notification.message.new", map[string]any{
		"reference": "account-deletion-" + uuid.NewString(),
		"userId":    userID,
		"clientId":  clientID,
		"key":       "account-deletion",
		"channels":  []string{"email"},
		"data":      map[string]any{"owner": email, "date": purgeAt.Format("2 January 2006"), "link": publicBaseURL()},
		"subject":   "Your account will be deleted",
		"type":      "security",
		"priority":  "high",
		"scope":     "user",
	})
}

// closure reports whether the account is closed and, if so, whether it is
// inside its deletion grace period (signing in reopens it).
func (c *AuthController) closure(userID string) (closed, inGrace bool) {
	if c.attributeEntity == nil {
		return false, false
	}
	if a, _ := c.attributeEntity.First(`"user_id" = ? AND "key" = ?`, userID, deletion.ClosedAttr); a == nil {
		return false, false
	}
	if c.db == nil {
		return true, false
	}
	in, err := deletion.InGrace(context.Background(), c.db.DB, userID, time.Now())
	return true, err == nil && in
}

// closedForGood is a closed account that signing in cannot reopen.
func (c *AuthController) closedForGood(userID string) bool {
	closed, inGrace := c.closure(userID)
	return closed && !inGrace
}

// reopen keeps an account its person signed in to during the grace period.
func (c *AuthController) reopen(userID string) {
	if closed, inGrace := c.closure(userID); closed && inGrace {
		_, _ = deletion.Reopen(context.Background(), c.db.DB, userID, time.Now())
	}
}

// usableReopening is usable, after reopening an account in its grace period
// (the second sign-in step completes a sign-in, which reopens it).
func (c *AuthController) usableReopening(userID string) bool {
	if c.usable(userID) {
		return true
	}
	c.reopen(userID)
	return c.usable(userID)
}
