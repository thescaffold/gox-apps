// Package auth ports the email/password auth surface from
// ntx-apps/libs/identity/src/app.controller.ts (there is no separate TS
// auth/identity controller — all of /initiate, /verify, /secret, /login,
// /reset-secret/{initiate,verify,update} and /attributes live on that one
// file, :101 onward) into gox's own existing schema (User, Attribute, UCW,
// Workspace, Device, DeviceSession, DeviceLog, RoleType, PermissionType,
// Permission — the same entities identity/app/provider's AuthorizeController
// already uses for the OAuth login flow).
//
// This is a scoped port, not a byte-for-byte one — PLAN M0-27a needs guard's
// sign-up/verify/sign-in/reset-password flows working end to end against
// Origine's actual schema, not TS's. Deliberately left out (see the research
// this was ported from for the full TS behaviour):
//
//   - The invite flow (workspaceId/roleTypeId threaded through initiate →
//     verify → secret). Origine's Invite entity is missing the ref/type/
//     stage/roleTypeId columns TS's version filters and updates on, and
//     guard's own initiate/verify/secret forms never send these fields
//     today. Building it out is a separate, additive-migration task.
//   - AES-256-CBC envelope encryption around the bcrypt hash. TS encrypts
//     the bcrypt digest at rest (ENCRYPTION_KEY) to interoperate with an
//     existing TS-created Users table; Origine's User table has no such
//     legacy data to stay compatible with, so the secret column just holds
//     the bcrypt hash directly (pkg/secret over security.Hash/Compare).
//   - Per-user Role *assignment* (a Role row linking a user to a RoleType).
//     seedDefaultRoles below only ensures the global RoleType/PermissionType
//     /Permission catalog rows exist, exactly like provider/authorize
//     .controller.go's already-shipped seedDefaultRoles does for the OAuth
//     path — neither path assigns a user a Role row today. Real per-user
//     RBAC assignment is a bigger, pre-existing gap this task didn't create
//     and isn't scoped to fix.
//   - TS's per-workspace token minting and "platform role" computation on
//     /login. Token issuance here reuses identity/pkg's already-live
//     AuthService.Login/IssueTokensByHandle (the same one
//     provider/authorize.controller.go already calls after an OAuth
//     exchange) for one access+refresh pair, rather than inventing a third,
//     divergent token shape.
//   - (Done in PLAN M1-40, see device.go.) Cookie-based device continuity
//     (`x_ntx_device_id`): a response's headers can carry Set-Cookie through
//     the Output's Headers() map, so sign-in and sign-up now open a device
//     session on the browser's own device, and GET sessions, POST logout,
//     GET user-clients and POST client-log/register serve the browser shell.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/awesome-goose/goose/types"
	identityattribute "github.com/thescaffold/gox-apps/libs/identity/app/attribute"
	identityclient "github.com/thescaffold/gox-apps/libs/identity/app/client"
	identityclientlog "github.com/thescaffold/gox-apps/libs/identity/app/clientlog"
	identitydevice "github.com/thescaffold/gox-apps/libs/identity/app/device"
	identitydevicelog "github.com/thescaffold/gox-apps/libs/identity/app/devicelog"
	identitydevicesession "github.com/thescaffold/gox-apps/libs/identity/app/devicesession"
	identitypermission "github.com/thescaffold/gox-apps/libs/identity/app/permission"
	identitypermissiontype "github.com/thescaffold/gox-apps/libs/identity/app/permissiontype"
	identityroletype "github.com/thescaffold/gox-apps/libs/identity/app/roletype"
	identityuser "github.com/thescaffold/gox-apps/libs/identity/app/user"
	identityucw "github.com/thescaffold/gox-apps/libs/identity/app/userclientworkspace"
	identityworkspace "github.com/thescaffold/gox-apps/libs/identity/app/workspace"
	identitypkg "github.com/thescaffold/gox-apps/libs/identity/pkg"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/events"
	"github.com/thescaffold/gox-packages/libs/core/i18n"
	"github.com/thescaffold/gox-packages/libs/core/response"
	"github.com/thescaffold/gox-packages/libs/core/security"
	"github.com/thescaffold/gox-packages/libs/core/services"
	"github.com/thescaffold/gox-packages/libs/core/services/otp"
	identityotp "github.com/thescaffold/gox-apps/libs/identity/pkg/otp"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/account"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/secret"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/revocation"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/mfa"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/sso"
	"github.com/thescaffold/gox-packages/libs/core/utils"
	"sync"
)

// otpToken is the decoded shape of the base64 `token` field every
// verify/secret/reset-secret handler receives — the otp.Service's own
// `OTP.Hashed` field, round-tripped. Field order matches otp.OTP's JSON tags
// (value, owner, type, userId), which in turn mirrors TS's object-literal
// insertion order.
type otpToken struct {
	Value  string `json:"value"`
	Owner  string `json:"owner"`
	Type   string `json:"type"`
	UserID string `json:"userId"`
}

func decodeToken(token string) (otpToken, error) {
	raw, err := security.FromBase64(token)
	if err != nil {
		return otpToken{}, err
	}
	var out otpToken
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return otpToken{}, err
	}
	if out.Value == "" || out.Owner == "" || out.UserID == "" {
		return otpToken{}, errors.New("malformed token")
	}
	return out, nil
}

