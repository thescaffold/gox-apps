package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/awesome-goose/goose/io/output"
	"github.com/awesome-goose/goose/types"
	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/export"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/mfa"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// Data export (pkg/export).
//
// POST /account/export returns a download link that works once and for 24
// hours, tells the person by email (template data-export; the link itself is
// never sent) and records the request. A person with a second factor proves it
// first, as for changing their factors (challenge from POST /mfa/challenge, and
// code, recoveryCode or assertion). Opening the link (GET
// /account/export/download?token=…, no session: the link is the credential)
// has the host build the archive then and streams it. GET /account/exports is
// the person's history. 503 while the host has set no builder.

var limitExportDownload = abuse.Limit{Max: 30, Window: 10 * time.Minute, PerAddress: true}

// RequestExportDto carries POST /account/export.
type RequestExportDto struct {
	Ctx          ntxctx.NTXContext `context:"ntx"`
	Challenge    string            `json:"challenge"`
	Code         string            `json:"code"`
	RecoveryCode string            `json:"recoveryCode"`
	Assertion    json.RawMessage   `json:"assertion"`
}

// ExportsDto carries GET /account/exports.
type ExportsDto struct {
	Ctx ntxctx.NTXContext `context:"ntx"`
}

// DownloadExportDto carries GET /account/export/download.
type DownloadExportDto struct {
	Ctx   ntxctx.NTXContext `context:"ntx"`
	Token string            `query:"token"`
}

// ExportPathEnv is where identity's routes are reached from a browser, for the
// download link (default /api/apps/identity).
const ExportPathEnv = "IDENTITY_PUBLIC_PATH"

func exportLink(token string) string {
	base := strings.TrimRight(os.Getenv(ExportPathEnv), "/")
	if base == "" {
		base = "/api/apps/identity"
	}
	return publicBaseURL() + base + "/account/export/download?token=" + url.QueryEscape(token)
}

// RequestExport is POST /account/export.
func (c *AuthController) RequestExport(dto *RequestExportDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if dto.Ctx.UserID == "" || c.db == nil {
		return response.Unauthorized(title, "sign in first")
	}
	ctx := context.Background()
	if c.mfa != nil {
		on, err := c.mfa.Enrolled(ctx, dto.Ctx.UserID)
		if err != nil {
			return response.InternalServerError(title, "could not check your second factor")
		}
		if on {
			if err := c.mfa.Prove(ctx, dto.Ctx.UserID, dto.Challenge, mfa.Proof{Code: dto.Code, RecoveryCode: dto.RecoveryCode, Assertion: dto.Assertion}); err != nil {
				return mfaError(c.mfaTitle(dto.Ctx.Preference), err)
			}
		}
	}
	if !export.Available() {
		return response.Error(title, "exports are not available right now", 503)
	}
	token, expires, err := export.Create(ctx, c.db.DB, dto.Ctx.UserID, dto.Ctx.IP, time.Now().UTC())
	if err != nil {
		return response.InternalServerError(title, "the export could not be prepared")
	}
	c.exportNotice(dto.Ctx.UserID, dto.Ctx.ClientID, expires)
	return response.Success(map[string]any{"url": exportLink(token), "token": token, "expiresAt": expires}, title,
		"your download link works once, until "+expires.Format("2 January 2006 at 15:04 UTC"), nil)
}

// Exports is GET /account/exports: the person's exports, newest first.
func (c *AuthController) Exports(dto *ExportsDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if dto.Ctx.UserID == "" || c.db == nil {
		return response.Unauthorized(title, "sign in first")
	}
	rows, err := export.History(context.Background(), c.db.DB, dto.Ctx.UserID, 20)
	if err != nil {
		return response.InternalServerError(title, "your exports could not be read")
	}
	if rows == nil {
		rows = []export.Record{}
	}
	return response.Success(rows, title, "", nil)
}

// exportName is the downloaded file's name, before the date
// (IDENTITY_EXPORT_NAME, default "export").
func exportName() string {
	if v := strings.TrimSpace(os.Getenv("IDENTITY_EXPORT_NAME")); v != "" {
		return v
	}
	return "export"
}

// DownloadExport is GET /account/export/download?token=…
func (c *AuthController) DownloadExport(dto *DownloadExportDto) types.Output {
	title := c.lang.Translate("apps.identity.app.title", nil, dto.Ctx.Preference)
	if out := c.limitAddress(context.Background(), "export-download", dto.Ctx, limitExportDownload, title); out != nil {
		return out
	}
	if c.db == nil || !export.Available() {
		return response.Error(title, "exports are not available right now", 503)
	}
	userID, err := export.Redeem(context.Background(), c.db.DB, dto.Token, dto.Ctx.IP, time.Now().UTC())
	if errors.Is(err, export.ErrGone) {
		return response.ErrorCode(title, "this download link has expired or was already used; ask for a new export", 410, "export_gone")
	}
	if err != nil {
		return response.InternalServerError(title, "the export could not be opened")
	}
	name := exportName() + "-" + time.Now().UTC().Format("2006-01-02") + ".zip"
	return output.StreamContext(func(ctx context.Context, write func([]byte) error) error {
		return export.Build(ctx, userID, writerFunc(write))
	},
		output.WithStreamContentType("application/zip"),
		output.WithStreamHeaders(map[string]string{
			"Content-Disposition": `attachment; filename="` + name + `"`,
			"Cache-Control":       "no-store",
			"Referrer-Policy":     "no-referrer",
		}),
	)
}

// writerFunc adapts the stream's write callback to an io.Writer.
type writerFunc func([]byte) error

func (f writerFunc) Write(b []byte) (int, error) {
	if err := f(b); err != nil {
		return 0, err
	}
	return len(b), nil
}

// exportNotice tells the person an export was made, so one they did not ask
// for is noticed. The link itself is never sent.
func (c *AuthController) exportNotice(userID, clientID string, expires time.Time) {
	if c.tracker == nil {
		return
	}
	u, _ := c.userEntity.First(`"id" = ?`, userID)
	if u == nil || u.Email == "" {
		return
	}
	c.tracker.Message("apps.notification.message.new", map[string]any{
		"reference": "data-export-" + uuid.NewString(),
		"userId":    userID,
		"clientId":  clientID,
		"key":       "data-export",
		"channels":  []string{"email"},
		"data":      map[string]any{"owner": u.Email, "until": expires.Format("2 January 2006 at 15:04 UTC"), "link": publicBaseURL()},
		"subject":   "An export of your data was made",
		"type":      "security",
		"priority":  "high",
		"scope":     "user",
	})
}
