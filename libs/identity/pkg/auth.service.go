package pkg

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/awesome-goose/goose/modules/sql"
	"github.com/google/uuid"
	identityroletype "github.com/thescaffold/gox-apps/libs/identity/app/roletype"
	identityucw "github.com/thescaffold/gox-apps/libs/identity/app/userclientworkspace"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/mfa"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/secret"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/rbac"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/tokenstore"
	mrand "math/rand"
	"os"
	"slices"
	"strings"
	"time"

	identityattribute "github.com/thescaffold/gox-apps/libs/identity/app/attribute"
	identitypermission "github.com/thescaffold/gox-apps/libs/identity/app/permission"
	identityrole "github.com/thescaffold/gox-apps/libs/identity/app/role"
	"github.com/thescaffold/gox-apps/libs/identity/app/token"
	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-packages/libs/core/auth"
	"github.com/thescaffold/gox-packages/libs/core/events"
	"github.com/thescaffold/gox-packages/libs/core/security"
	"github.com/thescaffold/gox-packages/libs/core/services"
	"github.com/thescaffold/gox-packages/libs/core/utils"
)

const (
	tokenTypeRefresh = "refresh"
	tokenTypeAPI     = "api"
	accessExpiry     = 15 * time.Minute
	refreshExpiry    = 30 * 24 * time.Hour
	otpExpiry        = 10 * time.Minute
	otpCachePrefix   = "identity:otp:"
)

type AuthService struct {
	userEntity       *user.UserEntity                       `inject:""`
	tokenEntity      *token.TokenEntity                     `inject:""`
	roleEntity       *identityrole.RoleEntity               `inject:""`
	permissionEntity *identitypermission.PermissionEntity   `inject:""`
	db               *sql.Db                                `inject:""`
	roleTypeEntity   *identityroletype.RoleTypeEntity       `inject:""`
	ucwEntity        *identityucw.UserClientWorkspaceEntity `inject:""`
	attributeEntity  *identityattribute.AttributeEntity     `inject:""`
	cache            services.CacheBackend                  `inject:""`
	tracker          *events.TrackerService                 `inject:""`
}

// GenerateOTP produces a 6-digit numeric one-time code and stores it under
// `identity:otp:<handle>` in CacheBackend for otpExpiry. Returns the code so
// caller (controller) can wrap it in an event for the email/SMS dispatch.
// nil-cache tolerance: returns the code but doesn't persist it — handy for
// tests that want determinism without setting up the cache.
func (s *AuthService) GenerateOTP(handle string) string {
	code := fmt.Sprintf("%06d", mrand.Intn(1_000_000))
	if s.cache != nil && handle != "" {
		s.cache.Set(otpCachePrefix+handle, code, otpExpiry)
	}
	if s.tracker != nil && handle != "" {
		// Mirror TS trackerService.message dispatch on initiate — the
		// notification handler reads `key:'auth-initiate'` and routes the
		// code over the user's preferred channel (email/SMS).
		s.tracker.Message("apps.notification.message.new", map[string]any{
			"reference": handle,
			"key":       "auth-initiate",
			"channels":  []string{"email"},
			"data":      map[string]any{"code": code, "handle": handle},
			"subject":   "Your one-time verification code",
			"type":      "system",
			"priority":  "high",
			"scope":     "user",
		})
	}
	return code
}

// IssueTokensByHandle issues an access+refresh pair for the user identified
// by `handle` (ref OR email). Used by the OTP-verify path which has already
// validated the user out-of-band — no password check. workspaceId is the
// workspace the caller has already resolved for this session (U-S9): pass
// "" only when the user genuinely has no workspace yet (never as a
// convenience default — that's exactly the F6 bug this parameter exists to
// close, see buildClaims's own doc comment).
func (s *AuthService) IssueTokensByHandle(handle, clientId, workspaceId string) (string, string, error) {
	u, err := s.userEntity.First(`"ref" = ? OR "email" = ?`, handle, handle)
	if err != nil || u == nil {
		return "", "", errors.New("invalid credentials")
	}
	if err := s.MayOpen(context.Background(), u, workspaceId, ""); err != nil {
		return "", "", err
	}
	claims := s.buildClaims(u, clientId, workspaceId)
	access, err := auth.Sign(claims, s.jwtSecret(), accessExpiry)
	if err != nil {
		return "", "", err
	}
	refresh, err := auth.Sign(claims, s.jwtSecret(), refreshExpiry)
	if err != nil {
		return "", "", err
	}
	s.recordRefresh(u.Id, clientId, refresh, uuid.NewString(), time.Now().Add(refreshExpiry))
	return access, refresh, nil
}