// registerInitiateEntry / resetInitiateEntry are the cache payloads Initiate
// and ResetSecretInitiate stash, mirroring TS's
// `user:register:initiate:<ref>:<type>` / `user:secret-reset:initiate:<ref>:<type>`
// cache entries (minus the invite-only sessionId field).
type registerInitiateEntry struct {
	Id       string `json:"id"`
	Ref      string `json:"ref"`
	Type     string `json:"type"`
	ClientId string `json:"clientId"`
}

const (
	registerInitiatePrefix = "identity:register:initiate:"
	registerVerifyPrefix   = "identity:register:verify:"
	resetInitiatePrefix    = "identity:reset:initiate:"
	tempEntryTTL           = 24 * time.Hour
)

// AuthController hosts the email/password auth surface — see the package
// doc for what this does and doesn't port from TS.
type AuthController struct {
	userEntity           *identityuser.UserEntity                     `inject:""`
	attributeEntity      *identityattribute.AttributeEntity           `inject:""`
	workspaceEntity      *identityworkspace.WorkspaceEntity           `inject:""`
	ucwEntity            *identityucw.UserClientWorkspaceEntity       `inject:""`
	deviceEntity         *identitydevice.DeviceEntity                 `inject:""`
	deviceSessionEntity  *identitydevicesession.DeviceSessionEntity   `inject:""`
	deviceLogEntity      *identitydevicelog.DeviceLogEntity           `inject:""`
	clientEntity         *identityclient.ClientEntity                 `inject:""`
	clientLogEntity      *identityclientlog.ClientLogEntity           `inject:""`
	clientLog            *identityclientlog.ClientLogService
	roleTypeEntity       *identityroletype.RoleTypeEntity             `inject:""`
	permissionTypeEntity *identitypermissiontype.PermissionTypeEntity `inject:""`
	permissionEntity     *identitypermission.PermissionEntity         `inject:""`
	cache                services.CacheBackend                        `inject:""`
	tracker              *events.TrackerService                       `inject:""`
	lang                 *i18n.Service                                `inject:""`
	auth                 *identitypkg.AuthService                     `inject:""`

	// otpSvc is constructed lazily from the injected CacheBackend (Boot,
	// below) rather than trusting DI to inject *otp.Service directly — the
	// upstream research for this task flagged that goose's container may not
	// register a CoreModule-declared root instance as a resolvable binding,
	// which would hand this a zero-value Service (nil cache). Constructing
	// it ourselves from a field we already know is wired removes the doubt.
	otpSvc *otp.Service

	// db backs the passwordless sign-in codes (durable, unlike the cache).
	db     *sql.Db                 `inject:""`
	signin *identityotp.Service

	// Single sign-on (sso.go). Built at Boot; nil when no database.
	ssoStore  *sso.Store
	ssoClient *sso.Client

	// Two-factor sign-in (mfa.go). Built at Boot; nil when no database.
	mfa *mfa.Service

	// Rate limits and lockouts (abuse.go). Built at Boot when
	// IDENTITY_ABUSE_CONTROL is on; nil (no limits) otherwise.
	abuse *abuse.Store
}

func (c *AuthController) Boot(_ types.Kernel) error {
	if c.signin == nil && c.db != nil {
		c.signin = &identityotp.Service{DB: c.db.DB}
	}
	if c.otpSvc == nil {
		c.otpSvc = otp.New(c.cache, 7*time.Minute)
	}
	if c.ssoStore == nil && c.db != nil {
		c.ssoStore = &sso.Store{DB: c.db.DB}
		c.ssoClient = sso.New(os.Getenv("SSO_ALLOW_PRIVATE") == "true")
		sso.SetStore(c.ssoStore)
		revocation.SetStore(&revocation.Store{DB: c.db.DB})
	}
	c.bootMfa()
	if c.abuse == nil && c.db != nil && abuse.Enabled() {
		c.abuse = &abuse.Store{DB: c.db.DB}
	}
	return nil
}

// Initiate mirrors TS POST /initiate (app.controller.ts:697-764) — register
// step 1: reject a duplicate ref, otherwise mint (or resend) an OTP under a
// temporary id and cache the pending registration for 24h.
func (c *AuthController) Initiate(dto *InitiateDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)

	if out, bad := needClient(title, dto.ClientId); bad {
		return out
	}
	if out := c.limitAddress(context.Background(), "sign-up", dto.Ctx, limitSignUp, title); out != nil {
		return out
	}
	if sso.Enforced(context.Background(), dto.Ref) {
		return c.ssoEnforcedResponse(pref)
	}
	if existing, _ := c.userEntity.First(`"ref" = ? OR "email" = ?`, dto.Ref, dto.Ref); existing != nil {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.initiate.error.duplicate", nil, pref))
	}
	if out := c.requirePow(dto.PowChallenge, dto.PowSolution, title); out != nil {
		return out
	}

	key := registerInitiatePrefix + dto.Ref + ":" + dto.Type
	id := ""
	if cached, ok := c.cache.Get(key); ok {
		var entry registerInitiateEntry
		if json.Unmarshal([]byte(cached), &entry) == nil {
			id = entry.Id
		}
	}
	if id == "" {
		id = utils.UUID()
		entry := registerInitiateEntry{Id: id, Ref: dto.Ref, Type: dto.Type, ClientId: dto.ClientId}
		bytes, _ := json.Marshal(entry)
		c.cache.Set(key, string(bytes), tempEntryTTL)
	}

	rec := c.otpSvc.Initiate(dto.Type, id, dto.Ref, "register")
	c.sendVerificationEmail(dto.Ref, id, dto.ClientId, rec)

	return response.Success(map[string]any{"id": id}, title,
		c.lang.Translate("apps.identity.app.post.initiate.success", map[string]any{"type": dto.Type}, pref), nil)
}

