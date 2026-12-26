package auth

import (
	"context"
	"time"

	"github.com/awesome-goose/goose/types"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/legal"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// Legal documents (pkg/legal).
//
// GET /legal lists the documents in force (open: a sign-up form shows them).
// A sign-up (POST /secret, or the first POST /otp/verify) may carry `legal`,
// each person's document and the version shown; it is recorded, and with
// IDENTITY_LEGAL_REQUIRED=true a sign-up without the current versions is 400
// terms_required. GET /legal/status names the person's documents they have no
// acceptance of that still counts (a material new version, or an account made
// through a provider or SSO), and `first` says they never accepted any; POST
// /legal/accept records them.

// LegalDto carries GET /legal and GET /legal/status.
type LegalDto struct {
	Ctx ntxctx.NTXContext `context:"ntx"`
}

// AcceptLegalDto carries POST /legal/accept.
type AcceptLegalDto struct {
	Ctx ntxctx.NTXContext `context:"ntx"`
	// Documents maps each document accepted to the version shown.
	Documents map[string]string `json:"documents"`
}

// LegalDocuments is GET /legal.
func (c *AuthController) LegalDocuments(dto *LegalDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	return response.Success(legal.Documents(), title, "", nil)
}

func (c *AuthController) legalDue(ctx context.Context, userID string) ([]legal.Document, error) {
	return legal.Due(ctx, c.db.DB, legal.SubjectUser, userID, legal.For(legal.SubjectUser))
}

// LegalStatus is GET /legal/status.
func (c *AuthController) LegalStatus(dto *LegalDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if dto.Ctx.UserID == "" || c.db == nil {
		return response.Unauthorized(title, "sign in first")
	}
	due, err := c.legalDue(context.Background(), dto.Ctx.UserID)
	if err != nil {
		return response.InternalServerError(title, "the documents you accepted could not be read")
	}
	ever, err := legal.Ever(context.Background(), c.db.DB, legal.SubjectUser, dto.Ctx.UserID)
	if err != nil {
		return response.InternalServerError(title, "the documents you accepted could not be read")
	}
	return response.Success(map[string]any{"due": due, "first": !ever}, title, "", nil)
}

// AcceptLegal is POST /legal/accept: the person accepts current versions of
// their own documents (a workspace's are the host's to record).
func (c *AuthController) AcceptLegal(dto *AcceptLegalDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if dto.Ctx.UserID == "" || c.db == nil {
		return response.Unauthorized(title, "sign in first")
	}
	if len(dto.Documents) == 0 {
		return response.BadRequest(title, "name the documents you accept")
	}
	mine := map[string]bool{}
	for _, id := range legal.For(legal.SubjectUser) {
		mine[id] = true
	}
	for doc, version := range dto.Documents {
		if !mine[doc] {
			return response.BadRequest(title, "a person accepts only their own documents here")
		}
		if version != legal.Current(doc) {
			return response.ErrorCode(title, "that version is no longer the current one; read it again", 409, "terms_changed")
		}
	}
	ctx := context.Background()
	now := time.Now().UTC()
	for doc, version := range dto.Documents {
		if err := legal.Record(ctx, c.db.DB, legal.SubjectUser, dto.Ctx.UserID, doc, version, dto.Ctx.UserID, legal.AtSignIn, now); err != nil {
			return response.InternalServerError(title, "your acceptance could not be recorded")
		}
	}
	due, err := c.legalDue(ctx, dto.Ctx.UserID)
	if err != nil {
		return response.InternalServerError(title, "the documents you accepted could not be read")
	}
	return response.Success(map[string]any{"due": due}, title, "", nil)
}

// legalAtSignUp refuses a sign-up that did not show the person's documents in
// their current versions, when IDENTITY_LEGAL_REQUIRED is on.
func legalAtSignUp(versions map[string]string, title string) types.Output {
	if legal.Required() && !legal.Matches(versions, legal.For(legal.SubjectUser)) {
		return response.ErrorCode(title, "accept the current terms to sign up", 400, "terms_required")
	}
	return nil
}

// recordSignUpLegal records the current versions a sign-up carried.
func (c *AuthController) recordSignUpLegal(userID string, versions map[string]string) {
	if c.db == nil || len(versions) == 0 {
		return
	}
	now := time.Now().UTC()
	for _, doc := range legal.For(legal.SubjectUser) {
		if v := versions[doc]; v != "" && v == legal.Current(doc) {
			_ = legal.Record(context.Background(), c.db.DB, legal.SubjectUser, userID, doc, v, userID, legal.AtSignUp, now)
		}
	}
}