// VerifyOTP returns true when the stored code for `handle` matches `code`.
// On a successful verify the stored code is removed (single-use semantics).
func (s *AuthService) VerifyOTP(handle, code string) bool {
	if s.cache == nil || handle == "" || code == "" {
		return false
	}
	stored, ok := s.cache.Get(otpCachePrefix + handle)
	if !ok || stored != code {
		return false
	}
	s.cache.Del(otpCachePrefix + handle)
	return true
}

func (s *AuthService) jwtSecret() string {
	if v := os.Getenv("JWT_SECRET"); v != "" {
		return v
	}
	return "changeme"
}

// DerivedKey is a key for one purpose (label), derived from the token signing
// secret so every instance of the host agrees on it without another setting
// (the proof-of-work challenges).
func (s *AuthService) DerivedKey(label string) []byte {
	h := hmac.New(sha256.New, []byte(s.jwtSecret()))
	h.Write([]byte("identity:" + label))
	return h.Sum(nil)
}

func (s *AuthService) hmacKey() string {
	if v := os.Getenv("HMAC_KEY"); v != "" {
		return v
	}
	return "changeme-hmac"
}

// --- Auth methods ---

// VerifyCredentials checks handle+password (accepts either the new `ref`
// column, TS-aligned Phase H, or the legacy `email` — lookup is OR'd so
// existing accounts keep working) and returns the user on success. Split out
// of Login (PLAN M1-02) so a caller that needs to check something about the
// account — closed/suspended status, say — can do so *between* verifying
// the password and issuing tokens, without revealing that status to a
// request that never had a valid password in the first place (identity/app/
// auth's Login handler is exactly this: checking suspended/closed before
// VerifyCredentials would let an attacker learn an account's status with no
// valid credentials at all).
func (s *AuthService) VerifyCredentials(handle, password string) (*user.User, error) {
	u, err := s.userEntity.First(`"ref" = ? OR "email" = ?`, handle, handle)
	if err != nil || u == nil {
		return nil, errors.New("invalid credentials")
	}
	if u.Secret == nil || !secret.Compare(password, *u.Secret) {
		return nil, errors.New("invalid credentials")
	}
	return u, nil
}

// IssueTokens signs and persists an access+refresh pair for an
// already-verified user. workspaceId (U-S9, PLAN M1-02) is the workspace
// this session's claims are scoped to — the caller must resolve it before
// calling (the user's own default membership, or one the caller
// re-verified belongs to them; see identity/app/auth's Login handler and
// SwitchWorkspace). Passing "" is only correct when the user genuinely has
// no workspace yet, never as a shortcut: an empty workspaceId here used to
// mean "every workspace's permissions, unfiltered" (TRD F6) —
// ResolveRoles/ResolvePermissions now treat it as "global-scope rows only"
// instead, but a caller that always passes "" out of convenience would
// still hand out a token good for nothing tenant-scoped, silently.
//
// sid, when given, is the device session the tokens belong to (V0-15): it goes in their claims, so
// signing that session out ends them at once (revocation.Check).
//
// Where the host has rules for it (pkg/entry), a workspace this session may not open is refused
// (*entry.Refusal).
func (s *AuthService) IssueTokens(u *user.User, clientId, workspaceId string, sid ...string) (accessToken, refreshToken string, err error) {
	if err := s.MayOpen(context.Background(), u, workspaceId, first(sid)); err != nil {
		return "", "", err
	}
	claims := s.withSession(s.buildClaims(u, clientId, workspaceId), sid)
	accessToken, err = auth.Sign(claims, s.jwtSecret(), accessExpiry)
	if err != nil {
		return "", "", err
	}
	refreshToken, err = auth.Sign(claims, s.jwtSecret(), refreshExpiry)
	if err != nil {
		return "", "", err
	}

	s.recordRefresh(u.Id, clientId, refreshToken, uuid.NewString(), time.Now().Add(refreshExpiry))
	return accessToken, refreshToken, nil
}