// Verify mirrors TS POST /verify (app.controller.ts:766-919) — register step
// 2. Verifies the OTP without clearing it (the same token is re-verified,
// clearing it, by Secret) and stashes the pending registration under its
// permanent-looking `id` for Secret to pick up.
func (c *AuthController) Verify(dto *VerifyDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)

	tok, err := decodeToken(dto.Token)
	if err != nil {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.verify.error.expired", nil, pref))
	}

	key := registerInitiatePrefix + tok.Owner + ":" + tok.Type
	if _, ok := c.cache.Get(key); !ok {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.verify.error.expired", nil, pref))
	}

	if _, err := c.otpSvc.Verify(tok.Value, tok.Type, tok.UserID, tok.Owner, "register", false); err != nil {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.verify.error.mismatch", nil, pref))
	}

	entry := registerInitiateEntry{Id: tok.UserID, Ref: tok.Owner, Type: tok.Type}
	if cached, ok := c.cache.Get(key); ok {
		_ = json.Unmarshal([]byte(cached), &entry)
	}
	bytes, _ := json.Marshal(entry)
	c.cache.Set(registerVerifyPrefix+tok.UserID, string(bytes), tempEntryTTL)

	return response.Success(map[string]any{"id": tok.UserID, "userAlreadyExist": false, "client": c.clientInfo(entry.ClientId)}, title,
		c.lang.Translate("apps.identity.app.post.verify.success.new", nil, pref), nil)
}

// Secret mirrors TS POST /secret (app.controller.ts:921-1194) — register
// step 3: set the password, create the account, bootstrap a workspace, and
// sign the user in.
func (c *AuthController) Secret(dto *SecretDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)

	if dto.Secret != dto.ConfirmSecret {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.secret.error.mismatch", nil, pref))
	}
	if code, p := secret.Refusal(dto.Secret); p != "" {
		return response.ErrorCode(title, p, 400, code)
	}
	if out := legalAtSignUp(dto.Legal, title); out != nil {
		return out
	}

	tok, err := decodeToken(dto.Token)
	if err != nil {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.secret.error.unknown", nil, pref))
	}
	if _, err := c.otpSvc.Verify(tok.Value, tok.Type, tok.UserID, tok.Owner, "register", true); err != nil {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.secret.error.unknown", nil, pref))
	}

	verifyKey := registerVerifyPrefix + tok.UserID
	entry := registerInitiateEntry{Id: tok.UserID, Ref: tok.Owner, Type: tok.Type}
	if cached, ok := c.cache.Get(verifyKey); ok {
		_ = json.Unmarshal([]byte(cached), &entry)
	} else {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.secret.error.unknown", nil, pref))
	}

	hashed, err := secret.Hash(dto.Secret)
	if err != nil {
		return response.InternalServerError(title, err.Error())
	}
	name := strings.TrimSpace(dto.FirstName + " " + dto.LastName)
	if name == "" {
		name = entry.Ref
	}
	ref, userType := entry.Ref, entry.Type
	newUser := &identityuser.User{
		Ref: &ref, Type: &userType, Name: name, Email: entry.Ref, Secret: &hashed,
	}
	if err := c.userEntity.Insert(newUser); err != nil {
		return response.InternalServerError(title, err.Error())
	}

	ws := c.bootstrapWorkspace(newUser, entry.ClientId)
	c.recordSignUpLegal(newUser.Id, dto.Legal)

	if dto.ReferralCode != "" {
		c.redeemReferralCode(newUser.Id, dto.ReferralCode)
	}
	c.upsertAttributes(newUser.Id, "user", map[string]string{
		"first_name": dto.FirstName,
		"last_name":  dto.LastName,
		"email":      entry.Ref,
		"username":   strings.ToLower(strings.ReplaceAll(name, " ", "-")),
	})
	c.upsertAttributes(newUser.Id, "preference", map[string]string{
		"theme": dto.Theme, "language": dto.Language, "timezone": dto.Timezone,
		"country": dto.Country, "currency": dto.Currency,
	})
	c.seedDefaultRoles()
	c.cache.Del(verifyKey)
	identityuser.Created(c.tracker, newUser, entry.ClientId, wsID(ws), "password")

	// The new account has exactly one workspace at this point (just
	// bootstrapped above) — no need to re-verify the password we just set,
	// IssueTokens goes straight from the User row we already have.
	deviceId, sessionId := c.bootstrapDevice(newUser.Id, entry.ClientId, "", cookieValue(dto.Cookie, DeviceCookie))
	access, refresh, err := c.auth.IssueTokens(newUser, entry.ClientId, wsID(ws), sessionId)
	if err != nil {
		return response.Unauthorized(title, err.Error())
	}

	// the new account is signed in on this browser: open its device session too,
	// with or without a workspace (one created later is handed out from it)
	c.logDeviceLogin(deviceId, sessionId, dto.Ctx)
	return withDeviceCookie(response.Success(c.sessionPayload(newUser, entry.ClientId, sessionId, map[string]any{
		"user":         maskUser(newUser),
		"accessToken":  access,
		"refreshToken": refresh,
	}), title, c.lang.Translate("apps.identity.app.post.secret.success", nil, pref), nil), deviceId)
}

// Login mirrors TS POST /login (app.controller.ts:1196-1363). Credential
// verification and token issuance are identity/pkg's already-live
// AuthService (split into VerifyCredentials/IssueTokens, PLAN M1-02, so the
// closed/suspended checks below can run strictly *after* the password is
// verified and *before* tokens are issued — checking them before
// VerifyCredentials would let a request with no valid password at all learn
// whether an account exists and is suspended); this handler layers on the
// workspace/attribute/device bootstrap guard's gate.component.ts actually
// consumes.
func (c *AuthController) Login(dto *LoginDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)

	if out, bad := needClient(title, dto.ClientId); bad {
		return out
	}
	if sso.Enforced(context.Background(), dto.Ref) {
		return c.ssoEnforcedResponse(pref)
	}
	ctx := context.Background()
	if out := c.limitAddress(ctx, "login", dto.Ctx, limitLogin, title); out != nil {
		return out
	}
	lock := signInKey(dto.Ref)
	if out := c.lockedOut(ctx, lock, title); out != nil {
		return out
	}
	u, err := c.auth.VerifyCredentials(dto.Ref, dto.Secret)
	if err != nil {
		if out := c.failed(ctx, lock, title); out != nil {
			return out
		}
		return response.Unauthorized(title,
			c.lang.Translate("apps.identity.app.post.login.error.invalid-request", nil, pref))
	}
	c.succeeded(ctx, lock)

	if c.closedForGood(u.Id) {
		return response.Unauthorized(title,
			c.lang.Translate("apps.identity.app.post.login.error.invalid-request", nil, pref))
	}
	if suspended, _ := c.attributeEntity.First(`"user_id" = ? AND "key" = ?`, u.Id, "suspended_at"); suspended != nil {
		return response.Unauthorized(title,
			c.lang.Translate("apps.identity.app.post.login.error.suspended", nil, pref))
	}
	// An initial password (pkg/account) is changed before anything is issued.
	if out, stop := c.initialPasswordStep(u, dto.ClientId); stop {
		return out
	}
	// A person with 2FA finishes at POST /mfa/verify; nothing is issued yet.
	if out, stop := c.secondStep(u, dto.ClientId, dto.UserAgent, pref); stop {
		return out
	}
	// signing in during a deletion grace period keeps the account
	c.reopen(u.Id)

	// Login selects a workspace (U-S9, PLAN M1-02): the user's first
	// membership by default. A different one is reached via SwitchWorkspace
	// once the client has shown them the `workspaces` list this response
	// carries — Login itself never accepts a client-requested workspaceId,
	// so there's nothing here to re-verify against UCW membership.
	workspaces := c.workspacesForUser(u.Id, dto.ClientId)
	workspaceId := ""
	if len(workspaces) > 0 {
		workspaceId = workspaces[0].Id
	}

	deviceId, sessionId := c.bootstrapDevice(u.Id, dto.ClientId, dto.UserAgent, cookieValue(dto.Cookie, DeviceCookie))
	access, refresh, err := c.auth.IssueTokens(u, dto.ClientId, workspaceId, sessionId)
	if err != nil {
		return response.Unauthorized(title,
			c.lang.Translate("apps.identity.app.post.login.error.invalid-request", nil, pref))
	}

	// A device session for everyone signed in, with or without a workspace: it is
	// what the browser re-mints its token from (GET sessions), and it hands out the
	// workspace's token once the person creates or joins one.
	c.logDeviceLogin(deviceId, sessionId, dto.Ctx)

	return withDeviceCookie(response.Success(c.sessionPayload(u, dto.ClientId, sessionId, map[string]any{
		"user":         maskUser(u),
		"accessToken":  access,
		"refreshToken": refresh,
	}), title, c.lang.Translate("apps.identity.app.post.login.success", nil, pref), nil), deviceId)
}

// SwitchWorkspace mirrors TRD §6.14/U-S9's "a workspace switch re-issues
// claims": the client already has the `workspaces` list from Login or
// Attributes and picks a different one. dto.WorkspaceId is client-supplied
// and untrusted until checked against UserClientWorkspace — without that
// check this would be the exact same shape of IDOR U-S9 exists to close,
// just moved to a new endpoint: any authenticated user could mint a token
// scoped to a workspace they don't belong to simply by asking for its id.
func (c *AuthController) SwitchWorkspace(dto *SwitchWorkspaceDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)

	if dto.Ctx.UserID == "" || dto.Ctx.ClientID == "" {
		return response.Unauthorized(title,
			c.lang.Translate("apps.identity.app.post.switch.error.unauthorized", nil, pref))
	}

	link, _ := c.ucwEntity.First(`"user_id" = ? AND "client_id" = ? AND "workspace_id" = ?`,
		dto.Ctx.UserID, dto.Ctx.ClientID, dto.WorkspaceId)
	if link == nil {
		link = c.ownerLinkForClient(dto.Ctx.UserID, dto.Ctx.ClientID, dto.WorkspaceId)
	}
	if link == nil {
		return response.Unauthorized(title,
			c.lang.Translate("apps.identity.app.post.switch.error.forbidden", nil, pref))
	}

	u, _ := c.userEntity.First(`"id" = ?`, dto.Ctx.UserID)
	if u == nil {
		return response.Unauthorized(title,
			c.lang.Translate("apps.identity.app.post.switch.error.unauthorized", nil, pref))
	}

	access, refresh, err := c.auth.IssueTokens(u, dto.Ctx.ClientID, dto.WorkspaceId, sessionOf(dto.Ctx))
	if err != nil {
		return response.InternalServerError(title, err.Error())
	}

	return response.Success(map[string]any{
		"accessToken":  access,
		"refreshToken": refresh,
	}, title, c.lang.Translate("apps.identity.app.post.switch.success", nil, pref), nil)
}