// IssueAccessToken mints a short-lived access token for a workspace and nothing
// else: no refresh token, and no record is written. The browser shell calls it
// (through the device's sessions) every time it needs a fresh token, and a
// refresh token per call would fill the table with credentials nobody holds.
// sid, when given, is the device session it belongs to, and a workspace may be refused (see
// IssueTokens).
func (s *AuthService) IssueAccessToken(u *user.User, clientId, workspaceId string, sid ...string) (string, error) {
	if err := s.MayOpen(context.Background(), u, workspaceId, first(sid)); err != nil {
		return "", err
	}
	return auth.Sign(s.withSession(s.buildClaims(u, clientId, workspaceId), sid), s.jwtSecret(), accessExpiry)
}

// withSession names the device session in claims ("sid") when there is one, with how its second
// sign-in step was passed and when ("amr", "auth_time"), so a token re-minted from the session
// (refresh, a workspace switch) keeps them. "bound" is the one workspace the session opens
// (pkg/entry), absent when it opens any. Such a session never carries a platform role: that
// workspace's identity provider may have made it, or its own domain hold it.
func (s *AuthService) withSession(claims map[string]any, sid []string) map[string]any {
	if len(sid) == 0 || sid[0] == "" {
		return claims
	}
	claims["sid"] = sid[0]
	if s.db == nil || s.db.DB == nil {
		return claims
	}
	var row struct {
		Amr      string
		AuthTime *time.Time
		Bound    string
	}
	if err := s.db.DB.Raw(`SELECT "amr", "auth_time", "bound_workspace_id" AS "bound" FROM "IdentityDeviceSessions" WHERE "id" = ?`, sid[0]).Scan(&row).Error; err != nil {
		return claims
	}
	if row.Amr != "" {
		claims["amr"] = strings.Split(row.Amr, ",")
	}
	if row.AuthTime != nil {
		claims["auth_time"] = row.AuthTime.Unix()
	}
	if row.Bound != "" {
		claims["bound"] = row.Bound
		if roles, ok := claims["roles"].([]string); ok {
			claims["roles"] = slices.DeleteFunc(roles, rbac.Privileged)
		}
	}
	return claims
}

// MarkSession records that device session sid passed its second step with method (mfa.Method*)
// at at; "" clears it (a new sign-in on the same device starts with nothing).
func (s *AuthService) MarkSession(sid, method string, at time.Time) error {
	if sid == "" || s.db == nil || s.db.DB == nil {
		return nil
	}
	if method == "" {
		return s.db.DB.Exec(`UPDATE "IdentityDeviceSessions" SET "amr" = '', "auth_time" = NULL WHERE "id" = ?`, sid).Error
	}
	return s.db.DB.Exec(`UPDATE "IdentityDeviceSessions" SET "amr" = ?, "auth_time" = ? WHERE "id" = ?`, AMR(method), at.UTC(), sid).Error
}

// AMR is the amr value for a second-step method: "otp" for an authenticator app, "webauthn"
// for a security key or passkey, "recovery" for a recovery code.
func AMR(method string) string {
	if method == mfa.MethodTOTP {
		return "otp"
	}
	return method
}

// ErrSecondFactorRequired: the person has two-factor authentication, so a
// one-step sign-in is refused.
var ErrSecondFactorRequired = errors.New("two-factor authentication is required; sign in with your second factor")

// Login is VerifyCredentials + IssueTokens combined, for a caller that has
// no reason to interleave anything between the two (see VerifyCredentials's
// own doc comment for why identity/app/auth's real Login handler doesn't
// use this).
func (s *AuthService) Login(handle, password, clientId, workspaceId string) (accessToken, refreshToken string, err error) {
	u, err := s.VerifyCredentials(handle, password)
	if err != nil {
		return "", "", err
	}
	// This one-step sign-in has no second step: a person with 2FA signs in
	// through apps/identity/login and /mfa/verify instead.
	if m := mfa.Default(); m != nil {
		if on, err := m.Enrolled(context.Background(), u.Id); err != nil || on {
			return "", "", ErrSecondFactorRequired
		}
	}
	return s.IssueTokens(u, clientId, workspaceId)
}