// needClient refuses a request that names no app: memberships, devices and sign-in codes are kept
// per client, so a session without one would make workspaces nobody can switch into. The DTOs
// mark clientId required, but binding tags are not enforced on these routes.
func needClient(title, clientID string) (types.Output, bool) {
	if strings.TrimSpace(clientID) == "" {
		return response.ErrorCode(title, "clientId is required: name the app you are signing in from", 400, "invalid"), true
	}
	return nil, false
}

// ownerLinkForClient lets an owner into their workspace from any app: memberships are recorded
// per client, so an owner who signs in from another app than the one that made the workspace
// would otherwise be locked out of it. When userID owns ws (a live workspace) under another
// client, the owner membership is recorded for this client too and returned. Only owners: a
// member under another client is not let in this way.
func (c *AuthController) ownerLinkForClient(userID, clientID, ws string) *identityucw.UserClientWorkspace {
	if userID == "" || clientID == "" || ws == "" {
		return nil
	}
	if w, _ := c.workspaceEntity.First(`"id" = ?`, ws); w == nil {
		return nil
	}
	if o, _ := c.ucwEntity.First(`"user_id" = ? AND "workspace_id" = ? AND lower("status") = 'owner'`, userID, ws); o == nil {
		return nil
	}
	owner := "owner"
	link := &identityucw.UserClientWorkspace{UserId: userID, ClientId: clientID, WorkspaceId: ws, Status: &owner}
	if err := c.ucwEntity.Insert(link); err != nil {
		// a concurrent switch may have recorded it first
		existing, _ := c.ucwEntity.First(`"user_id" = ? AND "client_id" = ? AND "workspace_id" = ?`, userID, clientID, ws)
		return existing
	}
	return link
}

// ResetSecretInitiate mirrors TS POST /reset-secret/initiate
// (app.controller.ts:1988-2033). Always returns success regardless of
// whether ref matches an account, so the response can't be used to enumerate
// accounts.
func (c *AuthController) ResetSecretInitiate(dto *InitiateDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)
	if out := c.limitAddress(context.Background(), "reset", dto.Ctx, limitReset, title); out != nil {
		return out
	}

	if u, _ := c.userEntity.First(`"ref" = ? OR "email" = ?`, dto.Ref, dto.Ref); u != nil {
		key := resetInitiatePrefix + dto.Ref + ":" + dto.Type
		entry := registerInitiateEntry{Id: u.Id, Ref: dto.Ref, Type: dto.Type, ClientId: dto.ClientId}
		bytes, _ := json.Marshal(entry)
		c.cache.Set(key, string(bytes), tempEntryTTL)

		rec := c.otpSvc.Initiate(dto.Type, u.Id, dto.Ref, "reset")
		c.sendVerificationEmail(dto.Ref, u.Id, dto.ClientId, rec)
	}

	return response.Success(map[string]any{"ref": dto.Ref}, title,
		c.lang.Translate("apps.identity.app.post.reset-secret.initiate.success", nil, pref), nil)
}

// ResetSecretVerify mirrors TS POST /reset-secret/verify (:2035-2074).
func (c *AuthController) ResetSecretVerify(dto *VerifyDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)

	tok, err := decodeToken(dto.Token)
	if err != nil {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.reset-secret.verify.error.expired", nil, pref))
	}
	key := resetInitiatePrefix + tok.Owner + ":" + tok.Type
	if _, ok := c.cache.Get(key); !ok {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.reset-secret.verify.error.expired", nil, pref))
	}
	if _, err := c.otpSvc.Verify(tok.Value, tok.Type, tok.UserID, tok.Owner, "reset", false); err != nil {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.reset-secret.verify.error.mismatch", nil, pref))
	}

	return response.Success(map[string]any{"id": tok.UserID, "client": c.clientInfo(c.pendingClientID(resetInitiatePrefix, tok))}, title,
		c.lang.Translate("apps.identity.app.post.reset-secret.verify.success", nil, pref), nil)
}

// ResetSecretUpdate mirrors TS POST /reset-secret/update (:2076-2118).
func (c *AuthController) ResetSecretUpdate(dto *ResetSecretUpdateDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)

	if dto.NewSecret != dto.ConfirmNewSecret {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.reset-secret.update.error.mismatch", nil, pref))
	}
	if code, p := secret.Refusal(dto.NewSecret); p != "" {
		return response.ErrorCode(title, p, 400, code)
	}
	tok, err := decodeToken(dto.Token)
	if err != nil {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.reset-secret.update.error.mismatch", nil, pref))
	}
	if _, err := c.otpSvc.Verify(tok.Value, tok.Type, tok.UserID, tok.Owner, "reset", true); err != nil {
		return response.BadRequest(title,
			c.lang.Translate("apps.identity.app.post.reset-secret.update.error.mismatch", nil, pref))
	}

	hashed, err := secret.Hash(dto.NewSecret)
	if err != nil {
		return response.InternalServerError(title, err.Error())
	}
	if _, err := c.userEntity.Update(&identityuser.User{Secret: &hashed}, `"id" = ?`, tok.UserID); err != nil {
		return response.InternalServerError(title, err.Error())
	}
	// a password the person chose through their mailbox is no longer an initial one
	if c.db != nil {
		_ = c.db.DB.Exec(`DELETE FROM "IdentityAttributes" WHERE "user_id" = ? AND "key" = ?`, tok.UserID, account.AttrChangeRequired).Error
	}
	// a reset is the way out of a sign-in lockout
	if u, _ := c.userEntity.First(`"id" = ?`, tok.UserID); u != nil {
		keys := []string{signInKey(u.Email), signInKey(tok.Owner)}
		if u.Ref != nil {
			keys = append(keys, signInKey(*u.Ref))
		}
		c.succeeded(context.Background(), keys...)
	}

	return response.Success(map[string]any{"id": tok.UserID, "ref": tok.Owner}, title,
		c.lang.Translate("apps.identity.app.post.reset-secret.update.success", nil, pref), nil)
}

// Attributes mirrors TS GET /attributes (:1563-1616) — always scoped to the
// current authenticated user.
func (c *AuthController) Attributes(dto *AttributesQueryDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)

	if dto.Ctx.UserID == "" {
		return response.Unauthorized(title,
			c.lang.Translate("apps.identity.app.get.attributes.error.unauthorized", nil, pref))
	}
	u, _ := c.userEntity.First(`"id" = ?`, dto.Ctx.UserID)
	if u == nil {
		return response.Unauthorized(title,
			c.lang.Translate("apps.identity.app.get.attributes.error.unauthorized", nil, pref))
	}

	attributes := c.attributesForUserFiltered(dto.Ctx.UserID, dto.Type)
	workspaces := c.workspacesForUser(dto.Ctx.UserID, dto.Ctx.ClientID)

	out := maskUser(u)
	out["attributes"] = attributes
	out["workspaces"] = workspaces
	return response.Success(out, title,
		c.lang.Translate("apps.identity.app.get.attributes.success", nil, pref), nil)
}

// createOnlyAttributeKeys mirrors TS CreateOnlyUserAttributeType
// (app.config.ts:17-21) — set-once preference fields a later PATCH can't
// silently overwrite. The time zone is not one of them: it is a person's
// choice (their profile) and changes when they move.
var createOnlyAttributeKeys = map[string]bool{"country": true, "currency": true}

// reservedAttributeKeys are written only by the server (account state, referral
// links, anything a host stores such as a PIN hash or a verification result).
// PATCH /attributes/:type rejects them: a user can edit their own preferences
// and profile, never the facts the server holds about their account.
var (
	reservedMu             sync.RWMutex
	reservedAttributeKeys  = map[string]bool{"closed_at": true, "suspended_at": true, "referrer_id": true, account.AttrChangeRequired: true}
	reservedAttributeTypes = map[string]bool{"system": true, "security": true}
)

// ReserveAttributeKeys lets a host or plugin add server-owned keys at startup.
// Keys (and types) starting with "_" are always reserved.
func ReserveAttributeKeys(keys ...string) {
	reservedMu.Lock()
	defer reservedMu.Unlock()
	for _, k := range keys {
		reservedAttributeKeys[k] = true
	}
}

// ReserveAttributeTypes reserves whole attribute types.
func ReserveAttributeTypes(types ...string) {
	reservedMu.Lock()
	defer reservedMu.Unlock()
	for _, t := range types {
		reservedAttributeTypes[t] = true
	}
}

func isReservedAttribute(attrType, key string) bool {
	if strings.HasPrefix(key, "_") || strings.HasPrefix(attrType, "_") {
		return true
	}
	reservedMu.RLock()
	defer reservedMu.RUnlock()
	return reservedAttributeKeys[key] || reservedAttributeTypes[attrType]
}

// UpdateAttribute mirrors TS PATCH /attributes/:type (:1618-1711).
func (c *AuthController) UpdateAttribute(dto *UpdateAttributesDto) types.Output {
	pref := dto.Ctx.Preference
	title := c.lang.Translate("apps.identity.app.title", nil, pref)

	if dto.Ctx.UserID == "" {
		return response.Unauthorized(title,
			c.lang.Translate("apps.identity.app.patch.attributes.error.unauthorized", nil, pref))
	}
	if dto.Type == "" {
		return response.NotFound(title,
			c.lang.Translate("apps.identity.app.patch.attributes.error.not-found", nil, pref))
	}

	// Check every key before writing any, so a rejected request changes nothing.
	for key := range dto.Body {
		if isReservedAttribute(dto.Type, key) {
			return response.Forbidden(title,
				c.lang.Translate("apps.identity.app.patch.attributes.error.reserved", map[string]any{"key": key}, pref))
		}
	}

	for key, raw := range dto.Body {
		value := fmt.Sprintf("%v", raw)
		if createOnlyAttributeKeys[key] {
			if existing, _ := c.attributeEntity.First(
				`"user_id" = ? AND "type" = ? AND "key" = ?`, dto.Ctx.UserID, dto.Type, key,
			); existing != nil {
				continue
			}
		}
		c.upsertAttribute(dto.Ctx.UserID, dto.Type, key, value)
	}

	if c.tracker != nil {
		c.tracker.Message("apps.identity.attribute.type.update", map[string]any{
			"user": dto.Ctx.UserID, "type": dto.Type,
		})
	}

	return response.Success(map[string]any{"attributes": c.attributesForUser(dto.Ctx.UserID)}, title,
		c.lang.Translate("apps.identity.app.patch.attributes.success", nil, pref), nil)
}