// BearerAuth verifies a JWT Bearer token and returns the decoded claims.
func (s *AuthService) BearerAuth(tokenStr string) (map[string]any, error) {
	claims, err := auth.Verify(tokenStr, s.jwtSecret())
	if err != nil {
		return nil, errors.New("invalid or expired token")
	}
	return claims, nil
}

// BasicAuth authenticates via base64-encoded "user:password" credentials.
func (s *AuthService) BasicAuth(encoded, clientId string) (map[string]any, error) {
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errors.New("invalid basic auth encoding")
	}
	parts := strings.SplitN(string(decoded), ":", 2)
	if len(parts) != 2 {
		return nil, errors.New("malformed basic auth: expected user:password")
	}
	handle, password := parts[0], parts[1]

	u, err := s.userEntity.First(`"ref" = ? OR "email" = ?`, handle, handle)
	if err != nil || u == nil {
		return nil, errors.New("invalid credentials")
	}
	if u.Secret == nil || !secret.Compare(password, *u.Secret) {
		return nil, errors.New("invalid credentials")
	}

	return s.buildClaims(u, clientId, ""), nil
}

// TokenAuth authenticates via a stored API token value.
func (s *AuthService) TokenAuth(tokenValue, clientId string) (map[string]any, error) {
	rec, err := s.tokenEntity.First(`"token" = ? AND "type" = ?`, tokenValue, tokenTypeAPI)
	if err != nil || rec == nil {
		return nil, errors.New("token not found")
	}
	if rec.ExpiresAt != nil && rec.ExpiresAt.Before(time.Now()) {
		return nil, errors.New("token expired")
	}

	u, err := s.userEntity.First(`"id" = ?`, rec.UserId)
	if err != nil || u == nil {
		return nil, errors.New("user not found")
	}

	return s.buildClaims(u, clientId, ""), nil
}

// HMACAuth verifies an HMAC-signed request signature.
// payload is the map that was signed (typically includes nonce + timestamp).
func (s *AuthService) HMACAuth(signature string, payload map[string]any) (bool, error) {
	expected, err := security.GenerateHmac(payload, "sha256", s.hmacKey())
	if err != nil {
		return false, err
	}
	if signature != expected {
		return false, errors.New("invalid hmac signature")
	}
	return true, nil
}

// RefreshToken verifies a refresh token record and issues a new access token.
func (s *AuthService) RefreshToken(refreshToken string) (string, error) {
	claims, err := auth.Verify(refreshToken, s.jwtSecret())
	if err != nil {
		return "", errors.New("invalid or expired token")
	}

	rec, err := s.tokenEntity.First(`"token" = ? AND "type" = ?`, tokenstore.HashRefresh(refreshToken), tokenTypeRefresh)
	if err != nil || rec == nil {
		return "", errors.New("token revoked")
	}
	if rec.ExpiresAt != nil && rec.ExpiresAt.Before(time.Now()) {
		return "", errors.New("token expired")
	}

	newAccess, err := auth.Sign(claims, s.jwtSecret(), accessExpiry)
	if err != nil {
		return "", err
	}
	return newAccess, nil
}

// Logout soft-deletes the token record by ID.
func (s *AuthService) Logout(tokenId string) error {
	_, err := s.tokenEntity.Delete(`"id" = ?`, tokenId)
	return err
}

// RevokeRefreshToken ends the one session a refresh token belongs to by deleting
// its record. The token must verify, so a guess cannot delete anything; a token
// already gone is not an error, so signing out twice is safe.
func (s *AuthService) RevokeRefreshToken(refreshToken string) error {
	if _, err := auth.Verify(refreshToken, s.jwtSecret()); err != nil {
		return errors.New("invalid or expired token")
	}
	_, err := s.tokenEntity.Delete(`"token" = ? AND "type" = ?`, tokenstore.HashRefresh(refreshToken), tokenTypeRefresh)
	return err
}