// --- helpers ---

// sendVerificationEmail dispatches the OTP over email, best-effort — a nil
// tracker (or one that no notification channel is wired to) just means no
// email goes out; it never fails the request.
//
// The email carries the code and the link the sign-up and reset screens open: they read `token`
// from the address and verify it, so the link must hold the OTP's hashed form, point at the
// right screen (`source`: register or reset) and start from this host's address (baseUrl).
func (c *AuthController) sendVerificationEmail(ref, userId, clientId string, rec *otp.OTP) {
	if c.tracker == nil {
		return
	}
	c.tracker.Message("apps.notification.message.new", map[string]any{
		"reference": utils.Reference("OTP", 32),
		"userId":    userId,
		"clientId":  clientId,
		"key":       "email-verification",
		"channels":  []string{"email"},
		// owner is the address notification delivers to. Without it the
		// provider falls back to resolving the user by id, which fails for a
		// registration in progress (the user row does not exist yet) — so a
		// verification code was generated and never sent.
		"data": map[string]any{
			"code": rec.Value, "ref": ref, "owner": ref,
			"hashed": rec.Hashed, "token": url.QueryEscape(rec.Hashed), "source": rec.Source, "isRegister": rec.IsRegister, "isReset": rec.IsReset,
			"baseUrl": publicBaseURL(),
		},
		"subject":   "Email Verification",
		"type":      "security",
		"priority":  "medium",
		"scope":     "user",
	})
}

// bootstrapWorkspace creates a default workspace + owner UCW row for a new
// user. Same shape as provider/authorize.controller.go's bootstrapWorkspace.
func (c *AuthController) bootstrapWorkspace(u *identityuser.User, clientId string) *identityworkspace.Workspace {
	if c.workspaceEntity == nil || c.ucwEntity == nil || !org.SelfService() {
		return nil
	}
	ws := &identityworkspace.Workspace{
		UserId: u.Id, ClientId: clientId, Name: "My Workspace", Slug: utils.Reference("WS", 16),
	}
	// Its handle comes from the person's address (renamed in onboarding).
	local, _, _ := strings.Cut(u.Email, "@")
	if local == "" {
		local = u.Name
	}
	if err := c.insertWithHandle(ws, "", local, ""); err != nil {
		return nil
	}
	owner := "owner"
	_ = c.ucwEntity.Insert(&identityucw.UserClientWorkspace{
		UserId: u.Id, ClientId: clientId, WorkspaceId: ws.Id, Status: &owner,
	})
	return ws
}

// wsID returns ws.Id, or "" if bootstrapWorkspace failed (ws == nil).
func wsID(ws *identityworkspace.Workspace) string {
	if ws == nil {
		return ""
	}
	return ws.Id
}

// workspacesForUser mirrors provider/authorize.controller.go's helper of the
// same name.
func (c *AuthController) workspacesForUser(userId, clientId string) []identityworkspace.Workspace {
	if c.ucwEntity == nil || c.workspaceEntity == nil {
		return nil
	}
	links, _ := c.ucwEntity.Find(0, 0, `"user_id" = ? AND "client_id" = ?`, userId, clientId)
	out := make([]identityworkspace.Workspace, 0, len(links))
	for _, link := range links {
		if w, err := c.workspaceEntity.First(`"id" = ?`, link.WorkspaceId); err == nil && w != nil {
			out = append(out, *w)
		}
	}
	return out
}

// attributesForUser groups every Attribute row for userId into
// {[type]: {[key]: value}}, mirroring TS attributeService.getAll.
func (c *AuthController) attributesForUser(userId string) map[string]map[string]string {
	return c.attributesForUserFiltered(userId, "")
}

func (c *AuthController) attributesForUserFiltered(userId, attrType string) map[string]map[string]string {
	out := map[string]map[string]string{}
	if c.attributeEntity == nil {
		return out
	}
	var rows []identityattribute.Attribute
	if attrType != "" {
		rows, _ = c.attributeEntity.Find(0, 0, `"user_id" = ? AND "type" = ?`, userId, attrType)
	} else {
		rows, _ = c.attributeEntity.Find(0, 0, `"user_id" = ?`, userId)
	}
	for _, row := range rows {
		if row.Type == nil || row.Value == nil {
			continue
		}
		if out[*row.Type] == nil {
			out[*row.Type] = map[string]string{}
		}
		out[*row.Type][row.Key] = *row.Value
	}
	return out
}

// upsertAttribute writes one (type, key) => value row, idempotently.
func (c *AuthController) upsertAttribute(userId, attrType, key, value string) {
	if c.attributeEntity == nil {
		return
	}
	existing, _ := c.attributeEntity.First(`"user_id" = ? AND "type" = ? AND "key" = ?`, userId, attrType, key)
	if existing != nil {
		v := value
		existing.Value = &v
		_, _ = c.attributeEntity.Update(existing, `"id" = ?`, existing.Id)
		return
	}
	t := attrType
	v := value
	_ = c.attributeEntity.Insert(&identityattribute.Attribute{UserId: userId, Key: key, Value: &v, Type: &t})
}

// upsertAttributes upserts several (type, key) => value pairs, skipping
// blank values (mirrors the "silently drop empty fields" behaviour used
// throughout the ported handlers above).
func (c *AuthController) upsertAttributes(userId, attrType string, kv map[string]string) {
	for key, value := range kv {
		if value == "" {
			continue
		}
		c.upsertAttribute(userId, attrType, key, value)
	}
}