// ValidateToken verifies a JWT access token and returns its claims.
func (s *AuthService) ValidateToken(tokenStr string) (map[string]any, error) {
	return auth.Verify(tokenStr, s.jwtSecret())
}

// RegisterUser creates a new user with a bcrypt-hashed password. Mirrors TS:
// `ref` is set to the supplied email (the canonical handle going forward),
// `type` is set to "email" so identity-level dispatchers know which channel
// to route OTPs through. Both legacy email + new ref columns are populated.
func (s *AuthService) RegisterUser(name, email, password string) (*user.User, error) {
	hashed, err := secret.Hash(password)
	if err != nil {
		return nil, err
	}
	ref := email
	refType := "email"
	u := &user.User{
		Name:   name,
		Email:  email,
		Ref:    &ref,
		Type:   &refType,
		Secret: &hashed,
	}
	u.Id = utils.UUID()
	if err := s.userEntity.Insert(u); err != nil {
		return nil, err
	}
	user.Created(s.tracker, u, "", "", "register")
	return u, nil
}

// --- Role / Permission resolution ---

// workspaceScope builds the workspace half of a Resolve* WHERE clause. A
// real workspaceId scopes to that workspace's own rows plus global rows
// (workspace_id IS NULL); an empty one (U-S9, PLAN M1-02 / TRD F6) used to
// mean "no filter at all" — every row for every workspace this user or
// client ever touched, the exact cross-tenant leak F6 found. It now means
// "global rows only": the safe, minimal result for a session that genuinely
// has no workspace context yet, never a silent "everything."
func workspaceScope(workspaceId string) (clause string, args []any) {
	if workspaceId != "" {
		return ` AND ("workspace_id" = ? OR "workspace_id" IS NULL)`, []any{workspaceId}
	}
	return ` AND "workspace_id" IS NULL`, nil
}

// ResolveRoles returns the roles that apply to a user in a client (optionally
// scoped to workspace). A row attached to a user applies to that user alone; a
// row with no user entity applies to everyone in scope.
func (s *AuthService) ResolveRoles(userId, clientId, workspaceId string) ([]identityrole.Role, error) {
	query := `"client_id" = ?`
	args := []any{clientId}
	clause, extra := workspaceScope(workspaceId)
	query += clause + ` AND ("entity_name" IS NULL OR "entity_name" <> 'user' OR "entity_id" = ?)`
	args = append(append(args, extra...), userId)
	return s.roleEntity.Find(0, 0, query, args...)
}

// roleTypeNames names the role types behind attached roles. An attached row
// stores the type's id as its name, so without this a token never says what the
// role is.
func (s *AuthService) roleTypeNames(roles []identityrole.Role) []string {
	if s.roleTypeEntity == nil {
		return nil
	}
	ids := make([]string, 0, len(roles))
	for i := range roles {
		if roles[i].RoleTypeId != nil {
			ids = append(ids, *roles[i].RoleTypeId)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	types, err := s.roleTypeEntity.Find(0, 0, `"id" IN ?`, ids)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(types))
	for i := range types {
		names = append(names, types[i].Name)
	}
	return names
}

// membershipRoles returns the role names a user holds in a workspace, from
// their membership row. An owner also holds the admin grants. Empty when the
// user is not a member of the workspace (or no workspace is given), so a
// token never carries role grants for a workspace the user does not belong to.
func (s *AuthService) membershipRoles(userId, clientId, workspaceId string) []string {
	if s.ucwEntity == nil || workspaceId == "" {
		return nil
	}
	m, _ := s.ucwEntity.First(`"user_id" = ? AND "client_id" = ? AND "workspace_id" = ?`, userId, clientId, workspaceId)
	if m == nil || m.Status == nil || *m.Status == "" {
		return nil
	}
	role := strings.ToLower(*m.Status)
	if role == "owner" {
		return []string{"owner", "admin"}
	}
	return []string{role}
}

// rolePermissions returns the catalog grants (RegisterRolePermissions) of the
// given role names.
func (s *AuthService) rolePermissions(roles []string) []identitypermission.Permission {
	if s.roleTypeEntity == nil || len(roles) == 0 {
		return nil
	}
	types, _ := s.roleTypeEntity.Find(0, 0, `LOWER("name") IN ?`, roles)
	ids := make([]string, 0, len(types))
	for i := range types {
		ids = append(ids, types[i].Id)
	}
	if len(ids) == 0 {
		return nil
	}
	out, _ := s.permissionEntity.Find(0, 0, `"user_id" IS NULL AND "role_type_id" IN ?`, ids)
	return out
}

// ResolvePermissions returns the permissions a user holds in a client
// workspace: their own per-user grants, plus the catalog grants of the role
// their membership of that workspace carries.
func (s *AuthService) ResolvePermissions(userId, clientId, workspaceId string) ([]identitypermission.Permission, error) {
	query := `"user_id" = ? AND "client_id" = ?`
	args := []any{userId, clientId}
	clause, extra := workspaceScope(workspaceId)
	query += clause
	args = append(args, extra...)
	own, err := s.permissionEntity.Find(0, 0, query, args...)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i := range own {
		seen[own[i].Key] = true
	}
	for _, p := range s.rolePermissions(s.membershipRoles(userId, clientId, workspaceId)) {
		if !seen[p.Key] {
			seen[p.Key] = true
			own = append(own, p)
		}
	}
	// Roles the company defined, held by this person or by a team they are in.
	for _, key := range s.organisation(userId, workspaceId).Permissions {
		if !seen[key] {
			seen[key] = true
			own = append(own, identitypermission.Permission{Key: key})
		}
	}
	return own, nil
}

// organisation resolves the person's custom roles and teams in the workspace. A
// failure to read them grants nothing rather than failing the sign-in.
func (s *AuthService) organisation(userId, workspaceId string) org.Granted {
	if s.db == nil || s.db.DB == nil || workspaceId == "" {
		return org.Granted{}
	}
	g, _ := org.New(s.db.DB).For(context.Background(), workspaceId, userId)
	return g
}

// ResolvePreference returns the user's preference attributes for a client workspace.
func (s *AuthService) ResolvePreference(userId, clientId, workspaceId string) (map[string]any, error) {
	query := `"user_id" = ? AND "client_id" = ?`
	args := []any{userId, clientId}
	clause, extra := workspaceScope(workspaceId)
	query += clause
	args = append(args, extra...)
	attrs, err := s.attributeEntity.Find(0, 0, query, args...)
	if err != nil {
		return nil, err
	}

	pref := map[string]any{}
	for _, a := range attrs {
		if a.Value != nil {
			pref[a.Key] = *a.Value
		}
	}
	return pref, nil
}

// --- helpers ---

func (s *AuthService) buildClaims(u *user.User, clientId, workspaceId string) map[string]any {
	claims := map[string]any{
		"sub":      u.Id,
		"email":    u.Email,
		"clientId": clientId,
		// Issue time in milliseconds: what revocation compares against.
		"iatMs": time.Now().UnixMilli(),
	}
	if workspaceId != "" {
		claims["workspaceId"] = workspaceId
	}

	roles, _ := s.ResolveRoles(u.Id, clientId, workspaceId)
	roleNames := make([]string, 0, len(roles))
	for i := range roles {
		roleNames = append(roleNames, roles[i].Name)
	}
	for _, r := range s.membershipRoles(u.Id, clientId, workspaceId) {
		roleNames = append(roleNames, r)
	}
	claims["roles"] = append(roleNames, s.roleTypeNames(roles)...)

	permissions, _ := s.ResolvePermissions(u.Id, clientId, workspaceId)
	permKeys := make([]string, 0, len(permissions))
	for i := range permissions {
		permKeys = append(permKeys, permissions[i].Key)
	}
	claims["permissions"] = permKeys
	if g := s.organisation(u.Id, workspaceId); len(g.Teams) > 0 || len(g.Roles) > 0 {
		claims["teams"] = g.Teams
		claims["customRoles"] = g.Roles
		// What an app switch written for a team, a department or a role is matched against.
		claims["orgUnits"] = g.OrgUnits
		claims["roleIds"] = g.RoleIDs
	}

	return claims
}