// redeemReferralCode mirrors provider/authorize.controller.go's helper —
// duplicated rather than shared because that one writes the camelCase
// `referralCode`/`referrerId` keys the OAuth path already established, while
// this one (freshly porting from TS, which was never ported into the OAuth
// path) uses TS's own snake_case `referral_code`/`referrer_id`. The two
// paths' attribute keys are already inconsistent with each other before this
// change; reconciling that is a separate cleanup, not this task's job.
func (c *AuthController) redeemReferralCode(userId, code string) {
	if c.attributeEntity == nil {
		return
	}
	referrer, _ := c.attributeEntity.First(`"type" = ? AND "key" = ? AND "value" = ?`, "user", "referral_code", code)
	if referrer == nil {
		return
	}
	c.upsertAttribute(userId, "user", "referrer_id", referrer.UserId)
}

// logDeviceLogin records a DeviceLog row for a successful login. Same shape
// as provider/authorize.controller.go's helper, minus the OAuth `profile`
// object this path never has.
func (c *AuthController) logDeviceLogin(deviceId, sessionId string, ntx ntxctx.NTXContext) {
	if c.deviceLogEntity == nil || deviceId == "" {
		return
	}
	country, _ := ntx.Preference["country"].(string)
	meta, _ := json.Marshal(map[string]any{
		"theme": ntx.Preference["theme"], "language": ntx.Preference["language"],
		"timezone": ntx.Preference["timezone"], "currency": ntx.Preference["currency"],
	})
	_ = c.deviceLogEntity.Insert(&identitydevicelog.DeviceLog{
		DeviceId: deviceId, SessionId: &sessionId, Event: "login", Country: &country, Meta: meta,
	})
	if sessionId != "" && c.deviceSessionEntity != nil {
		if row, _ := c.deviceSessionEntity.First(`"id" = ?`, sessionId); row != nil {
			row.LastSeenAt = nil // a sign-in is always a use
			c.touchSession(row, ntx.IP)
			client := ""
			if row.ClientId != nil {
				client = *row.ClientId
			}
			c.noteDevice(row.UserId, deviceId, client, ntx.IP)
		}
	}
}

// seedDefaultRoles ensures the global Admin/Member RoleType + wildcard
// PermissionType + Permission catalog rows exist. Identical in shape to
// provider/authorize.controller.go's helper of the same name — see the
// package doc's note on per-user Role assignment not being done by either
// path.
func (c *AuthController) seedDefaultRoles() {
	if c.roleTypeEntity == nil || c.permissionTypeEntity == nil || c.permissionEntity == nil {
		return
	}
	defaults := []struct{ roleName, permName, permVerb, permScope string }{
		{"Admin", "admin:*:*:*:*:*:workspace", "*", "workspace"},
		{"Member", "member:*:*:*:*:workspace", "update", "workspace"},
	}
	for _, def := range defaults {
		rt, _ := c.roleTypeEntity.First(`"name" = ?`, def.roleName)
		if rt == nil {
			rt = &identityroletype.RoleType{Name: def.roleName}
			_ = c.roleTypeEntity.Insert(rt)
		}
		pt, _ := c.permissionTypeEntity.First(`"name" = ?`, def.permName)
		if pt == nil {
			pt = &identitypermissiontype.PermissionType{Name: def.permName}
			_ = c.permissionTypeEntity.Insert(pt)
		}
		if existing, _ := c.permissionEntity.First(
			`"role_type_id" = ? AND "permission_type_id" = ?`, rt.Id, pt.Id,
		); existing != nil {
			continue
		}
		rtId, ptId := rt.Id, pt.Id
		_ = c.permissionEntity.Insert(&identitypermission.Permission{
			RoleTypeId: &rtId, PermissionTypeId: &ptId,
			Key: def.permName, Action: def.permVerb, Scope: def.permScope,
		})
	}
}

// maskUser mirrors TS maskUser() / provider/authorize.controller.go's helper
// of the same name — strips Secret before the user envelope reaches a
// client.
func maskUser(u *identityuser.User) map[string]any {
	if u == nil {
		return nil
	}
	out := map[string]any{"id": u.Id, "name": u.Name, "email": u.Email}
	if u.Ref != nil {
		out["ref"] = *u.Ref
	}
	if u.Type != nil {
		out["type"] = *u.Type
	}
	return out
}

// publicBaseURL is the address people reach this host at, for links in email: PUBLIC_BASE_URL, else
// the origin of GUARD_BASE_URL (the sign-in screens' address), else BASE_URL, else this machine on
// PORT. It never names another product's domain: a host that sets none of them gets links that only
// work locally, and production hosts must set PUBLIC_BASE_URL.
func publicBaseURL() string {
	if v := strings.TrimRight(os.Getenv("PUBLIC_BASE_URL"), "/"); v != "" {
		return v
	}
	if g := os.Getenv("GUARD_BASE_URL"); g != "" {
		if u, err := url.Parse(g); err == nil && u.Scheme != "" && u.Host != "" {
			return u.Scheme + "://" + u.Host
		}
	}
	if v := strings.TrimRight(os.Getenv("BASE_URL"), "/"); v != "" {
		return v
	}
	if port := os.Getenv("PORT"); port != "" {
		return "http://localhost:" + port
	}
	return "http://localhost"
}
